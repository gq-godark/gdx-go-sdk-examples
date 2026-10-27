// Package transport is the low-level WebSocket transport for gdx-edge.
//
// It handles:
//
//   - The docs-wire envelope (`{id, op, args}` out; `{id, op, code, data?,
//     message?}` in) and its translation to the legacy `{type, event, ...}`
//     shape the client uses internally.
//   - Authentication (login op -> auth_result frame).
//   - HPKE setup relay (binary HpkeSetup -> HpkeSetupReply).
//   - Command serialization (one in flight at a time) with timeout.
//   - Subscribe / unsubscribe ack collation.
//   - Heartbeat + staleness detection.
//   - Push frame dispatch to handler callbacks set by client.go.
//
// It does NOT handle:
//
//   - Auto-reconnect lifecycle (client.go / market_data.go).
//   - Crypto. Encrypted push frames are forwarded raw to the on-encrypted-push
//     handler; the client decrypts them via internal/session.
package transport

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/wire"
)

// Config holds optional WebSocket transport settings.
type Config struct {
	// HTTPClient is an optional override for the dial HTTP client (lets the
	// caller plug in a custom Transport with a proxy, custom TLS, etc.).
	HTTPClient *http.Client
	// Headers are extra HTTP headers sent on the upgrade request.
	Headers http.Header
	// MaxMessageSize is the per-frame size limit. Default 8 MiB (aligned with
	// Java/Python; open_orders_snapshot frames grow with resting-order count).
	MaxMessageSize int64
	// HeartbeatInterval is the ping period. Default 30s.
	HeartbeatInterval time.Duration
	// StaleTimeout: if no inbound traffic for this long, the connection is
	// considered dead. Default 120s.
	StaleTimeout time.Duration
	// MissedHeartbeatLimit closes the connection after this many consecutive
	// heartbeat intervals without inbound traffic. Default 2.
	MissedHeartbeatLimit int
	// CommandTimeout: max wait for a command ack. Default 30s.
	CommandTimeout time.Duration
	// LegacyWire selects the legacy `{type, data}` wire envelope. The default
	// (zero value, false) uses the docs envelope `{id, op, args}` which is
	// what every gdx-edge deployment after `v0.x` speaks.
	LegacyWire bool
}

func (c *Config) applyDefaults() {
	if c.MaxMessageSize == 0 {
		c.MaxMessageSize = 8 * 1024 * 1024
	}
	if c.HeartbeatInterval == 0 {
		c.HeartbeatInterval = 30 * time.Second
	}
	if c.StaleTimeout == 0 {
		c.StaleTimeout = 120 * time.Second
	}
	if c.MissedHeartbeatLimit == 0 {
		c.MissedHeartbeatLimit = 2
	}
	if c.CommandTimeout == 0 {
		c.CommandTimeout = 30 * time.Second
	}
}

// useDocsWire is the boolean view the rest of the transport uses internally.
func (c *Config) useDocsWire() bool { return !c.LegacyWire }

// Message is the normalized inbound message envelope handled by the client.
type Message = map[string]any

var (
	// ErrNotConnected means the frame was not written: no live socket.
	ErrNotConnected = errors.New("not connected")
	// ErrClosed means the socket closed after the frame was written and
	// before its reply arrived.
	ErrClosed = errors.New("transport closed while awaiting ack")
	// ErrCommandTimeout means no reply arrived within CommandTimeout.
	ErrCommandTimeout = errors.New("command timed out")
)

// Handlers are the callbacks the client registers for unsolicited frames.
type Handlers struct {
	OnAuthResult         func(Message)
	OnSessionEstablished func(Message)
	OnRekeyRequired      func(Message)
	OnEncryptedPush      func(Message)
	OnPublicMessage      func(Message)
	OnStale              func(reason string)
	OnDisconnect         func()
}

// Transport is one live WebSocket session with gdx-edge.
type Transport struct {
	url     string
	config  Config
	use     bool // docs-wire shorthand
	handler Handlers

	// connection state
	mu        sync.Mutex
	conn      *websocket.Conn
	connected bool
	closed    bool

	// writeMu serializes every frame write (commands, heartbeat ping, and
	// pong replies to edge pings).
	writeMu sync.Mutex

	// Command waiters.
	//
	// cmdLock serializes only the *send* (nonce assignment, encryption, and
	// the WS write) so frames leave in nonce order; the round-trip wait
	// happens without the lock. Correlation-keyed commands (encrypted trading
	// ops) may therefore be in flight concurrently, each matched back by
	// correlation id (or wire id, which business rejects carry when the header
	// correlation id is dropped). Commands without a correlation id use the
	// single `pending` slot and stay serialized.
	cmdLock   sync.Mutex
	pending   chan Message
	pendingMu sync.Mutex
	byCorr    map[string]chan Message
	byWireID  map[string]chan Message

	// HPKE setup waiter (binary HpkeSetupReply).
	sessionMu      sync.Mutex
	pendingSession chan Message

	// subscription ack waiter
	subWaiter chan error
	subExpect int
	subOp     string
	subMu     sync.Mutex

	// liveness tracking
	lastInbound               time.Time
	inboundSinceLastHeartbeat bool
	missedCount               int
	livenessMu                sync.Mutex

	// goroutine bookkeeping
	loopCtx    context.Context
	loopCancel context.CancelFunc
	wg         sync.WaitGroup
}

// New constructs an unconnected Transport. Call Connect to dial.
func New(targetURL string, config Config, handlers Handlers) *Transport {
	config.applyDefaults()
	return &Transport{
		url:      targetURL,
		config:   config,
		use:      config.useDocsWire(),
		handler:  handlers,
		byCorr:   make(map[string]chan Message),
		byWireID: make(map[string]chan Message),
	}
}

// IsConnected reports whether the underlying WS connection is open.
func (t *Transport) IsConnected() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.connected && t.conn != nil
}

// UseDocsWire reports the current wire envelope mode.
func (t *Transport) UseDocsWire() bool {
	return t.use
}

func newWireID() string {
	return uuid.NewString()
}

// Connect opens the WebSocket and starts the recv + heartbeat goroutines.
// Connect is NOT safe to call concurrently with itself.
func (t *Transport) Connect(ctx context.Context) error {
	opts := &websocket.DialOptions{
		HTTPClient: t.config.HTTPClient,
		HTTPHeader: t.config.Headers,
	}
	conn, _, err := websocket.Dial(ctx, t.url, opts)
	if err != nil {
		return fmt.Errorf("websocket dial %s: %w", t.url, err)
	}
	if t.config.MaxMessageSize > 0 {
		conn.SetReadLimit(t.config.MaxMessageSize)
	}

	loopCtx, loopCancel := context.WithCancel(context.Background())

	t.mu.Lock()
	t.conn = conn
	t.connected = true
	t.closed = false
	t.loopCtx = loopCtx
	t.loopCancel = loopCancel
	t.mu.Unlock()

	t.livenessMu.Lock()
	t.lastInbound = time.Now()
	t.inboundSinceLastHeartbeat = true
	t.missedCount = 0
	t.livenessMu.Unlock()

	t.wg.Add(2)
	go t.recvLoop(loopCtx, conn, loopCancel)
	go t.heartbeatLoop(loopCtx, conn)
	return nil
}

// Disconnect closes the WebSocket and stops all background goroutines. Safe
// to call from multiple goroutines; subsequent calls are no-ops.
func (t *Transport) Disconnect() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.connected = false
	conn := t.conn
	t.conn = nil
	cancel := t.loopCancel
	t.loopCancel = nil
	t.loopCtx = nil
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "disconnect")
	}
	t.rejectPending(errors.New("disconnected"))
	t.wg.Wait()
}

// SendBinary writes a single WebSocket binary frame.
func (t *Transport) SendBinary(ctx context.Context, payload []byte) error {
	t.mu.Lock()
	conn := t.conn
	connected := t.connected
	t.mu.Unlock()
	if conn == nil || !connected {
		return ErrNotConnected
	}
	if err := t.writeFrame(ctx, conn, websocket.MessageBinary, payload); err != nil {
		t.handleWriteError(ctx, conn, err)
		return err
	}
	return nil
}

func (t *Transport) writeFrame(ctx context.Context, conn *websocket.Conn, typ websocket.MessageType, payload []byte) error {
	if conn == nil {
		return ErrNotConnected
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	return conn.Write(ctx, typ, payload)
}

// SendJSON serializes obj and writes it as a single WebSocket text frame.
func (t *Transport) SendJSON(ctx context.Context, obj any) error {
	t.mu.Lock()
	conn := t.conn
	connected := t.connected
	t.mu.Unlock()
	if conn == nil || !connected {
		return ErrNotConnected
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	if err := t.writeFrame(ctx, conn, websocket.MessageText, b); err != nil {
		t.handleWriteError(ctx, conn, err)
		return err
	}
	return nil
}

// commandKeys extracts the header correlation id and wire id from an outbound
// payload. Correlation id selects the concurrent routing path; wire id is a
// fallback for error frames that omit the correlation id.
func commandKeys(payload any) (corr, wireID string) {
	m, ok := payload.(map[string]any)
	if !ok {
		return "", ""
	}
	if id, ok := m["id"].(string); ok {
		wireID = id
	}
	var header map[string]any
	if args, ok := m["args"].(map[string]any); ok {
		header, _ = args["header"].(map[string]any)
	}
	if header == nil {
		if data, ok := m["data"].(map[string]any); ok {
			header, _ = data["header"].(map[string]any)
		}
	}
	if header != nil {
		if c, ok := header["correlation_id"].(string); ok && c != "" {
			corr = correlationKeyFromString(c)
		}
	}
	return corr, wireID
}

// SendCommand sends a JSON payload and waits for its matching ack or error.
func (t *Transport) SendCommand(ctx context.Context, payload any) (Message, error) {
	return t.SendCommandFunc(ctx, func() (any, error) { return payload, nil })
}

// SendCommandFunc builds the frame via prepare while holding the send lock,
// then sends it and awaits its ack/error. prepare lets the caller keep nonce
// assignment and encryption atomic with the send so concurrent commands still
// hit the wire in nonce order. Commands carrying a correlation id are matched
// back by that id (or wire id) and may be in flight concurrently; commands
// without one fall back to the serialized single slot.
func (t *Transport) SendCommandFunc(ctx context.Context, prepare func() (any, error)) (Message, error) {
	waiter := make(chan Message, 1)

	t.cmdLock.Lock()
	payload, err := prepare()
	if err != nil {
		t.cmdLock.Unlock()
		return nil, err
	}
	corr, wireID := commandKeys(payload)

	if corr == "" {
		// Serialized single-slot path: keep the lock across the round-trip so
		// the unkeyed response cannot be confused with another command.
		defer t.cmdLock.Unlock()
		t.pendingMu.Lock()
		t.pending = waiter
		t.pendingMu.Unlock()
		defer func() {
			t.pendingMu.Lock()
			t.pending = nil
			t.pendingMu.Unlock()
		}()
		if err := t.SendJSON(ctx, payload); err != nil {
			return nil, err
		}
		return t.awaitWaiter(ctx, waiter)
	}

	// Concurrent path: register keyed waiter, send, then release the lock and
	// await the response off-lock so other commands can pipeline.
	t.pendingMu.Lock()
	t.byCorr[corr] = waiter
	if wireID != "" {
		t.byWireID[wireID] = waiter
	}
	t.pendingMu.Unlock()

	cleanup := func() {
		t.pendingMu.Lock()
		delete(t.byCorr, corr)
		if wireID != "" {
			delete(t.byWireID, wireID)
		}
		t.pendingMu.Unlock()
	}

	if err := t.SendJSON(ctx, payload); err != nil {
		cleanup()
		t.cmdLock.Unlock()
		return nil, err
	}
	t.cmdLock.Unlock()

	defer cleanup()
	return t.awaitWaiter(ctx, waiter)
}

// SendHpkeSetup sends a binary HpkeSetup frame and waits for HpkeSetupReply.
func (t *Transport) SendHpkeSetup(ctx context.Context, frame []byte) (Message, error) {
	waiter := make(chan Message, 1)
	t.sessionMu.Lock()
	t.pendingSession = waiter
	t.sessionMu.Unlock()
	defer func() {
		t.sessionMu.Lock()
		t.pendingSession = nil
		t.sessionMu.Unlock()
	}()

	if err := t.SendBinary(ctx, frame); err != nil {
		return nil, err
	}
	return t.awaitWaiter(ctx, waiter)
}

// SendBinaryCommand builds a binary TradingWsBinaryFrame via prepare while
// holding the send lock, registers a correlation-keyed waiter, sends the frame,
// and awaits the matching encrypted_push ack.
func (t *Transport) SendBinaryCommand(ctx context.Context, corrID string, prepare func() ([]byte, error)) (Message, error) {
	if corrID == "" {
		return nil, errors.New("encrypted command requires correlation id")
	}
	waiter := make(chan Message, 1)

	t.cmdLock.Lock()
	payload, err := prepare()
	if err != nil {
		t.cmdLock.Unlock()
		return nil, err
	}
	t.pendingMu.Lock()
	t.byCorr[corrID] = waiter
	t.pendingMu.Unlock()

	cleanup := func() {
		t.pendingMu.Lock()
		delete(t.byCorr, corrID)
		t.pendingMu.Unlock()
	}

	if err := t.SendBinary(ctx, payload); err != nil {
		cleanup()
		t.cmdLock.Unlock()
		return nil, err
	}
	t.cmdLock.Unlock()

	defer cleanup()
	return t.awaitWaiter(ctx, waiter)
}

func (t *Transport) awaitWaiter(ctx context.Context, waiter chan Message) (Message, error) {
	timeout := t.config.CommandTimeout
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("%w after %s", ErrCommandTimeout, timeout)
	case msg, ok := <-waiter:
		if !ok {
			return nil, ErrClosed
		}
		return msg, nil
	}
}

// SendSubscribe sends a subscribe/unsubscribe op and waits for all per-channel
// acks. op must be "subscribe" or "unsubscribe".
func (t *Transport) SendSubscribe(ctx context.Context, channels []string, op string) error {
	if len(channels) == 0 {
		return errors.New("subscribe: empty channel list")
	}

	t.cmdLock.Lock()
	defer t.cmdLock.Unlock()

	waiter := make(chan error, 1)
	t.subMu.Lock()
	t.subWaiter = waiter
	t.subExpect = len(channels)
	t.subOp = op
	t.subMu.Unlock()

	defer func() {
		t.subMu.Lock()
		t.subWaiter = nil
		t.subExpect = 0
		t.subOp = ""
		t.subMu.Unlock()
	}()

	args := make([]map[string]string, len(channels))
	for i, c := range channels {
		args[i] = map[string]string{"channel": c}
	}

	payload := map[string]any{
		"op":   op,
		"args": args,
	}
	if t.use {
		payload["id"] = newWireID()
	}
	if err := t.SendJSON(ctx, payload); err != nil {
		return err
	}

	timer := time.NewTimer(t.config.CommandTimeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("%s timed out", op)
	case err, ok := <-waiter:
		if !ok {
			return errors.New("transport closed while awaiting subscribe ack")
		}
		return err
	}
}

// Authenticate sends the login op and waits for the auth_result frame. Returns
// the parsed auth_result Message (with `account`, `session_id`, etc.).
func (t *Transport) Authenticate(ctx context.Context, apiKey string) (Message, error) {
	return t.authenticatePayload(ctx, t.loginPayload(map[string]any{"token": apiKey}))
}

func (t *Transport) AuthenticateSigned(ctx context.Context, apiKey string, timestampMs int64, signature string) (Message, error) {
	return t.authenticatePayload(ctx, t.loginPayload(map[string]any{
		"api_key":   apiKey,
		"timestamp": timestampMs,
		"signature": signature,
	}))
}

func (t *Transport) loginPayload(args map[string]any) any {
	if t.use {
		return map[string]any{"id": newWireID(), "op": "login", "args": args}
	}
	return map[string]any{"type": "auth", "data": args}
}

func (t *Transport) authenticatePayload(ctx context.Context, payload any) (Message, error) {
	result := make(chan Message, 1)
	t.mu.Lock()
	prev := t.handler.OnAuthResult
	t.handler.OnAuthResult = func(m Message) {
		select {
		case result <- m:
		default:
		}
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.handler.OnAuthResult = prev
		t.mu.Unlock()
	}()
	if err := t.SendJSON(ctx, payload); err != nil {
		return nil, err
	}

	timer := time.NewTimer(t.config.CommandTimeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errors.New("auth timed out")
	case m, ok := <-result:
		if !ok {
			return nil, errors.New("transport closed while awaiting auth")
		}
		return m, nil
	}
}

// ResolveCommand resolves any pending command future with the supplied
// message. Used by client.go to feed an encrypted_push -> decoded ack frame
// back into the awaiting SendCommand caller.
//
// Returns true if a pending command was resolved.
func (t *Transport) ResolveCommand(msg Message) bool {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	return t.resolveLocked(msg)
}

// resolveLocked routes a response to its waiter by correlation id, then wire
// id, then the serialized single slot. A reply that carries a correlation id
// only completes the waiter with that id: a late reply for another command
// is dropped. Callers must hold pendingMu.
func (t *Transport) resolveLocked(msg Message) bool {
	rawCorr := msg["correlation_id"]
	corr := correlationKey(rawCorr)
	if corr != "" {
		if ch, ok := t.byCorr[corr]; ok {
			t.deliverLocked(ch, msg)
			return true
		}
		// float64 JSON numbers cannot hold 128 bits; match on the rounded value.
		if f, ok := rawCorr.(float64); ok {
			for key, ch := range t.byCorr {
				if correlationKeyAsFloat(key) == f {
					t.deliverLocked(ch, msg)
					return true
				}
			}
		}
	}
	if wireID, _ := msg["wire_id"].(string); wireID != "" {
		if ch, ok := t.byWireID[wireID]; ok {
			t.deliverLocked(ch, msg)
			return true
		}
	}
	if corr != "" {
		return false
	}
	// No correlation id on the reply: only the unkeyed single slot may take
	// it. A keyed waiter never completes on an uncorrelated reply.
	if t.pending != nil {
		select {
		case t.pending <- msg:
			return true
		default:
			return false
		}
	}
	return false
}

func (t *Transport) deliverLocked(ch chan Message, msg Message) {
	t.forgetLocked(ch)
	select {
	case ch <- msg:
	default:
	}
}

func correlationKeyAsFloat(key string) float64 {
	n, ok := new(big.Int).SetString(key, 16)
	if !ok {
		return -1
	}
	f, _ := new(big.Float).SetInt(n).Float64()
	return f
}

// forgetLocked removes ch from both keyed waiter maps. Callers hold pendingMu.
func (t *Transport) forgetLocked(ch chan Message) {
	for k, v := range t.byCorr {
		if v == ch {
			delete(t.byCorr, k)
		}
	}
	for k, v := range t.byWireID {
		if v == ch {
			delete(t.byWireID, k)
		}
	}
}

// correlationKey normalizes a wire correlation id to a canonical lowercase-hex
// key over the underlying 16 bytes. The request header stamps the id as hex
// while edge responses return it as a decimal integer string, so both encodings
// must map to the same key (matching the Java SDK's normalizeCorrelationKey).
func correlationKey(v any) string {
	var s string
	switch value := v.(type) {
	case string:
		s = value
	case json.Number:
		s = value.String()
	case float64:
		s = big.NewFloat(value).Text('f', 0)
	case uint64:
		s = fmt.Sprintf("%d", value)
	case int64:
		s = fmt.Sprintf("%d", value)
	case int:
		s = fmt.Sprintf("%d", value)
	default:
		return ""
	}
	return correlationKeyFromString(s)
}

func correlationKeyFromString(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var n *big.Int
	var ok bool
	switch {
	case isAllDigits(s):
		n, ok = new(big.Int).SetString(s, 10)
	case len(s) == 32 && isHex(s):
		n, ok = new(big.Int).SetString(s, 16)
	default:
		// Unknown format: fall back to a lowercased passthrough so at least
		// identical encodings still match.
		return strings.ToLower(s)
	}
	if !ok || n.Sign() <= 0 || n.BitLen() > 128 {
		return strings.ToLower(s)
	}
	raw := n.Bytes()
	out := make([]byte, 16)
	copy(out[16-len(raw):], raw)
	return hex.EncodeToString(out)
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isHex(s string) bool {
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// FailInFlightCommands fails command waiters and leaves the socket open.
// Rekey uses this so a place that was already written becomes an unknown
// outcome and runs one Get Order after the new session is up.
func (t *Transport) FailInFlightCommands() {
	t.rejectPending(errors.New("rekey invalidated in-flight command"))
}

// rejectPending fails any in-flight command/subscribe waiter with err.
func (t *Transport) rejectPending(err error) {
	t.pendingMu.Lock()
	if t.pending != nil {
		close(t.pending)
	}
	// Close every concurrent waiter exactly once (the same channel may be
	// registered under both a correlation id and a wire id).
	closed := make(map[chan Message]struct{})
	for _, ch := range t.byCorr {
		if _, done := closed[ch]; !done {
			close(ch)
			closed[ch] = struct{}{}
		}
	}
	for _, ch := range t.byWireID {
		if _, done := closed[ch]; !done {
			close(ch)
			closed[ch] = struct{}{}
		}
	}
	t.byCorr = make(map[string]chan Message)
	t.byWireID = make(map[string]chan Message)
	t.pendingMu.Unlock()

	t.sessionMu.Lock()
	if t.pendingSession != nil {
		close(t.pendingSession)
		t.pendingSession = nil
	}
	t.sessionMu.Unlock()

	t.subMu.Lock()
	if t.subWaiter != nil {
		select {
		case t.subWaiter <- err:
		default:
		}
	}
	t.subMu.Unlock()
}

// failSubscribeIfWaiting completes an in-flight subscribe/unsubscribe when
// the edge rejects the channel with a bare error frame. Command rejects
// include wire_id and are left for the command waiter.
func (t *Transport) failSubscribeIfWaiting(msg Message) bool {
	if wireID, _ := msg["wire_id"].(string); wireID != "" {
		return false
	}
	t.subMu.Lock()
	defer t.subMu.Unlock()
	if t.subWaiter == nil {
		return false
	}
	errMsg, _ := msg["message"].(string)
	if errMsg == "" {
		errMsg = "channel error"
	}
	select {
	case t.subWaiter <- errors.New(errMsg):
	default:
	}
	t.subWaiter = nil
	return true
}

// recvLoop reads messages from the WS, normalizes them, and dispatches.
func (t *Transport) recvLoop(ctx context.Context, conn *websocket.Conn, cancel context.CancelFunc) {
	defer t.wg.Done()
	defer t.afterDisconnect(conn, cancel)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		if conn == nil {
			return
		}

		typ, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}

		t.noteInbound()

		if websocket.MessageType(typ) == websocket.MessageBinary {
			t.dispatchBinary(raw)
			continue
		}

		var msg Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		if op, _ := msg["op"].(string); op == "ping" {
			t.replyPong(ctx, conn, msg["id"])
			continue
		}
		t.dispatch(normalizeInboundMessage(msg))
	}
}

// replyPong answers an edge `{"id":..,"op":"ping"}` with `{"op":"pong","id":..}`.
// gdx-edge closes a socket that does not answer its idle ping.
func (t *Transport) replyPong(ctx context.Context, conn *websocket.Conn, id any) {
	b, err := json.Marshal(map[string]any{"op": "pong", "id": id})
	if err != nil {
		return
	}
	pongCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := t.writeFrame(pongCtx, conn, websocket.MessageText, b); err != nil && ctx.Err() == nil {
		t.closeForWriteFailure(conn)
	}
}

func (t *Transport) dispatchBinary(raw []byte) {
	decoded, err := wire.DecodeBinaryFrame(raw)
	if err != nil {
		return
	}
	switch decoded.Kind {
	case wire.DecodedHpkeSetupReply:
		reply := decoded.HpkeSetupReply
		if reply == nil {
			return
		}
		msg := Message{
			"type":        "hpke_setup_reply",
			"conn_id":     reply.GetConnId(),
			"established": reply.GetEstablished(),
		}
		t.sessionMu.Lock()
		ch := t.pendingSession
		t.sessionMu.Unlock()
		if ch != nil {
			select {
			case ch <- msg:
			default:
			}
			return
		}
		if t.handler.OnSessionEstablished != nil {
			t.handler.OnSessionEstablished(msg)
		}
	case wire.DecodedEncryptedPush:
		if decoded.EncryptedPush == nil {
			return
		}
		msg := wire.EncryptedPushToMessage(decoded.EncryptedPush)
		if msg == nil {
			return
		}
		if t.handler.OnEncryptedPush != nil {
			t.handler.OnEncryptedPush(msg)
		}
	}
}

// dispatch routes a normalized inbound message to the appropriate handler.
func (t *Transport) dispatch(msg Message) {
	msgType, _ := msg["type"].(string)
	event, _ := msg["event"].(string)

	switch msgType {
	case "pong":
		return
	case "auth_result":
		if t.handler.OnAuthResult != nil {
			t.handler.OnAuthResult(msg)
		}
		return
	case "session_established":
		if t.handler.OnSessionEstablished != nil {
			t.handler.OnSessionEstablished(msg)
		}
		return
	case "hpke_setup_reply":
		if t.handler.OnSessionEstablished != nil {
			t.handler.OnSessionEstablished(msg)
		}
		return
	case "rekey_required":
		if t.handler.OnRekeyRequired != nil {
			t.handler.OnRekeyRequired(msg)
		}
		return
	case "encrypted_push":
		if t.handler.OnEncryptedPush != nil {
			t.handler.OnEncryptedPush(msg)
		}
		return
	case "ack":
		t.pendingMu.Lock()
		t.resolveLocked(msg)
		t.pendingMu.Unlock()
		return
	case "error":
		// Hosted edges reject an unknown channel with a bare
		// `{type:"error", message:"invalid subscribe: ..."}` frame (no op,
		// no wire id). Command rejects carry wire_id and must stay on the
		// command waiter. Leaving the bare frame on the command path makes
		// Subscribe wait until CommandTimeout.
		if t.failSubscribeIfWaiting(msg) {
			return
		}
		t.pendingMu.Lock()
		t.resolveLocked(msg)
		t.pendingMu.Unlock()
		return
	}

	// Subscription acks come as `event=subscribe`/`unsubscribe`.
	if event == "subscribe" || event == "unsubscribe" {
		t.subMu.Lock()
		if t.subWaiter != nil && event == t.subOp {
			t.subExpect--
			if t.subExpect <= 0 {
				select {
				case t.subWaiter <- nil:
				default:
				}
				t.subWaiter = nil
			}
		}
		t.subMu.Unlock()
		return
	}

	if event == "error" {
		t.subMu.Lock()
		if t.subWaiter != nil {
			errMsg, _ := msg["message"].(string)
			if errMsg == "" {
				errMsg = "channel error"
			}
			select {
			case t.subWaiter <- errors.New(errMsg):
			default:
			}
			t.subWaiter = nil
		}
		t.subMu.Unlock()
		return
	}

	switch msgType {
	case "funding_rate_snapshot", "volume_snapshot", "open_interest_snapshot", "account_update":
		if t.handler.OnPublicMessage != nil {
			t.handler.OnPublicMessage(msg)
		}
	}
}

func (t *Transport) noteInbound() {
	t.livenessMu.Lock()
	t.lastInbound = time.Now()
	t.inboundSinceLastHeartbeat = true
	t.missedCount = 0
	t.livenessMu.Unlock()
}

func (t *Transport) closeForStale(conn *websocket.Conn, reason string) {
	t.mu.Lock()
	active := t.conn == conn && t.connected
	t.mu.Unlock()
	if !active {
		return
	}
	if t.handler.OnStale != nil {
		t.handler.OnStale(reason)
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusGoingAway, reason)
	}
}

// closeForWriteFailure closes the socket so recvLoop exits and OnDisconnect
// fires. Needed when the write half dies while reads may still succeed
// (gdx-rust-sdk#56 / Go equivalent): without this, reconnect never runs.
func (t *Transport) closeForWriteFailure(conn *websocket.Conn) {
	t.mu.Lock()
	active := t.conn == conn && t.connected
	t.mu.Unlock()
	if !active || conn == nil {
		return
	}
	_ = conn.Close(websocket.StatusGoingAway, "write failed")
}

// handleWriteError forces a disconnect when a WebSocket write fails for a
// connection-level reason. Caller context cancel/deadline alone is not treated
// as write-half death (a single timed-out command must not tear down the socket).
func (t *Transport) handleWriteError(ctx context.Context, conn *websocket.Conn, err error) {
	if err == nil {
		return
	}
	// Caller's ctx is done — Write failed because of that deadline/cancel, not
	// because the socket write half is dead.
	if ctx.Err() != nil {
		return
	}
	t.closeForWriteFailure(conn)
}

// heartbeatLoop sends periodic pings and closes the connection when the
// absolute stale timeout is exceeded or the missed-heartbeat limit is reached.
func (t *Transport) heartbeatLoop(ctx context.Context, conn *websocket.Conn) {
	defer t.wg.Done()

	ticker := time.NewTicker(t.config.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.livenessMu.Lock()
			elapsed := time.Since(t.lastInbound)
			if elapsed > t.config.StaleTimeout {
				reason := fmt.Sprintf("stale heartbeat: no inbound message for %s", t.config.StaleTimeout)
				t.livenessMu.Unlock()
				t.closeForStale(conn, reason)
				return
			}
			if !t.inboundSinceLastHeartbeat {
				t.missedCount++
			}
			if t.missedCount >= t.config.MissedHeartbeatLimit {
				reason := fmt.Sprintf(
					"stale heartbeat: missed %d heartbeat responses (limit %d)",
					t.missedCount, t.config.MissedHeartbeatLimit,
				)
				t.livenessMu.Unlock()
				t.closeForStale(conn, reason)
				return
			}
			t.inboundSinceLastHeartbeat = false
			t.livenessMu.Unlock()

			var payload any
			if t.use {
				payload = map[string]any{
					"id":   newWireID(),
					"op":   "ping",
					"args": map[string]any{},
				}
			} else {
				payload = map[string]any{"type": "ping"}
			}

			pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := t.sendJSONOnConn(pingCtx, conn, payload)
			cancel()
			if err != nil {
				// Write half gone (or ping timed out) while read may still be
				// alive — must wake reconnect; do not rely on inbound staleness.
				if ctx.Err() == nil {
					t.closeForWriteFailure(conn)
				}
				return
			}
		}
	}
}

func (t *Transport) sendJSONOnConn(ctx context.Context, conn *websocket.Conn, obj any) error {
	b, err := json.Marshal(obj)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	return t.writeFrame(ctx, conn, websocket.MessageText, b)
}

func (t *Transport) afterDisconnect(conn *websocket.Conn, cancel context.CancelFunc) {
	cancel()

	shouldNotify := false
	t.mu.Lock()
	switch {
	case t.conn == conn:
		t.connected = false
		t.conn = nil
		shouldNotify = true
	case t.closed && t.conn == nil:
		shouldNotify = true
	}
	t.mu.Unlock()
	if !shouldNotify {
		return
	}
	t.rejectPending(errors.New("connection lost"))
	if t.handler.OnDisconnect != nil {
		t.handler.OnDisconnect()
	}
}

// normalizeInboundMessage maps gdx-edge docs replies to the legacy
// `type` / `event` frames the dispatch logic expects.
//
// A docs reply has shape:
//
//	{ id, op, code, data?, message? }
//
// A legacy frame already carries `type` or `event` - those are passed through
// unchanged.
func normalizeInboundMessage(msg Message) Message {
	if _, hasType := msg["type"]; hasType {
		return msg
	}
	if _, hasOp := msg["op"]; !hasOp {
		return msg
	}
	codeFloat, ok := msg["code"].(float64)
	if !ok {
		return msg
	}
	code := int(codeFloat)

	op, _ := msg["op"].(string)
	data, _ := msg["data"].(map[string]any)
	message, _ := msg["message"].(string)
	wireID, _ := msg["id"].(string)

	switch {
	case op == "pong" && code == 0:
		return Message{"type": "pong"}

	case op == "login":
		if code != 0 {
			errText := message
			if errText == "" {
				errText = "authentication failed"
			}
			out := Message{
				"type":    "auth_result",
				"success": false,
				"error":   errText,
				"code":    code,
			}
			if d, ok := retryAfterFromData(data); ok {
				out["retry_after"] = d
			}
			return out
		}
		if data != nil {
			out := Message{
				"type":    "auth_result",
				"success": true,
			}
			for _, k := range []string{
				"account", "user_uuid", "account_id", "session_id",
				"token_expires_at", "conn_id",
			} {
				if v, ok := data[k]; ok {
					out[k] = v
				}
			}
			return out
		}
		return Message{"type": "auth_result", "success": false, "error": "invalid auth response"}

	case op == "hpke.setup" || op == "hpke_setup":
		if code != 0 {
			errText := message
			if errText == "" {
				errText = "HPKE setup failed"
			}
			return Message{"type": "error", "message": errText}
		}
		if data == nil {
			return Message{"type": "error", "message": "invalid HPKE setup response"}
		}
		return Message{
			"type":        "hpke_setup_reply",
			"conn_id":     data["conn_id"],
			"message":     data["message"],
			"established": data["established"],
		}

	case op == "session.setup" || op == "session_setup":
		return Message{"type": "error", "message": "session.setup is not supported (HPKE WebSocket required)"}

	case op == "subscribe" || op == "unsubscribe":
		if code != 0 {
			ch := ""
			if data != nil {
				ch = stringFromAny(data["channel"])
			}
			errText := message
			if errText == "" {
				errText = "channel error"
			}
			return Message{"event": "error", "message": errText, "channel": ch}
		}
		if data != nil {
			if ch, hasCh := data["channel"]; hasCh {
				return Message{"event": op, "channel": ch}
			}
		}
		return Message{"event": op}

	case op == "logout":
		if code != 0 {
			errText := message
			if errText == "" {
				errText = "logout failed"
			}
			return Message{"type": "error", "message": errText}
		}
		return Message{"type": "ack", "success": true}

	case op == "order.place" || op == "order.cancel" || op == "order.modify" ||
		op == "order.mass_quote" || op == "order.batch_cancel" || op == "order.batch_modify" ||
		op == "order.encrypted":
		// Edge replies to a binary encrypted order echo op order.encrypted
		// with id = the decimal header correlation id.
		var corr any
		if data != nil {
			corr = data["correlation_id"]
		}
		if corr == nil && op == "order.encrypted" && wireID != "" && isAllDigits(wireID) {
			corr = wireID
		}
		if code != 0 {
			errText := message
			if errText == "" {
				errText = "order error"
			}
			// wire_id lets a concurrent command's error route to its waiter
			// even when the edge omits the header correlation id on rejects.
			out := Message{"type": "error", "message": errText, "wire_id": wireID}
			if corr != nil {
				out["correlation_id"] = corr
			}
			if ec := stringFromAny(msg["error_code"]); ec != "" {
				out["error_code"] = ec
			} else if data != nil {
				if ec := stringFromAny(data["error_code"]); ec != "" {
					out["error_code"] = ec
				}
			}
			return out
		}
		if data == nil {
			return Message{"type": "error", "message": "invalid order response", "wire_id": wireID}
		}
		// If the server responded with an encrypted ack, surface it as an
		// encrypted_push frame the client will decrypt.
		if mt, _ := data["message_type"].(string); mt != "" {
			ciphertext := stringFromAny(data["ciphertext"])
			if ciphertext == "" {
				ciphertext = stringFromAny(data["encrypted_body"])
			}
			if ciphertext != "" {
				return Message{
					"type":           "encrypted_push",
					"message_type":   mt,
					"encrypted_body": ciphertext,
					"nonce":          data["nonce"],
					"fencing_epoch":  data["fencing_epoch"],
					"correlation_id": data["correlation_id"],
					"session_seq":    data["session_seq"],
					"wire_id":        wireID,
				}
			}
		}
		out := Message{"type": "ack", "wire_id": wireID}
		for _, k := range []string{"success", "order_id", "sequence", "error", "error_code", "correlation_id"} {
			if v, ok := data[k]; ok {
				out[k] = v
			}
		}
		if _, has := out["success"]; !has {
			out["success"] = true
		}
		return out
	}

	if data != nil {
		if ev, _ := data["event"].(string); ev == "rekey_required" {
			return Message{"type": "rekey_required", "session_id": data["session_id"]}
		}

		mt, _ := data["message_type"].(string)
		if mt != "" {
			ciphertext := stringFromAny(data["ciphertext"])
			if ciphertext == "" {
				ciphertext = stringFromAny(data["encrypted_body"])
			}
			if ciphertext != "" {
				return Message{
					"type":           "encrypted_push",
					"message_type":   mt,
					"encrypted_body": ciphertext,
					"nonce":          data["nonce"],
					"fencing_epoch":  data["fencing_epoch"],
					"correlation_id": data["correlation_id"],
					"session_seq":    data["session_seq"],
				}
			}
		}
	}

	return msg
}

// retryAfterFromData reads a login rate-limit delay. retry_after_ms is
// milliseconds. Retry-After and retry_after are seconds, matching the HTTP header.
func retryAfterFromData(data map[string]any) (time.Duration, bool) {
	if data == nil {
		return 0, false
	}
	if n, ok := jsonNumber(data["retry_after_ms"]); ok {
		if n < 0 {
			n = 0
		}
		return time.Duration(n) * time.Millisecond, true
	}
	for _, key := range []string{"Retry-After", "retry_after"} {
		if n, ok := jsonNumber(data[key]); ok {
			if n < 0 {
				n = 0
			}
			return time.Duration(n) * time.Second, true
		}
		if s, ok := data[key].(string); ok {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				continue
			}
			return time.Duration(n) * time.Second, true
		}
	}
	return 0, false
}

func jsonNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}

func stringFromAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// EdgeURL canonicalises an SDK base URL by appending /ws/v1 when not already
// present. Mirrors python's _resolve_edge_url helper.
func EdgeURL(base string) string {
	base = strings.TrimRight(base, "/")
	parsed, err := url.Parse(base)
	if err != nil {
		return base + "/ws/v1"
	}
	if strings.HasSuffix(parsed.Path, "/ws/v1") {
		return base
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/ws/v1"
	return parsed.String()
}

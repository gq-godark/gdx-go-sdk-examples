package godark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

// MarketDataMessage is the parsed JSON envelope for one market-data frame.
//
// GoDark is a darkpool: there is no public order book or trade tape. The
// public `/ws/v1` channels are `volume`, `open_interest` and `funding_rate`
// snapshots. Raw is the decoded JSON object.
type MarketDataMessage struct {
	Type    string // "volume_snapshot" / "open_interest_snapshot" / "funding_rate_snapshot" / ...
	Channel string // "volume" / "open_interest" / "funding_rate", or "" for control frames
	Raw     map[string]any
}

// PublicChannels are the channels served on `/ws/v1`.
var PublicChannels = []string{"volume", "open_interest", "funding_rate"}

var snapshotChannel = map[string]string{
	"volume_snapshot":        "volume",
	"open_interest_snapshot": "open_interest",
	"funding_rate_snapshot":  "funding_rate",
}

func isPublicChannel(channel string) bool {
	for _, c := range PublicChannels {
		if c == channel {
			return true
		}
	}
	return false
}

// MarketDataConfig configures NewMarketDataClient.
type MarketDataConfig struct {
	// BaseURL is the edge host origin (e.g. `wss://api.godark-dex.com`); the
	// client dials its `/ws/v1` path. Defaults to the production edge when
	// empty.
	BaseURL string

	// HTTPClient is forwarded to the underlying coder/websocket dialer for
	// the upgrade request.
	HTTPClient *http.Client

	// Headers are extra HTTP headers sent on the upgrade request.
	Headers http.Header

	// HeartbeatInterval is the JSON-ping period. Default 30s.
	HeartbeatInterval time.Duration

	// StaleTimeout is the absolute cap without inbound traffic. Default 120s.
	StaleTimeout time.Duration

	// MissedHeartbeatLimit closes after this many consecutive heartbeat
	// intervals without inbound traffic. Default 2.
	MissedHeartbeatLimit int

	// DisableAutoReconnect suppresses automatic reconnect after unexpected
	// disconnects. Default false (auto-reconnect enabled).
	DisableAutoReconnect bool

	// MaxMessageSize bounds the per-frame size. Default 1 MiB.
	MaxMessageSize int64

	// EventBufferSize is the max in-memory buffer of dispatched events on
	// the per-stream channels. When full, the oldest event is dropped.
	// Default 256.
	EventBufferSize int
}

func rewriteHTTPToWS(url string) string {
	if strings.HasPrefix(url, "http://") {
		return "ws://" + strings.TrimPrefix(url, "http://")
	}
	if strings.HasPrefix(url, "https://") {
		return "wss://" + strings.TrimPrefix(url, "https://")
	}
	return url
}

// tradingWsURL mirrors Java GodarkClient.wsUrl / Python _ws_url.
func tradingWsURL(baseURL string) string {
	url := rewriteHTTPToWS(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if strings.HasSuffix(url, "/ws/v1") {
		return url
	}
	if strings.HasSuffix(url, "/ws") {
		return url + "/v1"
	}
	return url + "/ws/v1"
}

// ResolveMarketDataWsURL is the `/ws/v1` URL for baseURL (`http(s)` is
// rewritten to `ws(s)`).
func ResolveMarketDataWsURL(baseURL string) string {
	return tradingWsURL(baseURL)
}

// SubscriptionCallbackKey is the public channel a market-data frame belongs
// to, or "" for control frames. The edge embeds the first snapshot in the
// subscribe ack as `data.type`.
func SubscriptionCallbackKey(msg map[string]any) string {
	typ, _ := msg["type"].(string)
	if typ == "" {
		if data, ok := msg["data"].(map[string]any); ok {
			typ, _ = data["type"].(string)
		}
	}
	return snapshotChannel[typ]
}

// MarketDataClient is the public market-data WebSocket client.
//
// It auto-reconnects after unexpected disconnects unless DisableAutoReconnect
// is set or Disconnect() was called intentionally.
type MarketDataClient struct {
	url     string
	cfg     MarketDataConfig
	bufSize int

	conn   *websocket.Conn
	connMu sync.Mutex
	// writeMu serializes frame writes, including pong replies to edge pings.
	writeMu sync.Mutex

	// callbacks per public channel.
	cbMu      sync.RWMutex
	callbacks map[string][]func(MarketDataMessage)

	// every decoded frame is also pushed onto rawCh.
	rawCh chan MarketDataMessage

	// channels to subscribe again after a reconnect (caller-controlled).
	desiredMu sync.Mutex
	desired   map[string]struct{}

	disconnectMu sync.RWMutex
	disconnectCB []func()
	errorMu      sync.RWMutex
	errorCB      []func(error)
	reconnectMu  sync.RWMutex
	reconnectCB  []func()

	// liveness
	livenessMu                sync.Mutex
	lastInbound               time.Time
	inboundSinceLastHeartbeat bool
	missedCount               int

	disableAutoReconnect bool
	intentionalClose     bool
	reconnectLoopMu      sync.Mutex
	reconnectInProgress  bool

	loopCtx    context.Context
	loopCancel context.CancelFunc
	wg         sync.WaitGroup

	closed bool
	mu     sync.Mutex
}

// NewMarketDataClient constructs an unconnected market-data client. Call
// Connect to dial.
func NewMarketDataClient(cfg MarketDataConfig) *MarketDataClient {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = defaultEdgeBaseURL
	}
	resolved := ResolveMarketDataWsURL(base)

	bufSize := cfg.EventBufferSize
	if bufSize <= 0 {
		bufSize = 256
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = 30 * time.Second
	}
	if cfg.StaleTimeout == 0 {
		cfg.StaleTimeout = 120 * time.Second
	}
	if cfg.MissedHeartbeatLimit == 0 {
		cfg.MissedHeartbeatLimit = 2
	}
	if cfg.MaxMessageSize == 0 {
		cfg.MaxMessageSize = 1 << 20
	}

	return &MarketDataClient{
		url:                  resolved,
		cfg:                  cfg,
		bufSize:              bufSize,
		disableAutoReconnect: cfg.DisableAutoReconnect,
		callbacks:            make(map[string][]func(MarketDataMessage)),
		rawCh:                make(chan MarketDataMessage, bufSize),
		desired:              make(map[string]struct{}),
	}
}

// URL returns the resolved market-data WebSocket URL the client will dial.
func (m *MarketDataClient) URL() string { return m.url }

// IsConnected reports whether the underlying WS is currently open.
func (m *MarketDataClient) IsConnected() bool {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	return m.conn != nil && !m.closed
}

// Connect opens the WebSocket and starts the recv + heartbeat goroutines.
func (m *MarketDataClient) Connect(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("market data client is closed")
	}
	m.intentionalClose = false
	m.mu.Unlock()
	return m.connectInternal(ctx)
}

func (m *MarketDataClient) connectInternal(ctx context.Context) error {
	if m.loopCancel != nil {
		m.loopCancel()
	}
	m.connMu.Lock()
	if m.conn != nil {
		_ = m.conn.Close(websocket.StatusNormalClosure, "reconnect")
		m.conn = nil
	}
	m.connMu.Unlock()
	m.wg.Wait()

	parsed, err := url.Parse(m.url)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if parsed.Scheme != "ws" && parsed.Scheme != "wss" {
		return fmt.Errorf("market data url must be ws:// or wss://, got %q", parsed.Scheme)
	}

	opts := &websocket.DialOptions{
		HTTPClient: m.cfg.HTTPClient,
		HTTPHeader: m.cfg.Headers,
	}
	conn, _, err := websocket.Dial(ctx, m.url, opts)
	if err != nil {
		return fmt.Errorf("websocket dial %s: %w", m.url, err)
	}
	if m.cfg.MaxMessageSize > 0 {
		conn.SetReadLimit(m.cfg.MaxMessageSize)
	}

	m.connMu.Lock()
	m.conn = conn
	m.connMu.Unlock()

	m.livenessMu.Lock()
	m.lastInbound = time.Now()
	m.inboundSinceLastHeartbeat = true
	m.missedCount = 0
	m.livenessMu.Unlock()

	m.loopCtx, m.loopCancel = context.WithCancel(context.Background())
	m.wg.Add(2)
	go m.recvLoop()
	go m.heartbeatLoop()

	// Replay every previously-requested subscription so callers can call
	// Subscribe / Disconnect / Connect again without re-registering.
	m.desiredMu.Lock()
	pending := make([]string, 0, len(m.desired))
	for k := range m.desired {
		pending = append(pending, k)
	}
	m.desiredMu.Unlock()
	for _, channel := range pending {
		_ = m.sendChannelOp(ctx, "subscribe", channel)
	}
	return nil
}

// Disconnect closes the WebSocket and stops background goroutines.
func (m *MarketDataClient) Disconnect() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.intentionalClose = true
	m.mu.Unlock()

	if m.loopCancel != nil {
		m.loopCancel()
	}
	m.connMu.Lock()
	conn := m.conn
	m.conn = nil
	m.connMu.Unlock()
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "disconnect")
	}
	m.wg.Wait()
}

// SubscribePublicChannel subscribes to `volume`, `open_interest` or
// `funding_rate`, with an optional callback.
func (m *MarketDataClient) SubscribePublicChannel(ctx context.Context, channel string, cb func(MarketDataMessage)) error {
	if !isPublicChannel(channel) {
		return fmt.Errorf("unknown public channel %q; use one of %s", channel, strings.Join(PublicChannels, ", "))
	}
	if cb != nil {
		m.cbMu.Lock()
		m.callbacks[channel] = append(m.callbacks[channel], cb)
		m.cbMu.Unlock()
	}
	m.desiredMu.Lock()
	m.desired[channel] = struct{}{}
	m.desiredMu.Unlock()
	return m.sendChannelOp(ctx, "subscribe", channel)
}

// UnsubscribePublicChannel drops the channel's callbacks and sends an
// unsubscribe op.
func (m *MarketDataClient) UnsubscribePublicChannel(ctx context.Context, channel string) error {
	m.cbMu.Lock()
	delete(m.callbacks, channel)
	m.cbMu.Unlock()
	m.desiredMu.Lock()
	delete(m.desired, channel)
	m.desiredMu.Unlock()
	return m.sendChannelOp(ctx, "unsubscribe", channel)
}

// RawEvents returns a receive-only channel of every decoded frame,
// including control frames (`status`, `pong`, `error`, ...). Useful for
// debugging or for routes the typed channels don't surface.
func (m *MarketDataClient) RawEvents() <-chan MarketDataMessage { return m.rawCh }

// OnDisconnect registers a callback fired when the WebSocket closes for any
// reason.
func (m *MarketDataClient) OnDisconnect(cb func()) {
	m.disconnectMu.Lock()
	m.disconnectCB = append(m.disconnectCB, cb)
	m.disconnectMu.Unlock()
}

// OnError registers a callback for non-fatal connection errors such as stale
// heartbeat disconnects.
func (m *MarketDataClient) OnError(cb func(error)) {
	m.errorMu.Lock()
	m.errorCB = append(m.errorCB, cb)
	m.errorMu.Unlock()
}

// OnReconnect registers a callback fired after a successful automatic reconnect.
func (m *MarketDataClient) OnReconnect(cb func()) {
	m.reconnectMu.Lock()
	m.reconnectCB = append(m.reconnectCB, cb)
	m.reconnectMu.Unlock()
}

// -----------------------------------------------------------------------
// Internals
// -----------------------------------------------------------------------

func (m *MarketDataClient) sendChannelOp(ctx context.Context, op, channel string) error {
	m.connMu.Lock()
	conn := m.conn
	m.connMu.Unlock()
	if conn == nil {
		return nil
	}
	b, err := json.Marshal(map[string]any{
		"id":   uuid.NewString(),
		"op":   op,
		"args": []map[string]any{{"channel": channel}},
	})
	if err != nil {
		return err
	}
	if err := m.writeText(ctx, conn, b); err != nil {
		m.handleWriteError(ctx, conn, err)
		return err
	}
	return nil
}

func (m *MarketDataClient) recvLoop() {
	defer m.wg.Done()
	defer m.afterDisconnect()

	for {
		select {
		case <-m.loopCtx.Done():
			return
		default:
		}

		m.connMu.Lock()
		conn := m.conn
		m.connMu.Unlock()
		if conn == nil {
			return
		}

		_, raw, err := conn.Read(m.loopCtx)
		if err != nil {
			return
		}
		m.noteInbound()
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			continue
		}
		if op, _ := obj["op"].(string); op == "ping" {
			m.replyPong(conn, obj["id"])
			continue
		}
		m.dispatch(obj)
	}
}

func (m *MarketDataClient) writeText(ctx context.Context, conn *websocket.Conn, b []byte) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	return conn.Write(ctx, websocket.MessageText, b)
}

// replyPong answers an edge `{"id":..,"op":"ping"}` with `{"op":"pong","id":..}`.
func (m *MarketDataClient) replyPong(conn *websocket.Conn, id any) {
	b, err := json.Marshal(map[string]any{"op": "pong", "id": id})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(m.loopCtx, 5*time.Second)
	defer cancel()
	if err := m.writeText(ctx, conn, b); err != nil && m.loopCtx.Err() == nil {
		m.closeForWriteFailure(conn)
	}
}

func (m *MarketDataClient) noteInbound() {
	m.livenessMu.Lock()
	m.lastInbound = time.Now()
	m.inboundSinceLastHeartbeat = true
	m.missedCount = 0
	m.livenessMu.Unlock()
}

func (m *MarketDataClient) closeForStale(reason string) {
	m.emitError(newConnectionError(reason))
	m.connMu.Lock()
	conn := m.conn
	m.connMu.Unlock()
	if conn != nil {
		_ = conn.Close(websocket.StatusGoingAway, reason)
	}
}

// closeForWriteFailure closes the socket so recvLoop exits and auto-reconnect
// can run. Mirrors market-data write/ping failure → abort recv in the Rust SDK (#56).
func (m *MarketDataClient) closeForWriteFailure(conn *websocket.Conn) {
	m.connMu.Lock()
	active := m.conn == conn && conn != nil
	m.connMu.Unlock()
	if !active {
		return
	}
	_ = conn.Close(websocket.StatusGoingAway, "write failed")
}

func (m *MarketDataClient) handleWriteError(ctx context.Context, conn *websocket.Conn, err error) {
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	m.closeForWriteFailure(conn)
}

func (m *MarketDataClient) emitError(err error) {
	m.errorMu.RLock()
	cbs := append([]func(error){}, m.errorCB...)
	m.errorMu.RUnlock()
	for _, cb := range cbs {
		func() {
			defer func() { _ = recover() }()
			cb(err)
		}()
	}
}

func (m *MarketDataClient) heartbeatLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(m.cfg.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.loopCtx.Done():
			return
		case <-ticker.C:
			m.livenessMu.Lock()
			elapsed := time.Since(m.lastInbound)
			if elapsed > m.cfg.StaleTimeout {
				reason := fmt.Sprintf("stale heartbeat: no inbound message for %s", m.cfg.StaleTimeout)
				m.livenessMu.Unlock()
				m.closeForStale(reason)
				return
			}
			if !m.inboundSinceLastHeartbeat {
				m.missedCount++
			}
			if m.missedCount >= m.cfg.MissedHeartbeatLimit {
				reason := fmt.Sprintf(
					"stale heartbeat: missed %d heartbeat responses (limit %d)",
					m.missedCount, m.cfg.MissedHeartbeatLimit,
				)
				m.livenessMu.Unlock()
				m.closeForStale(reason)
				return
			}
			m.inboundSinceLastHeartbeat = false
			m.livenessMu.Unlock()

			m.connMu.Lock()
			conn := m.conn
			m.connMu.Unlock()
			if conn == nil {
				return
			}
			b, _ := json.Marshal(map[string]any{"id": uuid.NewString(), "op": "ping"})
			pingCtx, cancel := context.WithTimeout(m.loopCtx, 5*time.Second)
			err := m.writeText(pingCtx, conn, b)
			cancel()
			if err != nil {
				// Same as stale path: wake recv so supervisor reconnects (#56).
				if m.loopCtx.Err() == nil {
					m.closeForWriteFailure(conn)
				}
				return
			}
		}
	}
}

func (m *MarketDataClient) dispatch(obj map[string]any) {
	typ, _ := obj["type"].(string)
	channel := SubscriptionCallbackKey(obj)
	msg := MarketDataMessage{Type: typ, Channel: channel, Raw: obj}
	nonBlockingSend(m.rawCh, msg)
	if channel == "" {
		return
	}
	m.cbMu.RLock()
	cbs := append([]func(MarketDataMessage){}, m.callbacks[channel]...)
	m.cbMu.RUnlock()
	for _, cb := range cbs {
		safeCallMarket(cb, msg)
	}
}

func (m *MarketDataClient) afterDisconnect() {
	m.disconnectMu.RLock()
	cbs := append([]func(){}, m.disconnectCB...)
	m.disconnectMu.RUnlock()
	for _, cb := range cbs {
		safeCallNoArg(cb)
	}
	m.maybeStartReconnect()
}

func (m *MarketDataClient) maybeStartReconnect() {
	m.mu.Lock()
	intentional := m.intentionalClose
	closed := m.closed
	disable := m.disableAutoReconnect
	m.mu.Unlock()
	if intentional || closed || disable {
		return
	}
	m.reconnectLoopMu.Lock()
	if m.reconnectInProgress {
		m.reconnectLoopMu.Unlock()
		return
	}
	m.reconnectInProgress = true
	m.reconnectLoopMu.Unlock()
	go m.reconnectLoop()
}

func (m *MarketDataClient) reconnectLoop() {
	defer func() {
		m.reconnectLoopMu.Lock()
		m.reconnectInProgress = false
		m.reconnectLoopMu.Unlock()
	}()

	attempt := 0
	for {
		m.mu.Lock()
		intentional := m.intentionalClose
		closed := m.closed
		disable := m.disableAutoReconnect
		m.mu.Unlock()
		if intentional || closed || disable {
			return
		}

		if delay := currentReconnectBackoff(attempt); delay > 0 {
			sleepFor(context.Background(), delay)
		}
		attempt++

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := m.connectInternal(ctx)
		cancel()
		if err != nil {
			continue
		}
		m.fireReconnectCallbacks()
		return
	}
}

func (m *MarketDataClient) fireReconnectCallbacks() {
	m.reconnectMu.RLock()
	cbs := append([]func(){}, m.reconnectCB...)
	m.reconnectMu.RUnlock()
	for _, cb := range cbs {
		safeCallNoArg(cb)
	}
}

func safeCallMarket(cb func(MarketDataMessage), v MarketDataMessage) {
	defer func() { _ = recover() }()
	cb(v)
}

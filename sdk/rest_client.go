package godark

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/hpke"
	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/identity"
	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/rest"
	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/session"
	"google.golang.org/protobuf/proto"
)

const defaultRestBaseURL = "https://api.godark-dex.com"

// LocalnetAccount is the Solana account the local edge binds to API keys.
// REST does not return it: set RestClientConfig.Account or GODARK_ACCOUNT /
// GDX_ACCOUNT. WebSocket login still returns the account in auth_result.
const LocalnetAccount = "4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM"

// REST-local HPKE sequencer pins (Track A). Do not fill client.go
// testnetHpkeStaticPublicKeyHex / devnetHpkeStaticPublicKeyHex here — those
// are reserved for the separate WS pin PR.
const (
	restTestnetHpkeStaticPublicKeyHex = "a9fdd7f26c0de36d82811e9fe1df2509960cd5b25eef037355e209b9222bea7d"
	restDevnetHpkeStaticPublicKeyHex  = "a6807e2f6cd04b54cc19be2fd4faea2a1239f1e2896912d91222678ab54cdd45"
)

// RestClientConfig is the constructor input for NewRestClient. APIKeyID and
// PrivateKey sign every protected request; omit both for public reads only.
type RestClientConfig struct {
	APIKeyID   string
	PrivateKey string

	// BaseURL is the REST origin (e.g. "https://api.godark-dex.com"). If
	// empty, the SDK tries `GODARK_REST_URL` / `GDX_REST_URL`, then derives
	// from `GODARK_EDGE_URL` (translating `wss://host/ws/v1` ->
	// `https://host`), then falls back to the default production URL.
	BaseURL string

	// Account is the Solana base58 account for encrypted REST bodies. The edge
	// resolves the same account from the API key and does not return a JWT.
	// Also read from GODARK_ACCOUNT / GDX_ACCOUNT. On localnet this is
	// LocalnetAccount.
	Account string

	// HpkeStaticPublicKeyHex pins the sequencer's 32-byte X25519 HPKE key for
	// one-shot REST encryption. Preference: this field → env vars (same list
	// as resolveHpkeStaticPublicKey) → REST-local baked pin for Environment
	// (or URL-inferred environment). Localnet has no baked pin.
	HpkeStaticPublicKeyHex string

	// Environment selects the deployment for HPKE pin baking when
	// HpkeStaticPublicKeyHex and env vars are unset. If empty, inferred from
	// the resolved BaseURL via inferEnvironmentFromRestURL.
	Environment Environment

	// SymbolMap is for tests and mocks. When set, Connect does not load the
	// edge instrument catalog; set DecimalsMap with it.
	SymbolMap map[string]int64

	// DecimalsMap gives price/quantity decimals for the SymbolMap symbols.
	DecimalsMap map[string]InstrumentDecimals

	// HTTPClient is forwarded to the REST transport. Pass nil for a 45s
	// default.
	HTTPClient *http.Client
}

// String redacts PrivateKey. fmt uses it for %v and %+v.
func (c RestClientConfig) String() string {
	c.PrivateKey = redactSecret(c.PrivateKey)
	type alias RestClientConfig
	return fmt.Sprintf("%+v", alias(c))
}

// GoString redacts PrivateKey. fmt uses it for %#v.
func (c RestClientConfig) GoString() string {
	c.PrivateKey = redactSecret(c.PrivateKey)
	type alias RestClientConfig
	return fmt.Sprintf("%#v", alias(c))
}

// restRecoveryTimeout is the fresh budget for the Get Order that follows an
// unknown REST place (HTTP 408 / 5xx / network failure).
const restRecoveryTimeout = 45 * time.Second

// GodarkRestClient exposes REST account, market, and encrypted trading
// endpoints. Each encrypted request uses one-shot HPKE (encapped_key +
// request_id); there is no persistent REST session.
type GodarkRestClient struct {
	apiKeyID       string
	privateKey     ed25519.PrivateKey
	baseURL        string
	symbolMap      map[string]int64
	instrumentDecs map[string]InstrumentDecimals
	userSymbolMap  bool
	http           *rest.Transport
	hpkePinHex     string
	fallback       string

	mu            sync.RWMutex
	connected     bool
	signer        *rest.Signer
	account       string
	nextRequestID atomic.Uint64
}

// NewRestClient validates the config and returns an unconnected client.
// Call Connect before protected RPCs. Connect does not mint a token; each
// protected request is Ed25519-signed.
func NewRestClient(cfg RestClientConfig) (*GodarkRestClient, error) {
	creds, err := resolveRestCredentials(RestClientConfig{
		APIKeyID:   cfg.APIKeyID,
		PrivateKey: cfg.PrivateKey,
	})
	if err != nil {
		return nil, err
	}
	base := resolveRestBaseURL(cfg.BaseURL)
	env := cfg.Environment
	if strings.TrimSpace(string(env)) == "" {
		env = inferEnvironmentFromRestURL(base)
	} else {
		env = env.normalize()
	}
	symMap, decimalsMap := initialInstruments(cfg.SymbolMap, cfg.DecimalsMap)
	c := &GodarkRestClient{
		apiKeyID:       creds.apiKeyID,
		privateKey:     creds.privateKey,
		baseURL:        base,
		symbolMap:      symMap,
		instrumentDecs: decimalsMap,
		userSymbolMap:  cfg.SymbolMap != nil,
		http:           rest.New(base, cfg.HTTPClient),
		hpkePinHex:     resolveRestHpkePin(cfg.HpkeStaticPublicKeyHex, env),
		fallback:       resolveAccount(cfg.Account),
	}
	c.nextRequestID.Store(1)
	return c, nil
}

type restCredentials struct {
	apiKeyID   string
	privateKey ed25519.PrivateKey
}

func resolveRestCredentials(cfg RestClientConfig) (restCredentials, error) {
	if cfg.APIKeyID != "" || strings.TrimSpace(cfg.PrivateKey) != "" {
		if cfg.APIKeyID == "" {
			return restCredentials{}, errors.New("APIKeyID and PrivateKey must be provided together")
		}
		pemText, err := resolvePrivateKey(cfg.PrivateKey)
		if err != nil {
			return restCredentials{}, err
		}
		key, err := rest.ParsePKCS8PrivateKey(pemText)
		if err != nil {
			return restCredentials{}, err
		}
		return restCredentials{apiKeyID: cfg.APIKeyID, privateKey: key}, nil
	}
	return restCredentials{}, nil
}

// IsSessionEstablished is always false: REST uses one-shot HPKE per request.
func (c *GodarkRestClient) IsSessionEstablished() bool {
	return false
}

// BaseURL returns the resolved REST origin.
func (c *GodarkRestClient) BaseURL() string { return c.baseURL }

// Account returns the authenticated 32-byte Solana account as base58.
func (c *GodarkRestClient) Account() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.account
}

// Connect prepares Ed25519 signing. The edge resolves the account from the API
// key and does not return a JWT, so Account (or GODARK_ACCOUNT / GDX_ACCOUNT)
// must already be set. Public GETs do not require Connect.
func (c *GodarkRestClient) Connect(ctx context.Context) error {
	if c.apiKeyID == "" || c.privateKey == nil {
		return newAuthenticationError("REST requests are Ed25519-signed; set APIKeyID and PrivateKey (the key pair is required)")
	}
	account := strings.TrimSpace(c.fallback)
	if _, err := identity.AccountToBytes(account); err != nil {
		return newAuthenticationError(
			"the edge does not return the account on REST; set RestClientConfig.Account or GODARK_ACCOUNT / GDX_ACCOUNT" +
				" (localnet account " + LocalnetAccount + ")",
		)
	}

	c.mu.Lock()
	c.connected = true
	c.signer = rest.NewSignerFromKey(c.apiKeyID, c.privateKey)
	c.account = account
	c.mu.Unlock()

	if !c.userSymbolMap {
		if err := c.refreshInstruments(ctx); err != nil {
			return newConnectionError(fmt.Sprintf("could not load instruments from the edge: %v", err))
		}
	}
	return nil
}

// Disconnect clears local signing state. There is no token to revoke.
func (c *GodarkRestClient) Disconnect(ctx context.Context) error {
	c.mu.Lock()
	c.connected = false
	c.signer = nil
	c.account = ""
	c.mu.Unlock()
	return nil
}

func (c *GodarkRestClient) requestSigner() *rest.Signer {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.requestSignerLocked()
}

func (c *GodarkRestClient) requestSignerLocked() *rest.Signer {
	if !c.connected {
		return nil
	}
	return c.signer
}

// -----------------------------------------------------------------------
// Trading
// -----------------------------------------------------------------------

// PlaceOrderRestRequest is a REST place. ClientOrderID is sealed inside
// PlaceOrderInput, same as the WebSocket client. The outer ClientOrderID
// field is accepted when the embedded request leaves it empty.
type PlaceOrderRestRequest struct {
	PlaceOrderRequest
	ClientOrderID string
}

// PlaceOrder sends an encrypted place via `POST /api/v1/orders`.
func (c *GodarkRestClient) PlaceOrder(ctx context.Context, req PlaceOrderRestRequest) (*OrderAck, error) {
	clientOrderID, err := placeClientOrderID(req.PlaceOrderRequest, req.ClientOrderID)
	if err != nil {
		return nil, fmt.Errorf("PlaceOrder: %w", err)
	}
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	if req.Symbol == "" || req.Side == "" || req.OrderType == "" {
		return nil, errors.New("PlaceOrder: Symbol, Side, and OrderType are required")
	}
	symbolID, err := c.resolveSymbol(req.Symbol)
	if err != nil {
		return nil, err
	}
	tif := req.TimeInForce
	if tif == "" {
		tif = TimeInForceGTC
	}

	corrID := newCorrelationID()
	var pricePtr *string
	if req.Price != "" {
		p := req.Price
		pricePtr = &p
	}

	decimals, err := c.instrumentDecimals(req.Symbol)
	if err != nil {
		return nil, err
	}
	plaintext, err := BuildPlaceOrderRequest(
		uint64(symbolID),
		req.Side, req.OrderType,
		req.Quantity,
		c.accountBytes(),
		pricePtr,
		tif,
		req.AON,
		req.MinFillSize,
		req.ExpiryTime,
		corrID,
		withPlaceClientOrderID(req.Options, clientOrderID),
		decimals,
	)
	if err != nil {
		return nil, err
	}

	ack, err := c.sendEncrypted(ctx, "place", symbolRef(uint64(symbolID)), plaintext, corrID)
	if err != nil {
		return recoverUnknownPlace(clientOrderID, err, func(coid string) (*OrderRow, error) {
			qctx, cancel := recoveryContext(restRecoveryTimeout)
			defer cancel()
			return c.queryOrder(qctx, 0, coid, req.Symbol)
		})
	}
	return ack, nil
}

// CancelOrder sends an encrypted cancel on POST /api/v1/orders; the order id
// travels only in the sealed body. symbol is the order's market.
func (c *GodarkRestClient) CancelOrder(ctx context.Context, orderID, symbol string) (*OrderAck, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	if symbol == "" {
		return nil, errors.New("CancelOrder: symbol is required (the order's market)")
	}
	symbolID, err := c.resolveSymbol(symbol)
	if err != nil {
		return nil, err
	}
	oid, err := strconv.ParseUint(orderID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("CancelOrder: invalid order_id %q: %w", orderID, err)
	}
	return c.cancelOrderID(ctx, oid, uint64(symbolID))
}

// CancelOrderByClientID loads the private order by client id, then cancels
// the venue order id on the row's symbol. symbol is kept for source
// A terminal row (FILLED, CANCELLED, REJECTED,
// TRIGGERED) returns OrderError ORDER_NOT_CANCELLABLE and sends no cancel.
func (c *GodarkRestClient) CancelOrderByClientID(ctx context.Context, clientOrderID string) (*OrderAck, error) {
	row, err := c.GetOrderByClientID(ctx, clientOrderID)
	if err != nil {
		return nil, err
	}
	oid, symbolID, err := cancellableRow(row)
	if err != nil {
		return nil, err
	}
	return c.cancelOrderID(ctx, oid, symbolID)
}

func (c *GodarkRestClient) cancelOrderID(ctx context.Context, orderID, symbolID uint64) (*OrderAck, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	corrID := newCorrelationID()
	plaintext, err := BuildCancelOrderRequest(orderID, c.accountBytes(), symbolID, corrID)
	if err != nil {
		return nil, err
	}
	return c.sendEncrypted(ctx, "cancel", symbolRef(symbolID), plaintext, corrID)
}

// ModifyOrder sends an encrypted modify on POST /api/v1/orders; the order id
// travels only in the sealed body. symbol is the order's market. Price/size
// args are decimal strings.
func (c *GodarkRestClient) ModifyOrder(ctx context.Context, orderID, symbol string, newPrice, newQuantity, newTriggerPrice *string) (*OrderAck, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	if newPrice == nil && newQuantity == nil && newTriggerPrice == nil {
		return nil, errors.New("ModifyOrder: at least one of newPrice / newQuantity / newTriggerPrice required")
	}
	if symbol == "" {
		return nil, errors.New("ModifyOrder: symbol is required (the order's market)")
	}
	symbolID, err := c.resolveSymbol(symbol)
	if err != nil {
		return nil, err
	}
	oid, err := strconv.ParseUint(strings.TrimSpace(orderID), 10, 64)
	if err != nil || oid == 0 {
		return nil, fmt.Errorf("ModifyOrder: order_id must be a non-zero decimal, got %q", orderID)
	}
	corrID := newCorrelationID()
	decimals, err := c.instrumentDecimals(symbol)
	if err != nil {
		return nil, err
	}
	plaintext, err := BuildModifyOrderRequest(oid, c.accountBytes(), uint64(symbolID), newPrice, newQuantity, newTriggerPrice, corrID, decimals)
	if err != nil {
		return nil, err
	}
	return c.sendEncrypted(ctx, "modify", symbolRef(uint64(symbolID)), plaintext, corrID)
}

// GetOrder decrypts a private Get Order reply for a venue order id.
func (c *GodarkRestClient) GetOrder(ctx context.Context, orderID string) (*OrderRow, error) {
	oid, err := strconv.ParseUint(strings.TrimSpace(orderID), 10, 64)
	if err != nil || oid == 0 {
		return nil, fmt.Errorf("GetOrder: order_id must be a non-zero decimal")
	}
	return c.queryOrder(ctx, oid, "", "")
}

// GetOrderByClientID decrypts Get Order with client_order_id set and order_id unset.
// clientOrderID is trimmed and must be 1-64 chars of [A-Za-z0-9_-].
func (c *GodarkRestClient) GetOrderByClientID(ctx context.Context, clientOrderID string) (*OrderRow, error) {
	coid, err := requireClientOrderID(clientOrderID)
	if err != nil {
		return nil, fmt.Errorf("GetOrderByClientID: %w", err)
	}
	return c.queryOrder(ctx, 0, coid, "")
}

func (c *GodarkRestClient) queryOrder(ctx context.Context, orderID uint64, clientOrderID, symbolHint string) (*OrderRow, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	corrID := newCorrelationID()
	plaintext, err := BuildGetOrderRequest(c.accountBytes(), corrID, orderID, clientOrderID)
	if err != nil {
		return nil, err
	}
	sealed, raw, err := c.sendEncryptedEnvelope(ctx, "get_order", nil, plaintext, corrID, restOrdersPath)
	if err != nil {
		return nil, classifyGetOrderErr(err)
	}
	body, err := c.decryptRestPlaintext(raw, sealed)
	if err != nil {
		return nil, err
	}
	mt, _ := raw["message_type"].(string)
	if mt == "" {
		mt = "get_order"
	}
	row, err := ParsePrivateGetOrder(mt, body)
	if err != nil {
		return nil, classifyGetOrderErr(err)
	}
	return row, nil
}

// GetFundingRates calls `GET /api/v1/market-data/funding-rates` (public; Connect not required).
func (c *GodarkRestClient) GetFundingRates(ctx context.Context) ([]map[string]any, error) {
	return c.http.GetFundingRates(ctx)
}

// GetOpenInterest calls `GET /api/v1/market-data/open-interest` (public; Connect not required).
func (c *GodarkRestClient) GetOpenInterest(ctx context.Context) ([]map[string]any, error) {
	return c.http.GetOpenInterest(ctx)
}

// GetVolume calls `GET /api/v1/market-data/volume` (public; Connect not required).
func (c *GodarkRestClient) GetVolume(ctx context.Context) (map[string]any, error) {
	return c.http.GetVolume(ctx)
}

// GetTime calls `GET /api/v1/time` (public; Connect not required).
func (c *GodarkRestClient) GetTime(ctx context.Context) (map[string]any, error) {
	return c.http.TimePublic(ctx)
}

// GetInstruments calls `GET /api/v1/instruments` (public; Connect not required).
// Connect also refreshes the local symbol map and decimal scales from this endpoint.
func (c *GodarkRestClient) GetInstruments(ctx context.Context) (map[string]any, error) {
	return c.http.GetInstruments(ctx)
}

// GetRateLimits calls `GET /api/v1/rate-limits` (public; Connect not required).
func (c *GodarkRestClient) GetRateLimits(ctx context.Context) (map[string]any, error) {
	return c.http.GetRateLimits(ctx)
}

func (c *GodarkRestClient) refreshInstruments(ctx context.Context) error {
	data, err := c.http.GetInstruments(ctx)
	if err != nil {
		return fmt.Errorf("load instruments: %w", err)
	}
	symMap, decs, err := parseInstrumentsPayload(data)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.symbolMap = symMap
	c.instrumentDecs = decs
	return nil
}

func (c *GodarkRestClient) instrumentDecimals(symbol string) (InstrumentDecimals, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if d, ok := c.instrumentDecs[symbol]; ok {
		return d, nil
	}
	return InstrumentDecimals{}, fmt.Errorf("price/quantity decimals for %q are unknown; call Connect to load instruments, or set DecimalsMap with SymbolMap", symbol)
}

// GetOpenOrders returns live open orders via encrypted POST /api/v1/openOrders.
func (c *GodarkRestClient) GetOpenOrders(ctx context.Context) (*OpenOrdersSnapshot, error) {
	variant, err := c.snapshotRPC(ctx, "get_open_orders", BuildGetOpenOrdersRequest, "/api/v1/openOrders")
	if err != nil {
		return nil, err
	}
	if variant.Kind != "open_orders_snapshot" || variant.OpenOrders == nil {
		return nil, newOrderError(fmt.Sprintf("expected open_orders_snapshot, got %s", variant.Kind), "")
	}
	return variant.OpenOrders, nil
}

// GetPositions returns live positions via encrypted POST /api/v1/positions.
func (c *GodarkRestClient) GetPositions(ctx context.Context) (*PositionsSnapshot, error) {
	variant, err := c.snapshotRPC(ctx, "get_positions", BuildGetPositionsRequest, "/api/v1/positions")
	if err != nil {
		return nil, err
	}
	if variant.Kind != "positions_snapshot" || variant.Positions == nil {
		return nil, newOrderError(fmt.Sprintf("expected positions_snapshot, got %s", variant.Kind), "")
	}
	return variant.Positions, nil
}

// GetAccount returns live account margin via encrypted POST /api/v1/account.
func (c *GodarkRestClient) GetAccount(ctx context.Context) (*AccountSummaryUpdate, error) {
	variant, err := c.snapshotRPC(ctx, "get_account", BuildGetAccountRequest, "/api/v1/account")
	if err != nil {
		return nil, err
	}
	if variant.Kind != "account_summary_update" || variant.AccountSummary == nil {
		return nil, newOrderError(fmt.Sprintf("expected account_summary_update, got %s", variant.Kind), "")
	}
	return variant.AccountSummary, nil
}

// MassQuote performs bulk cancel-replace via encrypted POST /api/v1/orders/massQuote.
func (c *GodarkRestClient) MassQuote(ctx context.Context, symbol string, legs []MassQuoteLegInput, postOnly *bool) (*MassQuoteAck, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	symbolID, err := c.resolveSymbol(symbol)
	if err != nil {
		return nil, err
	}
	corrID := newCorrelationID()
	decimals, err := c.instrumentDecimals(symbol)
	if err != nil {
		return nil, err
	}
	plaintext, err := BuildMassQuoteRequest(uint64(symbolID), c.accountBytes(), legs, corrID, postOnly, decimals)
	if err != nil {
		return nil, err
	}
	sealed, raw, err := c.sendEncryptedEnvelope(ctx, "mass_quote", symbolRef(uint64(symbolID)), plaintext, corrID, "/api/v1/orders/massQuote")
	if err != nil {
		return nil, err
	}
	return c.parseMassQuoteREST(raw, sealed)
}

// BatchCancel cancels up to 20 resting orders via encrypted POST /api/v1/orders.
func (c *GodarkRestClient) BatchCancel(ctx context.Context, symbol string, orderIDs []uint64) (*BatchCancelAck, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	symbolID, err := c.resolveSymbol(symbol)
	if err != nil {
		return nil, err
	}
	corrID := newCorrelationID()
	plaintext, err := BuildBatchCancelRequest(uint64(symbolID), c.accountBytes(), orderIDs, corrID)
	if err != nil {
		return nil, err
	}
	sealed, raw, err := c.sendEncryptedEnvelope(ctx, "batch_cancel", symbolRef(uint64(symbolID)), plaintext, corrID, restOrdersPath)
	if err != nil {
		return nil, err
	}
	return c.parseBatchCancelREST(raw, sealed)
}

// BatchModify amends up to 20 resting orders via encrypted POST /api/v1/orders.
func (c *GodarkRestClient) BatchModify(ctx context.Context, symbol string, legs []BatchModifyLegInput) (*BatchModifyAck, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	symbolID, err := c.resolveSymbol(symbol)
	if err != nil {
		return nil, err
	}
	corrID := newCorrelationID()
	decimals, err := c.instrumentDecimals(symbol)
	if err != nil {
		return nil, err
	}
	plaintext, err := BuildBatchModifyRequest(uint64(symbolID), c.accountBytes(), legs, corrID, decimals)
	if err != nil {
		return nil, err
	}
	sealed, raw, err := c.sendEncryptedEnvelope(ctx, "batch_modify", symbolRef(uint64(symbolID)), plaintext, corrID, restOrdersPath)
	if err != nil {
		return nil, err
	}
	return c.parseBatchModifyREST(raw, sealed)
}

// UpdateLeverage sends an encrypted leverage update via `POST /api/v1/leverage`.
// The JSON header must include `leverage` so the edge can update its DB cache
// and fan out WS pushes on success.
func (c *GodarkRestClient) UpdateLeverage(ctx context.Context, symbol string, leverage int) (*OrderAck, error) {
	if err := c.ensureReady(); err != nil {
		return nil, err
	}
	symbolID, err := c.resolveSymbol(symbol)
	if err != nil {
		return nil, err
	}
	if leverage < 1 {
		return nil, fmt.Errorf("leverage must be >= 1, got %d", leverage)
	}

	corrID := newCorrelationID()
	plaintext, err := BuildUpdateLeverageRequest(c.accountBytes(), uint64(symbolID), leverage, corrID)
	if err != nil {
		return nil, err
	}

	sealed, raw, err := c.sendEncryptedEnvelope(ctx, "update_leverage", symbolRef(uint64(symbolID)), plaintext, corrID, "/api/v1/leverage")
	if err != nil {
		return nil, err
	}
	return c.parseAck(raw, sealed)
}

// AwaitTerminalStatus polls GetOrder until the order reaches one of
// `FILLED`, `CANCELLED`, `REJECTED`, or times out.
func (c *GodarkRestClient) AwaitTerminalStatus(ctx context.Context, orderID string, timeout, pollInterval time.Duration) (*OrderRow, error) {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	terminal := map[string]struct{}{
		"FILLED": {}, "CANCELLED": {}, "REJECTED": {}, "TRIGGERED": {},
	}
	for time.Now().Before(deadline) {
		row, err := c.GetOrder(ctx, orderID)
		if err != nil {
			return nil, err
		}
		if _, ok := terminal[strings.ToUpper(string(row.Status))]; ok {
			return row, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
	return nil, newTimeoutError(fmt.Sprintf("order %s did not reach terminal status within %s", orderID, timeout))
}

// -----------------------------------------------------------------------
// Internals
// -----------------------------------------------------------------------

// restOrdersPath carries every encrypted order request; routing data stays in the sealed body.
const restOrdersPath = "/api/v1/orders"

func correlationIDHeaderHex(correlationID []byte) string {
	if len(correlationID) != 16 {
		if len(correlationID) == 0 {
			return ""
		}
		return hex.EncodeToString(correlationID)
	}
	for _, b := range correlationID {
		if b != 0 {
			return hex.EncodeToString(correlationID)
		}
	}
	return ""
}

func (c *GodarkRestClient) pinnedRecipient() ([]byte, error) {
	c.mu.RLock()
	pin := c.hpkePinHex
	c.mu.RUnlock()
	if strings.TrimSpace(pin) == "" {
		return nil, newSessionError("HPKE static public key unset; set HpkeStaticPublicKeyHex or GDX_HPKE_STATIC_PUBLIC_KEY")
	}
	return hpke.ParsePinnedStaticPublicKey(pin)
}

func (c *GodarkRestClient) setupRESTSession(account []byte) (uint64, []byte, *hpke.SealedSession, error) {
	recipient, err := c.pinnedRecipient()
	if err != nil {
		return 0, nil, nil, err
	}
	requestID := c.nextRequestID.Add(1) - 1
	info := hpke.InfoForRESTRequest(account, requestID)
	encapped, sealed, err := hpke.SetupSession(recipient, info)
	if err != nil {
		return 0, nil, nil, newEncryptionError(fmt.Sprintf("HPKE setup: %v", err))
	}
	return requestID, encapped, sealed, nil
}

// sendEncryptedEnvelope seals plaintext for the sequencer and POSTs it to
// path. The cleartext header carries only routing fields: symbolID is the
// market for a book request and nil for the account lane.
func (c *GodarkRestClient) sendEncryptedEnvelope(
	ctx context.Context,
	requestType string,
	symbolID *uint64,
	plaintext, correlationID []byte,
	path string,
) (*hpke.SealedSession, map[string]any, error) {
	account := c.accountBytes()
	if len(account) == 0 {
		return nil, nil, newSessionError("account is not bound; call Connect first")
	}
	const nonce = uint64(0)
	bodyLength := uint32(len(plaintext) + session.GCMTagLen)
	header, err := BuildRequestHeader(account, requestType, symbolID, nonce, bodyLength, correlationID, 0)
	if err != nil {
		return nil, nil, err
	}
	aad, err := proto.Marshal(header)
	if err != nil {
		return nil, nil, err
	}
	requestID, encapped, sealed, err := c.setupRESTSession(account)
	if err != nil {
		return nil, nil, err
	}
	nonceBytes := hpke.NonceFromU64(nonce)
	ciphertext, err := sealed.SealC2S(nonceBytes[:], aad, plaintext)
	if err != nil {
		return nil, nil, newEncryptionError(fmt.Sprintf("encrypt request: %v", err))
	}

	headerObj := map[string]any{
		"request_type":   requestType,
		"nonce":          nonce,
		"body_length":    bodyLength,
		"correlation_id": correlationIDHeaderHex(correlationID),
	}
	if header.SymbolId != nil {
		headerObj["symbol_id"] = *header.SymbolId
	}
	payload := map[string]any{
		"header":         headerObj,
		"encrypted_body": base64.StdEncoding.EncodeToString(ciphertext),
		"encapped_key":   base64.StdEncoding.EncodeToString(encapped),
		"request_id":     requestID,
	}
	raw, err := c.http.PostEncrypted(ctx, c.requestSigner(), path, payload)
	if err != nil {
		return nil, nil, err
	}
	return sealed, raw, nil
}

func (c *GodarkRestClient) sendEncrypted(ctx context.Context, requestType string, symbolID *uint64, plaintext, correlationID []byte) (*OrderAck, error) {
	sealed, raw, err := c.sendEncryptedEnvelope(ctx, requestType, symbolID, plaintext, correlationID, restOrdersPath)
	if err != nil {
		return nil, err
	}
	return c.parseAck(raw, sealed)
}

func (c *GodarkRestClient) snapshotRPC(
	ctx context.Context,
	requestType string,
	build func([]byte, []byte) ([]byte, error),
	path string,
) (*NodeResponseVariant, error) {
	corrID := newCorrelationID()
	plaintext, err := build(c.accountBytes(), corrID)
	if err != nil {
		return nil, err
	}
	sealed, raw, err := c.sendEncryptedEnvelope(ctx, requestType, nil, plaintext, corrID, path)
	if err != nil {
		return nil, err
	}
	if !hasEncrypted(raw) {
		return nil, newOrderError(fmt.Sprintf("expected encrypted snapshot reply for %s", requestType), "")
	}
	return c.decryptRestNodeResponse(raw, sealed)
}

func (c *GodarkRestClient) parseAck(raw map[string]any, sealed *hpke.SealedSession) (*OrderAck, error) {
	if hasEncrypted(raw) {
		if sealed == nil {
			return nil, newEncryptionError("encrypted REST ack requires one-shot HPKE session")
		}
		return c.decryptRestAck(raw, sealed)
	}
	if v, ok := raw["success"].(bool); (ok && !v) || ackHasErrorCode(raw["error_code"]) {
		ec := stringValue(raw["error_code"])
		reason, _ := raw["error"].(string)
		if reason == "" {
			reason = "order rejected"
		}
		return nil, MakeOrderErrorFromJSON(reason, ec)
	}
	return &OrderAck{
		OrderID:  stringValue(raw["order_id"]),
		Success:  true,
		Sequence: stringValue(raw["sequence"]),
	}, nil
}

func (c *GodarkRestClient) decryptRestPlaintext(msg map[string]any, sealed *hpke.SealedSession) ([]byte, error) {
	ctB64, _ := msg["encrypted_body"].(string)
	if ctB64 == "" {
		ctB64, _ = msg["ciphertext"].(string)
	}
	ct, err := base64.StdEncoding.DecodeString(ctB64)
	if err != nil {
		return nil, newEncryptionError(fmt.Sprintf("decode ack: %v", err))
	}
	nonce := coerceUint64(msg["nonce"])
	fencingEpoch := coerceUint64(msg["fencing_epoch"])
	messageType, _ := msg["message_type"].(string)
	if messageType == "" {
		messageType = "ack"
	}
	aad, err := BuildResponseHeaderAAD(
		c.accountBytes(), messageType, uint32(len(ct)), nonce, fencingEpoch,
		correlationIDFromWire(msg["correlation_id"]), coerceUint64(msg["session_seq"]),
	)
	if err != nil {
		return nil, err
	}
	nonceBytes := hpke.NonceFromU64(nonce)
	pt, err := sealed.OpenS2C(nonceBytes[:], aad, ct)
	if err != nil {
		return nil, newEncryptionError(fmt.Sprintf("decrypt REST reply: %v", err))
	}
	return pt, nil
}

func (c *GodarkRestClient) decryptRestAck(msg map[string]any, sealed *hpke.SealedSession) (*OrderAck, error) {
	pt, err := c.decryptRestPlaintext(msg, sealed)
	if err != nil {
		return nil, err
	}
	ack, isAck, err := ParseNodeResponseAck(pt)
	if err != nil {
		return nil, err
	}
	if !isAck {
		return nil, newOrderError("expected ack inside REST encrypted body", "")
	}
	if !ack.Success {
		if ack.ErrorCode != nil {
			code := int32(*ack.ErrorCode)
			return nil, MakeOrderErrorFromCode(&code, ack.RejectText)
		}
		return nil, MakeOrderErrorFromJSON(ack.RejectText, "")
	}
	return &OrderAck{
		OrderID:  strconv.FormatUint(ack.OrderID, 10),
		Success:  true,
		Sequence: strconv.FormatUint(ack.Sequence, 10),
	}, nil
}

func (c *GodarkRestClient) decryptRestNodeResponse(msg map[string]any, sealed *hpke.SealedSession) (*NodeResponseVariant, error) {
	pt, err := c.decryptRestPlaintext(msg, sealed)
	if err != nil {
		return nil, err
	}
	messageType, _ := msg["message_type"].(string)
	return ParseNodeResponseVariant(pt, messageType)
}

func (c *GodarkRestClient) parseMassQuoteREST(raw map[string]any, sealed *hpke.SealedSession) (*MassQuoteAck, error) {
	pt, err := c.decryptRestPlaintext(raw, sealed)
	if err != nil {
		return nil, err
	}
	if err := plainAckReject(stringValue(raw["message_type"]), pt); err != nil {
		return nil, err
	}
	ack, ok, err := ParseMassQuoteAck(pt)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newOrderError("expected mass_quote_ack inside encrypted REST body", "")
	}
	if err := requestRejectErr(ack.ErrorCode, ack.RejectText); err != nil {
		return nil, err
	}
	return ack, nil
}

func (c *GodarkRestClient) parseBatchCancelREST(raw map[string]any, sealed *hpke.SealedSession) (*BatchCancelAck, error) {
	pt, err := c.decryptRestPlaintext(raw, sealed)
	if err != nil {
		return nil, err
	}
	if err := plainAckReject(stringValue(raw["message_type"]), pt); err != nil {
		return nil, err
	}
	ack, ok, err := ParseBatchCancelAck(pt)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newOrderError("expected batch_cancel_ack inside encrypted REST body", "")
	}
	if err := requestRejectErr(ack.ErrorCode, ack.RejectText); err != nil {
		return nil, err
	}
	return ack, nil
}

func (c *GodarkRestClient) parseBatchModifyREST(raw map[string]any, sealed *hpke.SealedSession) (*BatchModifyAck, error) {
	pt, err := c.decryptRestPlaintext(raw, sealed)
	if err != nil {
		return nil, err
	}
	if err := plainAckReject(stringValue(raw["message_type"]), pt); err != nil {
		return nil, err
	}
	ack, ok, err := ParseBatchModifyAck(pt)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newOrderError("expected batch_modify_ack inside encrypted REST body", "")
	}
	if err := requestRejectErr(ack.ErrorCode, ack.RejectText); err != nil {
		return nil, err
	}
	return ack, nil
}

func hasEncrypted(raw map[string]any) bool {
	if v, ok := raw["encrypted"].(bool); ok && v {
		return true
	}
	if s, _ := raw["encrypted_body"].(string); s != "" {
		return true
	}
	if s, _ := raw["ciphertext"].(string); s != "" {
		// Differentiate from the WS payload shape: if the response also
		// carries a top-level `header`, we treat it as the encrypted REST
		// ack envelope.
		if _, hasHeader := raw["header"]; hasHeader {
			return true
		}
		if _, hasMsgType := raw["message_type"]; hasMsgType {
			return true
		}
	}
	return false
}

func (c *GodarkRestClient) ensureReady() error {
	c.mu.RLock()
	connected := c.connected
	account := c.account
	hpkePin := c.hpkePinHex
	c.mu.RUnlock()
	if !connected {
		return newNotSentError("not connected: call Connect first")
	}
	if account == "" {
		return newNotSentError("not authenticated")
	}
	if strings.TrimSpace(hpkePin) == "" {
		return newSessionError("HPKE static public key unset; set HpkeStaticPublicKeyHex or GDX_HPKE_STATIC_PUBLIC_KEY")
	}
	return nil
}

func (c *GodarkRestClient) accountBytes() []byte {
	c.mu.RLock()
	account := c.account
	c.mu.RUnlock()
	if account == "" {
		return nil
	}
	b, err := identity.AccountToBytes(account)
	if err != nil {
		return nil
	}
	return b
}

func (c *GodarkRestClient) resolveSymbol(symbol string) (int64, error) {
	id, ok := c.symbolMap[symbol]
	if !ok {
		known := make([]string, 0, len(c.symbolMap))
		for k := range c.symbolMap {
			known = append(known, k)
		}
		return 0, fmt.Errorf("unknown symbol %q (known: %v)", symbol, known)
	}
	return id, nil
}

// inferEnvironmentFromRestURL maps a REST origin to an Environment for pin baking.
// Localhost / 127.0.0.1 → localnet (no baked pin); hosts containing "devnet" or
// the public devnet IP → devnet; godark-dex.com (and unknown hosts) → testnet.
func inferEnvironmentFromRestURL(base string) Environment {
	host := strings.TrimSpace(strings.ToLower(base))
	for _, prefix := range []string{"https://", "http://", "wss://", "ws://"} {
		if strings.HasPrefix(host, prefix) {
			host = host[len(prefix):]
			break
		}
	}
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	if host == "127.0.0.1" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return EnvironmentLocalnet
	}
	if strings.Contains(host, "devnet") {
		return EnvironmentDevnet
	}
	if strings.Contains(host, "godark-dex.com") {
		return EnvironmentTestnet
	}
	return EnvironmentTestnet
}

// resolveRestHpkePin resolves the REST HPKE pin: explicit → env vars → REST-local
// baked testnet/devnet constants. Localnet returns "" (env/explicit required).
func resolveRestHpkePin(explicit string, env Environment) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	for _, key := range []string{
		"GDX_HPKE_STATIC_PUBLIC_KEY",
		"GDX_HPKE_STATIC_PUBKEY",
		"GODARK_HPKE_STATIC_PUBLIC_KEY",
		"VITE_GDX_HPKE_STATIC_PUBKEY",
	} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	switch env.normalize() {
	case EnvironmentTestnet:
		return restTestnetHpkeStaticPublicKeyHex
	case EnvironmentDevnet:
		return restDevnetHpkeStaticPublicKeyHex
	default:
		return ""
	}
}

func resolveRestBaseURL(explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return strings.TrimRight(v, "/")
	}
	for _, key := range []string{"GODARK_REST_URL", "GDX_REST_URL"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return strings.TrimRight(v, "/")
		}
	}
	ws := strings.TrimSpace(os.Getenv("GODARK_EDGE_URL"))
	if ws == "" {
		ws = strings.TrimSpace(os.Getenv("GDX_EDGE_URL"))
	}
	if ws != "" {
		return wsOriginToHTTPRest(ws)
	}
	return defaultRestBaseURL
}

func wsOriginToHTTPRest(wsURL string) string {
	u := strings.TrimRight(strings.TrimSpace(wsURL), "/")
	if strings.HasSuffix(u, "/ws/v1") {
		u = strings.TrimSuffix(u, "/ws/v1")
	} else if strings.HasSuffix(u, "/ws") {
		u = strings.TrimSuffix(u, "/ws")
	}
	switch {
	case strings.HasPrefix(u, "ws://"):
		return "http://" + strings.TrimPrefix(u, "ws://")
	case strings.HasPrefix(u, "wss://"):
		return "https://" + strings.TrimPrefix(u, "wss://")
	}
	return u
}

// Make sure url import isn't dead-stripped (helps in builds where the only
// reference is inside an unused branch). Compiler would have flagged it
// otherwise; this assertion is a no-op at runtime.
var _ = url.PathEscape

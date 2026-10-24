// Package rest is the HTTP transport for the GoDark REST API at /api/v1.
//
// Docs envelopes `{ code, data, message?, request_id? }` are unwrapped;
// non-zero `code` becomes a typed [EnvelopeError]. Protected calls are
// Ed25519-signed ([Signer]). Public GETs (`/api/v1/time`, `/api/v1/instruments`,
// `/api/v1/rate-limits`, and the public market-data reads) are unsigned.
package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// EnvelopeError represents a docs envelope with code != 0.
type EnvelopeError struct {
	Code      int
	Message   string
	RequestID string
}

func (e *EnvelopeError) Error() string {
	return fmt.Sprintf("rest envelope error code=%d message=%q", e.Code, e.Message)
}

// StatusError is an HTTP response that is not 2xx. Status 408, 500, 502,
// 503, and 504 on place are an unknown outcome. RetryAfter is set from the
// Retry-After header on HTTP 429. A place 429 stays final.
type StatusError struct {
	Status int
	Method string
	URL    string
	Body   string
	// RetryAfter is the Retry-After delay. Zero when the header is absent.
	RetryAfter time.Duration
}

// NotSentError means the HTTP request was not written. A dial failure and a
// context that is already done before Do use this type. Place recovery does
// not query after it.
type NotSentError struct {
	Err error
}

func (e *NotSentError) Error() string {
	if e == nil || e.Err == nil {
		return "request was not sent"
	}
	return e.Err.Error()
}

func (e *NotSentError) Unwrap() error { return e.Err }

// DecodeError is a 2xx body that is not JSON. On place, that outcome is unknown.
type DecodeError struct {
	Status int
	Method string
	URL    string
	Err    error
}

func (e *DecodeError) Error() string {
	return fmt.Sprintf("%s %s: bad JSON (status %d): %v", e.Method, e.URL, e.Status, e.Err)
}

func (e *DecodeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *StatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("%s %s: status %d (empty body)", e.Method, e.URL, e.Status)
	}
	return fmt.Sprintf("%s %s: status %d: %s", e.Method, e.URL, e.Status, e.Body)
}

// Transport is a thin net/http wrapper that asserts the docs envelope shape.
type Transport struct {
	base    string
	client  *http.Client
	timeout time.Duration
}

// New returns a Transport rooted at base (e.g. "https://api.godark-dex.com").
// Pass nil for client to use a default 45s-timeout http.Client. Edge REST
// place returns 408 at about 30s, so the client must outlast it.
func New(base string, client *http.Client) *Transport {
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	return &Transport{
		base:    strings.TrimRight(base, "/"),
		client:  client,
		timeout: 30 * time.Second,
	}
}

// BaseURL returns the configured root URL (no trailing slash).
func (t *Transport) BaseURL() string { return t.base }

// SetClient swaps the underlying http.Client (useful for tests that need a
// transport with a custom transport.RoundTripper or shorter timeout).
func (t *Transport) SetClient(c *http.Client) { t.client = c }

// -----------------------------------------------------------------------
// Generic verbs
// -----------------------------------------------------------------------

func (t *Transport) doJSON(ctx context.Context, method, path string, signer *Signer, body any, query url.Values) (map[string]any, error) {
	raw, err := t.doJSONRaw(ctx, method, path, signer, body, query)
	if err != nil {
		return nil, err
	}
	return unwrap(raw)
}

// doJSONRaw issues a request and returns the parsed top-level JSON
// object as-is, WITHOUT unwrapping the docs `{code, data, ...}`
// envelope. Use this only for endpoints that intentionally return their
// payload at the response root (e.g. legacy / non-docs APIs like
// shielded-pool, auth/me). Status >= 400 still surfaces as an error.
func (t *Transport) doJSONRaw(ctx context.Context, method, path string, signer *Signer, body any, query url.Values) (map[string]any, error) {
	v, err := t.doJSONValue(ctx, method, path, signer, body, query)
	if err != nil {
		return nil, err
	}
	out, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s %s: expected JSON object at root", method, path)
	}
	return out, nil
}

// doJSONValue is like doJSONRaw but accepts any JSON root (object or array).
func (t *Transport) doJSONValue(ctx context.Context, method, path string, signer *Signer, body any, query url.Values) (any, error) {
	// Sign the path the client actually requests, including the query string.
	signedPath := path
	if len(query) > 0 {
		signedPath += "?" + query.Encode()
	}
	u := t.base + signedPath

	var bodyBytes []byte
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal body: %w", err)
		}
		bodyBytes = b
		reader = bytes.NewReader(bodyBytes)
	}

	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if signer != nil {
		signer.Apply(req, signedPath, bodyBytes, time.Now().UnixMilli())
	}

	// A context that is already done never reaches the socket.
	if err := ctx.Err(); err != nil {
		return nil, &NotSentError{Err: fmt.Errorf("%s %s: %w", method, u, err)}
	}

	resp, err := t.client.Do(req)
	if err != nil {
		wrapped := fmt.Errorf("%s %s: %w", method, u, err)
		if isDialFailure(err) {
			return nil, &NotSentError{Err: wrapped}
		}
		return nil, wrapped
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		se := &StatusError{
			Status: resp.StatusCode,
			Method: method,
			URL:    u,
			Body:   strings.TrimSpace(string(respBody)),
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			if d, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
				se.RetryAfter = d
			}
		}
		return nil, se
	}

	var out any
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, &DecodeError{Status: resp.StatusCode, Method: method, URL: u, Err: err}
	}
	return out, nil
}

func isDialFailure(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// parseRetryAfter reads a delta-seconds or HTTP-date Retry-After value.
func parseRetryAfter(h string) (time.Duration, bool) {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(h); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, true
	}
	if t, err := http.ParseTime(h); err == nil {
		d := time.Until(t)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

func unwrap(env map[string]any) (map[string]any, error) {
	code := envCode(env)
	if code != 0 {
		msg, _ := env["message"].(string)
		reqID, _ := env["request_id"].(string)
		return nil, &EnvelopeError{Code: code, Message: msg, RequestID: reqID}
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		reqID, _ := env["request_id"].(string)
		return nil, &EnvelopeError{Code: 1500, Message: "missing data object", RequestID: reqID}
	}
	return data, nil
}

func envCode(env map[string]any) int {
	switch v := env["code"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	}
	return 1
}

// -----------------------------------------------------------------------
// Endpoints
// -----------------------------------------------------------------------

// TimePublic calls `GET /api/v1/time`.
func (t *Transport) TimePublic(ctx context.Context) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodGet, "/api/v1/time", nil, nil, nil)
}

// PostOrdersEncrypted issues `POST /api/v1/orders` with an already-encrypted
// body. The header + ciphertext layout is constructed by the SDK.
func (t *Transport) PostOrdersEncrypted(ctx context.Context, signer *Signer, body map[string]any) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodPost, "/api/v1/orders", signer, body, nil)
}

// GetLeverage issues `GET /api/v1/leverage`.
func (t *Transport) GetLeverage(ctx context.Context, signer *Signer) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodGet, "/api/v1/leverage", signer, nil, nil)
}

// PostLeverageEncrypted issues `POST /api/v1/leverage` with an already-
// encrypted update-leverage body.
func (t *Transport) PostLeverageEncrypted(ctx context.Context, signer *Signer, body map[string]any) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodPost, "/api/v1/leverage", signer, body, nil)
}

// PostEncrypted issues an authenticated encrypted POST to an arbitrary
// `/api/v1/...` path (e.g. openOrders snapshot RPCs, massQuote).
func (t *Transport) PostEncrypted(ctx context.Context, signer *Signer, path string, body map[string]any) (map[string]any, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return t.doJSON(ctx, http.MethodPost, path, signer, body, nil)
}

// DeleteOrderEncrypted issues `DELETE /api/v1/orders/{order_id}` with an
// encrypted body.
func (t *Transport) DeleteOrderEncrypted(ctx context.Context, signer *Signer, orderID string, body map[string]any) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodDelete, "/api/v1/orders/"+url.PathEscape(orderID), signer, body, nil)
}

// PatchOrderEncrypted issues `PATCH /api/v1/orders/{order_id}` with an
// encrypted modify body.
func (t *Transport) PatchOrderEncrypted(ctx context.Context, signer *Signer, orderID string, body map[string]any) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodPatch, "/api/v1/orders/"+url.PathEscape(orderID), signer, body, nil)
}

// GetShieldedPoolBalances issues
// `GET /api/v1/shielded-pool/balances/{owner}`. `owner` is the user's
// Solana base58 wallet pubkey (the same value `GetMe` returns as
// `wallet_address`). The edge returns its payload at the JSON root
// (no docs envelope), with all u64 raw amounts decimal-encoded as
// strings:
//
//	{
//	  "walletUsdtRaw":        "12345",
//	  "walletUsdtUi":          12.345,
//	  "pendingDepositsRaw":   "1000",
//	  "shieldedBalanceRaw":   "5000"
//	}
//
// Note: hitting this endpoint also nudges the edge's BalanceWatchService
// to start streaming shielded-balance pushes for (user, owner).
func (t *Transport) GetShieldedPoolBalances(ctx context.Context, signer *Signer, owner string) (map[string]any, error) {
	return t.doJSONRaw(ctx, http.MethodGet, "/api/v1/shielded-pool/balances/"+url.PathEscape(owner), signer, nil, nil)
}

// GetAuthMe issues `GET /api/v1/auth/me` and returns the authenticated
// user's profile (raw JSON root, snake_case keys -- not envelope-wrapped).
func (t *Transport) GetAuthMe(ctx context.Context, signer *Signer) (map[string]any, error) {
	return t.doJSONRaw(ctx, http.MethodGet, "/api/v1/auth/me", signer, nil, nil)
}

func asObjectSlice(v any, path string) ([]map[string]any, error) {
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("GET %s: expected JSON array", path)
	}
	out := make([]map[string]any, 0, len(arr))
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("GET %s: element %d is not an object", path, i)
		}
		out = append(out, m)
	}
	return out, nil
}

// GetInstruments issues `GET /api/v1/instruments` (public).
func (t *Transport) GetInstruments(ctx context.Context) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodGet, "/api/v1/instruments", nil, nil, nil)
}

// GetRateLimits issues `GET /api/v1/rate-limits` (public).
func (t *Transport) GetRateLimits(ctx context.Context) (map[string]any, error) {
	return t.doJSON(ctx, http.MethodGet, "/api/v1/rate-limits", nil, nil, nil)
}

// GetFundingRates issues `GET /api/v1/market-data/funding-rates` (public, raw array).
func (t *Transport) GetFundingRates(ctx context.Context) ([]map[string]any, error) {
	const path = "/api/v1/market-data/funding-rates"
	v, err := t.doJSONValue(ctx, http.MethodGet, path, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	return asObjectSlice(v, path)
}

// GetOpenInterest issues `GET /api/v1/market-data/open-interest` (public, raw array).
func (t *Transport) GetOpenInterest(ctx context.Context) ([]map[string]any, error) {
	const path = "/api/v1/market-data/open-interest"
	v, err := t.doJSONValue(ctx, http.MethodGet, path, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	return asObjectSlice(v, path)
}

// GetVolume issues `GET /api/v1/market-data/volume` (public, raw object).
func (t *Transport) GetVolume(ctx context.Context) (map[string]any, error) {
	return t.doJSONRaw(ctx, http.MethodGet, "/api/v1/market-data/volume", nil, nil, nil)
}

// IsEnvelopeError reports whether err is (or wraps) an *EnvelopeError.
func IsEnvelopeError(err error) bool {
	var e *EnvelopeError
	return errors.As(err, &e)
}

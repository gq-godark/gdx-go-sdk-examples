package godark

import (
	"context"
	"errors"
	"strings"

	"github.com/gq-godark/gdx-go-sdk/internal/rest"
)

func cancelSymbolID(symbol string, rowSymbolID int64, resolve func(string) (int64, error)) (uint64, error) {
	if symbol != "" {
		sid, err := resolve(symbol)
		if err != nil {
			return 0, err
		}
		return uint64(sid), nil
	}
	if rowSymbolID > 0 {
		return uint64(rowSymbolID), nil
	}
	return 0, errors.New("CancelOrderByClientID: symbol is required")
}

func tradingHeaderSymbolID(symbolMap map[string]int64) uint64 {
	if id, ok := symbolMap["BTC-USDC-PERP"]; ok && id > 0 {
		return uint64(id)
	}
	for _, id := range symbolMap {
		if id > 0 {
			return uint64(id)
		}
	}
	return 1
}

func placeClientOrderID(req PlaceOrderRequest, extra string) string {
	if id := strings.TrimSpace(req.ClientOrderID); id != "" {
		return id
	}
	return strings.TrimSpace(extra)
}

func withPlaceClientOrderID(opts PlaceOrderOptions, clientOrderID string) PlaceOrderOptions {
	opts.ClientOrderID = strings.TrimSpace(clientOrderID)
	return opts
}

// isUnknownPlaceOutcome is true when the place command was submitted but no
// definitive ack came back (timeout or disconnect). Local validation and
// sequencer rejects are definitive.
func isUnknownPlaceOutcome(err error) bool {
	if err == nil {
		return false
	}
	var oe *OrderError
	if errors.As(err, &oe) {
		return false
	}
	var nf *OrderNotFoundError
	if errors.As(err, &nf) {
		return false
	}
	var ae *AuthenticationError
	if errors.As(err, &ae) {
		return false
	}
	var se *SessionError
	if errors.As(err, &se) {
		return false
	}
	var ee *EncryptionError
	if errors.As(err, &ee) {
		return false
	}
	var env *rest.EnvelopeError
	if errors.As(err, &env) {
		return false
	}
	var httpStatus *rest.StatusError
	if errors.As(err, &httpStatus) {
		return httpStatus.Status == 408 || httpStatus.Status >= 500
	}
	var uo *UnknownOutcomeError
	if errors.As(err, &uo) {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "not connected") || strings.Contains(msg, "not authenticated") {
		return false
	}
	var to *TimeoutError
	if errors.As(err, &to) {
		return true
	}
	var ce *ConnectionError
	if errors.As(err, &ce) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	return strings.Contains(msg, "timed out") ||
		strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "transport closed") ||
		strings.Contains(msg, "server status 5") ||
		strings.Contains(msg, "eof")
}

// recoverUnknownPlace queries Get Order by client id after a place that did
// not finish with a definitive ack. A found row is returned as the place
// result. Confirmed absence is OrderNotFoundError (caller may retry). A
// failed query is UnknownOutcomeError and does not place again.
func recoverUnknownPlace(
	ctx context.Context,
	clientOrderID string,
	placeErr error,
	query func(context.Context, string) (*OrderRow, error),
) (*OrderAck, error) {
	clientOrderID = strings.TrimSpace(clientOrderID)
	if !isUnknownPlaceOutcome(placeErr) {
		return nil, placeErr
	}
	if clientOrderID == "" {
		return nil, newUnknownOutcomeError("", placeErr)
	}
	row, err := query(ctx, clientOrderID)
	if err != nil {
		if classified := classifyGetOrderErr(err); errors.As(classified, new(*OrderNotFoundError)) {
			return nil, classified
		}
		return nil, newUnknownOutcomeError(clientOrderID, err)
	}
	if row == nil || row.OrderID == "" || row.OrderID == "0" {
		return nil, newOrderNotFoundError()
	}
	if row.Status == OrderStatusRejected {
		if row.RejectReasonCode != nil {
			code := int32(*row.RejectReasonCode)
			return nil, MakeOrderErrorFromCode(&code, "")
		}
		return nil, newOrderError("order rejected", "REJECTED")
	}
	return &OrderAck{OrderID: row.OrderID, Success: true}, nil
}

func classifyGetOrderErr(err error) error {
	if err == nil {
		return nil
	}
	var nf *OrderNotFoundError
	if errors.As(err, &nf) {
		return err
	}
	var oe *OrderError
	if errors.As(err, &oe) && oe.ErrorCode == "ORDER_NOT_FOUND" {
		return newOrderNotFoundError()
	}
	var env *rest.EnvelopeError
	if errors.As(err, &env) && strings.Contains(env.Message, "ORDER_NOT_FOUND") {
		return newOrderNotFoundError()
	}
	return err
}

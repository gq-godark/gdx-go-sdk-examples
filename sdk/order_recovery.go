package godark

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/rest"
	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/transport"
	commonpb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/common/v1"
)

const (
	maxClientOrderIDLen = 64
	orderNotFoundCode   = int(commonpb.OrderErrorCode_ORDER_ERROR_CODE_ORDER_NOT_FOUND)
)

// normalizeClientOrderID trims a client order id and checks the core rule:
// 1-64 characters of [A-Za-z0-9_-]. An empty input is "omitted" and returns
// "". A non-empty input that trims to blank is an error.
func normalizeClientOrderID(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", errors.New("client_order_id is blank; omit it or set 1-64 chars of [A-Za-z0-9_-]")
	}
	if len(id) > maxClientOrderIDLen {
		return "", errors.New("client_order_id must be 1-64 chars of [A-Za-z0-9_-]")
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
		if !ok {
			return "", errors.New("client_order_id must be 1-64 chars of [A-Za-z0-9_-]")
		}
	}
	return id, nil
}

// requireClientOrderID is normalizeClientOrderID for selectors where the id
// is mandatory (Get Order and cancel by client id).
func requireClientOrderID(raw string) (string, error) {
	id, err := normalizeClientOrderID(raw)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("client_order_id is required")
	}
	return id, nil
}

// placeClientOrderID resolves the sealed client id. The request field wins.
// Options.ClientOrderID is the fallback. extra is the REST outer field, used
// only when both of those are empty. Two different non-empty values is an error.
func placeClientOrderID(req PlaceOrderRequest, extra string) (string, error) {
	field, err := normalizeClientOrderID(req.ClientOrderID)
	if err != nil {
		return "", err
	}
	opt, err := normalizeClientOrderID(req.Options.ClientOrderID)
	if err != nil {
		return "", err
	}
	outer, err := normalizeClientOrderID(extra)
	if err != nil {
		return "", err
	}
	resolved := ""
	for _, id := range []string{field, opt, outer} {
		if id == "" {
			continue
		}
		if resolved != "" && id != resolved {
			return "", errors.New("client_order_id values on the request differ")
		}
		resolved = id
	}
	return resolved, nil
}

func withPlaceClientOrderID(opts PlaceOrderOptions, clientOrderID string) PlaceOrderOptions {
	opts.ClientOrderID = clientOrderID
	return opts
}

func isTerminalOrderStatus(s OrderStatus) bool {
	switch s {
	case OrderStatusFilled, OrderStatusCancelled, OrderStatusRejected:
		return true
	}
	return false
}

// cancellableRow returns the venue order id and symbol id to cancel. A
// terminal row, a row with an unknown status, or a row without a symbol is
// refused before any cancel is sent.
func cancellableRow(row *OrderRow) (uint64, uint64, error) {
	if isTerminalOrderStatus(row.Status) {
		return 0, 0, newOrderError(
			fmt.Sprintf("order %s is %s and cannot be cancelled", row.OrderID, row.Status),
			"ORDER_NOT_CANCELLABLE",
			fmt.Sprintf("The order is already %s.", strings.ToLower(string(row.Status))),
		)
	}
	switch row.Status {
	case OrderStatusNew, OrderStatusPartiallyFilled:
	default:
		return 0, 0, newOrderError(
			fmt.Sprintf("order %s has an unrecognized status; cancel by order id instead", row.OrderID),
			"ORDER_STATUS_UNKNOWN",
		)
	}
	if row.SymbolID <= 0 {
		return 0, 0, newOrderError(
			fmt.Sprintf("order %s has no symbol; cancel by order id instead", row.OrderID), "")
	}
	oid, err := strconv.ParseUint(row.OrderID, 10, 64)
	if err != nil || oid == 0 {
		return 0, 0, newOrderNotFoundError()
	}
	return oid, uint64(row.SymbolID), nil
}

// isUnknownPlaceStatus is the HTTP status rule shared with the other SDKs:
// 408 and 500/502/503/504 may have applied the place. Other statuses are
// definitive.
func isUnknownPlaceStatus(status int) bool {
	switch status {
	case 408, 500, 502, 503, 504:
		return true
	}
	return false
}

// isUnknownPlaceOutcome is true when the place may have reached the venue but
// no definitive reply came back (timeout, disconnect, gateway status). Local
// validation, a frame that was never written, and venue rejects are
// definitive.
func isUnknownPlaceOutcome(err error) bool {
	if err == nil {
		return false
	}
	var ns *rest.NotSentError
	if errors.As(err, &ns) {
		return false
	}
	var oe *OrderError
	if errors.As(err, &oe) {
		// SYSTEM_UNAVAILABLE means the place may have reached the sequencer.
		// Every other business code, including an unknown one, is final.
		return oe.ErrorCode == "SYSTEM_UNAVAILABLE"
	}
	var nf *OrderNotFoundError
	if errors.As(err, &nf) {
		return false
	}
	var uo *UnknownOutcomeError
	if errors.As(err, &uo) {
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
		// A sent place whose reply cannot be opened may have been applied.
		return ee.AfterSend
	}
	var env *rest.EnvelopeError
	if errors.As(err, &env) {
		// 1500 here is the synthetic "missing data object" failure, and a
		// server envelope with that code. The body was not a definitive ack.
		return env.Code == 1500
	}
	var decode *rest.DecodeError
	if errors.As(err, &decode) {
		return decode.Status >= 200 && decode.Status < 300
	}
	var httpStatus *rest.StatusError
	if errors.As(err, &httpStatus) {
		return isUnknownPlaceStatus(httpStatus.Status)
	}
	if errors.Is(err, transport.ErrNotConnected) {
		return false
	}
	var ce *ConnectionError
	if errors.As(err, &ce) {
		return !ce.notSent
	}
	var to *TimeoutError
	if errors.As(err, &to) {
		return true
	}
	return isTransportFailure(err)
}

// isTransportFailure classifies network and timeout errors by type.
func isTransportFailure(err error) bool {
	if isDialFailure(err) {
		return false
	}
	var ns *rest.NotSentError
	if errors.As(err, &ns) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, transport.ErrClosed) || errors.Is(err, transport.ErrCommandTimeout) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return !isDialFailure(ue.Err)
	}
	var ne net.Error
	return errors.As(err, &ne)
}

// isDialFailure is a TCP dial that failed before the request was written.
func isDialFailure(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// recoveryContext is a fresh context for the recovery Get Order. The place
// context may already be done; recovery gets its own budget.
func recoveryContext(budget time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), budget)
}

// recoverUnknownPlace queries Get Order by client id after a place that did
// not finish with a definitive ack. query owns its context and deadline (see
// recoveryContext). A found row is returned as the place result. Confirmed absence is OrderNotFoundError (caller may
// retry). A failed query is UnknownOutcomeError and does not place again.
func recoverUnknownPlace(
	clientOrderID string,
	placeErr error,
	query func(string) (*OrderRow, error),
) (*OrderAck, error) {
	if !isUnknownPlaceOutcome(placeErr) {
		return nil, placeErr
	}
	if clientOrderID == "" {
		return nil, newUnknownOutcomeError("", placeErr)
	}
	row, err := query(clientOrderID)
	if err != nil {
		if classified := classifyGetOrderErr(err); errors.As(classified, new(*OrderNotFoundError)) {
			return nil, classified
		}
		return nil, newUnknownOutcomeError(clientOrderID, err)
	}
	if row == nil {
		return nil, newUnknownOutcomeError(clientOrderID, errors.New("Get Order returned no venue order id"))
	}
	if row.Status == OrderStatusRejected {
		if row.RejectReasonCode != nil {
			code := int32(*row.RejectReasonCode)
			return nil, MakeOrderErrorFromCode(&code, "")
		}
		return nil, newOrderError("order rejected", "REJECTED")
	}
	if row.OrderID == "" || row.OrderID == "0" {
		return nil, newUnknownOutcomeError(clientOrderID, errors.New("Get Order returned no venue order id"))
	}
	return &OrderAck{OrderID: row.OrderID, Success: true}, nil
}

// ackHasErrorCode is true when a JSON ack carries a non-zero business or
// system code. Such an ack is not applied, whatever `success` says.
func ackHasErrorCode(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		s := strings.TrimSpace(x)
		return s != "" && s != "0"
	}
	if num := coerceNumericErrorCode(v); num != nil {
		return *num != 0
	}
	return false
}

// requestRejectErr turns a non-zero whole-request error_code on a batch ack
// (mass quote, batch cancel, batch modify) into an OrderError. Nil or zero
// means the request was accepted; per-leg results then carry the detail.
func requestRejectErr(code *uint32, rejectText string) error {
	if code == nil || *code == 0 {
		return nil
	}
	c := int32(*code)
	return MakeOrderErrorFromCode(&c, rejectText)
}

// plainAckReject returns the decoded reject when a reply is a plain ack
// instead of the expected body. The cleartext message_type names the body:
// a refused batch, count or TP/SL request answers with an AckMessage.
func plainAckReject(messageType string, pt []byte) error {
	if messageType != "ack" {
		return nil
	}
	na, _, err := ParseNodeResponseAck(pt)
	if err != nil {
		return err
	}
	if !na.Success {
		return nodeAckRejectErr(na)
	}
	return newOrderError("expected a batch ack, got a plain ack", "")
}

// nodeAckRejectErr maps a failed NodeAck to an OrderError.
func nodeAckRejectErr(ack *NodeAck) error {
	if ack.ErrorCode != nil && *ack.ErrorCode != 0 {
		return requestRejectErr(ack.ErrorCode, ack.RejectText)
	}
	return MakeOrderErrorFromJSON(ack.RejectText, "")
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
	if errors.As(err, &env) && env.Code == orderNotFoundCode {
		return newOrderNotFoundError()
	}
	return err
}

// errorFrameErr is the typed error for an edge type=error frame. The edge
// text stays in the message; a WS admit code adds its symbol and reason.
func errorFrameErr(msg map[string]any) error {
	text := stringValue(msg["message"])
	if text == "" {
		text = "request failed"
	}
	raw := strings.TrimSpace(stringValue(msg["error_code"]))
	code, err := strconv.ParseUint(raw, 10, 16)
	if err == nil {
		if entry, ok := FindWsAdmitError(uint16(code)); ok {
			return newOrderError(fmt.Sprintf("%s (%s, code=%d)", text, entry.Symbolic, code), entry.Symbolic, entry.Reason)
		}
	}
	return MakeOrderErrorFromJSON(text, raw)
}

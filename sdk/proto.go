package godark

// Bridge between clean public Go types and serialized protobuf messages.
//
// The generated bindings under `proto/gdx/...` are kept untouched; everything
// the WS / REST clients actually call lives here so we have a single place
// to maintain wire compatibility with the python / rust / js SDKs.

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/identity"
	commonpb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/common/v1"
	edgepb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/edge/v1"
	healthpb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/health/v1"
	sequencerpb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/sequencer/v1"
)

// SequencerPush is the union type emitted by ParseSequencerToEdgeMessage.
// Callers should type-switch on it to handle individual variants. Any new
// inner variant the wire format gains will surface as *UnknownSequencerPush
// rather than panicking - this is the forward-compatibility contract
// mirrored from rust's `EdgeMessage::Unknown`.
type SequencerPush interface{ isSequencerPush() }

func (*OrderUpdate) isSequencerPush()            {}
func (*TpslUpdate) isSequencerPush()             {}
func (*PositionsSnapshot) isSequencerPush()      {}
func (*SystemHealthUpdate) isSequencerPush()     {}
func (*BalanceAndPositionPush) isSequencerPush() {}
func (*LeverageSettings) isSequencerPush()       {}
func (*AccountSummaryUpdate) isSequencerPush()   {}
func (*UnknownSequencerPush) isSequencerPush()   {}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// correlationIDHex decodes a sequencer-body correlation id (little-endian
// u128) into 32 lowercase hex digits of the value, the same key the request
// header carries. Empty or zero is "".
func correlationIDHex(raw []byte) string {
	if len(raw) == 0 || len(raw) > 16 {
		return ""
	}
	var be [16]byte
	zero := true
	for i, b := range raw {
		be[15-i] = b
		if b != 0 {
			zero = false
		}
	}
	if zero {
		return ""
	}
	return hex.EncodeToString(be[:])
}

// correlationIDBodyBytes converts canonical big-endian u128 bytes to the
// little-endian encoding used by correlation_id fields in sequencer messages.
func correlationIDBodyBytes(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	out := make([]byte, len(raw))
	for i := range raw {
		out[len(raw)-1-i] = raw[i]
	}
	return out
}

// correlationIDFromWire parses the decimal u128 emitted by edge JSON responses
// and returns the canonical 16-byte big-endian representation used in AAD.
func correlationIDFromWire(v any) []byte {
	var text string
	switch value := v.(type) {
	case string:
		text = strings.TrimSpace(value)
	case float64:
		text = fmt.Sprintf("%.0f", value)
	case uint64:
		text = fmt.Sprintf("%d", value)
	case int64:
		if value < 0 {
			return nil
		}
		text = fmt.Sprintf("%d", value)
	default:
		return nil
	}
	if text == "" {
		return nil
	}
	if len(text) == 32 {
		if b, err := hex.DecodeString(text); err == nil && len(b) == 16 {
			return b
		}
	}
	n, ok := new(big.Int).SetString(text, 10)
	if !ok || n.Sign() <= 0 || n.BitLen() > 128 {
		return nil
	}
	raw := n.Bytes()
	out := make([]byte, 16)
	copy(out[16-len(raw):], raw)
	return out
}

// uuidBytesToString converts 16 raw UUID bytes to canonical hex form, or
// returns the all-zero UUID on malformed input.
func uuidBytesToString(raw []byte) string {
	if len(raw) == 16 {
		var u uuid.UUID
		copy(u[:], raw)
		return u.String()
	}
	return "00000000-0000-0000-0000-000000000000"
}

func accountBytesToString(raw []byte) string {
	account, err := identity.AccountFromBytes(raw)
	if err != nil {
		return ""
	}
	return account
}

func stringOr(p *string, fallback string) string {
	if p == nil {
		return fallback
	}
	return *p
}

// ---------------------------------------------------------------------------
// Builders -- public Go inputs => serialized protobuf bytes
// ---------------------------------------------------------------------------

// BuildPlaceOrderRequest assembles the encrypted-body payload for a Place
// command: a bare PlaceOrderInput protobuf (not wrapped in EdgeSequencerRequest).
// Prices and sizes are public decimal strings, normalized at the instrument scales.
func BuildPlaceOrderRequest(
	symbolID uint64,
	side Side,
	orderType OrderType,
	quantity string,
	userUUID []byte,
	price *string,
	timeInForce TimeInForce,
	aon bool,
	minFillSize *string,
	expiryTime *uint64,
	correlationID []byte,
	options PlaceOrderOptions,
	decimals InstrumentDecimals,
) ([]byte, error) {
	sideInt, ok := sideToProto[side]
	if !ok {
		return nil, fmt.Errorf("unknown side: %q", side)
	}
	otypeInt, ok := orderTypeToProto[orderType]
	if !ok {
		return nil, fmt.Errorf("unknown order type: %q", orderType)
	}
	tifInt, ok := timeInForceToProto[timeInForce]
	if !ok {
		return nil, fmt.Errorf("unknown time in force: %q", timeInForce)
	}
	stpInt, ok := stpModeToProto[options.StpMode]
	if !ok && options.StpMode != "" {
		return nil, fmt.Errorf("unknown stp mode: %q", options.StpMode)
	}
	hasQuantity := quantity != ""
	hasQuoteNotional := options.QuoteNotional != nil
	if hasQuantity == hasQuoteNotional {
		return nil, fmt.Errorf("exactly one of quantity or options.QuoteNotional is required")
	}
	if aon && hasQuoteNotional {
		return nil, fmt.Errorf("aon requires base quantity, not quote notional")
	}
	if aon && minFillSize == nil {
		q := quantity
		minFillSize = &q
	}

	place := &sequencerpb.PlaceOrderInput{
		SymbolId:    symbolID,
		Side:        commonpb.Side(sideInt),
		OrderType:   commonpb.OrderType(otypeInt),
		TimeInForce: commonpb.TimeInForce(tifInt),
		Account:     userUUID,
		StpMode:     commonpb.StpMode(stpInt),
		ReduceOnly:  options.ReduceOnly,
		PostOnly:    options.PostOnly,
	}
	if hasQuantity {
		qtyStr, err := NormalizeDecimal(quantity, decimals.QuantityDecimals)
		if err != nil {
			return nil, fmt.Errorf("quantity: %w", err)
		}
		place.Quantity = &qtyStr
	} else {
		qnStr, err := NormalizeDecimal(*options.QuoteNotional, decimals.PriceDecimals)
		if err != nil {
			return nil, fmt.Errorf("quote_notional: %w", err)
		}
		place.QuoteNotional = &qnStr
	}
	if price != nil {
		pStr, err := NormalizeDecimal(*price, decimals.PriceDecimals)
		if err != nil {
			return nil, fmt.Errorf("price: %w", err)
		}
		place.Price = &pStr
	}
	if minFillSize != nil {
		mStr, err := NormalizeDecimal(*minFillSize, decimals.QuantityDecimals)
		if err != nil {
			return nil, fmt.Errorf("min_fill_size: %w", err)
		}
		place.MinFillSize = &mStr
	}
	if expiryTime != nil {
		place.ExpiryTime = expiryTime
	}
	if correlationID != nil {
		place.CorrelationId = correlationIDBodyBytes(correlationID)
	}
	if options.PegOffsetBps != nil {
		place.PegOffsetBps = options.PegOffsetBps
	}
	if options.TriggerPrice != nil {
		s, err := NormalizeDecimal(*options.TriggerPrice, decimals.PriceDecimals)
		if err != nil {
			return nil, fmt.Errorf("trigger_price: %w", err)
		}
		place.TriggerPrice = &s
	}
	if options.TakeProfitPrice != nil {
		s, err := NormalizeDecimal(*options.TakeProfitPrice, decimals.PriceDecimals)
		if err != nil {
			return nil, fmt.Errorf("take_profit_price: %w", err)
		}
		place.TakeProfitPrice = &s
	}
	if options.StopLossPrice != nil {
		s, err := NormalizeDecimal(*options.StopLossPrice, decimals.PriceDecimals)
		if err != nil {
			return nil, fmt.Errorf("stop_loss_price: %w", err)
		}
		place.StopLossPrice = &s
	}
	if options.SlippageBps != nil {
		place.SlippageBps = options.SlippageBps
	}
	id, err := normalizeClientOrderID(options.ClientOrderID)
	if err != nil {
		return nil, err
	}
	if id != "" {
		place.ClientOrderId = &id
	}

	return proto.Marshal(place)
}

// BuildCancelAll serializes a bare CancelAllInput for the HPKE-sealed body.
// symbolID nil cancels every market for the user.
func BuildCancelAll(symbolID *uint64, userUUID, correlationID []byte) ([]byte, error) {
	cancelAll := &sequencerpb.CancelAllInput{
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	if symbolID != nil {
		cancelAll.SymbolId = symbolID
	}
	return proto.Marshal(cancelAll)
}

// BuildCloseAll serializes a bare CloseAllInput for the HPKE-sealed body.
// symbolID nil closes every market for the user.
func BuildCloseAll(symbolID *uint64, userUUID, correlationID []byte) ([]byte, error) {
	closeAll := &sequencerpb.CloseAllInput{
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	if symbolID != nil {
		closeAll.SymbolId = symbolID
	}
	return proto.Marshal(closeAll)
}

// BuildReverse serializes a bare ReverseInput for the HPKE-sealed body.
func BuildReverse(symbolID uint64, userUUID, correlationID []byte) ([]byte, error) {
	reverse := &sequencerpb.ReverseInput{
		SymbolId:      symbolID,
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	return proto.Marshal(reverse)
}

// BuildAmendTpsl serializes a bare AmendTpslRequest for the HPKE-sealed body.
func BuildAmendTpsl(
	userUUID []byte,
	orderID uint64,
	correlationID []byte,
	takeProfitPrice *string,
	stopLossPrice *string,
	symbolID *uint64,
	positionSide *Side,
	decimals InstrumentDecimals,
) ([]byte, error) {
	amend := &sequencerpb.AmendTpslRequest{
		Account:       userUUID,
		OrderId:       orderID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	tp, err := formatOptDecimal(takeProfitPrice, decimals.PriceDecimals)
	if err != nil {
		return nil, fmt.Errorf("take_profit_price: %w", err)
	}
	amend.TakeProfitPrice = tp
	sl, err := formatOptDecimal(stopLossPrice, decimals.PriceDecimals)
	if err != nil {
		return nil, fmt.Errorf("stop_loss_price: %w", err)
	}
	amend.StopLossPrice = sl
	if symbolID != nil {
		amend.SymbolId = symbolID
	}
	if positionSide != nil {
		s, ok := sideToProto[*positionSide]
		if !ok {
			return nil, fmt.Errorf("unknown side: %s", *positionSide)
		}
		ps := commonpb.Side(s)
		amend.PositionSide = &ps
	}
	return proto.Marshal(amend)
}

// BuildCancelTpsl serializes a bare CancelTpslRequest for the HPKE-sealed body.
func BuildCancelTpsl(
	userUUID []byte,
	orderID uint64,
	correlationID []byte,
	symbolID *uint64,
	positionSide *Side,
) ([]byte, error) {
	cancel := &sequencerpb.CancelTpslRequest{
		Account:       userUUID,
		OrderId:       orderID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	if symbolID != nil {
		cancel.SymbolId = symbolID
	}
	if positionSide != nil {
		s, ok := sideToProto[*positionSide]
		if !ok {
			return nil, fmt.Errorf("unknown side: %s", *positionSide)
		}
		ps := commonpb.Side(s)
		cancel.PositionSide = &ps
	}
	return proto.Marshal(cancel)
}

// BuildCancelOrderRequest serializes a bare CancelOrderInput for the HPKE-sealed body.
func BuildCancelOrderRequest(orderID uint64, userUUID []byte, symbolID uint64, correlationID []byte) ([]byte, error) {
	cancel := &sequencerpb.CancelOrderInput{
		OrderId:       orderID,
		SymbolId:      symbolID,
		CorrelationId: correlationIDBodyBytes(correlationID),
		Account:       userUUID,
	}
	return proto.Marshal(cancel)
}

// BuildUpdateLeverageRequest serializes a bare UpdateLeverageRequest for the
// HPKE-sealed body. A leverage below 1 is refused.
func BuildUpdateLeverageRequest(userUUID []byte, symbolID uint64, leverage int, correlationID []byte) ([]byte, error) {
	if leverage < 1 || int64(leverage) > int64(^uint32(0)) {
		return nil, fmt.Errorf("leverage must be between 1 and %d, got %d", ^uint32(0), leverage)
	}
	lev := leverage
	ul := &sequencerpb.UpdateLeverageRequest{
		Account:       userUUID,
		SymbolId:      symbolID,
		Leverage:      uint32(lev),
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	return proto.Marshal(ul)
}

// BuildGetOpenOrdersRequest serializes a bare GetOpenOrdersRequest for the
// HPKE-sealed body.
func BuildGetOpenOrdersRequest(userUUID, correlationID []byte) ([]byte, error) {
	inner := &sequencerpb.GetOpenOrdersRequest{
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	return proto.Marshal(inner)
}

// BuildGetPositionsRequest serializes a bare GetPositionsRequest for the
// HPKE-sealed body.
func BuildGetPositionsRequest(userUUID, correlationID []byte) ([]byte, error) {
	inner := &sequencerpb.GetPositionsRequest{
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	return proto.Marshal(inner)
}

// BuildGetAccountRequest serializes a bare GetAccountRequest for the
// HPKE-sealed body.
func BuildGetAccountRequest(userUUID, correlationID []byte) ([]byte, error) {
	inner := &sequencerpb.GetAccountRequest{
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	return proto.Marshal(inner)
}

// BuildGetOrderRequest serializes a bare GetOrderRequest. Exactly one of
// orderID (non-zero) or clientOrderID selects the order. A present
// clientOrderID must be 1-64 chars of [A-Za-z0-9_-] after trimming.
func BuildGetOrderRequest(userUUID, correlationID []byte, orderID uint64, clientOrderID string) ([]byte, error) {
	clientOrderID, err := normalizeClientOrderID(clientOrderID)
	if err != nil {
		return nil, err
	}
	hasID := orderID != 0
	hasClient := clientOrderID != ""
	if hasID == hasClient {
		return nil, fmt.Errorf("get order requires exactly one of order_id or client_order_id")
	}
	inner := &sequencerpb.GetOrderRequest{
		Account:       userUUID,
		OrderId:       orderID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	if hasClient {
		inner.OrderId = 0
		inner.ClientOrderId = &clientOrderID
	}
	return proto.Marshal(inner)
}

// ParsePrivateGetOrder decodes a decrypted Get Order body. messageType is the
// response header discriminant (`get_order` or `ack`). An ack with
// ORDER_NOT_FOUND is authoritative only when carried by an explicit ack.
func ParsePrivateGetOrder(messageType string, plaintext []byte) (*OrderRow, error) {
	mt := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(messageType)), "-", "_")
	switch mt {
	case "ack":
		return nil, orderResultFromAckPlaintext(plaintext)
	case "get_order":
		return orderRowFromGetOrderReply(plaintext)
	default:
		return nil, newOrderError(fmt.Sprintf("expected get_order reply, got %q", messageType), "")
	}
}

func orderRowFromGetOrderReply(plaintext []byte) (*OrderRow, error) {
	var reply sequencerpb.GetOrderReply
	if err := proto.Unmarshal(plaintext, &reply); err != nil {
		return nil, err
	}
	row := reply.GetOrder()
	if row == nil || (row.GetOrderId() == 0 && row.GetOrderStatus() != commonpb.OrderStatus_ORDER_STATUS_REJECTED) {
		return nil, fmt.Errorf("malformed Get Order reply: missing venue order")
	}
	return orderRowFromProto(row), nil
}

func orderResultFromAckPlaintext(plaintext []byte) error {
	var msg sequencerpb.AckMessage
	if err := proto.Unmarshal(plaintext, &msg); err != nil {
		return err
	}
	ack := nodeAckFromProto(&msg)
	if ack.Success && ack.ErrorCode == nil {
		return newOrderError("expected get_order reply", "")
	}
	if ack.ErrorCode != nil && *ack.ErrorCode == uint32(commonpb.OrderErrorCode_ORDER_ERROR_CODE_ORDER_NOT_FOUND) {
		return newOrderNotFoundError()
	}
	if ack.ErrorCode != nil {
		code := int32(*ack.ErrorCode)
		return MakeOrderErrorFromCode(&code, ack.RejectText)
	}
	return MakeOrderErrorFromJSON(ack.RejectText, "")
}

func openOrderRowFromProto(r *sequencerpb.OpenOrderRow) OpenOrderRow {
	side, _ := sideEnumFromProto(int32(r.GetSide()))
	status, _ := orderStatusEnumFromProto(int32(r.GetOrderStatus()))
	orderType, _ := orderTypeEnumFromProto(int32(r.GetOrderType()))
	tif, _ := timeInForceEnumFromProto(int32(r.GetTimeInForce()))
	out := OpenOrderRow{
		OrderID:       fmt.Sprintf("%d", r.GetOrderId()),
		SymbolID:      int64(r.GetSymbolId()),
		Leverage:      int32(r.GetLeverage()),
		Price:         r.GetPrice(),
		Quantity:      r.GetQuantity(),
		RemainingQty:  r.GetRemainingQty(),
		FilledQty:     r.GetFilledQty(),
		Side:          side,
		Status:        status,
		OrderType:     orderType,
		TimeInForce:   tif,
		Timestamp:     r.GetTimestamp(),
		CorrelationID: correlationIDHex(r.GetCorrelationId()),
		ReduceOnly:    r.GetReduceOnly(),
		PostOnly:      r.GetPostOnly(),
		TakeProfit:    r.GetTakeProfit(),
		StopLoss:      r.GetStopLoss(),
		TriggerPrice:  r.GetTriggerPrice(),
	}
	if r.ExpiryTime != nil {
		v := r.GetExpiryTime()
		out.ExpiryTime = &v
	}
	if r.TpslStatus != nil {
		out.TpslStatus = tpslStatusName(r.GetTpslStatus())
	}
	if r.CloseReason != nil {
		out.CloseReason = closeReasonName(r.GetCloseReason())
	}
	if r.PegOffsetBps != nil {
		v := r.GetPegOffsetBps()
		out.PegOffsetBps = &v
	}
	return out
}

func orderRowFromProto(row *sequencerpb.OrderRow) *OrderRow {
	out := &OrderRow{
		OrderID:       fmt.Sprintf("%d", row.GetOrderId()),
		SymbolID:      int64(row.GetSymbolId()),
		Price:         row.GetPrice(),
		Quantity:      row.GetQuantity(),
		FilledQty:     row.GetFilledQty(),
		RemainingQty:  row.GetRemainingQty(),
		Leverage:      int32(row.GetLeverage()),
		Timestamp:     row.GetTimestamp(),
		CorrelationID: correlationIDHex(row.GetCorrelationId()),
		ReduceOnly:    row.GetReduceOnly(),
		PostOnly:      row.GetPostOnly(),
		ClientOrderID: row.GetClientOrderId(),
	}
	if side, ok := sideEnumFromProto(int32(row.GetSide())); ok {
		out.Side = side
	}
	if ot, ok := orderTypeEnumFromProto(int32(row.GetOrderType())); ok {
		out.OrderType = ot
	}
	if st, ok := orderStatusEnumFromProto(int32(row.GetOrderStatus())); ok {
		out.Status = st
	}
	if tif, ok := timeInForceEnumFromProto(int32(row.GetTimeInForce())); ok {
		out.TimeInForce = tif
	}
	if row.ExpiryTime != nil {
		v := row.GetExpiryTime()
		out.ExpiryTime = &v
	}
	if row.TakeProfit != nil {
		out.TakeProfit = row.GetTakeProfit()
	}
	if row.StopLoss != nil {
		out.StopLoss = row.GetStopLoss()
	}
	if row.TpslStatus != nil {
		out.TpslStatus = tpslStatusName(row.GetTpslStatus())
	}
	if row.CloseReason != nil {
		out.CloseReason = closeReasonName(row.GetCloseReason())
	}
	if row.PegOffsetBps != nil {
		v := row.GetPegOffsetBps()
		out.PegOffsetBps = &v
	}
	if row.TriggerPrice != nil {
		out.TriggerPrice = row.GetTriggerPrice()
	}
	if row.AvgFillPrice != nil {
		out.AvgFillPrice = row.GetAvgFillPrice()
	}
	if row.CancelReason != nil {
		if reason, ok := cancelReasonEnumFromProto(int32(row.GetCancelReason())); ok {
			out.CancelReason = reason
		}
	}
	if row.RejectReasonCode != nil {
		v := row.GetRejectReasonCode()
		out.RejectReasonCode = &v
	}
	if row.RealizedPnl != nil {
		out.RealizedPnl = row.GetRealizedPnl()
	}
	if row.TradingFee != nil {
		out.TradingFee = row.GetTradingFee()
	}
	if row.TerminalTimestamp != nil {
		v := row.GetTerminalTimestamp()
		out.TerminalTimestamp = &v
	}
	if row.TriggeredOrderId != nil {
		out.TriggeredOrderID = strconv.FormatUint(row.GetTriggeredOrderId(), 10)
	}
	return out
}

func tpslStatusName(v commonpb.TpslStatus) string {
	switch v {
	case commonpb.TpslStatus_TPSL_STATUS_PENDING:
		return "PENDING"
	case commonpb.TpslStatus_TPSL_STATUS_ACTIVE:
		return "ACTIVE"
	case commonpb.TpslStatus_TPSL_STATUS_TRIGGERED:
		return "TRIGGERED"
	case commonpb.TpslStatus_TPSL_STATUS_CANCELLED:
		return "CANCELLED"
	default:
		return ""
	}
}

func closeReasonName(v commonpb.CloseReason) string {
	switch v {
	case commonpb.CloseReason_CLOSE_REASON_MANUAL:
		return "MANUAL"
	case commonpb.CloseReason_CLOSE_REASON_TAKE_PROFIT:
		return "TAKE_PROFIT"
	case commonpb.CloseReason_CLOSE_REASON_STOP_LOSS:
		return "STOP_LOSS"
	case commonpb.CloseReason_CLOSE_REASON_ADL:
		return "ADL"
	case commonpb.CloseReason_CLOSE_REASON_LIQUIDATION:
		return "LIQUIDATION"
	case commonpb.CloseReason_CLOSE_REASON_WIND_DOWN:
		return "WIND_DOWN"
	default:
		return ""
	}
}

// BuildModifyOrderRequest serializes a bare ModifyOrderInput for the HPKE-sealed body.
func BuildModifyOrderRequest(
	orderID uint64,
	userUUID []byte,
	symbolID uint64,
	newPrice *string,
	newQuantity *string,
	newTriggerPrice *string,
	correlationID []byte,
	decimals InstrumentDecimals,
) ([]byte, error) {
	modify := &sequencerpb.ModifyOrderInput{
		OrderId:       orderID,
		SymbolId:      symbolID,
		CorrelationId: correlationIDBodyBytes(correlationID),
		Account:       userUUID,
	}
	np, err := formatOptDecimal(newPrice, decimals.PriceDecimals)
	if err != nil {
		return nil, fmt.Errorf("new_price: %w", err)
	}
	modify.NewPrice = np
	nq, err := formatOptDecimal(newQuantity, decimals.QuantityDecimals)
	if err != nil {
		return nil, fmt.Errorf("new_quantity: %w", err)
	}
	modify.NewQuantity = nq
	nt, err := formatOptDecimal(newTriggerPrice, decimals.PriceDecimals)
	if err != nil {
		return nil, fmt.Errorf("new_trigger_price: %w", err)
	}
	modify.NewTriggerPrice = nt
	return proto.Marshal(modify)
}

func newLegCorrelationID() []byte {
	u := uuid.New()
	return u[:]
}

// maxBatchLegs is the maximum number of legs / ids accepted in a single
// mass-quote, batch-cancel, or batch-modify request. The node fans batches out
// at ~constant MPC cost only up to this bound; larger batches are rejected
// client-side before reaching the wire.
const maxBatchLegs = 20

// BuildMassQuoteRequest serializes a bare MassQuoteInput (bulk cancel-replace)
// for the HPKE-sealed body. Each leg becomes its own order and carries a
// unique 16-byte correlation id (the wire requires exactly 16 bytes per leg).
// postOnly is the batch-level post-only flag: nil defaults to true on the wire;
// false enables the relaxed path where a crossing leg takes liquidity up to its
// limit and rests the remainder instead of being rejected.
func BuildMassQuoteRequest(symbolID uint64, userUUID []byte, legs []MassQuoteLegInput, correlationID []byte, postOnly *bool, decimals InstrumentDecimals) ([]byte, error) {
	if len(legs) == 0 {
		return nil, fmt.Errorf("mass quote requires at least one leg")
	}
	if len(legs) > maxBatchLegs {
		return nil, fmt.Errorf("mass quote accepts at most %d legs, got %d", maxBatchLegs, len(legs))
	}
	pbLegs := make([]*sequencerpb.MassQuoteLeg, 0, len(legs))
	for i, leg := range legs {
		sideInt, ok := sideToProto[leg.Side]
		if !ok {
			return nil, fmt.Errorf("mass quote leg %d: unknown side: %q", i, leg.Side)
		}
		tif := leg.TimeInForce
		if tif == "" {
			tif = TimeInForceGTC
		}
		tifInt, ok := timeInForceToProto[tif]
		if !ok {
			return nil, fmt.Errorf("mass quote leg %d: unknown time in force: %q", i, tif)
		}
		if tif == TimeInForceGTD && leg.ExpiryTime == nil {
			return nil, fmt.Errorf("mass quote leg %d: ExpiryTime is required when TimeInForce=GTD", i)
		}
		var cancelID uint64
		if leg.CancelOrderID != nil {
			cancelID = *leg.CancelOrderID
		}
		priceStr, err := NormalizeDecimal(leg.Price, decimals.PriceDecimals)
		if err != nil {
			return nil, fmt.Errorf("mass quote leg %d price: %w", i, err)
		}
		qtyStr, err := NormalizeDecimal(leg.Quantity, decimals.QuantityDecimals)
		if err != nil {
			return nil, fmt.Errorf("mass quote leg %d quantity: %w", i, err)
		}
		pbLeg := &sequencerpb.MassQuoteLeg{
			CancelOrderId: cancelID,
			Side:          commonpb.Side(sideInt),
			Price:         priceStr,
			Quantity:      qtyStr,
			TimeInForce:   commonpb.TimeInForce(tifInt),
			CorrelationId: newLegCorrelationID(),
		}
		if leg.ExpiryTime != nil {
			pbLeg.ExpiryTime = leg.ExpiryTime
		}
		pbLegs = append(pbLegs, pbLeg)
	}
	postOnlyVal := true
	if postOnly != nil {
		postOnlyVal = *postOnly
	}
	mq := &sequencerpb.MassQuoteInput{
		SymbolId:      symbolID,
		Legs:          pbLegs,
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
		PostOnly:      &postOnlyVal,
	}
	return proto.Marshal(mq)
}

// BuildBatchCancelRequest serializes a bare BatchCancelInput (cancel up to 20
// resting orders on one symbol) for the HPKE-sealed body.
func BuildBatchCancelRequest(symbolID uint64, userUUID []byte, orderIDs []uint64, correlationID []byte) ([]byte, error) {
	if len(orderIDs) == 0 {
		return nil, fmt.Errorf("batch cancel requires at least one order id")
	}
	if len(orderIDs) > maxBatchLegs {
		return nil, fmt.Errorf("batch cancel accepts at most %d ids, got %d", maxBatchLegs, len(orderIDs))
	}
	bc := &sequencerpb.BatchCancelInput{
		SymbolId:      symbolID,
		OrderIds:      orderIDs,
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	return proto.Marshal(bc)
}

// BuildBatchModifyRequest serializes a bare BatchModifyInput (post-only amend
// up to 20 resting orders on one symbol) for the HPKE-sealed body. Each leg
// carries a unique 16-byte correlation id.
func BuildBatchModifyRequest(symbolID uint64, userUUID []byte, legs []BatchModifyLegInput, correlationID []byte, decimals InstrumentDecimals) ([]byte, error) {
	if len(legs) == 0 {
		return nil, fmt.Errorf("batch modify requires at least one leg")
	}
	if len(legs) > maxBatchLegs {
		return nil, fmt.Errorf("batch modify accepts at most %d legs, got %d", maxBatchLegs, len(legs))
	}
	for i, leg := range legs {
		if leg.NewPrice == nil && leg.NewQuantity == nil {
			return nil, fmt.Errorf("batch modify leg %d must set NewPrice and/or NewQuantity", i)
		}
	}
	pbLegs := make([]*sequencerpb.BatchModifyLeg, 0, len(legs))
	for i, leg := range legs {
		pbLeg := &sequencerpb.BatchModifyLeg{
			OrderId:       leg.OrderID,
			CorrelationId: newLegCorrelationID(),
		}
		np, err := formatOptDecimal(leg.NewPrice, decimals.PriceDecimals)
		if err != nil {
			return nil, fmt.Errorf("batch modify leg %d new_price: %w", i, err)
		}
		pbLeg.NewPrice = np
		nq, err := formatOptDecimal(leg.NewQuantity, decimals.QuantityDecimals)
		if err != nil {
			return nil, fmt.Errorf("batch modify leg %d new_quantity: %w", i, err)
		}
		pbLeg.NewQuantity = nq
		pbLegs = append(pbLegs, pbLeg)
	}
	bm := &sequencerpb.BatchModifyInput{
		SymbolId:      symbolID,
		Legs:          pbLegs,
		Account:       userUUID,
		CorrelationId: correlationIDBodyBytes(correlationID),
	}
	return proto.Marshal(bm)
}

// BuildRequestHeader builds the cleartext RequestHeader for one encrypted
// request. The edge reads only these fields; symbolID is the partition key
// and is nil for account-lane requests (see HeaderSymbolFor). connID is 0 on
// REST.
func BuildRequestHeader(account []byte, requestType string, symbolID *uint64, nonce uint64, bodyLength uint32, correlationID []byte, connID uint64) (*edgepb.RequestHeader, error) {
	reqInt, ok := requestTypeToProto[requestType]
	if !ok {
		return nil, fmt.Errorf("unknown request type: %q", requestType)
	}
	sym, err := HeaderSymbolFor(requestType, symbolID)
	if err != nil {
		return nil, err
	}
	return &edgepb.RequestHeader{
		Account:       account,
		SymbolId:      sym,
		RequestType:   commonpb.RequestType(reqInt),
		Nonce:         nonce,
		BodyLength:    bodyLength,
		CorrelationId: correlationID,
		ConnId:        connID,
	}, nil
}

// BuildResponseHeaderAAD serializes a ResponseHeader for use as AES-GCM AAD.
func BuildResponseHeaderAAD(userUUID []byte, messageType string, bodyLength uint32, nonce uint64, fencingEpoch uint64, correlationID []byte, sessionSeq uint64) ([]byte, error) {
	return BuildResponseHeaderAADWithConn(userUUID, messageType, bodyLength, nonce, fencingEpoch, correlationID, sessionSeq, 0)
}

// BuildResponseHeaderAADWithConn includes the HPKE-bound WebSocket conn_id.
func BuildResponseHeaderAADWithConn(userUUID []byte, messageType string, bodyLength uint32, nonce uint64, fencingEpoch uint64, correlationID []byte, sessionSeq uint64, connID uint64) ([]byte, error) {
	msgInt, ok := responseMessageTypeToProto[messageType]
	if !ok {
		return nil, fmt.Errorf("unknown response message type: %q", messageType)
	}
	hdr := &edgepb.ResponseHeader{
		Account:       userUUID,
		MessageType:   commonpb.ResponseMessageType(msgInt),
		BodyLength:    bodyLength,
		Nonce:         nonce,
		FencingEpoch:  fencingEpoch,
		CorrelationId: correlationID,
		SessionSeq:    sessionSeq,
		ConnId:        connID,
	}
	return proto.Marshal(hdr)
}

// normalizeExpectedSnapshotVariant maps a cleartext message_type to the decode key.
func normalizeExpectedSnapshotVariant(messageType string) string {
	return strings.ReplaceAll(messageType, "-", "_")
}

// resolveRestPayload names a reply body by its cleartext message_type; the
// plaintext is the bare inner message.
func resolveRestPayload(data []byte, expected string) (variant string, payload []byte) {
	if expected != "" {
		return expected, data
	}
	return "ack", data
}

func nodeAckFromProto(ack *sequencerpb.AckMessage) *NodeAck {
	out := &NodeAck{
		Sequence:      ack.Sequence,
		OrderID:       ack.OrderId,
		RejectText:    ack.GetRejectText(),
		CorrelationID: ack.CorrelationId,
	}
	if outcome := ack.GetAckOutcome(); outcome != nil {
		out.Success = outcome.GetKind() == sequencerpb.AckOutcomeKind_ACK_OUTCOME_KIND_APPLIED
		if code := outcome.GetBusinessErrorCode(); code != 0 {
			out.ErrorCode = &code
			out.Success = false
		} else if code := outcome.GetSystemErrorCode(); code != 0 {
			out.ErrorCode = &code
			out.Success = false
		}
		if outcome.OrderStatus != nil {
			if s, ok := orderStatusEnumFromProto(int32(*outcome.OrderStatus)); ok {
				sCopy := s
				out.OrderStatus = &sCopy
			}
		}
	} else {
		out.Success = false
	}
	return out
}

// ---------------------------------------------------------------------------
// Parsers -- serialized protobuf bytes => public Go types
// ---------------------------------------------------------------------------

// NodeAck is the parsed form of a NodeResponse with an `ack` inner variant.
// Fill / Signing variants are intentionally not parsed in the trading path -
// the WS client only consumes acks here.
type NodeAck struct {
	Sequence  uint64
	OrderID   uint64
	Success   bool
	ErrorCode *uint32
	// RejectText is AckMessage.reject_text when the sequencer supplied detail.
	RejectText    string
	CorrelationID []byte
	OrderStatus   *OrderStatus
}

// ParseNodeResponseAck decodes a plain AckMessage reply body.
func ParseNodeResponseAck(data []byte) (*NodeAck, bool, error) {
	variant, payload := resolveRestPayload(data, "ack")
	if variant != "ack" {
		return nil, false, nil
	}
	var ack sequencerpb.AckMessage
	if err := proto.Unmarshal(payload, &ack); err != nil {
		return nil, false, err
	}
	return nodeAckFromProto(&ack), true, nil
}

func massQuoteLegStatusString(s sequencerpb.MassQuoteLegStatus) string {
	switch s {
	case sequencerpb.MassQuoteLegStatus_MASS_QUOTE_LEG_STATUS_OPEN:
		return "open"
	case sequencerpb.MassQuoteLegStatus_MASS_QUOTE_LEG_STATUS_FILLED:
		return "filled"
	case sequencerpb.MassQuoteLegStatus_MASS_QUOTE_LEG_STATUS_FAILED:
		return "failed"
	case sequencerpb.MassQuoteLegStatus_MASS_QUOTE_LEG_STATUS_UNSPECIFIED:
		return "unspecified"
	default:
		return "unknown"
	}
}

func uint64OrEmpty(v uint64) string {
	if v == 0 {
		return ""
	}
	return fmt.Sprintf("%d", v)
}

// ParseMassQuoteAck decodes a MassQuoteAck.
func ParseMassQuoteAck(data []byte) (*MassQuoteAck, bool, error) {
	variant, payload := resolveRestPayload(data, "mass_quote_ack")
	if variant != "mass_quote_ack" {
		return nil, false, nil
	}
	var a sequencerpb.MassQuoteAck
	if err := proto.Unmarshal(payload, &a); err != nil {
		return nil, false, err
	}
	results := make([]MassQuoteLegResult, 0, len(a.Results))
	success := len(a.Results) > 0
	for _, r := range a.Results {
		status := massQuoteLegStatusString(r.Status)
		if status == "failed" {
			success = false
		}
		results = append(results, MassQuoteLegResult{
			LegIndex:         r.LegIndex,
			Status:           status,
			CancelledOrderID: uint64OrEmpty(r.CancelledOrderId),
			NewOrderID:       uint64OrEmpty(r.NewOrderId),
			ErrorCode:        r.ErrorCode,
			FillCount:        r.FillCount,
		})
	}
	return &MassQuoteAck{
		Success:    success && !nonZeroCode(a.ErrorCode),
		Sequence:   fmt.Sprintf("%d", a.Sequence),
		Results:    results,
		ErrorCode:  a.ErrorCode,
		RejectText: a.GetRejectText(),
	}, true, nil
}

func nonZeroCode(code *uint32) bool { return code != nil && *code != 0 }

// ParseBatchCancelAck decodes a BatchCancelAck.
func ParseBatchCancelAck(data []byte) (*BatchCancelAck, bool, error) {
	variant, payload := resolveRestPayload(data, "batch_cancel_ack")
	if variant != "batch_cancel_ack" {
		return nil, false, nil
	}
	var a sequencerpb.BatchCancelAck
	if err := proto.Unmarshal(payload, &a); err != nil {
		return nil, false, err
	}
	results := make([]BatchCancelLegResult, 0, len(a.Results))
	success := len(a.Results) > 0
	for _, r := range a.Results {
		if !r.Cancelled {
			success = false
		}
		results = append(results, BatchCancelLegResult{
			OrderID:   fmt.Sprintf("%d", r.OrderId),
			Cancelled: r.Cancelled,
			ErrorCode: r.ErrorCode,
		})
	}
	return &BatchCancelAck{
		Success:    success && !nonZeroCode(a.ErrorCode),
		Sequence:   fmt.Sprintf("%d", a.Sequence),
		Results:    results,
		ErrorCode:  a.ErrorCode,
		RejectText: a.GetRejectText(),
	}, true, nil
}

// ParseOpenOrdersSnapshot decodes an OpenOrdersSnapshot.
func ParseOpenOrdersSnapshot(data []byte) (*OpenOrdersSnapshot, error) {
	return unmarshalOpenOrdersSnapshot(data)
}

func unmarshalOpenOrdersSnapshot(payload []byte) (*OpenOrdersSnapshot, error) {
	var s sequencerpb.OpenOrdersSnapshot
	if err := proto.Unmarshal(payload, &s); err != nil {
		return nil, err
	}
	// A refused request is its code, not an empty book.
	if s.ErrorCode != nil {
		code := int32(*s.ErrorCode)
		return nil, MakeOrderErrorFromCode(&code, s.GetRejectText())
	}
	rows := make([]OpenOrderRow, 0, len(s.Rows))
	for _, r := range s.Rows {
		if r == nil {
			continue
		}
		rows = append(rows, openOrderRowFromProto(r))
	}
	return &OpenOrdersSnapshot{
		Rows:            rows,
		ServerTimestamp: s.ServerTimestamp,
		CorrelationID:   correlationIDHex(s.CorrelationId),
	}, nil
}

// ParseAccountSummaryUpdate maps a sequencer AccountSummaryUpdate proto to the
// public snapshot type. A missing summary stays nil.
func ParseAccountSummaryUpdate(msg *sequencerpb.AccountSummaryUpdate) *AccountSummaryUpdate {
	if msg == nil {
		return &AccountSummaryUpdate{}
	}
	out := &AccountSummaryUpdate{
		OwnerAccount:    accountBytesToString(msg.Account),
		ServerTimestamp: msg.ServerTimestamp,
		CorrelationID:   correlationIDHex(msg.CorrelationId),
		AsOfTx:          msg.AsOfTx,
	}
	if a := msg.Summary; a != nil {
		out.Summary = accountSummaryFromProto(a)
	}
	return out
}

func accountSummaryFromProto(a *sequencerpb.AccountSummary) *AccountSummary {
	return &AccountSummary{
		CashBalance:        a.CashBalance,
		UnrealizedPnl:      a.UnrealizedPnl,
		Equity:             a.Equity,
		PositionMargin:     a.PositionMargin,
		OrderMargin:        a.OrderMargin,
		InitialMargin:      a.InitialMargin,
		MaintenanceMargin:  a.MaintenanceMargin,
		Available:          a.Available,
		Withdrawable:       a.Withdrawable,
		PendingWithdrawals: a.PendingWithdrawals,
		RealizedPnl:        a.RealizedPnl,
	}
}

func jsonStringField(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// ParseCleartextAccountUpdate maps a plaintext WebSocket account_update.
// summary is an AccountSummary object or JSON null. Null means unknown:
// Summary is nil. The frame has no risk object and no balance update.
func ParseCleartextAccountUpdate(msg map[string]any) (*AccountSummaryUpdate, bool) {
	typ, _ := msg["type"].(string)
	if typ != "account_update" {
		return nil, false
	}
	ts := coerceUint64(msg["timestamp"])
	var summary *AccountSummary
	if raw, ok := msg["summary"]; ok && raw != nil {
		if m, ok := raw.(map[string]any); ok {
			summary = &AccountSummary{
				CashBalance:        jsonStringField(m, "cash_balance"),
				UnrealizedPnl:      jsonStringField(m, "unrealized_pnl"),
				Equity:             jsonStringField(m, "equity"),
				PositionMargin:     jsonStringField(m, "position_margin"),
				OrderMargin:        jsonStringField(m, "order_margin"),
				InitialMargin:      jsonStringField(m, "initial_margin"),
				MaintenanceMargin:  jsonStringField(m, "maintenance_margin"),
				Available:          jsonStringField(m, "available"),
				Withdrawable:       jsonStringField(m, "withdrawable"),
				PendingWithdrawals: jsonStringField(m, "pending_withdrawals"),
				RealizedPnl:        jsonStringField(m, "realized_pnl"),
			}
		}
	}
	return &AccountSummaryUpdate{
		ServerTimestamp: ts,
		Summary:         summary,
		AsOfTx:          coerceUint64(msg["as_of_tx"]),
	}, true
}

// ParsePositionsSnapshotFromNodeResponse decodes positions snapshot REST plaintext.
func ParsePositionsSnapshotFromNodeResponse(data []byte) (*PositionsSnapshot, error) {
	variant, payload := resolveRestPayload(data, "positions_snapshot")
	if variant != "positions_snapshot" {
		return nil, fmt.Errorf("expected positions_snapshot, got %s", variant)
	}
	var s sequencerpb.PositionsSnapshot
	if err := proto.Unmarshal(payload, &s); err != nil {
		return nil, err
	}
	return ParsePositionsSnapshot(&s), nil
}

// NodeResponseVariant is the parsed union of synchronous NodeResponse replies.
type NodeResponseVariant struct {
	Kind           string
	Ack            *NodeAck
	OpenOrders     *OpenOrdersSnapshot
	Positions      *PositionsSnapshot
	AccountSummary *AccountSummaryUpdate
	MassQuote      *MassQuoteAck
	BatchCancel    *BatchCancelAck
	BatchModify    *BatchModifyAck
	CountAck       *CountAck
}

// ParseNodeResponseVariant decodes REST snapshot/ack plaintext into a public variant.
func ParseNodeResponseVariant(data []byte, messageType ...string) (*NodeResponseVariant, error) {
	expected := ""
	if len(messageType) > 0 {
		expected = normalizeExpectedSnapshotVariant(messageType[0])
	}
	variant, payload := resolveRestPayload(data, expected)
	return decodeNodeResponseVariant(data, variant, payload)
}

func decodeNodeResponseVariant(data []byte, variant string, payload []byte) (*NodeResponseVariant, error) {
	switch variant {
	case "ack":
		var ack sequencerpb.AckMessage
		if err := proto.Unmarshal(payload, &ack); err != nil {
			return nil, err
		}
		return &NodeResponseVariant{Kind: "ack", Ack: nodeAckFromProto(&ack)}, nil
	case "open_orders_snapshot":
		snap, err := unmarshalOpenOrdersSnapshot(payload)
		if err != nil {
			return nil, err
		}
		return &NodeResponseVariant{Kind: "open_orders_snapshot", OpenOrders: snap}, nil
	case "positions_snapshot":
		var s sequencerpb.PositionsSnapshot
		if err := proto.Unmarshal(payload, &s); err != nil {
			return nil, err
		}
		return &NodeResponseVariant{
			Kind:      "positions_snapshot",
			Positions: ParsePositionsSnapshot(&s),
		}, nil
	case "account_update":
		var s sequencerpb.AccountSummaryUpdate
		if err := proto.Unmarshal(payload, &s); err != nil {
			return nil, err
		}
		return &NodeResponseVariant{
			Kind:           "account_update",
			AccountSummary: ParseAccountSummaryUpdate(&s),
		}, nil
	case "mass_quote_ack":
		ack, ok, err := ParseMassQuoteAck(data)
		if err != nil {
			return nil, err
		}
		if !ok {
			return &NodeResponseVariant{Kind: "mass_quote_ack"}, nil
		}
		return &NodeResponseVariant{Kind: "mass_quote_ack", MassQuote: ack}, nil
	case "batch_cancel_ack":
		ack, ok, err := ParseBatchCancelAck(data)
		if err != nil {
			return nil, err
		}
		if !ok {
			return &NodeResponseVariant{Kind: "batch_cancel_ack"}, nil
		}
		return &NodeResponseVariant{Kind: "batch_cancel_ack", BatchCancel: ack}, nil
	case "batch_modify_ack":
		ack, ok, err := ParseBatchModifyAck(data)
		if err != nil {
			return nil, err
		}
		if !ok {
			return &NodeResponseVariant{Kind: "batch_modify_ack"}, nil
		}
		return &NodeResponseVariant{Kind: "batch_modify_ack", BatchModify: ack}, nil
	case "cancel_all_ack":
		ack, ok, err := ParseCountAck(data, "cancel_all_ack")
		if err != nil {
			return nil, err
		}
		if !ok {
			return &NodeResponseVariant{Kind: "cancel_all_ack"}, nil
		}
		return &NodeResponseVariant{Kind: "cancel_all_ack", CountAck: ack}, nil
	case "close_all_ack":
		ack, ok, err := ParseCountAck(data, "close_all_ack")
		if err != nil {
			return nil, err
		}
		if !ok {
			return &NodeResponseVariant{Kind: "close_all_ack"}, nil
		}
		return &NodeResponseVariant{Kind: "close_all_ack", CountAck: ack}, nil
	case "reverse_ack":
		ack, ok, err := ParseCountAck(data, "reverse_ack")
		if err != nil {
			return nil, err
		}
		if !ok {
			return &NodeResponseVariant{Kind: "reverse_ack"}, nil
		}
		return &NodeResponseVariant{Kind: "reverse_ack", CountAck: ack}, nil
	default:
		return &NodeResponseVariant{Kind: variant}, nil
	}
}

func countAckFromCancelAll(ack *sequencerpb.CancelAllAck) *CountAck {
	orderIDs := make([]string, 0, len(ack.GetCancelledOrderIds()))
	for _, id := range ack.GetCancelledOrderIds() {
		orderIDs = append(orderIDs, fmt.Sprintf("%d", id))
	}
	out := &CountAck{
		Sequence: fmt.Sprintf("%d", ack.GetSequence()),
		Count:    ack.GetCancelled(),
		OrderIDs: orderIDs,
	}
	if ack.ErrorCode != nil {
		out.ErrorCode = ack.ErrorCode
	}
	if ack.RejectText != nil {
		out.RejectText = *ack.RejectText
	}
	return out
}

func countAckFromCloseAll(ack *sequencerpb.CloseAllAck) *CountAck {
	orderIDs := make([]string, 0, len(ack.GetCloseOrderIds()))
	for _, id := range ack.GetCloseOrderIds() {
		orderIDs = append(orderIDs, fmt.Sprintf("%d", id))
	}
	out := &CountAck{
		Sequence: fmt.Sprintf("%d", ack.GetSequence()),
		Count:    ack.GetClosed(),
		OrderIDs: orderIDs,
	}
	if ack.ErrorCode != nil {
		out.ErrorCode = ack.ErrorCode
	}
	if ack.RejectText != nil {
		out.RejectText = *ack.RejectText
	}
	return out
}

func countAckFromReverse(ack *sequencerpb.ReverseAck) *CountAck {
	orderIDs := make([]string, 0, len(ack.GetReverseOrderIds()))
	for _, id := range ack.GetReverseOrderIds() {
		orderIDs = append(orderIDs, fmt.Sprintf("%d", id))
	}
	out := &CountAck{
		Sequence: fmt.Sprintf("%d", ack.GetSequence()),
		Count:    ack.GetReversed(),
		OrderIDs: orderIDs,
	}
	if ack.ErrorCode != nil {
		out.ErrorCode = ack.ErrorCode
	}
	if ack.RejectText != nil {
		out.RejectText = *ack.RejectText
	}
	return out
}

// ParseCountAck decodes cancel_all_ack / close_all_ack / reverse_ack plaintext.
func ParseCountAck(data []byte, expected string) (*CountAck, bool, error) {
	variant, payload := resolveRestPayload(data, expected)
	if variant == "ack" {
		var ack sequencerpb.AckMessage
		if err := proto.Unmarshal(payload, &ack); err == nil {
			na := nodeAckFromProto(&ack)
			if !na.Success {
				return nil, false, fmt.Errorf("expected %s, got ack failure", expected)
			}
			return nil, false, nil
		}
	}
	ack, ok, err := decodeCountAckVariant(variant, payload)
	if (err != nil || !ok) && expected != "" && variant != expected {
		if retry, retryOk, retryErr := decodeCountAckVariant(expected, data); retryErr == nil && retryOk {
			return retry, retryOk, nil
		}
	}
	if err != nil {
		return nil, false, err
	}
	if !ok {
		if expected != "" {
			na, isAck, err := ParseNodeResponseAck(data)
			if err != nil {
				return nil, false, err
			}
			if isAck && !na.Success {
				return nil, false, fmt.Errorf("expected %s, got ack failure", expected)
			}
		}
		return nil, false, nil
	}
	return ack, ok, nil
}

func decodeCountAckVariant(variant string, payload []byte) (*CountAck, bool, error) {
	switch variant {
	case "cancel_all_ack":
		var ack sequencerpb.CancelAllAck
		if err := proto.Unmarshal(payload, &ack); err != nil {
			return nil, false, err
		}
		return countAckFromCancelAll(&ack), true, nil
	case "close_all_ack":
		var ack sequencerpb.CloseAllAck
		if err := proto.Unmarshal(payload, &ack); err != nil {
			return nil, false, err
		}
		return countAckFromCloseAll(&ack), true, nil
	case "reverse_ack":
		var ack sequencerpb.ReverseAck
		if err := proto.Unmarshal(payload, &ack); err != nil {
			return nil, false, err
		}
		return countAckFromReverse(&ack), true, nil
	default:
		return nil, false, nil
	}
}

func tpslAckFromProto(ack *sequencerpb.TpslAck) *TpslAck {
	out := &TpslAck{
		ParentOrderID: strconv.FormatUint(ack.ParentOrderId, 10),
	}
	if ack.TakeProfit != nil {
		out.TakeProfit = *ack.TakeProfit
	}
	if ack.StopLoss != nil {
		out.StopLoss = *ack.StopLoss
	}
	if ack.ErrorCode != nil {
		out.ErrorCode = ack.ErrorCode
	}
	if ack.RejectText != nil {
		out.RejectText = *ack.RejectText
	}
	return out
}

// ParseTpslAck decodes a tpsl_ack plaintext body.
func ParseTpslAck(data []byte) (*TpslAck, bool, error) {
	variant, payload := resolveRestPayload(data, "tpsl_ack")
	if variant != "tpsl_ack" {
		if variant != "" {
			na, isAck, err := ParseNodeResponseAck(data)
			if err != nil {
				return nil, false, err
			}
			if isAck && !na.Success {
				return nil, false, fmt.Errorf("expected tpsl_ack, got ack failure")
			}
		}
		return nil, false, nil
	}
	var ack sequencerpb.TpslAck
	if err := proto.Unmarshal(payload, &ack); err != nil {
		return nil, false, err
	}
	return tpslAckFromProto(&ack), true, nil
}

// ParseBatchModifyAck decodes a BatchModifyAck.
func ParseBatchModifyAck(data []byte) (*BatchModifyAck, bool, error) {
	variant, payload := resolveRestPayload(data, "batch_modify_ack")
	if variant != "batch_modify_ack" {
		return nil, false, nil
	}
	var a sequencerpb.BatchModifyAck
	if err := proto.Unmarshal(payload, &a); err != nil {
		return nil, false, err
	}
	results := make([]BatchModifyLegResult, 0, len(a.Results))
	success := len(a.Results) > 0
	for _, r := range a.Results {
		if !r.Modified {
			success = false
		}
		results = append(results, BatchModifyLegResult{
			OrderID:   fmt.Sprintf("%d", r.OrderId),
			Modified:  r.Modified,
			ErrorCode: r.ErrorCode,
		})
	}
	return &BatchModifyAck{
		Success:    success && !nonZeroCode(a.ErrorCode),
		Sequence:   fmt.Sprintf("%d", a.Sequence),
		Results:    results,
		ErrorCode:  a.ErrorCode,
		RejectText: a.GetRejectText(),
	}, true, nil
}

// ParseOrderUpdate decodes an OrderUpdateMessage into the public OrderUpdate.
func ParseOrderUpdate(data []byte) (*OrderUpdate, error) {
	var msg sequencerpb.OrderUpdateMessage
	if err := proto.Unmarshal(data, &msg); err != nil {
		return nil, err
	}

	// An unknown wire value stays empty; it is never guessed as BUY / NEW / OPEN.
	side, _ := sideEnumFromProto(int32(msg.Side))
	status, _ := orderStatusEnumFromProto(int32(msg.OrderStatus))
	updateType, _ := orderUpdateTypeEnumFromProto(int32(msg.MessageType))

	var cancelReason CancelReason
	if msg.CancelReason != nil {
		if cr, ok := cancelReasonEnumFromProto(int32(*msg.CancelReason)); ok {
			cancelReason = cr
		}
	}

	var rejectReason string
	if msg.RejectReasonCode != nil {
		rejectReason = fmt.Sprintf("%d", *msg.RejectReasonCode)
	}

	out := &OrderUpdate{
		OrderID:       fmt.Sprintf("%d", msg.OrderId),
		Account:       accountBytesToString(msg.Account),
		SymbolID:      int64(msg.SymbolId),
		Side:          side,
		Status:        status,
		UpdateType:    updateType,
		Price:         msg.Price,
		Quantity:      msg.Quantity,
		FilledQty:     msg.FilledQty,
		RemainingQty:  msg.RemainingQty,
		CumFill:       msg.CumFill,
		CancelReason:  cancelReason,
		RejectReason:  rejectReason,
		Msg:           msg.GetMsg(),
		ReduceOnly:    msg.ReduceOnly,
		PostOnly:      msg.PostOnly,
		CorrelationID: correlationIDHex(msg.CorrelationId),
		Timestamp:     msg.Timestamp,
		Leverage:      int32(msg.Leverage),
	}
	if msg.RealizedPnl != nil {
		out.RealizedPnl = *msg.RealizedPnl
	}
	if msg.AvgFillPrice != nil {
		out.AvgFillPrice = *msg.AvgFillPrice
	}
	if msg.TradingFee != nil {
		out.TradingFee = *msg.TradingFee
	}
	if msg.TriggeredOrderId != nil {
		out.TriggeredOrderID = strconv.FormatUint(*msg.TriggeredOrderId, 10)
	}
	return out, nil
}

func parsePositionsSnapshotSource(v commonpb.PositionsSnapshotSource) PositionsSnapshotSource {
	switch v {
	case commonpb.PositionsSnapshotSource_POSITIONS_SNAPSHOT_SOURCE_INITIAL:
		return PositionsSnapshotSourceInitial
	case commonpb.PositionsSnapshotSource_POSITIONS_SNAPSHOT_SOURCE_PERIODIC:
		return PositionsSnapshotSourcePeriodic
	case commonpb.PositionsSnapshotSource_POSITIONS_SNAPSHOT_SOURCE_EVENT:
		return PositionsSnapshotSourceEvent
	}
	return PositionsSnapshotSourceUnspecified
}

func parsePositionRow(row *sequencerpb.PositionRow) PositionRow {
	side, _ := sideEnumFromProto(int32(row.Side))
	out := PositionRow{
		SymbolID:   int64(row.SymbolId),
		Side:       side,
		Size:       row.Size,
		EntryPrice: row.EntryPrice,
		Leverage:   int32(row.Leverage),
	}
	if row.MarkPrice != nil {
		out.MarkPrice = *row.MarkPrice
	}
	if row.UnrealizedPnl != nil {
		out.UnrealizedPnl = *row.UnrealizedPnl
	}
	if row.Notional != nil {
		out.Notional = *row.Notional
	}
	if row.MarkPublishTimeSec != nil {
		out.MarkPublishTimeSec = *row.MarkPublishTimeSec
	}
	return out
}

// ParsePositionsSnapshot is exported because it consumes an already-decoded
// PositionsSnapshot proto. Callers that have raw bytes should use
// ParseSequencerToEdgeMessage(data, "positions_snapshot").
func ParsePositionsSnapshot(msg *sequencerpb.PositionsSnapshot) *PositionsSnapshot {
	rows := make([]PositionRow, len(msg.Rows))
	for i, r := range msg.Rows {
		rows[i] = parsePositionRow(r)
	}
	out := &PositionsSnapshot{
		Account:         accountBytesToString(msg.Account),
		Rows:            rows,
		ServerTimestamp: msg.ServerTimestamp,
		Source:          parsePositionsSnapshotSource(msg.Source),
	}
	if len(msg.CorrelationId) > 0 {
		out.CorrelationID = correlationIDHex(msg.CorrelationId)
	}
	return out
}

// ParseLeverageSettings converts a sequencer LeverageSettings proto into the
// public snapshot type.
func ParseLeverageSettings(msg *sequencerpb.LeverageSettings) *LeverageSettings {
	settings := make([]LeverageSetting, len(msg.Settings))
	for i, row := range msg.Settings {
		settings[i] = LeverageSetting{
			SymbolID: int64(row.SymbolId),
			Leverage: int32(row.Leverage),
		}
	}
	return &LeverageSettings{
		Account:         accountBytesToString(msg.Account),
		Settings:        settings,
		ServerTimestamp: msg.ServerTimestamp,
	}
}

// ParseSequencerToEdgeMessage is the umbrella push-frame parser. Decodes the
// bare inner sequencer protobuf selected by message_type (the ResponseHeader
// / encrypted_push envelope field). Unknown message types become
// *UnknownSequencerPush.
func ParseSequencerToEdgeMessage(data []byte, messageType string) (SequencerPush, error) {
	switch strings.ReplaceAll(messageType, "-", "_") {
	case "order_update":
		return ParseOrderUpdate(data)
	case "positions_snapshot":
		var s sequencerpb.PositionsSnapshot
		if err := proto.Unmarshal(data, &s); err != nil {
			return nil, err
		}
		return ParsePositionsSnapshot(&s), nil
	case "system_health":
		var h healthpb.HealthReport
		if err := proto.Unmarshal(data, &h); err != nil {
			return nil, err
		}
		return &SystemHealthUpdate{
			ComponentID:    h.ComponentId,
			State:          int32(h.State),
			Serving:        h.Serving,
			Cause:          h.Cause,
			UpdatedAtNanos: h.UpdatedAtNanos,
			Sequence:       h.Sequence,
			SchemaVersion:  h.SchemaVersion,
		}, nil
	case "balance_and_position":
		var bp sequencerpb.BalanceAndPosition
		if err := proto.Unmarshal(data, &bp); err != nil {
			return nil, err
		}
		out := &BalanceAndPositionPush{EventType: bp.EventType, ServerTimestamp: bp.ServerTimestamp}
		if b := bp.BalData; b != nil {
			out.Balance = &BalanceUpdate{
				Account:           accountBytesToString(b.Account),
				BalanceRaw:        b.BalanceRaw,
				Timestamp:         b.Timestamp,
				Balance:           b.Balance,
				SignedBalance8dp:  b.SignedBalance_8Dp,
				FreeCollateral8dp: b.FreeCollateral_8Dp,
			}
		}
		if bp.PosData != nil {
			out.Positions = ParsePositionsSnapshot(bp.PosData)
		}
		return out, nil
	case "leverage_settings":
		var ls sequencerpb.LeverageSettings
		if err := proto.Unmarshal(data, &ls); err != nil {
			return nil, err
		}
		return ParseLeverageSettings(&ls), nil
	case "account_update":
		var margin sequencerpb.AccountSummaryUpdate
		if err := proto.Unmarshal(data, &margin); err != nil {
			return nil, err
		}
		return ParseAccountSummaryUpdate(&margin), nil
	case "tpsl_update":
		var u sequencerpb.TpslUpdate
		if err := proto.Unmarshal(data, &u); err != nil {
			return nil, err
		}
		return parseTpslUpdate(&u), nil
	default:
		return &UnknownSequencerPush{OneofField: messageType}, nil
	}
}

var tpslLegNames = map[commonpb.TpslLeg]string{
	commonpb.TpslLeg_TPSL_LEG_TAKE_PROFIT: "TAKE_PROFIT",
	commonpb.TpslLeg_TPSL_LEG_STOP_LOSS:   "STOP_LOSS",
}

var tpslKindNames = map[commonpb.TpslKind]string{
	commonpb.TpslKind_TPSL_KIND_ORDER:    "ORDER",
	commonpb.TpslKind_TPSL_KIND_POSITION: "POSITION",
}

func parseTpslUpdate(u *sequencerpb.TpslUpdate) *TpslUpdate {
	side, _ := sideEnumFromProto(int32(u.PositionSide))
	out := &TpslUpdate{
		ParentOrderID: strconv.FormatUint(u.ParentOrderId, 10),
		Account:       accountBytesToString(u.Account),
		SymbolID:      int64(u.SymbolId),
		PositionSide:  side,
		TakeProfit:    u.GetTakeProfit(),
		StopLoss:      u.GetStopLoss(),
		Status:        tpslStatusName(u.Status),
		Kind:          tpslKindNames[u.Kind],
		Timestamp:     u.Timestamp,
	}
	if u.FiredLeg != nil {
		out.FiredLeg = tpslLegNames[u.GetFiredLeg()]
	}
	return out
}

// ParseFundingRateSnapshotJSON decodes public WS funding_rate_snapshot rows.
func ParseFundingRateSnapshotJSON(obj map[string]any) []*FundingRateUpdate {
	typ, _ := obj["type"].(string)
	if typ != "funding_rate_snapshot" {
		return nil
	}
	rows, _ := obj["rows"].([]any)
	out := make([]*FundingRateUpdate, 0, len(rows))
	for _, row := range rows {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		rate, _ := m["funding_rate"].(string)
		if rate == "" {
			continue
		}
		last, _ := m["last_funding_rate"].(string)
		out = append(out, &FundingRateUpdate{
			SymbolID:        fundingSnapshotSymbolID(m["symbol_id"]),
			FundingRate:     rate,
			LastFundingRate: last,
			Timestamp:       uint64(coerceUint64(m["timestamp"])),
		})
	}
	return out
}

func fundingSnapshotSymbolID(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	default:
		return 0
	}
}

package godark

import (
	"fmt"
	"strings"

	commonpb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/common/v1"
)

// String-typed enums match python / js / java; the underlying string is the
// stable wire value used in non-proto contexts (JSON acks, REST payloads).
// Each enum carries a *FromProto / *ToProto helper for the protobuf int paths.

type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

type OrderType string

const (
	OrderTypeMarket OrderType = "MARKET"
	OrderTypeLimit  OrderType = "LIMIT"
	OrderTypePeg    OrderType = "PEG"
)

type TimeInForce string

const (
	TimeInForceGTC TimeInForce = "GTC"
	TimeInForceIOC TimeInForce = "IOC"
	TimeInForceFOK TimeInForce = "FOK"
	TimeInForceGTD TimeInForce = "GTD"
)

type OrderStatus string

const (
	OrderStatusNew             OrderStatus = "NEW"
	OrderStatusPartiallyFilled OrderStatus = "PARTIALLY_FILLED"
	OrderStatusFilled          OrderStatus = "FILLED"
	OrderStatusCancelled       OrderStatus = "CANCELLED"
	OrderStatusRejected        OrderStatus = "REJECTED"
)

type OrderUpdateType string

const (
	OrderUpdateTypeOpen            OrderUpdateType = "OPEN"
	OrderUpdateTypeFilled          OrderUpdateType = "FILLED"
	OrderUpdateTypePartiallyFilled OrderUpdateType = "PARTIALLY_FILLED"
	OrderUpdateTypeCancelled       OrderUpdateType = "CANCELLED"
	OrderUpdateTypeRejected        OrderUpdateType = "REJECTED"
	OrderUpdateTypeModified        OrderUpdateType = "MODIFIED"
	OrderUpdateTypeCancelRejected  OrderUpdateType = "CANCEL_REJECTED"
	OrderUpdateTypeModifyRejected  OrderUpdateType = "MODIFY_REJECTED"
	// OrderUpdateTypeAck: the sequencer recorded the order; validation is
	// pending and it is not on the book. It does not confirm a place.
	OrderUpdateTypeAck OrderUpdateType = "ACK"
)

type CancelReason string

const (
	CancelReasonUserRequested      CancelReason = "USER_REQUESTED"
	CancelReasonIOCRemainder       CancelReason = "IOC_REMAINDER"
	CancelReasonFOKNotFilled       CancelReason = "FOK_NOT_FILLED"
	CancelReasonExpired            CancelReason = "EXPIRED"
	CancelReasonSystem             CancelReason = "SYSTEM"
	CancelReasonADL                CancelReason = "ADL"
	CancelReasonLiquidatedCanceled CancelReason = "LIQUIDATED_CANCELED"
	CancelReasonMarginCanceled     CancelReason = "MARGIN_CANCELED"
	CancelReasonReduceOnly         CancelReason = "REDUCE_ONLY"
	CancelReasonStpExpireTaker     CancelReason = "STP_EXPIRE_TAKER"
	CancelReasonStpCancelResting   CancelReason = "STP_CANCEL_RESTING"
	CancelReasonMinFillRemainder   CancelReason = "MIN_FILL_REMAINDER"
)

type PositionsSnapshotSource string

const (
	PositionsSnapshotSourceUnspecified PositionsSnapshotSource = "UNSPECIFIED"
	PositionsSnapshotSourceInitial     PositionsSnapshotSource = "INITIAL"
	PositionsSnapshotSourcePeriodic    PositionsSnapshotSource = "PERIODIC"
	PositionsSnapshotSourceEvent       PositionsSnapshotSource = "EVENT"
)

type StpMode string

const (
	StpModeUnspecified     StpMode = "UNSPECIFIED"
	StpModeCancelResting   StpMode = "CANCEL_RESTING"
	StpModeCancelAggressor StpMode = "CANCEL_AGGRESSOR"
	StpModeCancelBoth      StpMode = "CANCEL_BOTH"
)

// Proto int <-> enum tables. The ints come from the generated proto enums,
// so a renumbered proto changes them on regeneration.
//
// Helpers that return a zero value + ok flag follow the Go "comma ok" idiom;
// the proto bridge in proto.go is responsible for deciding how to react to
// an unknown wire value (typically: emit an UnknownSequencerPush instead of
// crashing).

// protoValue returns the generated value of prefix+name and panics at init
// when the proto has no such value.
func protoValue(values map[string]int32, prefix, name string) int32 {
	v, ok := values[prefix+strings.ToUpper(name)]
	if !ok {
		panic("godark: proto has no enum value " + prefix + strings.ToUpper(name))
	}
	return v
}

func toProto[T ~string](values map[string]int32, prefix string, names ...T) map[T]int32 {
	out := make(map[T]int32, len(names))
	for _, n := range names {
		out[n] = protoValue(values, prefix, string(n))
	}
	return out
}

func invert[T comparable](m map[T]int32) map[int32]T {
	out := make(map[int32]T, len(m))
	for k, v := range m {
		out[v] = k
	}
	return out
}

var stpModeToProto = toProto(commonpb.StpMode_value, "STP_MODE_",
	StpModeUnspecified, StpModeCancelResting, StpModeCancelAggressor, StpModeCancelBoth)

var sideToProto = toProto(commonpb.Side_value, "SIDE_", SideBuy, SideSell)

var sideFromProto = invert(sideToProto)

var orderTypeToProto = toProto(commonpb.OrderType_value, "ORDER_TYPE_",
	OrderTypeMarket, OrderTypeLimit, OrderTypePeg)

var orderTypeFromProto = invert(orderTypeToProto)

var timeInForceToProto = toProto(commonpb.TimeInForce_value, "TIME_IN_FORCE_",
	TimeInForceGTC, TimeInForceIOC, TimeInForceFOK, TimeInForceGTD)

var timeInForceFromProto = invert(timeInForceToProto)

var orderStatusFromProto = invert(toProto(commonpb.OrderStatus_value, "ORDER_STATUS_",
	OrderStatusNew, OrderStatusPartiallyFilled, OrderStatusFilled, OrderStatusCancelled,
	OrderStatusRejected))

var orderUpdateTypeFromProto = invert(toProto(commonpb.OrderUpdateType_value, "ORDER_UPDATE_TYPE_",
	OrderUpdateTypeOpen, OrderUpdateTypeFilled, OrderUpdateTypePartiallyFilled,
	OrderUpdateTypeCancelled, OrderUpdateTypeRejected, OrderUpdateTypeModified,
	OrderUpdateTypeCancelRejected, OrderUpdateTypeModifyRejected, OrderUpdateTypeAck))

var cancelReasonFromProto = invert(toProto(commonpb.CancelReason_value, "CANCEL_REASON_",
	CancelReasonUserRequested, CancelReasonIOCRemainder, CancelReasonFOKNotFilled,
	CancelReasonExpired, CancelReasonSystem, CancelReasonADL, CancelReasonLiquidatedCanceled,
	CancelReasonMarginCanceled, CancelReasonReduceOnly, CancelReasonStpExpireTaker,
	CancelReasonStpCancelResting, CancelReasonMinFillRemainder))

// Request / response message-type ints used in the request and response headers.
var requestTypeToProto = toProto(commonpb.RequestType_value, "REQUEST_TYPE_",
	"place", "cancel", "modify", "subscribe", "get_open_orders", "update_leverage",
	"adjust_margin", "mass_quote", "batch_cancel", "batch_modify", "cancel_tpsl",
	"amend_tpsl", "get_positions", "get_account", "cancel_all", "close_all", "reverse",
	"get_order", "set_referrer")

// Partition is where core routes a request type (RequestType::partition).
type Partition int

const (
	// PartitionBook is one market's book; the header names the market.
	PartitionBook Partition = iota
	// PartitionAccount is the account lane; the header names no market.
	PartitionAccount
	// PartitionBookOrAccount is one market's book, or the account lane for every market.
	PartitionBookOrAccount
)

var requestPartition = map[string]Partition{
	"place":           PartitionBook,
	"cancel":          PartitionBook,
	"modify":          PartitionBook,
	"update_leverage": PartitionBook,
	"adjust_margin":   PartitionBook,
	"mass_quote":      PartitionBook,
	"batch_cancel":    PartitionBook,
	"batch_modify":    PartitionBook,
	"cancel_tpsl":     PartitionBook,
	"amend_tpsl":      PartitionBook,
	"reverse":         PartitionBook,
	"cancel_all":      PartitionBookOrAccount,
	"close_all":       PartitionBookOrAccount,
	"subscribe":       PartitionAccount,
	"get_open_orders": PartitionAccount,
	"get_positions":   PartitionAccount,
	"get_account":     PartitionAccount,
	"get_order":       PartitionAccount,
	"set_referrer":    PartitionAccount,
}

// HeaderSymbolFor returns the header symbol_id for requestType: the market
// for a book request, nil for the account lane. Core refuses a header whose
// key does not fit the request type, so a mismatch is an error here.
func HeaderSymbolFor(requestType string, symbolID *uint64) (*uint64, error) {
	partition, ok := requestPartition[requestType]
	if !ok {
		return nil, fmt.Errorf("unknown request type: %q", requestType)
	}
	if symbolID != nil && *symbolID == 0 {
		return nil, fmt.Errorf("%s: symbol id must be positive", requestType)
	}
	switch {
	case partition == PartitionBook && symbolID == nil:
		return nil, fmt.Errorf("%s goes to one market's book and must name it", requestType)
	case partition == PartitionAccount && symbolID != nil:
		return nil, fmt.Errorf("%s goes to the account lane and names no market", requestType)
	}
	return symbolID, nil
}

var responseMessageTypeToProto = func() map[string]int32 {
	out := toProto(commonpb.ResponseMessageType_value, "RESPONSE_MESSAGE_TYPE_",
		"order_update", "ack", "open_orders_snapshot", "positions_snapshot", "mass_quote_ack",
		"batch_cancel_ack", "batch_modify_ack", "tpsl_update", "leverage_settings",
		"cancel_all_ack", "close_all_ack", "reverse_ack", "tpsl_ack", "get_order")
	out["account_update"] = int32(commonpb.ResponseMessageType_RESPONSE_MESSAGE_TYPE_ACCOUNT_SUMMARY_UPDATE)
	return out
}()

// SideFromProto / OrderTypeFromProto / ... are exported because the proto
// bridge in proto.go (a sibling package member) lives in the same package
// already - the public surface point is the enum constants and the wire-
// agnostic types in types.go. Helpers below are unexported but adjacent
// callers in this package can use them.

func sideEnumFromProto(v int32) (Side, bool)           { s, ok := sideFromProto[v]; return s, ok }
func orderTypeEnumFromProto(v int32) (OrderType, bool) { s, ok := orderTypeFromProto[v]; return s, ok }
func timeInForceEnumFromProto(v int32) (TimeInForce, bool) {
	s, ok := timeInForceFromProto[v]
	return s, ok
}
func orderStatusEnumFromProto(v int32) (OrderStatus, bool) {
	s, ok := orderStatusFromProto[v]
	return s, ok
}
func orderUpdateTypeEnumFromProto(v int32) (OrderUpdateType, bool) {
	s, ok := orderUpdateTypeFromProto[v]
	return s, ok
}
func cancelReasonEnumFromProto(v int32) (CancelReason, bool) {
	s, ok := cancelReasonFromProto[v]
	return s, ok
}

package godark

import "fmt"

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
	OrderTypeMarket     OrderType = "MARKET"
	OrderTypeLimit      OrderType = "LIMIT"
	OrderTypePeg        OrderType = "PEG"
	OrderTypeStopMarket OrderType = "STOP_MARKET"
	OrderTypeStopLimit  OrderType = "STOP_LIMIT"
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
	OrderStatusTriggered       OrderStatus = "TRIGGERED"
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

type PositionUpdateType string

const (
	PositionUpdateTypeSnapshot       PositionUpdateType = "SNAPSHOT"
	PositionUpdateTypeOpen           PositionUpdateType = "OPEN"
	PositionUpdateTypeIncrease       PositionUpdateType = "INCREASE"
	PositionUpdateTypeDecrease       PositionUpdateType = "DECREASE"
	PositionUpdateTypeClose          PositionUpdateType = "CLOSE"
	PositionUpdateTypeFundingApplied PositionUpdateType = "FUNDING_APPLIED"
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

var stpModeToProto = map[StpMode]int32{
	StpModeUnspecified:     0,
	StpModeCancelResting:   1,
	StpModeCancelAggressor: 2,
	StpModeCancelBoth:      3,
}

// Proto int <-> enum tables.
// The wire codes match python's mapping (which is the canonical reference).
//
// Helpers that return a zero value + ok flag follow the Go "comma ok" idiom;
// the proto bridge in proto.go is responsible for deciding how to react to
// an unknown wire value (typically: emit an UnknownSequencerPush instead of
// crashing).

var sideFromProto = map[int32]Side{
	1: SideBuy,
	2: SideSell,
}

var sideToProto = map[Side]int32{
	SideBuy:  1,
	SideSell: 2,
}

var orderTypeFromProto = map[int32]OrderType{
	1: OrderTypeMarket,
	2: OrderTypeLimit,
	3: OrderTypePeg,
	4: OrderTypeStopMarket,
	5: OrderTypeStopLimit,
}

var orderTypeToProto = map[OrderType]int32{
	OrderTypeMarket:     1,
	OrderTypeLimit:      2,
	OrderTypePeg:        3,
	OrderTypeStopMarket: 4,
	OrderTypeStopLimit:  5,
}

var timeInForceFromProto = map[int32]TimeInForce{
	1: TimeInForceGTC,
	2: TimeInForceIOC,
	3: TimeInForceFOK,
	4: TimeInForceGTD,
}

var timeInForceToProto = map[TimeInForce]int32{
	TimeInForceGTC: 1,
	TimeInForceIOC: 2,
	TimeInForceFOK: 3,
	TimeInForceGTD: 4,
}

var orderStatusFromProto = map[int32]OrderStatus{
	1: OrderStatusNew,
	2: OrderStatusPartiallyFilled,
	3: OrderStatusFilled,
	4: OrderStatusCancelled,
	5: OrderStatusRejected,
	6: OrderStatusTriggered,
}

var orderUpdateTypeFromProto = map[int32]OrderUpdateType{
	1: OrderUpdateTypeOpen,
	2: OrderUpdateTypeFilled,
	3: OrderUpdateTypePartiallyFilled,
	4: OrderUpdateTypeCancelled,
	5: OrderUpdateTypeRejected,
	6: OrderUpdateTypeModified,
	7: OrderUpdateTypeCancelRejected,
	8: OrderUpdateTypeModifyRejected,
	9: OrderUpdateTypeAck,
}

var positionUpdateTypeFromProto = map[int32]PositionUpdateType{
	1: PositionUpdateTypeSnapshot,
	2: PositionUpdateTypeOpen,
	3: PositionUpdateTypeIncrease,
	4: PositionUpdateTypeDecrease,
	5: PositionUpdateTypeClose,
	6: PositionUpdateTypeFundingApplied,
}

var cancelReasonFromProto = map[int32]CancelReason{
	1:  CancelReasonUserRequested,
	2:  CancelReasonIOCRemainder,
	3:  CancelReasonFOKNotFilled,
	4:  CancelReasonExpired,
	5:  CancelReasonSystem,
	6:  CancelReasonADL,
	7:  CancelReasonLiquidatedCanceled,
	8:  CancelReasonMarginCanceled,
	9:  CancelReasonReduceOnly,
	10: CancelReasonStpExpireTaker,
	11: CancelReasonStpCancelResting,
	12: CancelReasonMinFillRemainder,
}

// Request / response message-type ints used by the docs-wire envelope.
var requestTypeToProto = map[string]int32{
	"place":              1,
	"cancel":             2,
	"modify":             3,
	"subscribe":          4,
	"get_open_orders":    5,
	"update_leverage":    6,
	"adjust_margin":      7,
	"mass_quote":         8,
	"batch_cancel":       9,
	"batch_modify":       10,
	"cancel_tpsl":        11,
	"amend_tpsl":         12,
	"update_margin_mode": 13,
	"get_positions":      14,
	"get_account":        15,
	"cancel_all":         16,
	"close_all":          17,
	"reverse":            18,
	"get_order":          19,
	"set_referrer":       20,
}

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
	"place":              PartitionBook,
	"cancel":             PartitionBook,
	"modify":             PartitionBook,
	"update_leverage":    PartitionBook,
	"adjust_margin":      PartitionBook,
	"mass_quote":         PartitionBook,
	"batch_cancel":       PartitionBook,
	"batch_modify":       PartitionBook,
	"cancel_tpsl":        PartitionBook,
	"amend_tpsl":         PartitionBook,
	"update_margin_mode": PartitionBook,
	"reverse":            PartitionBook,
	"cancel_all":         PartitionBookOrAccount,
	"close_all":          PartitionBookOrAccount,
	"subscribe":          PartitionAccount,
	"get_open_orders":    PartitionAccount,
	"get_positions":      PartitionAccount,
	"get_account":        PartitionAccount,
	"get_order":          PartitionAccount,
	"set_referrer":       PartitionAccount,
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

var responseMessageTypeToProto = map[string]int32{
	"order_update":          1,
	"system_health":         2,
	"ack":                   3,
	"open_orders_snapshot":  4,
	"positions_snapshot":    5,
	"balance_and_position":  6,
	"account_margin_update": 7,
	"account_update":        7, // devnet alias
	"mass_quote_ack":        8,
	"batch_cancel_ack":      9,
	"batch_modify_ack":      10,
	"tpsl_update":           11,
	"leverage_settings":     12,
	"cancel_all_ack":        13,
	"close_all_ack":         14,
	"reverse_ack":           15,
	"tpsl_ack":              16,
	"get_order":             17,
}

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
func positionUpdateTypeEnumFromProto(v int32) (PositionUpdateType, bool) {
	s, ok := positionUpdateTypeFromProto[v]
	return s, ok
}
func cancelReasonEnumFromProto(v int32) (CancelReason, bool) {
	s, ok := cancelReasonFromProto[v]
	return s, ok
}

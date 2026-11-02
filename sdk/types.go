package godark

// Public types returned from the client. Fields that hold money / size /
// price values are stringly-typed decimals so callers don't lose precision
// to float64. Convert with math/big or shopspring/decimal as needed.

// LeverageSetting is one row in a leverage-settings snapshot.
type LeverageSetting struct {
	SymbolID int64
	Leverage int32
}

// LeverageSettings is the per-user leverage snapshot pushed over the
// encrypted WS as `leverage_settings`.
type LeverageSettings struct {
	Account         string
	Settings        []LeverageSetting
	ServerTimestamp uint64
}

// PlaceOrderOptions carries optional place-order flags mirrored from
// gdx-web / sequencer PlaceOrderInput.
type PlaceOrderOptions struct {
	ReduceOnly bool
	PostOnly   bool
	StpMode    StpMode
	// ClientOrderID is sealed inside PlaceOrderInput. PlaceOrder copies
	// PlaceOrderRequest.ClientOrderID here before building the body.
	ClientOrderID string
	// PegOffsetBps is signed bps vs Pyth mark for PEG orders.
	PegOffsetBps *int32
	// TriggerPrice is the mark trigger for STOP_MARKET / STOP_LIMIT orders.
	TriggerPrice *string
	// TakeProfitPrice attaches TP at placement (optional; may also use AmendTpsl).
	TakeProfitPrice *string
	// StopLossPrice attaches SL at placement (optional; may also use AmendTpsl).
	StopLossPrice *string
	// SlippageBps is max walk vs mark for market / stop-market. Nil → venue max.
	SlippageBps *uint32
	// QuoteNotional sizes the order in quote currency. Set exactly one of
	// PlaceOrderRequest.Quantity or QuoteNotional.
	QuoteNotional *string
}

// CountAck is the ack for account-wide cancel_all / close_all or per-symbol reverse.
type CountAck struct {
	Sequence   string
	Count      uint32
	OrderIDs   []string
	ErrorCode  *uint32
	RejectText string
}

// OrderAck is the response to a Place / Cancel / Modify command.
type OrderAck struct {
	OrderID  string
	Success  bool
	Sequence string
	// ErrorCode is set on failure (Success == false); the symbolic name of
	// the canonical reject reason (e.g. "PRICE_DEVIATION_TOO_LARGE").
	ErrorCode string
	// Error is the human-readable failure message; empty on success.
	Error string
}

// MassQuoteLegInput is one cancel-replace leg of a mass quote.
type MassQuoteLegInput struct {
	Side     Side
	Price    string
	Quantity string
	// CancelOrderID is the resting order to cancel-replace; nil/0 = pure place.
	CancelOrderID *uint64
	// TimeInForce defaults to GTC when empty.
	TimeInForce TimeInForce
	// ExpiryTime (ns) is required when TimeInForce == GTD.
	ExpiryTime *uint64
}

// BatchModifyLegInput is one amend leg of a batch modify. At least one of
// NewPrice / NewQuantity must be set.
type BatchModifyLegInput struct {
	OrderID     uint64
	NewPrice    *string
	NewQuantity *string
}

// MassQuoteLegResult is the outcome of one cancel-replace leg in a mass quote.
type MassQuoteLegResult struct {
	LegIndex uint32
	// Status is "open" | "filled" | "failed" | "unspecified" | "unknown".
	Status string
	// CancelledOrderID is empty when there was no cancel target / cancel failed.
	CancelledOrderID string
	// NewOrderID is empty when the replacement failed.
	NewOrderID string
	// ErrorCode is set (non-nil) when the leg failed.
	ErrorCode *uint32
	// FillCount is the number of taker fills this leg produced in relaxed
	// (post-only=false) mode. 0 for a pure rest or a post-only leg.
	FillCount uint32
}

// MassQuoteAck is the batch-level result of a mass quote: one entry per leg.
// ErrorCode and RejectText are set when the sequencer rejects the whole
// request; MassQuote then returns an OrderError.
type MassQuoteAck struct {
	Success    bool
	Sequence   string
	Results    []MassQuoteLegResult
	ErrorCode  *uint32
	RejectText string
}

// BatchCancelLegResult is the outcome of cancelling one order id in a batch.
type BatchCancelLegResult struct {
	OrderID   string
	Cancelled bool
	ErrorCode *uint32
}

// BatchCancelAck is the batch-level result of a batch cancel.
// ErrorCode and RejectText are set when the sequencer rejects the whole
// request; BatchCancel then returns an OrderError.
type BatchCancelAck struct {
	Success    bool
	Sequence   string
	Results    []BatchCancelLegResult
	ErrorCode  *uint32
	RejectText string
}

// BatchModifyLegResult is the outcome of amending one resting order in a batch.
type BatchModifyLegResult struct {
	OrderID   string
	Modified  bool
	ErrorCode *uint32
}

// BatchModifyAck is the batch-level result of a batch modify.
// ErrorCode and RejectText are set when the sequencer rejects the whole
// request before any leg is amended.
type BatchModifyAck struct {
	Success    bool
	Sequence   string
	Results    []BatchModifyLegResult
	ErrorCode  *uint32
	RejectText string
}

// TpslAck is the RPC reply for amend / cancel TP-SL (live feed remains TpslUpdate).
type TpslAck struct {
	ParentOrderID string
	TakeProfit    string
	StopLoss      string
	ErrorCode     *uint32
	RejectText    string
}

// OrderUpdate is a push frame describing a single order lifecycle event.
type OrderUpdate struct {
	OrderID       string
	Account       string
	SymbolID      int64
	Side          Side
	Status        OrderStatus
	UpdateType    OrderUpdateType
	Price         string
	Quantity      string
	FilledQty     string
	RemainingQty  string
	CumFill       string
	CancelReason  CancelReason
	RejectReason  string
	Msg           string
	ReduceOnly    bool
	PostOnly      bool
	CorrelationID string
	Timestamp     uint64
	// Leverage is the client-selected leverage at order-placement time (1 = 1x).
	Leverage int32
	// RealizedPnl is an exact decimal string set on closing / terminal fills.
	// Empty when the proto field is absent.
	RealizedPnl string
	// AvgFillPrice is the cumulative execution VWAP as an exact decimal string.
	// Empty when the proto field is absent. It is not the submitted limit in Price.
	AvgFillPrice string
	// TradingFee is an exact decimal string, including a leading minus for maker
	// rebates. Empty when the proto field is absent.
	TradingFee string
	// TriggeredOrderID is the venue id of the spawned child when a stop
	// parent becomes TRIGGERED. Empty when absent.
	TriggeredOrderID string
	// TakeProfit, StopLoss and TriggerPrice are decimal strings; empty when absent.
	TakeProfit   string
	StopLoss     string
	TriggerPrice string
	// PegOffsetBps is set for PEG orders.
	PegOffsetBps *int32
}

// TpslUpdate is a TP/SL lifecycle push (tpsl_update) on the orders channel.
// Status is PENDING, ACTIVE, TRIGGERED or CANCELLED. FiredLeg names the leg
// (TAKE_PROFIT or STOP_LOSS) that caused a TRIGGERED close. Kind is ORDER
// (parent fill quantity) or POSITION (live size). Unknown wire values are empty.
type TpslUpdate struct {
	ParentOrderID string
	Account       string
	SymbolID      int64
	PositionSide  Side
	TakeProfit    string
	StopLoss      string
	Status        string
	FiredLeg      string
	Kind          string
	Timestamp     uint64
}

// AccountSummary is the sequencer account totals (decimal strings).
// A nil summary on a push means the edge did not send one.
type AccountSummary struct {
	CashBalance        string
	UnrealizedPnl      string
	Equity             string
	PositionMargin     string
	OrderMargin        string
	InitialMargin      string
	MaintenanceMargin  string
	Available          string
	Withdrawable       string
	PendingWithdrawals string
	RealizedPnl        string
}

// AccountSummaryUpdate is an encrypted account summary (REST snapshot or WS push).
type AccountSummaryUpdate struct {
	OwnerAccount    string
	ServerTimestamp uint64
	Summary         *AccountSummary
	CorrelationID   string
	AsOfTx          uint64
}

// OrderRow is the private order returned by Get Order. Working, parked,
// and retained terminal orders share this shape. Status comes from the
// decrypted sequencer row.
type OrderRow struct {
	OrderID           string
	SymbolID          int64
	Side              Side
	OrderType         OrderType
	Price             string
	Quantity          string
	FilledQty         string
	RemainingQty      string
	Status            OrderStatus
	TimeInForce       TimeInForce
	Leverage          int32
	Timestamp         uint64
	CorrelationID     string
	ExpiryTime        *uint64
	ReduceOnly        bool
	PostOnly          bool
	TakeProfit        string
	StopLoss          string
	TpslStatus        string
	CloseReason       string
	PegOffsetBps      *int32
	TriggerPrice      string
	AvgFillPrice      string
	CancelReason      CancelReason
	RejectReasonCode  *uint32
	RealizedPnl       string
	TradingFee        string
	TerminalTimestamp *uint64
	ClientOrderID     string
	// TriggeredOrderID is the venue id of the child order on a TRIGGERED
	// stop parent. Empty when absent.
	TriggeredOrderID string
}

// OpenOrderRow is one resting order within an OpenOrdersSnapshot.
type OpenOrderRow struct {
	OrderID      string
	SymbolID     int64
	Leverage     int32
	Price        string
	Quantity     string
	RemainingQty string
	FilledQty    string
	// Side, Status, OrderType and TimeInForce are empty when the wire value is unknown.
	Side          Side
	Status        OrderStatus
	OrderType     OrderType
	TimeInForce   TimeInForce
	Timestamp     uint64
	CorrelationID string
	ExpiryTime    *uint64
	ReduceOnly    bool
	PostOnly      bool
	TakeProfit    string
	StopLoss      string
	TpslStatus    string
	CloseReason   string
	PegOffsetBps  *int32
	TriggerPrice  string
}

// OpenOrdersSnapshot is the authoritative view of all open orders for the
// authenticated user, returned in response to GetOpenOrders.
type OpenOrdersSnapshot struct {
	Rows            []OpenOrderRow
	ServerTimestamp uint64
	CorrelationID   string
}

// PositionRow is one row within a PositionsSnapshot.
type PositionRow struct {
	SymbolID           int64
	Side               Side
	Size               string
	EntryPrice         string
	Leverage           int32
	MarkPrice          string
	UnrealizedPnl      string
	Notional           string
	MarkPublishTimeSec uint64
	// TakeProfit and StopLoss are the position's active TP/SL; empty when absent.
	TakeProfit string
	StopLoss   string
}

// PositionsSnapshot is the periodic / event-triggered authoritative view of
// all open positions for the authenticated user.
type PositionsSnapshot struct {
	Account         string
	Rows            []PositionRow
	ServerTimestamp uint64
	Source          PositionsSnapshotSource
	// CorrelationID echoes the SubscribePositions request id where present
	// (32 lowercase hex digits of the u128; empty when absent).
	CorrelationID string
	// AsOfTx is the L2 transaction count when the snapshot was built; equal to
	// AccountSummaryUpdate.AsOfTx means the same state.
	AsOfTx uint64
}

// SystemHealthUpdate is a unified component health report.
type SystemHealthUpdate struct {
	ComponentID    string
	State          int32
	Serving        bool
	Cause          string
	UpdatedAtNanos uint64
	Sequence       uint64
	SchemaVersion  uint32
}

// BalanceUpdate is the user's collateral balance from a balance_and_position push.
type BalanceUpdate struct {
	Account           string
	BalanceRaw        uint64
	Timestamp         uint64
	Balance           string
	SignedBalance8dp  int64
	FreeCollateral8dp uint64
}

// FundingRateUpdate is one per-symbol funding tick from the public funding_rate channel.
type FundingRateUpdate struct {
	SymbolID        int64
	FundingRate     string
	Timestamp       uint64
	LastFundingRate string
}

// BalanceAndPositionPush is the atomic fill / settlement / liquidation push:
// the new balance and the full positions snapshot.
type BalanceAndPositionPush struct {
	// EventType is why it was sent: "filled", "settlement" or "liquidation".
	EventType       string
	ServerTimestamp uint64
	Balance         *BalanceUpdate
	Positions       *PositionsSnapshot
}

// UnknownSequencerPush is emitted by the proto bridge when the sequencer
// sends an inner message variant this SDK revision doesn't yet map. Callers
// can use this to detect new wire features without crashing.
type UnknownSequencerPush struct {
	// OneofField is the protobuf field name of the unknown variant, e.g.
	// "new_message_type_5", to help with debugging.
	OneofField string
}

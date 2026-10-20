package godark

// Public types returned from the client. Fields that hold money / size /
// price values are stringly-typed decimals so callers don't lose precision
// to float64. Convert with math/big or shopspring/decimal as needed.

// LeverageSetting is one row in a leverage-settings snapshot.
type LeverageSetting struct {
	SymbolID int64
	Leverage int32
}

// LeverageSettings is the per-user leverage snapshot returned by
// GodarkRestClient.GetLeverage via `GET /api/v1/leverage` and pushed over
// the encrypted WS as `leverage_settings`. REST responses leave UserUUID
// empty and ServerTimestamp at zero.
type LeverageSettings struct {
	Account         string
	UserUUID        string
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
	CorrelationID uint64
	ParentOrderID string
	TakeProfit    string
	StopLoss      string
	Status        string
	Kind          string
	ErrorCode     *uint32
	RejectText    string
}

// OrderUpdate is a push frame describing a single order lifecycle event.
type OrderUpdate struct {
	OrderID       string
	Account       string
	UserUUID      string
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
	CorrelationID uint64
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
}

// PositionUpdate is a push frame describing a single position delta (fill,
// open, close, funding settlement).
type PositionUpdate struct {
	UserUUID      string
	SymbolID      int64
	Side          Side
	UpdateType    PositionUpdateType
	Size          string
	EntryPrice    string
	PreviousSize  string
	FillPrice     string
	FillQty       string
	CorrelationID uint64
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
	UserUUID        string
	ServerTimestamp uint64
	Summary         *AccountSummary
	CorrelationID   uint64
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
	CorrelationID     uint64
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
}

// OpenOrdersSnapshot is the authoritative view of all open orders for the
// authenticated user, returned in response to GetOpenOrders.
type OpenOrdersSnapshot struct {
	Rows            []OpenOrderRow
	ServerTimestamp uint64
	CorrelationID   uint64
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
}

// PositionsSnapshot is the periodic / event-triggered authoritative view of
// all open positions for the authenticated user.
type PositionsSnapshot struct {
	Account         string
	UserUUID        string
	Rows            []PositionRow
	ServerTimestamp uint64
	Source          PositionsSnapshotSource
	// CorrelationID echoes the SubscribePositions request id where present.
	CorrelationID uint64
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

// BalanceUpdate is a push frame describing the user's collateral balance.
type BalanceUpdate struct {
	Account           string
	UserUUID          string
	BalanceRaw        uint64
	Timestamp         uint64
	Balance           string
	SignedBalance8dp  int64
	FreeCollateral8dp uint64
}

// Balance is the REST snapshot returned by
// GodarkRestClient.GetBalance(ctx, owner). It reports the on-chain
// USDT balance breakdown across the user's wallet, in-flight shield
// deposits, and the sequencer-tracked shielded trading balance.
//
// All `*Raw` fields are u64 amounts in the asset's smallest denomination
// (USDT decimals; today this is 1e6 = 1 USDT). Numeric ordering on the
// wire is decimal-encoded as strings (because u64 doesn't roundtrip
// JSON safely); the SDK parses them back to uint64 here.
//
//	WalletUSDTRaw      - SPL USDT sitting in the user's owner-controlled
//	                     ATA (the on-chain wallet); funds that can be
//	                     shielded.
//	PendingDepositsRaw - shield deposits the user has signed but the
//	                     sequencer has not yet credited (e.g. inflight
//	                     Solana txs).
//	ShieldedBalanceRaw - the user's shielded balance held inside the
//	                     pool, as tracked by the sequencer. This is the
//	                     same number streamed by the BalanceUpdate WS
//	                     push, but as an on-demand snapshot.
//	WalletUSDTUI       - the same wallet amount expressed as the
//	                     ui-decimal preview (USDT human units, e.g.
//	                     12.345). Convenience only; do not use for
//	                     arithmetic -- always reconcile against
//	                     WalletUSDTRaw.
type Balance struct {
	WalletUSDTRaw      uint64
	PendingDepositsRaw uint64
	ShieldedBalanceRaw uint64
	WalletUSDTUI       float64
}

// MeProfile is the REST profile snapshot returned by
// GodarkRestClient.GetMe, fetched from `GET /api/v1/auth/me`. Notably
// WalletAddress is the Solana base58 owner pubkey the SDK passes as the
// path parameter to GetBalance.
type MeProfile struct {
	ID            string
	DynamicUserID string
	Email         string
	WalletAddress string
	ReferralCode  string
	Tier          string
}

// MarginAlert is a push frame describing a margin tier transition / recovery.
type MarginAlert struct {
	Owner            string
	SymbolID         int64
	Tier             int32
	MarginRatioBps   int64
	MarkPrice        string
	LiquidationPrice string
	TS               uint64
	StateVersion     uint64
	Recovered        bool
}

// FundingRateUpdate is a push frame describing per-symbol funding ticks.
type FundingRateUpdate struct {
	SymbolID        int64
	FundingRate     string
	Timestamp       uint64
	LastFundingRate string
}

// SettlementUpdate is a push frame describing a settlement batch lifecycle
// transition (Submitted / Confirmed / Failed).
type SettlementUpdate struct {
	BatchID           uint64
	Status            SettlementBatchStatus
	TxSignature       string
	Timestamp         uint64
	AffectedUserUUIDs []string
}

// UnknownSequencerPush is emitted by the proto bridge when the sequencer
// sends an inner message variant this SDK revision doesn't yet map. Callers
// can use this to detect new wire features without crashing.
type UnknownSequencerPush struct {
	// OneofField is the protobuf field name of the unknown variant, e.g.
	// "new_message_type_5", to help with debugging.
	OneofField string
}

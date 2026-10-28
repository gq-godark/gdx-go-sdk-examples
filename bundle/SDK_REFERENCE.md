# GoDark Go SDK Reference (MM Distribution)

This reference covers the `godark` public surface shipped under `sdk/` in
this bundle.

## Module + import

Fetch the SDK as a normal Go module:

```bash
go get gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk@latest
```

To build offline from this bundle instead, depend on the SDK via a
path-based `replace` directive pointing at the bundled copy (or a copy you
keep in your own repository):

```go
// go.mod
module github.com/your-org/your-mm-bot

go 1.22

require gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk v0.2.0

replace gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk => ./vendor/godark/sdk
```

Then import as usual:

```go
import godark "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk"
```

The package name in code is `godark`. The import path ends in `/sdk`, so
use the `godark` alias in the import to keep call sites readable.

## Constructors

Trading is available through the encrypted WebSocket `GodarkClient` and the
one-shot HPKE `GodarkRestClient` (pin the sequencer static public key — see
Configuration in `README.md` / `.env.example`). A read-only
`MarketDataClient` is also available for streaming public market data.

### Encrypted WebSocket trading -- `GodarkClient`

```go
client, err := godark.NewClient(godark.ClientConfig{
    APIKeyID:   os.Getenv("GODARK_API_KEY_ID"),
    PrivateKey:  os.Getenv("GODARK_PRIVATE_KEY"),
        // HpkeStaticPublicKeyHex: os.Getenv("GDX_HPKE_STATIC_PUBLIC_KEY"),
    // BaseURL defaults to wss://api.godark-dex.com; override via
    // GODARK_EDGE_URL/GDX_EDGE_URL env vars or this field.
    BaseURL: os.Getenv("GODARK_EDGE_URL"),
})
if err != nil { ... }
```

Lifecycle:

```go
ctx := context.Background()
if err := client.Connect(ctx); err != nil { ... }   // signed GET /ws/v1 login, then HPKE
defer client.Disconnect()                            // does not cancel resting orders

account := client.Account() // authenticated Solana account, base58
```

### One-shot encrypted REST -- `GodarkRestClient`

`GodarkRestClient` authenticates with the same credentials and encrypts each
private request with a separate HPKE setup:

```go
restClient, err := godark.NewRestClient(godark.RestClientConfig{
    APIKeyID:   os.Getenv("GODARK_API_KEY_ID"),
    PrivateKey:  os.Getenv("GODARK_PRIVATE_KEY"),
        Account:    os.Getenv("GODARK_ACCOUNT"),
    BaseURL:    os.Getenv("GODARK_REST_URL"),
})
if err != nil { ... }
if err := restClient.Connect(ctx); err != nil { ... }
defer restClient.Disconnect(ctx)

fmt.Printf("connected account=%s\n", restClient.Account())
```

Key-pair WebSocket login signs `{timestamp}GET/ws/v1` with Ed25519 and sends `api_key`, timestamp, and signature. REST does not mint an access token. Each protected REST request is signed the same way over `{timestamp}{METHOD}{path}{body}`, with headers `API-Key`, `API-Timestamp`, and `API-Signature`. Public `GET /api/v1/time`, `/api/v1/instruments`, and `/api/v1/rate-limits` stay unsigned. The edge allows 5 seconds of clock skew.

The API key is a key id (`gdk_` + 32 hex) and an Ed25519 PKCS#8 PEM private
key. `PrivateKey` takes the PEM text or a file path. When `PrivateKey` is
empty, the SDK reads `GODARK_PRIVATE_KEY` / `GDX_PRIVATE_KEY`, then
`GODARK_PRIVATE_KEY_PATH` / `GDX_PRIVATE_KEY_PATH`. There is no API secret
and no passphrase. Do not commit the private key.

The REST client supports place / modify / cancel, mass-quote, batch cancel /
modify, leverage updates, encrypted open-order / position / account snapshots,
authenticated order reads, and public
funding-rate / open-interest / volume reads. A client-order id is sealed inside the encrypted place on both WebSocket and REST. The sequencer owns the live mapping. There is no `POST /orders/_register_coid`. Query by that id before retrying an unknown place.

REST has no private push streams, subscriptions, automatic reconnect, or
persistent HPKE session. Use `GodarkClient` for live private updates and
subscription replay. REST does not receive the account from the edge, so
`Account` / `GODARK_ACCOUNT` is required (localnet
`4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM`). WebSocket login still
returns the account in `auth_result`. `UserUUID` remains compatibility
metadata and is not used for encrypted request identity.

### Public market-data feed -- `MarketDataClient`

Hosted market data defaults to `/ws/v1`. Public channels there are `volume`,
`open_interest`, and `funding_rate`. There is no `trades` channel on
`/ws/v1`. `SubscribeOrderbook` is rejected on that path. An unknown channel
fails the subscribe call immediately.

```go
md := godark.NewMarketDataClient(godark.MarketDataConfig{
    BaseURL: os.Getenv("GODARK_EDGE_URL"), // default path /ws/v1
})
if err := md.Connect(ctx); err != nil { ... }
defer md.Disconnect()

_ = md.SubscribePublicChannel(ctx, "volume", nil)
_ = md.SubscribePublicChannel(ctx, "open_interest", nil)
_ = md.SubscribePublicChannel(ctx, "funding_rate", nil)
```

## Trading commands

`PlaceOrder`, `CancelOrder`, `ModifyOrder` are exposed by the WebSocket
`GodarkClient`. Their request structs:

```go
sellPx := markPlus500   // decimal string; post-only limit at least 500 above the live mark
newPrice := markPlus501 // still at least 500 from the live mark
ack, err := client.PlaceOrder(ctx, godark.PlaceOrderRequest{
    Symbol:      "BTC-USDC-PERP",
    Side:        godark.SideSell,               // SideBuy | SideSell
    OrderType:   godark.OrderTypeLimit,
    Quantity:    "0.001",
    Price:       sellPx,                        // post-only limit, at least mark+500
    TimeInForce: godark.TimeInForceGTC,
    Options:     godark.PlaceOrderOptions{PostOnly: true},
})
// ack.OrderID -- decimal string, the assigned sequencer order id
// ack.Sequence -- decimal string, the sequencer sequence number
// ack.Success  -- always true on a non-error return

// Wait at least a second, then cancel this order id.
cancelAck, err := client.CancelOrder(ctx, ack.OrderID, "BTC-USDC-PERP")

// newPrice stays a post-only limit at least 500 from the live mark.
modAck, err := client.ModifyOrder(ctx, ack.OrderID, "BTC-USDC-PERP",
    &newPrice, /*newQuantity*/ nil, /*newTriggerPrice*/ nil)
```

**Rule:** prices and sizes on place/modify/mass-quote/batch-modify/TP-SL
(including `QuoteNotional`, min fill, and trigger) are decimal `string` /
`*string` only — not `float64` / int. Pass literals (`"0.001"`) or
format locally; the SDK has no float→string helper on the trading path.
`PlaceOrderRequest.Options` (`PlaceOrderOptions`) includes `ReduceOnly`,
`PostOnly`, `StpMode`, `PegOffsetBps`, `TriggerPrice`, `TakeProfitPrice`,
`StopLossPrice`, `SlippageBps`, and `QuoteNotional`. `SlippageBps` is accepted
only on `MARKET` and `STOP_MARKET`. Omit it (nil) to use the venue max walk
cap. `PEG` (`PegOffsetBps`) is incompatible with post-only. Set
`ClientOrderID` on the encrypted place. The sequencer owns the live mapping. Query by that id before retrying an unknown place, then cancel the venue order id.

**Admission:** a price must be a multiple of the instrument `tick_size` and a
quantity a multiple of `lot_size` (read both from `GET /api/v1/instruments`;
localnet ticks are BTC 0.5, ETH 0.05, SOL 0.01). Instrument `status` can be
`active`, `halt`, `prelaunch`, `post_only`, or `reduce_only`.

### Client order ids and place recovery

  - A present `ClientOrderID` is trimmed and must be 1-64 characters of
    `[A-Za-z0-9_-]`. A blank or invalid id is an error before any send.
  - A live, filled, or cancelled order locks its id for 24 hours. A
    duplicate place returns the original order.
  - An admission reject does not lock the id. `GetOrderByClientID` returns
    a row with `OrderID` `"0"`, status `REJECTED`, and `RejectReasonCode`
    until a new place reuses the id.
  - A fired stop updates the parent to `TRIGGERED`; `TriggeredOrderID` is
    the child venue id.
  - `CancelOrderByClientID` cancels on the row's symbol and refuses a
    FILLED, CANCELLED, REJECTED, or TRIGGERED row (`ORDER_NOT_CANCELLABLE`).
  - A place that times out, gets HTTP 408 / 500 / 502 / 503 / 504, or
    loses the connection has an unknown outcome. With a client id, the SDK
    runs Get Order by that id on a fresh deadline: a row is the place
    result, a REJECTED row is `*OrderError` with the catalog name,
    `*OrderNotFoundError` (`PlaceMayRetry(err)`) means safe to place again,
    and `*UnknownOutcomeError` means do not place again until a query
    answers. Without a client id the result is `*UnknownOutcomeError`.

Encrypted headers, HPKE info, command bodies, and private pushes use the
32-byte Solana account returned by login. `ClientConfig.Account` /
`GODARK_ACCOUNT` is only a fallback for older local edges that omit it.

## Push streams (encrypted WS only)

`GodarkClient` exposes one buffered channel per stream plus an
`On...(cb)` callback hook for each. Channels keep the latest
`StreamBufferSize` entries (default 256) and drop the oldest on overflow
so a slow consumer can never deadlock the recv loop.

```go
for upd := range client.OrderUpdates() {
    fmt.Printf("status=%s price=%s filled=%s\n", upd.Status, upd.Price, upd.FilledQty)
}

client.OnPositionUpdate(func(p *godark.PositionUpdate) { ... })
client.OnPositionsSnapshot(func(s *godark.PositionsSnapshot) { ... })
client.OnSystemHealth(func(h *godark.SystemHealthUpdate) { ... })
client.OnBalanceUpdate(func(b *godark.BalanceUpdate) { ... })
client.OnMarginAlert(func(a *godark.MarginAlert) { ... })
client.OnFundingRateUpdate(func(f *godark.FundingRateUpdate) { ... })
client.OnSettlementUpdate(func(s *godark.SettlementUpdate) { ... })

client.OnError(func(err error)          { ... }) // non-fatal session errors
client.OnDisconnect(func()              { ... }) // WS closed (any reason)
client.OnReconnect(func()               { ... }) // automatic reconnect succeeded
```

On a live `OrderUpdate`, `Price` is the submitted limit (working price), an exact decimal string. `AvgFillPrice` is the cumulative execution VWAP, also an exact decimal string. It is empty when the sequencer omits the field, including before any fill, and it is not the submitted limit in `Price`. Do not copy `Price` into `AvgFillPrice` when the VWAP is absent.

`TradingFee` and `RealizedPnl` are exact decimal strings and are empty when absent. A negative `TradingFee` is a maker rebate; keep the signed decimal as received. `RealizedPnl` is set on closing or terminal fills and stays empty when the fill did not realize PnL.

Subscribe with `client.Subscribe(ctx, "orders", "positions")`. The `/ws/v1`
channel set is `orders`, `positions`, `volume`, `open_interest`, and
`funding_rate`. An unknown name, including `trades`, returns an error on the
subscribe waiter. The SDK replays remembered subscriptions after an automatic
reconnect. Read positions from `PositionsSnapshots` after subscribing to
`positions`, or from `GodarkRestClient.GetPositions`.

Default transport heartbeat settings: ping every `30s`, absolute stale timeout
`120s`, missed-heartbeat limit `2` consecutive intervals without inbound traffic.
Stale disconnects surface through `OnError` before the socket closes. A disconnect does not cancel resting orders.
The client answers the edge `{"op":"ping","id":X}` with `{"op":"pong","id":X}`.

### Account summary

`client.AccountSummaries()` / `client.OnAccountSummary(cb)` and REST
`GetAccount` return `*godark.AccountSummaryUpdate`. `Summary` has
`CashBalance`, `UnrealizedPnl`, `Equity`, `PositionMargin`, `OrderMargin`,
`InitialMargin`, `MaintenanceMargin`, `Available`, `Withdrawable`,
`PendingWithdrawals`, and `RealizedPnl` (decimal strings). A nil `Summary`
means the venue has not sent totals yet (unknown, not zero).

## Error handling

`PlaceOrder` / `CancelOrder` / `ModifyOrder` return a Go error on a
sequencer reject. The SDK canonicalises the numeric error code into a
symbolic name (e.g. `PRICE_DEVIATION_TOO_LARGE`) and surfaces both:

```go
var oe *godark.OrderError
if errors.As(err, &oe) {
    fmt.Printf("reject reason: %s (code %s)\n", oe.Error(), oe.ErrorCode)
}
```

Other typed errors you may see:

  - `*godark.AuthenticationError` -- login failed (bad API key, expired token)
  - `*godark.SessionError`        -- HPKE setup handshake or rekey failed
  - `*godark.ConnectionError`     -- WS or HTTP layer failure
  - `*godark.EncryptionError`     -- crypto path returned an error
  - `*godark.TimeoutError`        -- command exceeded its timeout
  - `*godark.OrderNotFoundError`  -- Get Order found no such order (2003)
  - `*godark.UnknownOutcomeError` -- place outcome unknown; do not retry blindly

All implement the `error` interface; match with `errors.As` /
`errors.Is`. A whole-request reject of `MassQuote`, `BatchCancel`, or
`BatchModify` is `*OrderError` on REST and WebSocket alike.

## Concurrency

All client methods are safe to call from multiple goroutines. Internally
the trading client serialises commands so only one is in flight at a
time (matching the python / rust SDKs); push-stream channels and
callbacks fire concurrently with command issuance.

## Symbol map

The SDK ships a frozen `symbols.json` embedded via `go:embed`. To trade
against a non-prod edge with a custom symbol set, pass `SymbolMap` on
`ClientConfig` / `RestClientConfig`.

```go
client, _ := godark.NewClient(godark.ClientConfig{
    APIKeyID: ..., PrivateKey: ...,
    SymbolMap: map[string]int64{
        "BTC-USDC-PERP": 1,
        "ETH-USDC-PERP": 2,
    },
})
```

## Versioning

Each release ships a frozen `sdk/` tree under this bundle. To upgrade,
download a newer release zip, replace your local copy of `sdk/`, and
re-run `go build ./...` plus your regression tests.

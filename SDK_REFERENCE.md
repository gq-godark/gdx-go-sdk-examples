# SDK Reference (maintainer view)

This document is the maintainer-grade index of the `gdx-go-sdk` public
surface vendored under `sdk/`. It links every concept the examples
exercise back to the implementing Go file so a reviewer can verify the
distribution faithfully ships the upstream contract.

For the recipient-facing API tutorial, see `bundle/SDK_REFERENCE.md`
(which is what ends up in the released zip).

## Source layout (vendored under `sdk/`)

| File                                  | Surface                                       |
| ------------------------------------- | --------------------------------------------- |
| `sdk/client.go`                       | `GodarkClient`, `ClientConfig`, `TransportConfig` |
| `sdk/rest_client.go`                  | `GodarkRestClient`, `RestClientConfig` (one-shot HPKE REST; a client order id is sealed in the place, as on WebSocket) |
| `sdk/market_data.go`                  | `MarketDataClient`, `MarketDataConfig`, `MarketDataMessage` |
| `sdk/types.go`                        | `OrderAck`, `OrderUpdate`, `PositionsSnapshot`, etc. |
| `sdk/enums.go`                        | `Side`, `OrderType`, `OrderStatus`, `TimeInForce`, etc. |
| `sdk/errors.go`                       | `AuthenticationError`, `SessionError`, `OrderError`, `ConnectionError`, `EncryptionError`, `TimeoutError`, `OrderNotFoundError`, `UnknownOutcomeError`, `PlaceMayRetry` |
| `sdk/order_recovery.go`               | Client order id rule, place-outcome classifier (HTTP 408 / 5xx, transport, timeout), Get Order recovery, cancel-by-client-id refusal |
| `sdk/order_error_code.go`             | Numeric -> symbolic reject reason map (`OrderErrorCodes`) |
| `sdk/proto.go`                        | Hand-written wrappers around generated proto (AAD builders, parsers, encoders) |
| `sdk/symbols.go` + `sdk/shared/symbols.json` | Embedded symbol-id table |
| `sdk/internal/hpke`         | HPKE initiator |
| `sdk/internal/wire`                   | Docs-wire helpers |
| `sdk/internal/crypto/crypto.go`       | X25519 + AES-GCM primitives used by HPKE |
| `sdk/internal/session/session.go`     | Post-handshake `CryptoSession` (encrypt/decrypt) |
| `sdk/internal/identity/identity.go`   | UUID <-> 16-byte wire helpers |
| `sdk/internal/transport/transport.go` | WS transport + docs-wire envelope normalisation |
| `sdk/internal/rest/transport.go`      | HTTP wrapper + `{code, data, message?}` envelope unwrap |
| `sdk/proto/gdx/{common,edge,sequencer}/v1/*.pb.go` | Generated proto bindings (committed) |

`internal/` is not importable from outside the SDK; the public surface
above is enumerated in `bundle/SDK_REFERENCE.md`.

## Wire contract

  - **Trading WS endpoint**: `wss://api.godark-dex.com/ws/v1` (overridable
    via `GODARK_EDGE_URL` / `GDX_EDGE_URL`).
  - **REST root**: `https://api.godark-dex.com/api/v1` (auto-derived from
    the WS host). Key-pair WebSocket login signs `{timestamp}GET/ws/v1`
    with the Ed25519 private key (`api_key`, timestamp, base64 signature).
    The private key is PKCS#8 PEM text or a path (`GODARK_PRIVATE_KEY` or
    `GODARK_PRIVATE_KEY_PATH`). There is no API secret and no passphrase.
  - **Public `/ws/v1` channels**: `orders`, `positions`, `volume`,
    `open_interest`, `funding_rate`. No `trades` channel. An unknown channel
    fails the subscribe waiter immediately.
  - **Envelope**: docs-wire `{id, op, args}` out; `{id, op, code, data?,
    message?}` in. The transport normalises both legacy and docs envelopes
    transparently.
  - **Crypto**: after login the client runs HPKE setup. Pin the sequencer
    static key via `ClientConfig.HpkeStaticPublicKeyHex` or
    `GDX_HPKE_STATIC_PUBLIC_KEY`. Order bodies use bound AES-GCM
    (`SHA256(OrderHeader) || plaintext`). The legacy ECDH `session.setup`
    handshake is retired. REST trading is one-shot HPKE and does not keep a
    session.

## Examples mapping

| Example                              | API touchpoints                                                                                                                   |
| ------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------- |
| `examples/quickstart/main.go`        | `NewClient` -> `Connect` -> `Subscribe("orders")` -> `PlaceOrder` (book) -> `CancelOrder` -> `Disconnect`                          |
| `examples/full_trader_example/main.go` | `NewClient` (with `TransportConfig`) -> `Connect` -> `Subscribe` -> `UpdateLeverage` -> `PlaceOrder` / `ModifyOrder` / `CancelOrder` / `MassQuote` / `BatchCancel` (mixed) -> drain push channels -> `Disconnect` |

Both examples share `examples/internal/envloader/envloader.go` for `.env`
loading and `OrderError` pretty-printing.

`PlaceOrderRequest.Options` (`PlaceOrderOptions`) includes `ReduceOnly`, `PostOnly`,
`StpMode`, `PegOffsetBps`, `TriggerPrice`, `TakeProfitPrice`, `StopLossPrice`,
`SlippageBps`, and `QuoteNotional`. Prices and sizes on place/modify/mass-quote/
batch-modify/TP-SL (including `QuoteNotional`, min fill, and trigger) are
**decimal `string` / `*string` only** — `float64` / int fields and
`FormatDecimal` are not part of the public trading API. Pass literals such as
`"100.5"` / `"0.001"`, or format locally with `strconv` / `math/big` /
shopspring/decimal; `NormalizeDecimal` validates against instrument
`price_decimals` / `quantity_decimals`. `SlippageBps` is only for `MARKET`
and `STOP_MARKET`; omit it (nil) to use the venue max walk cap. `PEG` is
incompatible with post-only. A bot-generated `ClientOrderID` is sealed inside the encrypted place. The sequencer owns the live mapping. There is no `POST /orders/_register_coid`. Query by that id before retrying an unknown place, then cancel the venue order id. Disconnect does not cancel resting orders.
See `bundle/SDK_REFERENCE.md` for recipient-facing trading-command examples.

On a live `OrderUpdate` (`sdk/types.go`), `Price` is the submitted limit, an exact decimal string. `AvgFillPrice` is the cumulative execution VWAP, also an exact decimal string. `AvgFillPrice`, `TradingFee`, and `RealizedPnl` are empty strings when the proto field is absent. `AvgFillPrice` is empty before any fill and is not the submitted limit in `Price`; do not substitute `Price` when it is empty. A negative `TradingFee` is a maker rebate; keep the signed decimal as received. `RealizedPnl` is set on closing or terminal fills and stays empty when the fill did not realize PnL.

Current `gdx-core` encrypted wire identity is the authenticated 32-byte Solana
account. The vendored SDK derives it from `auth_result.account` / JWT `sub` and
exposes it through `Client.Account()`; UUID accessors are legacy metadata only.

## Reproducibility

The release pipeline (`scripts/package.sh` + `.github/workflows/release.yml`)
guarantees:

  - Vendored `sdk/` is **bit-equal** to `godark/gdx-go-sdk@<UPSTREAM_REF>` (GitLab)
    for every file the bundle ships, modulo the rsync excludes documented
    in `scripts/refresh_sdk.sh` (tests, repo docs, in-repo examples,
    `.env*`, VCS/CI metadata).
  - The bundle is source-only and platform-agnostic; recipients build the
    example binaries on their own platform with `go build
    ./examples/quickstart` (works on any OS / arch Go supports).
  - The zip's structure is asserted post-build: every required file must
    be present, no maintainer-only directories may leak, and the bundle
    must not contain any compiled artifacts or unexpected file types.

## Layer-2 automation

When the upstream SDK ships a new commit on `main`, its
`notify-examples.yml` (in `gdx-go-sdk`) dispatches a `gdx-sdk-changed`
event here. Our `auto-bump-sdk-pin.yml` listener:

  1. clones `gdx-go-sdk` at the dispatched SHA,
  2. runs `scripts/refresh_sdk.sh`,
  3. opens (or force-pushes) a rolling PR `auto/bump-sdk-pin` if anything
     changed under `sdk/`.

The PR is annotated with a checklist: review the descriptor diff under
`sdk/proto/`, confirm CI is green, and merge to cut a new Release zip.

## RestClient example

`rest_client_example` Ed25519-signs protected REST (`API-Key`, `API-Timestamp`, and `API-Signature`). It does not call `POST /api/v1/auth/token`. The account is `RestClientConfig.Account` / `GODARK_ACCOUNT` (localnet `4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM`); the edge does not return a JWT. The example reads encrypted positions, open orders, and the account summary (`GetAccount` returns `AccountSummaryUpdate`; a nil `Summary` is unknown, not zero), plus unsigned public funding/OI/volume GETs. It does not place orders. `full_trader_rest` places, modifies, and cancels one post-only limit (priced from the live mark, at least 500 away, rounded to the `tick_size` from `GET /api/v1/instruments`) over one-shot HPKE REST and reads positions with `GetPositions`. Neither REST example sets a client order id.

## Private-order contract

The client order id rule, the 24-hour lock, the REJECTED row with order id
`0`, TRIGGERED stop parents, place recovery (HTTP 408 / 500 / 502 / 503 / 504,
transport errors, and timeouts are an unknown outcome), and
cancel-by-client-id are documented in `bundle/SDK_REFERENCE.md`
("Client order ids and place recovery") and in the upstream SDK README.

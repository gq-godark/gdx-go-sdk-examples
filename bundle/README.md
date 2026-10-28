# GoDark Go SDK

This package provides the GoDark Go SDK and minimal examples for encrypted
darkpool trading.

Order types: `MARKET`, `LIMIT`, `PEG`, `STOP_MARKET`, `STOP_LIMIT`.
`SlippageBps` is valid only on `MARKET` and `STOP_MARKET`. `PEG` cannot be
combined with post-only. Prices and sizes are decimal Go strings.

## Package contents

- `examples/` — `quickstart`, `full_trader_example`, and `rest_client_example` sources
- `sdk/` — bundled `godark` module
- `go.mod`, `go.sum` — workspace manifest for `go build ./examples/...`
- `README.md`, `SDK_REFERENCE.md` — recipient docs
- `.env.example` — environment template

## 1) Prerequisites

| Item    | Requirement                                                                       |
|---------|-----------------------------------------------------------------------------------|
| OS / arch | any platform Go supports (Linux, macOS, Windows; amd64, arm64, …)                |
| Go      | stable ≥ 1.22 (`https://go.dev/dl/`)                                              |
| Network | default Go module proxy (`proxy.golang.org`) for third-party deps; `godark` is bundled in `sdk/` |

## 2) Create testnet credentials

1. Open the testnet frontend: `https://app.godark-dex.com`
2. Create an account using email sign-up.
3. Fund the account using the faucet: `https://faucet.godark-dex.com`
4. In the frontend, go to **Settings → API Key Management** and click
   **Create API Key**.

## 3) Configure environment

Copy `.env.example` to `.env`. Set values only in that file or the process
environment. This README names the variables and does not include secrets.

Required for hosted key-pair auth:

- `GODARK_API_KEY_ID` — `gdk_` + 32 hex
- `GODARK_PRIVATE_KEY` — Ed25519 PKCS#8 PEM text or a path to the PEM file
  (or set `GODARK_PRIVATE_KEY_PATH`). There is no API secret and no
  passphrase.

Optional:

- `GODARK_EDGE_URL` — WebSocket origin. Empty uses the testnet preset.
- `GODARK_REST_URL` — REST origin. Empty is derived from the edge host.
- `GODARK_ACCOUNT` — required for REST. The edge does not return a JWT.
  Localnet: `4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM`. WebSocket login
  still returns the account; this value is only a fallback there.
- `GDX_HPKE_STATIC_PUBLIC_KEY` — sequencer HPKE pin. Required on localnet;
  testnet and devnet pins are baked in. Aliases: `GDX_HPKE_STATIC_PUBKEY`,
  `GODARK_HPKE_STATIC_PUBLIC_KEY`, `VITE_GDX_HPKE_STATIC_PUBKEY`.

The OS environment always wins over `.env`.

## 4) Build and run the examples

From inside the unzipped bundle:

```bash
go build ./examples/quickstart            # produces ./quickstart
go build ./examples/full_trader_example   # produces ./full_trader_example
go build ./examples/rest_client_example   # produces ./rest_client_example
```

Then run either binary:

```bash
./quickstart
./full_trader_example
./rest_client_example
```

The bundled `go.mod` resolves `godark` from `./sdk`.

## Go integration (your own bot)

Fetch the SDK as a normal Go module:

```bash
go get gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk@latest
```

To build offline from this bundle instead, point your `go.mod` at the
bundled module:

```go
// go.mod — your own bot
module github.com/your-org/your-mm-bot

go 1.22

require gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk v0.2.0

replace gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk => ./vendor/godark/sdk
```

(Or copy `sdk/` into your own project and reference it as
`replace ... => ./sdk`.)

Key-pair WebSocket login signs `{timestamp}GET/ws/v1` with Ed25519 and sends `api_key`, timestamp, and signature. Protected REST signs each request with the same Ed25519 key over `{timestamp}{METHOD}{path}{body}` (`API-Key`, `API-Timestamp`, and `API-Signature`). There is no `POST /api/v1/auth/token`. Set `GODARK_ACCOUNT` for REST (localnet `4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM`).

`/ws/v1` subscribe channels are `orders`, `positions`, `volume`,
`open_interest`, and `funding_rate`. An unknown channel (including `trades`)
returns an error on the subscribe waiter instead of waiting out the command
timeout. There is no trades channel on `/ws/v1`.

`Price`, `Quantity`, and the other price/size fields are Go `string` values.
A price must be a multiple of the instrument `tick_size` and a quantity a
multiple of `lot_size` (`GET /api/v1/instruments`); the examples read the tick
from that endpoint. See `SDK_REFERENCE.md` for the client order id and place
recovery contract and for `AccountSummaryUpdate`.
A bot-generated `ClientOrderID` is sealed inside the encrypted place. The sequencer owns the live mapping. There is no `POST /orders/_register_coid`. If the place outcome is unknown, query Get Order by that client id before retrying, then cancel the returned venue order id. Disconnect does not cancel resting orders.

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"
    "time"

    godark "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk"
)

func main() {
    ctx := context.Background()

    rest, err := godark.NewRestClient(godark.RestClientConfig{
        APIKeyID:   os.Getenv("GODARK_API_KEY_ID"),
        PrivateKey:  os.Getenv("GODARK_PRIVATE_KEY"),
                Account:    os.Getenv("GODARK_ACCOUNT"),
        BaseURL:    os.Getenv("GODARK_REST_URL"),
    })
    if err != nil {
        log.Fatal(err)
    }
    if err := rest.Connect(ctx); err != nil { // signs later REST calls; account is GODARK_ACCOUNT
        log.Fatal(err)
    }
    defer rest.Disconnect(ctx)

    pos, err := rest.GetPositions(ctx)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Printf("positions=%d\n", len(pos.Rows))

    client, err := godark.NewClient(godark.ClientConfig{
        APIKeyID:   os.Getenv("GODARK_API_KEY_ID"),
        PrivateKey:  os.Getenv("GODARK_PRIVATE_KEY"),
                BaseURL:    os.Getenv("GODARK_EDGE_URL"),
    })
    if err != nil {
        log.Fatal(err)
    }
    if err := client.Connect(ctx); err != nil { // signed key-pair WS login
        log.Fatal(err)
    }
    defer client.Disconnect()

    if err := client.Subscribe(ctx, "orders", "positions"); err != nil {
        _ = client.Disconnect()
        log.Fatal(err)
    }

    ack, err := client.PlaceOrder(ctx, godark.PlaceOrderRequest{
        Symbol:    "BTC-USDC-PERP",
        Side:      godark.SideSell,
        OrderType: godark.OrderTypeLimit,
        Price:     sellPx, // tick-aligned post-only limit at least 500 above the live mark
        Quantity:  "0.001",
        Options:   godark.PlaceOrderOptions{PostOnly: true},
    })
    if err != nil {
        _ = client.Disconnect()
        log.Fatal(err)
    }

    time.Sleep(time.Second)
    if _, err := client.CancelOrder(ctx, ack.OrderID, "BTC-USDC-PERP"); err != nil {
        _ = client.Disconnect()
        log.Fatal(err)
    }
}
```

`SlippageBps` belongs only on `MARKET` and `STOP_MARKET`. Do not set post-only
on a `PEG` order.

See `SDK_REFERENCE.md` for the full client API.

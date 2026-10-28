// GoDark Go SDK -- Quickstart Example
//
// Place a post-only limit sell at least 500 above the live mark, wait, then
// cancel that order. Connect signs the WebSocket login with the Ed25519
// private key. A bot-generated ClientOrderID is sealed inside the place. A
// second session queries that id before any retry, then this session
// cancels the venue order id. Disconnect does not cancel resting orders.
//
// Prices and sizes are decimal strings only (not float64). The limit is
// formatted from the live mark (or GDX_LIVE_PRICE / GODARK_E2E_PRICE when
// set) and rounded to the instrument tick_size from GET /api/v1/instruments.
// Size is 0.001 (a multiple of the BTC lot size).
//
// Reads credentials from `.env` (or the OS environment):
//
//	GODARK_API_KEY_ID=gdk_...   (GDX_API_KEY_ID also accepted)
//	GODARK_PRIVATE_KEY=<PKCS#8 PEM or file path>  (or GODARK_PRIVATE_KEY_PATH)
//	GODARK_ACCOUNT=<Solana base58 account>
//	# GODARK_EDGE_URL=...   (optional; GDX_EDGE_URL also accepted)
//
// Run with:
//
//	go run ./examples/quickstart
//	# or, against the prebuilt bundle binary:
//	./quickstart
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/examples/internal/envloader"
	godark "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk"
)

const (
	symbol     = "BTC-USDC-PERP"
	cancelWait = 1200 * time.Millisecond
)

func main() {
	envloader.LoadDotenv()

	legacyKey := envloader.First("GODARK_API_KEY", "GDX_API_KEY")
	edge := envloader.First("GODARK_EDGE_URL", "GDX_EDGE_URL")

	cfg := godark.ClientConfig{
		Environment: godark.EnvironmentTestnet,
		BaseURL:     envloader.WSOrigin(edge),
		Account:     envloader.First("GODARK_ACCOUNT", "GDX_ACCOUNT"),
	}
	restCfg := godark.RestClientConfig{
		BaseURL: envloader.HTTPOrigin(edge),
		Account: cfg.Account,
	}
	if legacyKey != "" {
		cfg.APIKey = legacyKey
		cfg.UserUUID = envloader.First("GODARK_USER_UUID", "GDX_USER_UUID")
		restCfg.APIKey = legacyKey
	} else {
		apiKeyID := envloader.First("GODARK_API_KEY_ID", "GDX_API_KEY_ID")
		privateKey := envloader.PrivateKey()
		if apiKeyID == "" || privateKey == "" {
			log.Fatal("Set GODARK_API_KEY_ID and GODARK_PRIVATE_KEY (or GODARK_PRIVATE_KEY_PATH), or legacy GODARK_API_KEY")
		}
		cfg.APIKeyID = apiKeyID
		cfg.PrivateKey = privateKey
		restCfg.APIKeyID = apiKeyID
		restCfg.PrivateKey = privateKey
	}

	ctx := context.Background()
	mark, tick, err := liveMark(ctx, restCfg, 0)
	if err != nil {
		log.Fatal(err)
	}
	sellPx, err := envloader.PostOnlySell(mark, tick)
	if err != nil {
		log.Fatal(err)
	}

	client, err := godark.NewClient(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if err := client.Connect(ctx); err != nil {
		log.Fatal(err)
	}

	code := run(ctx, client, cfg, sellPx, mark)
	if err := client.Disconnect(); err != nil && code == 0 {
		fmt.Fprintf(os.Stderr, "disconnect: %v\n", err)
		code = 1
	}
	if code != 0 {
		os.Exit(code)
	}
}

func run(ctx context.Context, client *godark.GodarkClient, cfg godark.ClientConfig, sellPx string, mark float64) int {
	fmt.Printf("Connected as account %s\n", client.Account())
	fmt.Printf("live mark=%.4f  post-only sell=%s qty=%s\n", mark, sellPx, envloader.DemoQuantity)

	// Book confirmation waits on order-channel pushes; subscribe first.
	if err := client.Subscribe(ctx, "orders"); err != nil {
		fmt.Fprintf(os.Stderr, "Subscribe: %v\n", err)
		return 1
	}

	clientOrderID := fmt.Sprintf("bot-%d", time.Now().UnixNano())
	ack, err := client.PlaceOrder(ctx, godark.PlaceOrderRequest{
		Symbol:        symbol,
		Side:          godark.SideSell,
		OrderType:     godark.OrderTypeLimit,
		Price:         sellPx,
		Quantity:      envloader.DemoQuantity,
		ClientOrderID: clientOrderID,
		Options:       godark.PlaceOrderOptions{PostOnly: true},
	})
	if err != nil {
		envloader.PrintOrderError("PlaceOrder", err)
		return 1
	}
	fmt.Printf("Place OK -- order_id=%s (post-only limit SELL @ %s)\n", ack.OrderID, sellPx)
	recovered, err := godark.NewClient(cfg)
	if err != nil {
		envloader.PrintOrderError("recover client", err)
		_, _ = client.CancelOrder(ctx, ack.OrderID, symbol)
		return 1
	}
	if err := recovered.Connect(ctx); err != nil {
		envloader.PrintOrderError("recover connect", err)
		_, _ = client.CancelOrder(ctx, ack.OrderID, symbol)
		return 1
	}
	row, err := recovered.GetOrderByClientID(ctx, clientOrderID)
	_ = recovered.Disconnect()
	if err != nil || row.OrderID != ack.OrderID {
		envloader.PrintOrderError("GetOrderByClientID", err)
		_, _ = client.CancelOrder(ctx, ack.OrderID, symbol)
		return 1
	}
	fmt.Printf("recovered order_id=%s via client_order_id=%s\n", row.OrderID, clientOrderID)
	placedAt := time.Now()

	if wait := cancelWait - time.Since(placedAt); wait > 0 {
		time.Sleep(wait)
	}
	cancelAck, err := client.CancelOrder(ctx, ack.OrderID, symbol)
	if err != nil {
		envloader.PrintOrderError("CancelOrder", err)
		time.Sleep(cancelWait)
		cancelAck, err = client.CancelOrder(ctx, ack.OrderID, symbol)
		if err != nil {
			envloader.PrintOrderError("CancelOrder retry", err)
			return 1
		}
	}
	fmt.Printf("cancel OK -- order_id=%s\n", cancelAck.OrderID)
	return 0
}

func liveMark(ctx context.Context, cfg godark.RestClientConfig, snapshot float64) (float64, envloader.Tick, error) {
	rest, err := godark.NewRestClient(cfg)
	if err != nil {
		return 0, envloader.Tick{}, err
	}
	instruments, err := rest.GetInstruments(ctx)
	if err != nil {
		return 0, envloader.Tick{}, fmt.Errorf("GetInstruments: %w", err)
	}
	tick, err := envloader.InstrumentTick(instruments, symbol)
	if err != nil {
		return 0, envloader.Tick{}, err
	}
	oi, err := rest.GetOpenInterest(ctx)
	if err != nil {
		oi = nil
	}
	mark, err := envloader.ResolveMark(snapshot, oi)
	return mark, tick, err
}

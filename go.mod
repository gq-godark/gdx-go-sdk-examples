// gdx-go-sdk-examples -- feat/v2 (MM distribution)
//
// Self-contained darkpool trading examples. The `godark` SDK is vendored
// under `sdk/` (Go source with pre-generated protobuf bindings already
// committed under `sdk/proto/`), so building this repository requires only
// the standard Go toolchain plus the public modules referenced below --
// no extra `protoc` tooling, no extra system dependencies.
module gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples

go 1.26.0

toolchain go1.26.10

require gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk v0.2.0

require (
	github.com/cloudflare/circl v1.6.3 // indirect
	github.com/coder/websocket v1.8.13 // indirect
	github.com/google/uuid v1.6.0 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	google.golang.org/protobuf v1.36.4 // indirect
)

replace gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk => ./sdk

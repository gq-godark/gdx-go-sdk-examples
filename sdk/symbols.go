package godark

// testSymbolMap and testInstrumentDecimals are for offline tests and mocks.
// Connect replaces them with the live GET /api/v1/instruments catalog and
// never falls back to them.
var testSymbolMap = map[string]int64{
	"BTC-USDC-PERP": 1,
	"ETH-USDC-PERP": 2,
	"SOL-USDC-PERP": 3,
}

var testInstrumentDecimals = map[string]InstrumentDecimals{
	"BTC-USDC-PERP": {PriceDecimals: 1, QuantityDecimals: 4},
	"ETH-USDC-PERP": {PriceDecimals: 2, QuantityDecimals: 3},
	"SOL-USDC-PERP": {PriceDecimals: 2, QuantityDecimals: 2},
}

// DefaultSymbolMap returns a copy of the offline symbol ids for tests and
// mocks. Live clients load the catalog from the edge on Connect.
func DefaultSymbolMap() map[string]int64 {
	out := make(map[string]int64, len(testSymbolMap))
	for k, v := range testSymbolMap {
		out[k] = v
	}
	return out
}

// DefaultDecimalsMap returns a copy of the offline decimals for DefaultSymbolMap.
func DefaultDecimalsMap() map[string]InstrumentDecimals {
	out := make(map[string]InstrumentDecimals, len(testInstrumentDecimals))
	for k, v := range testInstrumentDecimals {
		out[k] = v
	}
	return out
}

// initialInstruments returns the symbol ids and decimals a client starts
// with: a caller-supplied map (tests), or the offline map until Connect
// loads the live catalog.
func initialInstruments(symbolMap map[string]int64, decimalsMap map[string]InstrumentDecimals) (map[string]int64, map[string]InstrumentDecimals) {
	if symbolMap == nil {
		return DefaultSymbolMap(), DefaultDecimalsMap()
	}
	syms := make(map[string]int64, len(symbolMap))
	for k, v := range symbolMap {
		syms[k] = v
	}
	decs := make(map[string]InstrumentDecimals, len(decimalsMap))
	for k, v := range decimalsMap {
		decs[k] = v
	}
	return syms, decs
}

// The classification module is NESTED on purpose (own go.mod): it is the only
// module in this repo that requires the collector module (public since
// 2026-09-08; it was private when this split was made), so the daily
// snapshot job (root module, cmd/driftwatch fetch) builds and runs even if
// collector-module auth is ever missing or expired. A classify failure can
// slow the report, never the snapshots.
module github.com/flanj-io/mcp-drift-watch/classify

go 1.27.0

require (
	github.com/flanj-io/collector v0.1.1-0.20260918132403-659e0b0198ab
	gopkg.in/yaml.v3 v3.0.1
)

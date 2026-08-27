// The classification module is NESTED on purpose (own go.mod): it is the only
// module in this repo that requires the private collector module, so the daily
// snapshot job (root module, cmd/driftwatch fetch) builds and runs even if
// collector-module auth is ever missing or expired. A classify failure can
// slow the report, never the snapshots.
module github.com/vinifera-io/mcp-drift-watch/classify

go 1.27.0

require (
	github.com/vinifera-io/collector v0.0.0-20260824141329-c7224e9cc621
	gopkg.in/yaml.v3 v3.0.1
)

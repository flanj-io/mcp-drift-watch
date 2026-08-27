// Package snapshot defines the on-disk snapshot format and its deterministic writer.
//
// A snapshot is the raw contract surface of one MCP server on one calendar day.
// It deliberately contains no time-of-day and no ordering that depends on the
// server's response order, so a re-run within the same day is byte-identical
// unless the server itself changed (idempotency requirement, v0.5 spec §4 F).
package snapshot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Snapshot struct {
	Server                  string              `json:"server"`
	URL                     string              `json:"url"`
	Date                    string              `json:"date"` // YYYY-MM-DD (UTC)
	ProtocolVersion         string              `json:"protocolVersion"`
	ServerInfo              *mcp.Implementation `json:"serverInfo"`
	ListChangedDeclared     bool                `json:"listChangedDeclared"`
	ToolCount               int                 `json:"toolCount"`
	OutputSchemaCoveragePct float64             `json:"outputSchemaCoveragePct"`
	// Tools holds the server's tool definitions as received (the SDK keeps
	// inputSchema/outputSchema as raw-decoded JSON, not re-inferred structs).
	// It is never nil: a server with no tools must serialize as [], not null,
	// or the snapshot stops being a valid tools/list payload (see New).
	Tools []*mcp.Tool `json:"tools"`
}

func New(name, url, date string, init *mcp.InitializeResult, tools []*mcp.Tool) *Snapshot {
	// A server that lists no tools is a real, snapshotable answer — but the
	// zero value of a slice marshals to null, and a snapshot whose "tools" is
	// null is no longer parseable as a tools/list payload (the classifier's
	// loader reads this file back through contract.ParseToolsList). Normalize
	// to an empty slice so an empty contract round-trips.
	if tools == nil {
		tools = []*mcp.Tool{}
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	withOutput := 0
	for _, t := range tools {
		if t.OutputSchema != nil {
			withOutput++
		}
	}
	pct := 0.0
	if len(tools) > 0 {
		pct = float64(int(10000*float64(withOutput)/float64(len(tools)))) / 100 // 2 decimals, no float drift
	}
	listChanged := false
	if init.Capabilities != nil && init.Capabilities.Tools != nil {
		listChanged = init.Capabilities.Tools.ListChanged
	}
	return &Snapshot{
		Server:                  name,
		URL:                     url,
		Date:                    date,
		ProtocolVersion:         init.ProtocolVersion,
		ServerInfo:              init.ServerInfo,
		ListChangedDeclared:     listChanged,
		ToolCount:               len(tools),
		OutputSchemaCoveragePct: pct,
		Tools:                   tools,
	}
}

// Write stores the snapshot at <root>/snapshots/<server>/<date>.json,
// overwriting any same-day file (re-runs within a day converge).
func (s *Snapshot) Write(root string) (string, error) {
	dir := filepath.Join(root, "snapshots", s.Server)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal snapshot %s: %w", s.Server, err)
	}
	path := filepath.Join(dir, s.Date+".json")
	return path, os.WriteFile(path, append(b, '\n'), 0o644)
}

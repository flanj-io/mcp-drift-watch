// Package snapshot defines the on-disk snapshot format and its deterministic writer.
//
// A snapshot is the raw contract surface of one MCP server at one observation.
// Its CONTENT deliberately carries no time-of-day and no ordering that depends
// on the server's response order, so a re-run within the same day serializes
// byte-identically unless the server itself changed (idempotency requirement,
// v0.5 spec §4 F) — which is exactly what lets WriteAt skip a no-op re-run.
// Time-of-day lives in the FILENAME when a day holds more than one observation.
package snapshot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/flanj-io/mcp-drift-watch/internal/expand"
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
	// Expanded is the catalog resolved behind discovery meta-tools, for a
	// server with a `discovery:` block (brief 2026-09-17 §2.3). Tools above
	// stays the surface exactly as served, meta-tools included, so every
	// ordinary server's snapshot is byte-identical to before this field
	// existed. Nil for ordinary servers.
	Expanded *expand.Result `json:"expanded,omitempty"`
}

// PreviousExpandedNames returns the domain tool names of the latest stored
// snapshot's expanded catalog for a server — what an exact-name lookup may
// confirm is gone. Nil when there is no such snapshot.
func PreviousExpandedNames(root, server string) []string {
	p, err := latestPath(filepath.Join(root, "snapshots", server))
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var s struct {
		Expanded *struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"expanded"`
	}
	if json.Unmarshal(b, &s) != nil || s.Expanded == nil {
		return nil
	}
	var out []string
	for _, t := range s.Expanded.Tools {
		out = append(out, t.Name)
	}
	return out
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

// Write stores the snapshot under <root>/snapshots/<server>/ using the current
// UTC time as the run key. See WriteAt.
func (s *Snapshot) Write(root string) (string, error) {
	return s.WriteAt(root, time.Now().UTC())
}

// WriteAt stores the snapshot and returns the path it is recorded at.
//
// A snapshot is NEVER overwritten. The first observation of a calendar day is
// <date>.json; a later run on the same day writes <date>T<HHMMSS>Z.json, and
// only when the contract surface actually differs from the most recent stored
// snapshot — an unchanged re-run writes nothing and returns the existing path,
// which preserves the documented idempotency ("a re-run within the same day is
// byte-identical unless the server itself changed").
//
// Not overwriting is what makes "classify the latest against the previous"
// well defined at any cadence. It used to overwrite, so a second run replaced
// the first: on 2026-08-28 neon served 101 tools at 03:49 and 35 at 16:41, the
// evening run replaced the morning snapshot, and 323 already-classified changes
// were left in data/changes.jsonl with no evidence behind them while the next
// day recorded the same migration all over again.
//
// The names sort lexicographically into observation order, because "<date>"
// sorts before "<date>T...", so the classifier's chain needs no date parsing.
func (s *Snapshot) WriteAt(root string, now time.Time) (string, error) {
	dir := filepath.Join(root, "snapshots", s.Server)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal snapshot %s: %w", s.Server, err)
	}
	b = append(b, '\n')

	path := filepath.Join(dir, s.Date+".json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path, os.WriteFile(path, b, 0o644)
	} else if err != nil {
		return "", err
	}

	// A file for this date already exists, so this is a re-run. Record a new
	// observation only if the surface actually moved.
	latest, err := latestPath(dir)
	if err != nil {
		return "", err
	}
	if prev, err := os.ReadFile(latest); err == nil && bytes.Equal(prev, b) {
		return latest, nil
	} else if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	path = filepath.Join(dir, s.Date+"T"+now.Format("150405")+"Z.json")
	return path, os.WriteFile(path, b, 0o644)
}

// latestPath returns the most recent snapshot file in dir by name order, which
// is observation order (see WriteAt).
func latestPath(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return "", os.ErrNotExist
	}
	sort.Strings(names)
	return filepath.Join(dir, names[len(names)-1]), nil
}

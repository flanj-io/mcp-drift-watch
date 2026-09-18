package site

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Export names one file published beside the page. The list is what the
// JSON-LD distribution and the footer describe, so a reader and a crawler are
// told about the same files that were actually written.
type Export struct {
	// Path is relative to the page's directory, and to the site root.
	Path string
	// Format is the MIME type a crawler needs to fetch it usefully.
	Format string
	// Description says what is in it, in one sentence.
	Description string
}

// exports is the fixed list. The snapshot pairs are described once as a
// pattern rather than listed: a few hundred files, all of the same shape.
var exports = []Export{
	{"changes.jsonl", "application/x-ndjson",
		"The committed record, verbatim: one JSON line per reported finding, with its kind, its severity and before/after fragments."},
	{"findings.json", "application/json",
		"The rows this page renders: every reported finding over the reported servers, folded per field per day, with the anchor and the two snapshot keys behind each."},
	{"summary.json", "application/json",
		"The rollup the page is built from: per-server and total counters, change events, the reported subset, declared exclusions, the coverage, reachability and protocol-version census."},
	{"servers.json", "application/json",
		"The servers table as rendered, with each endpoint and, for anonymous servers, the probe command."},
	{"rules.json", "application/json",
		"Every classifier rule id, its kind and severity, what triggers it and its consequence for a caller."},
	{"status/", "application/json",
		"One file per run day: the reachability of every watched server that day, as recorded."},
	{"snapshots/", "application/json",
		"The contracts as served, for both sides of every finding on this page: snapshots/<server>/<key>.json."},
}

// Exports returns the published-file list for the template and the JSON-LD.
func (p *Page) Exports() []Export { return exports }

// findingRow is one row of findings.json — the rendered row, with the raw
// fragments rather than their string form so a consumer gets JSON, not JSON
// inside a string.
type findingRow struct {
	Anchor       string `json:"anchor"`
	Server       string `json:"server"`
	Date         string `json:"date"`
	PrevDate     string `json:"prev_date"`
	Key          string `json:"snapshot_key"`
	PrevKey      string `json:"prev_snapshot_key"`
	Snapshot     string `json:"snapshot"`
	PrevSnapshot string `json:"prev_snapshot"`
	// Kind and Severity are the two independent fields of ruling R-A; the
	// single `class` field they replace mixed them.
	Kind         string `json:"kind"`
	Severity     string `json:"severity"`
	Rule         string `json:"rule"`
	Tool         string `json:"tool"`
	FieldPath    string `json:"field_path,omitempty"`
	Before       any    `json:"before,omitempty"`
	After        any    `json:"after,omitempty"`
	Sequence     []any  `json:"sequence,omitempty"`
	Observations int    `json:"observations"`
	Lines        int    `json:"lines"`
	Unstable     bool   `json:"unstable,omitempty"`
	Credentialed bool   `json:"credentialed"`
	URL          string `json:"url"`
}

type serverRowJSON struct {
	Server          string `json:"server"`
	URL             string `json:"url"`
	Tier            string `json:"tier,omitempty"`
	Credentialed    bool   `json:"credentialed"`
	DaysObserved    int    `json:"days_observed"`
	ComparisonPairs int    `json:"comparison_pairs"`
	ComparisonDays  int    `json:"comparison_days"`
	// Change events by each event's HIGHEST severity (R-D), then rows.
	Events          int    `json:"change_events"`
	EventsBreaking  int    `json:"events_breaking"`
	EventsWarning   int    `json:"events_warning"`
	EventsInfo      int    `json:"events_info"`
	Rows            int    `json:"rows"`
	Coverage        string `json:"output_schema_coverage"`
	ProtocolVersion string `json:"protocol_version,omitempty"`
	Probe           string `json:"probe,omitempty"`
}

type ruleJSON struct {
	Rule
	Count int `json:"count"`
}

// statusFile matches the run records under data/status.
var statusFile = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\.json$`)

// WriteExports publishes the data behind the page into dir, beside the page:
// the record and the rollup verbatim, the rendered rows and tables as JSON,
// the run records, and the two snapshots behind every rendered finding. It
// fails on a referenced snapshot that is missing — the record derives from
// disk, so that is corruption, not a gap to paper over.
func WriteExports(root, dir string, p *Page) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(root, "data", "changes.jsonl"), filepath.Join(dir, "changes.jsonl")); err != nil {
		return err
	}
	// summary.json carries no internal field (classify writes those to
	// data/internal/, which is never exported), so it is published verbatim.
	if err := copyFile(filepath.Join(root, "data", "summary.json"), filepath.Join(dir, "summary.json")); err != nil {
		return err
	}

	entries, err := os.ReadDir(filepath.Join(root, "data", "status"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !statusFile.MatchString(e.Name()) {
			continue
		}
		if err := copyPublic(filepath.Join(root, "data", "status", e.Name()), filepath.Join(dir, "status", e.Name())); err != nil {
			return err
		}
	}

	// Every rendered finding names two snapshots; both are published.
	want := map[string]bool{}
	for _, f := range p.Findings {
		want[f.PrevSnapshot] = true
		want[f.Snapshot] = true
	}
	paths := make([]string, 0, len(want))
	for path := range want {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		if err := copyFile(filepath.Join(root, filepath.FromSlash(rel)), filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("snapshot behind a rendered finding: %w", err)
		}
	}

	rows := make([]findingRow, 0, len(p.Findings))
	for _, f := range p.Findings {
		rows = append(rows, findingRow{
			Anchor: f.Anchor, Server: f.Server, Date: f.Date, PrevDate: f.PrevDate,
			Key: f.Key, PrevKey: f.PrevKey, Snapshot: f.Snapshot, PrevSnapshot: f.PrevSnapshot,
			Kind: f.ChangeKind, Severity: f.Severity, Rule: f.Rule, Tool: f.Tool, FieldPath: f.FieldPath,
			Before: f.BeforeValue, After: f.AfterValue, Sequence: f.SequenceValues,
			Observations: f.Observations, Lines: f.Lines, Unstable: f.Unstable,
			Credentialed: f.Authed, URL: p.SiteURL + "#" + f.Anchor,
		})
	}
	if err := writeJSON(filepath.Join(dir, "findings.json"), map[string]any{
		"as_of":             p.AsOfDate,
		"site":              p.SiteURL,
		"classifier":        map[string]string{"module": p.ClassifierModule, "version": p.ClassifierVersion},
		"rows_total":        p.FindingsTotal,
		"rows_shown":        p.FindingsShown,
		"comparison_days":   p.Reported.ComparisonDays,
		"signal_events":     p.SignalEvents,
		"signal_events_pct": p.RatePct,
		"change_events":     p.EventsTotal,
		"events_by_severity": map[string]int{
			"breaking": p.EventsBreaking, "warning": p.EventsWarning, "info": p.EventsInfo,
		},
		"observations_folded": p.ComparisonsCollapsed,
		"rows":                rows,
	}); err != nil {
		return err
	}

	servers := make([]serverRowJSON, 0, len(p.Servers))
	for _, s := range p.Servers {
		servers = append(servers, serverRowJSON{
			Server: s.Server, URL: s.URL, Tier: s.Tier, Credentialed: s.Authed,
			DaysObserved: s.DaysObserved, ComparisonPairs: s.ComparisonPairs, ComparisonDays: s.ComparisonDays,
			Events: s.Events, EventsBreaking: s.EventsBreaking, EventsWarning: s.EventsWarning,
			EventsInfo: s.EventsInfo, Rows: s.Rows,
			Coverage: s.Coverage, ProtocolVersion: s.ProtocolVersion, Probe: s.Probe,
		})
	}
	if err := writeJSON(filepath.Join(dir, "servers.json"), servers); err != nil {
		return err
	}

	counts := map[string]int{}
	for _, r := range p.Rules {
		counts[r.Rule] = r.Count
	}
	rs := make([]ruleJSON, 0, len(rules))
	for _, r := range AllRules() {
		rs = append(rs, ruleJSON{Rule: r, Count: counts[r.ID]})
	}
	return writeJSON(filepath.Join(dir, "rules.json"), rs)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// probeCommand is the copy-pasteable anonymous check for a server: the same
// tools/list the watch sends, minus initialize. It reads a JSON body or an
// SSE frame, because servers answer with either; a server that answers
// "Session ID required" insists on initialize first and is alive, which is
// itself the answer. Empty for a URL that cannot be quoted safely.
func probeCommand(url string) string {
	if url == "" || strings.ContainsAny(url, "'\n\r") {
		return ""
	}
	return "curl -sS '" + url + "' -H 'content-type: application/json' " +
		"-H 'accept: application/json, text/event-stream' -H 'mcp-protocol-version: 2025-06-18' " +
		`--data '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}' ` +
		`| sed -n 's/^data: //p; t; /^{/p' | jq '.result.tools[].name'`
}

// internalKeys are fields the record keeps for us and the site never
// publishes. R-E (Idan, 2026-09-17): which servers sit behind meta-tools, and
// how many, is tracked internally and NOT published — a published per-server
// tier is that share with the division left to the reader.
var internalKeys = map[string]bool{
	"meta_gated": true, "meta_gated_candidates": true, "meta_reason": true,
	"discovery_requests": true, "discovery_budget": true,
}

// copyPublic copies a JSON file with every internal key removed, at any depth.
// Everything else is published as recorded.
func copyPublic(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	var strip func(any) any
	strip = func(x any) any {
		switch t := x.(type) {
		case map[string]any:
			for k := range t {
				if internalKeys[k] {
					delete(t, k)
				} else {
					t[k] = strip(t[k])
				}
			}
		case []any:
			for i := range t {
				t[i] = strip(t[i])
			}
		}
		return x
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return writeJSON(dst, strip(v))
}

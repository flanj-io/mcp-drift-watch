package classify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// --- fixture helpers -------------------------------------------------------
//
// Each scenario builds a whole root (servers.yaml + data/status + snapshots)
// and runs the real pipeline, so the report assertions cover buildSummary's
// arithmetic as well as the rendering.

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tool(name string) map[string]any {
	return map[string]any{
		"name":        name,
		"description": name + " does a thing",
		"inputSchema": map[string]any{"type": "object"},
	}
}

func writeSnapshot(t *testing.T, root, server, date string, tools []map[string]any) {
	t.Helper()
	writeJSONFile(t, filepath.Join(root, "snapshots", server, date+".json"), map[string]any{
		"server":                  server,
		"url":                     "https://" + server + ".example/mcp",
		"date":                    date,
		"protocolVersion":         "2025-06-18",
		"serverInfo":              map[string]any{"name": server, "version": "1.0.0"},
		"listChangedDeclared":     false,
		"toolCount":               len(tools),
		"outputSchemaCoveragePct": 0,
		"tools":                   tools,
	})
}

type st struct {
	server, status, detail string
	authed                 bool
}

func writeStatus(t *testing.T, root, date string, entries []st) {
	t.Helper()
	var out []map[string]any
	for _, e := range entries {
		m := map[string]any{
			"server": e.server,
			"url":    "https://" + e.server + ".example/mcp",
			"status": e.status,
			"authed": e.authed,
		}
		if e.detail != "" {
			m["detail"] = e.detail
		}
		out = append(out, m)
	}
	writeJSONFile(t, filepath.Join(root, "data", "status", date+".json"), out)
}

// writeSeed writes a servers.yaml holding each entry's last UNAUTHENTICATED
// probe verdict — the input the report footer counts.
func writeSeed(t *testing.T, root string, verdicts map[string]string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("servers:\n")
	names := make([]string, 0, len(verdicts))
	for n := range verdicts {
		names = append(names, n)
	}
	// deterministic file, order is irrelevant to the reader
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	for _, n := range names {
		fmt.Fprintf(&b, "  - name: %s\n    url: https://%s.example/mcp\n    transport: streamable-http\n    auth: none\n    first_seen: \"2026-08-24\"\n    status: %s\n", n, n, verdicts[n])
	}
	if err := os.WriteFile(filepath.Join(root, "servers.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runReport(t *testing.T, root string) (string, *Summary) {
	t.Helper()
	res, err := Run(root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "REPORT.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b), res.Summary
}

// mainTableRows returns the server name of every row of REPORT.md's main
// table, so tests can assert exactly who is and is not listed.
func mainTableRows(md string) []string {
	var rows []string
	rowRE := regexp.MustCompile(`^\| ([a-z0-9-]+) \| \d+ \| \d+ \|`)
	for _, line := range strings.Split(md, "\n") {
		if m := rowRE.FindStringSubmatch(line); m != nil {
			rows = append(rows, m[1])
		}
	}
	return rows
}

func mustContain(t *testing.T, md string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(md, w) {
			t.Errorf("REPORT.md missing %q\n---\n%s", w, md)
		}
	}
}

func mustNotContain(t *testing.T, md string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if strings.Contains(md, w) {
			t.Errorf("REPORT.md unexpectedly contains %q\n---\n%s", w, md)
		}
	}
}

// --- (i) zero reachable servers -------------------------------------------

func TestReportZeroReachableServers(t *testing.T) {
	root := t.TempDir()
	writeSeed(t, root, map[string]string{"locked": statusAuthRequired, "gone": statusDead})
	writeStatus(t, root, "2026-08-27", []st{
		{server: "locked", status: "auth-required", detail: "Unauthorized"},
		{server: "gone", status: "unreachable", detail: "timeout after 1m30s"},
	})

	md, sum := runReport(t, root)

	if rows := mainTableRows(md); len(rows) != 0 {
		t.Errorf("main table should be empty, got rows %v", rows)
	}
	mustContain(t, md,
		"**No server currently qualifies for the table**",
		"**No drift rate computable yet**",
		"1 of 2 candidate servers refuse unauthenticated `tools/list` (OAuth/401/403). 1 unreachable.",
	)
	// An auth_required server must never reach the main table.
	mustNotContain(t, md, "| locked |", "| gone |")

	if sum.Totals.Reported.Servers != 0 || sum.Totals.Reported.ComparisonPairs != 0 {
		t.Errorf("reported totals = %+v, want zero", sum.Totals.Reported)
	}
}

// The footer must count auth_required candidates even when they are the whole
// roster — this is the number that says "the sample is limited by auth, not by
// our effort".
func TestReportFooterCountsAllAuthRequired(t *testing.T) {
	root := t.TempDir()
	writeSeed(t, root, map[string]string{
		"a": statusAuthRequired, "b": statusAuthRequired, "c": statusAuthRequired, "d": statusDead,
	})
	writeStatus(t, root, "2026-08-27", []st{
		{server: "a", status: "auth-required"},
		{server: "b", status: "auth-required"},
		{server: "c", status: "auth-required"},
		{server: "d", status: "unreachable"},
	})

	md, _ := runReport(t, root)
	mustContain(t, md, "3 of 4 candidate servers refuse unauthenticated `tools/list` (OAuth/401/403). 1 unreachable.")
}

// --- (ii) reachable, but zero comparison pairs -----------------------------

func TestReportReachableButNoComparisonPairs(t *testing.T) {
	root := t.TempDir()
	writeSeed(t, root, map[string]string{"alpha": statusReachable, "locked": statusAuthRequired})
	writeStatus(t, root, "2026-08-27", []st{
		{server: "alpha", status: "ok"},
		{server: "locked", status: "auth-required", detail: "Unauthorized"},
	})
	writeSnapshot(t, root, "alpha", "2026-08-27", []map[string]any{tool("one")})

	md, sum := runReport(t, root)

	if rows := mainTableRows(md); len(rows) != 1 || rows[0] != "alpha" {
		t.Fatalf("main table rows = %v, want [alpha]", rows)
	}
	mustContain(t, md,
		"| alpha | 1 | 0 | 0 | 0 | 0 |",
		"**No drift rate computable yet**",
		"1 of 2 candidate servers refuse unauthenticated `tools/list` (OAuth/401/403). 0 unreachable.",
	)
	mustNotContain(t, md, "| locked |")

	if sum.Totals.Reported.Servers != 1 || sum.Totals.Reported.ComparisonPairs != 0 {
		t.Errorf("reported = %+v, want 1 server / 0 pairs", sum.Totals.Reported)
	}
}

// --- (iii) mixed -----------------------------------------------------------

func TestReportMixedRoster(t *testing.T) {
	root := t.TempDir()
	writeSeed(t, root, map[string]string{
		"alpha":  statusReachable,    // anonymous-reachable, 3 days
		"bravo":  statusAuthRequired, // refuses anonymously AND in the daily run
		"credit": statusAuthRequired, // refuses anonymously, snapshots with a token
		"delta":  statusDead,
	})
	writeStatus(t, root, "2026-08-27", []st{
		{server: "alpha", status: "ok"},
		{server: "bravo", status: "auth-required", detail: "Unauthorized"},
		{server: "credit", status: "ok", authed: true},
		{server: "delta", status: "unreachable", detail: "timeout after 1m30s"},
	})

	// alpha: 3 days, one added tool on day 2 → exactly one NON_BREAKING change.
	writeSnapshot(t, root, "alpha", "2026-08-25", []map[string]any{tool("one")})
	writeSnapshot(t, root, "alpha", "2026-08-26", []map[string]any{tool("one"), tool("two")})
	writeSnapshot(t, root, "alpha", "2026-08-27", []map[string]any{tool("one"), tool("two")})
	// credit: 2 days, unchanged → one comparison pair, zero changes.
	writeSnapshot(t, root, "credit", "2026-08-26", []map[string]any{tool("charge")})
	writeSnapshot(t, root, "credit", "2026-08-27", []map[string]any{tool("charge")})

	md, sum := runReport(t, root)

	rows := mainTableRows(md)
	if len(rows) != 2 || rows[0] != "alpha" || rows[1] != "credit" {
		t.Fatalf("main table rows = %v, want [alpha credit]", rows)
	}
	// bravo refuses in the daily run too, so it has no observations and must be
	// absent; delta is unreachable and must be absent.
	mustNotContain(t, md, "| bravo |", "| delta |")

	mustContain(t, md,
		"| alpha | 3 | 2 | 0 | 1 | 0 |",
		"| credit | 2 | 1 | 0 | 0 | 0 |",
		// 1 additive change over 3 server-days: the published rate (breaking or
		// wording, per day) is 0 of 3; the all-classes pair share is 1 of 3, and
		// no mean per server-day is stated anywhere.
		"**0 of 3 comparison days carried a breaking or wording change (0%)**",
		"1 of 3 comparison pairs carried a change of any class (33.33%)",
		"**1 classified changes across 3 server-days compared**",
		// Two servers contribute 3 server-days over only 3 calendar days.
		"Watching since **2026-08-25**, 3 calendar days",
		"2 of 4 candidate servers refuse unauthenticated `tools/list` (OAuth/401/403). 1 unreachable.",
		"1 of those 2 are snapshotted daily with credentials attached.",
	)
	mustNotContain(t, md, "No drift rate computable yet", "per server-day)")

	if sum.Totals.CalendarDays != 3 || sum.FirstDate != "2026-08-25" {
		t.Errorf("calendar age = %s / %d days, want 2026-08-25 / 3",
			sum.FirstDate, sum.Totals.CalendarDays)
	}
	rep := sum.Totals.Reported
	if rep.Servers != 2 || rep.ComparisonPairs != 3 || rep.Changes != 1 || rep.PairsWithChanges != 1 {
		t.Errorf("reported = %+v, want 2 servers / 3 pairs / 1 change / 1 pair-with-changes", rep)
	}
	if rep.SignalDays != 0 {
		t.Errorf("signal days = %d, want 0 — an additive change is not signal", rep.SignalDays)
	}
	c := sum.Totals.Candidates
	if c.Total != 4 || c.AuthRequired != 2 || c.Dead != 1 || c.SnapshottingWithCredentials != 1 {
		t.Errorf("candidates = %+v, want 4 / 2 auth / 1 dead / 1 with-creds", c)
	}
}

// A server that snapshotted historically but is refusing today drops out of
// the table: its status is the honest latest one, and a stale row would imply
// live coverage we do not have.
func TestReportDropsServerThatWentAuthRequired(t *testing.T) {
	root := t.TempDir()
	writeSeed(t, root, map[string]string{"faded": statusAuthRequired})
	writeStatus(t, root, "2026-08-27", []st{
		{server: "faded", status: "auth-required", detail: "Unauthorized"},
	})
	writeSnapshot(t, root, "faded", "2026-08-25", []map[string]any{tool("one")})
	writeSnapshot(t, root, "faded", "2026-08-26", []map[string]any{tool("one"), tool("two")})

	md, sum := runReport(t, root)

	if rows := mainTableRows(md); len(rows) != 0 {
		t.Errorf("main table rows = %v, want none", rows)
	}
	mustContain(t, md, "**No drift rate computable yet**")
	// The history is retained as data even though it is not reported on.
	if sum.Totals.ComparisonPairs != 1 || sum.Totals.TotalChanges != 1 {
		t.Errorf("dataset-wide totals lost history: pairs=%d changes=%d",
			sum.Totals.ComparisonPairs, sum.Totals.TotalChanges)
	}
	if sum.Totals.Reported.ComparisonPairs != 0 {
		t.Errorf("reported pairs = %d, want 0", sum.Totals.Reported.ComparisonPairs)
	}
}

// Without servers.yaml the footer still has to be computed, falling back to
// the live status rather than printing nothing.
func TestReportFooterFallsBackToLiveStatus(t *testing.T) {
	root := t.TempDir()
	writeStatus(t, root, "2026-08-27", []st{
		{server: "alpha", status: "ok"},
		{server: "locked", status: "auth-required"},
		{server: "gone", status: "unreachable"},
	})
	writeSnapshot(t, root, "alpha", "2026-08-27", []map[string]any{tool("one")})

	md, _ := runReport(t, root)
	mustContain(t, md, "1 of 3 candidate servers refuse unauthenticated `tools/list` (OAuth/401/403). 1 unreachable.")
}

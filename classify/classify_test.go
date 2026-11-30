package classify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"bytes"
	"github.com/flanj-io/collector/contract"
)

// tempRoot copies the fixture tree (3 synthetic snapshot days + a status file)
// into a fresh temp dir so runs can mutate it.
func tempRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "root"))); err != nil {
		t.Fatal(err)
	}
	return dir
}

func key(l Line) string {
	return strings.Join([]string{l.Date, l.PrevDate, l.Server, l.Kind, l.Severity, l.Rule, l.Tool, l.FieldPath}, "|")
}

// TestFixtureBattery: the synthetic previous-snapshot fixture must classify
// correctly — at least one case per class, including a rename with
// co-occurring description + output changes surfacing under the new id.
// Day 2→3 is identical, so it must contribute zero lines.
func TestFixtureBattery(t *testing.T) {
	root := tempRoot(t)
	res, err := Run(root)
	if err != nil {
		t.Fatal(err)
	}

	// Each line is date|prev|server|KIND|SEVERITY|rule|tool|field — the two
	// axes of the kind/severity split, where a single class used to sit.
	want := []string{
		// pair 2026-08-01 → 2026-08-02, classifier's deterministic order
		"2026-08-02|2026-08-01|synthetic|catalog|BREAKING|operation-renamed|create_refund|",
		"2026-08-02|2026-08-01|synthetic|wording|WARNING|description-changed|get_balance|description",
		"2026-08-02|2026-08-01|synthetic|input|WARNING|input-required-property-added|get_balance|input.currency_filter",
		"2026-08-02|2026-08-01|synthetic|output|BREAKING|output-property-type-changed|get_balance|output.amount",
		// output enum GAINED a value: WARNING since 2026-09-17, not additive.
		"2026-08-02|2026-08-01|synthetic|output|WARNING|output-enum-value-added|get_balance|output.currency",
		"2026-08-02|2026-08-01|synthetic|catalog|BREAKING|operation-removed|old_tool|",
		// rename co-occurrence: description + output diffs under the NEW id
		"2026-08-02|2026-08-01|synthetic|wording|WARNING|description-changed|refund_create|description",
	}
	// FOUR fixture changes are deliberately ABSENT from that list, and their
	// absence is the assertion: additive changes are not reported, so
	// input-optional-property-added (list_transactions.cursor),
	// output-schema-declared (list_transactions.output), operation-added
	// (new_tool) and output-optional-property-added (refund_create.status)
	// produce no row at all. They were 1,507 of the 1,934 rows the published
	// record carried before additive changes stopped being reported.
	notWant := []string{
		"input-optional-property-added", "output-schema-declared",
		"operation-added", "output-optional-property-added",
	}

	lines, err := readChanges(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range lines {
		got = append(got, key(l))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("classified lines mismatch\n got: %s\nwant: %s",
			strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
	for _, rule := range notWant {
		for _, l := range lines {
			if l.Rule == rule {
				t.Errorf("additive rule %q must not be reported; got %s", rule, key(l))
			}
		}
	}
	if res.LinesAdded != len(want) || res.LinesTotal != len(want) {
		t.Fatalf("added=%d total=%d, want both %d", res.LinesAdded, res.LinesTotal, len(want))
	}

	// Spot-check fragments: the rename carries old→new ids; the type change
	// carries keyword fragments, never whole schemas.
	byKey := map[string]Line{}
	for _, l := range lines {
		byKey[l.Rule+"|"+l.Tool] = l
	}
	ren := byKey["operation-renamed|create_refund"]
	if ren.Before != "create_refund" || ren.After != "refund_create" {
		t.Fatalf("rename fragments: before=%v after=%v", ren.Before, ren.After)
	}
	tc := byKey["output-property-type-changed|get_balance"]
	if !reflect.DeepEqual(tc.Before, map[string]any{"type": "number"}) ||
		!reflect.DeepEqual(tc.After, map[string]any{"type": "string"}) {
		t.Fatalf("type-change fragments: before=%v after=%v", tc.Before, tc.After)
	}

	// Summary honesty: full roster (union of status file + snapshots), honest
	// statuses, per-class counters, and the no-op day counted as a pair.
	s := res.Summary
	if s.AsOfDate != "2026-08-03" {
		t.Fatalf("as_of_date = %s", s.AsOfDate)
	}
	if s.Totals.Servers != 3 || s.Totals.Reachable != 1 || s.Totals.AuthRequired != 1 || s.Totals.Dead != 1 {
		t.Fatalf("totals roster: %+v", s.Totals)
	}
	if s.Totals.ComparisonPairs != 2 { // 01→02 and 02→03 (the no-op pair)
		t.Fatalf("server-days compared = %d, want 2", s.Totals.ComparisonPairs)
	}
	// The dataset's AGE is a calendar count, never a sum across servers.
	if s.FirstDate != "2026-08-01" || s.Totals.CalendarDays != 3 {
		t.Fatalf("calendar age: first=%s days=%d, want 2026-08-01 / 3",
			s.FirstDate, s.Totals.CalendarDays)
	}
	var syn *ServerSummary
	for i := range s.Servers {
		if s.Servers[i].Server == "synthetic" {
			syn = &s.Servers[i]
		}
	}
	if syn == nil {
		t.Fatal("synthetic missing from summary")
	}
	if syn.DaysObserved != 3 || syn.FirstDate != "2026-08-01" || syn.LastDate != "2026-08-03" {
		t.Fatalf("synthetic observation window: %+v", syn)
	}
	// Both kind/severity axes, counted independently — and the kind counts do NOT
	// reproduce the severity counts, which is the property the two-axis split exists for.
	wantSev := map[string]int{"BREAKING": 3, "WARNING": 4}
	if !reflect.DeepEqual(syn.RowsBySeverity, wantSev) {
		t.Fatalf("rows_by_severity = %v, want %v", syn.RowsBySeverity, wantSev)
	}
	wantKind := map[string]int{"catalog": 2, "input": 1, "output": 2, "wording": 2}
	if !reflect.DeepEqual(syn.RowsByKind, wantKind) {
		t.Fatalf("rows_by_kind = %v, want %v", syn.RowsByKind, wantKind)
	}
	if syn.TotalRows != 7 {
		t.Fatalf("total_rows = %d, want 7", syn.TotalRows)
	}
	// Event counting: all seven rows fall on ONE day for ONE server, so they are ONE
	// change event — and its severity is the HIGHEST in it, not a tally.
	if syn.ChangeEvents != 1 || !reflect.DeepEqual(syn.EventsBySeverity, map[string]int{"BREAKING": 1}) {
		t.Fatalf("change_events = %d by severity %v, want 1 BREAKING event",
			syn.ChangeEvents, syn.EventsBySeverity)
	}
	if syn.OutputSchemaCoveragePct == nil || *syn.OutputSchemaCoveragePct != 75 {
		t.Fatalf("coverage from latest snapshot: %+v", syn.OutputSchemaCoveragePct)
	}

	// REPORT.md renders the row and the honest non-ok details.
	rep, err := os.ReadFile(filepath.Join(root, "REPORT.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, wantStr := range []string{
		// Events column first, rows last: the event is the unit.
		"| synthetic | 3 | 2 | 1 | 1 | 0 | 0 | 7 | 75% | no |",
		"classifier `github.com/flanj-io/collector`@",
		// Seven reported findings over 2 server-days compared, all on ONE day
		// for ONE server — so ONE change event, and the published rate is 1
		// of 2. The event's severity is BREAKING (its highest), even though
		// four of its seven rows are WARNING: an event is not a tally.
		"**1 of 2 comparison days carried a WARNING-or-BREAKING change event (50%)**",
		"Of the 1 change events in the record, **1 are BREAKING**, 0 WARNING and 0 INFO",
		"Underneath them sit 7 reported findings: 2 catalog/BREAKING · 1 input/WARNING · 1 output/BREAKING · 1 output/WARNING · 2 wording/WARNING",
		"Additive changes — a new tool, a new optional parameter, a widened input, a newly declared output schema — are not reported at all.",
		// Calendar age is stated separately from the server-day sums: the
		// fixture is 3 days old, not "2 comparisons" old.
		"Watching since **2026-08-01**, 3 calendar days",
		"1 of 3 candidate servers refuse unauthenticated `tools/list` (OAuth/401/403). 1 unreachable.",
	} {
		if !strings.Contains(string(rep), wantStr) {
			t.Fatalf("REPORT.md missing %q\n---\n%s", wantStr, rep)
		}
	}
	// Servers with no observations never dilute the main table.
	for _, unwanted := range []string{"| gone-server |", "| locked-server |"} {
		if strings.Contains(string(rep), unwanted) {
			t.Fatalf("REPORT.md must not list %q\n---\n%s", unwanted, rep)
		}
	}
}

// TestIdempotentRerun: running classify again the same day must change no
// byte of any artifact — no duplicated changes.jsonl lines, identical report.
func TestIdempotentRerun(t *testing.T) {
	root := tempRoot(t)
	if _, err := Run(root); err != nil {
		t.Fatal(err)
	}
	read := func() map[string][]byte {
		out := map[string][]byte{}
		for _, f := range []string{"data/changes.jsonl", "data/summary.json", "REPORT.md"} {
			b, err := os.ReadFile(filepath.Join(root, f))
			if err != nil {
				t.Fatal(err)
			}
			out[f] = b
		}
		return out
	}
	first := read()

	res, err := Run(root)
	if err != nil {
		t.Fatal(err)
	}
	if res.LinesAdded != 0 {
		t.Fatalf("re-run appended %d lines, want 0", res.LinesAdded)
	}
	second := read()
	for f, b := range first {
		if string(second[f]) != string(b) {
			t.Fatalf("%s changed across an identical re-run", f)
		}
	}
}

// TestParseRealSnapshots: every stored real vendor snapshot must round-trip
// through the collector's parser — both the wrapped shape ({"tools": [...]},
// which is how snapshot files store it) and the bare-array shape.
func TestParseRealSnapshots(t *testing.T) {
	realRoot := filepath.Join("..", "snapshots")
	servers, err := os.ReadDir(realRoot)
	if os.IsNotExist(err) {
		t.Skip("../snapshots not present")
	}
	if err != nil {
		t.Fatal(err)
	}
	tested := 0
	for _, srv := range servers {
		if !srv.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(realRoot, srv.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !snapFileRe.MatchString(f.Name()) {
				continue
			}
			path := filepath.Join(realRoot, srv.Name(), f.Name())
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var meta struct {
				ToolCount int             `json:"toolCount"`
				Tools     json.RawMessage `json:"tools"`
			}
			if err := json.Unmarshal(b, &meta); err != nil {
				t.Fatalf("%s: %v", path, err)
			}

			// Wrapped shape: the snapshot file itself.
			wrapped, err := contract.ParseToolsList(b)
			if err != nil {
				t.Fatalf("%s wrapped parse: %v", path, err)
			}
			if len(wrapped) != meta.ToolCount {
				t.Fatalf("%s: parsed %d tools, file declares %d", path, len(wrapped), meta.ToolCount)
			}

			// Bare-array shape: the same tools without the envelope.
			bare, err := contract.ParseToolsList(meta.Tools)
			if err != nil {
				t.Fatalf("%s bare parse: %v", path, err)
			}
			if !reflect.DeepEqual(wrapped, bare) {
				t.Fatalf("%s: wrapped and bare parses disagree", path)
			}

			c, err := contract.FromToolsList(wrapped, srv.Name(), "test", "test")
			if err != nil {
				t.Fatalf("%s normalize: %v", path, err)
			}
			if len(c.Operations) != meta.ToolCount {
				t.Fatalf("%s: %d operations from %d tools", path, len(c.Operations), meta.ToolCount)
			}
			if c.Version.ContentHash == "" {
				t.Fatalf("%s: contract not finished (no content hash)", path)
			}
			tested++
		}
	}
	if tested == 0 {
		t.Fatal("no real snapshots found to test")
	}
	fmt.Printf("parsed %d real vendor snapshots\n", tested)
}

// TestChangesFileIsDerived: a line that can no longer be derived from the
// snapshots on disk must disappear from the record. The file used to be
// append-only, which cannot express a retraction — that is how 323 changes
// survived the snapshot they were classified against (2026-08-28, neon) and
// double-counted a migration the next day.
func TestChangesFileIsDerived(t *testing.T) {
	root := tempRoot(t)
	if _, err := Run(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "data", "changes.jsonl")
	clean, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Splice in a finding no snapshot pair supports.
	orphan := `{"date":"2026-08-02","prev_date":"2026-08-01","server":"synthetic","class":"BREAKING","rule":"operation-removed","tool":"ghost"}`
	if err := os.WriteFile(path, append(append([]byte(orphan), '\n'), clean...), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Run(root)
	if err != nil {
		t.Fatal(err)
	}
	if res.LinesRemoved != 1 {
		t.Errorf("LinesRemoved = %d, want 1 — the run must report the retraction", res.LinesRemoved)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), `"ghost"`) {
		t.Error("an unreproducible line survived the run")
	}
	if !bytes.Equal(after, clean) {
		t.Error("rewriting the record did not restore it to exactly what the snapshots derive")
	}
}

// TestIntraDayObservationsAreChained: with more than one observation in a day,
// each snapshot is classified against the one immediately before it — not
// against the previous DAY. Days observed still counts days; comparison pairs
// count transitions. Conflating them would either inflate "server-days" on the
// public page or silently drop a real comparison.
func TestIntraDayObservationsAreChained(t *testing.T) {
	root := tempRoot(t)
	dir := filepath.Join(root, "snapshots", "synthetic")
	day2, err := os.ReadFile(filepath.Join(dir, "2026-08-02.json"))
	if err != nil {
		t.Fatal(err)
	}
	// A second observation on 08-02 that rewords list_transactions.
	//
	// It used to reword get_balance — but get_balance's description ALREADY
	// changed in the 08-01 → 08-02 pair, so the "at most one wording finding
	// per tool per day" cap now swallows a second edit to the same tool on the
	// same day, and this test would pass or fail on the cap rather than on the
	// chaining it is about. list_transactions saw only additive changes in the
	// first pair, so its wording finding is uncapped. The cap itself is
	// TestWordingCappedPerToolPerDay.
	var doc map[string]any
	if err := json.Unmarshal(day2, &doc); err != nil {
		t.Fatal(err)
	}
	tools, _ := doc["tools"].([]any)
	touched := false
	for _, raw := range tools {
		tl, _ := raw.(map[string]any)
		if tl["name"] == "list_transactions" {
			tl["description"] = "reworded mid-day"
			touched = true
		}
	}
	if !touched {
		t.Fatal("fixture no longer has list_transactions; test needs updating")
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-08-02T164100Z.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Run(root)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := readChanges(root)
	if err != nil {
		t.Fatal(err)
	}
	var midday *Line
	for i := range lines {
		if lines[i].ObservedAt == "2026-08-02T164100Z" {
			midday = &lines[i]
		}
	}
	if midday == nil {
		t.Fatal("the intra-day observation produced no comparison against its predecessor")
	}
	if midday.PrevObservedAt != "2026-08-02" {
		t.Errorf("compared against %q, want the observation immediately before it", midday.PrevObservedAt)
	}
	if midday.Date != "2026-08-02" || midday.PrevDate != "2026-08-02" {
		t.Errorf("date fields = %s/%s, want both 2026-08-02", midday.PrevDate, midday.Date)
	}

	var row *ServerSummary
	for i := range res.Summary.Servers {
		if res.Summary.Servers[i].Server == "synthetic" {
			row = &res.Summary.Servers[i]
		}
	}
	if row == nil {
		t.Fatal("synthetic server missing from the summary")
	}
	if row.DaysObserved != 3 {
		t.Errorf("DaysObserved = %d, want 3 — a second observation is not a second day", row.DaysObserved)
	}
	if row.ComparisonPairs != 3 {
		t.Errorf("ComparisonPairs = %d, want 3 — four observations make three transitions", row.ComparisonPairs)
	}

	// observed_at appears exactly when it disambiguates: set if and only if one
	// side of the pair is an intra-day observation. Pairs of plain daily
	// snapshots keep the schema published before, byte for byte.
	for _, l := range lines {
		intraday := strings.Contains(l.ObservedAt, "T") || strings.Contains(l.PrevObservedAt, "T")
		if l.ObservedAt == "" && intraday {
			t.Errorf("intra-day pair lost its disambiguating keys: %+v", l)
		}
		if l.ObservedAt != "" && !intraday {
			t.Errorf("a plain day-over-day line carries observed_at needlessly: %+v", l)
		}
	}
	// The 08-01 → 08-02 pair is plain daily on both sides and must stay bare.
	bare := 0
	for _, l := range lines {
		if l.PrevDate == "2026-08-01" && l.Date == "2026-08-02" {
			bare++
			if l.ObservedAt != "" || l.PrevObservedAt != "" {
				t.Errorf("daily-cadence line gained keys it does not need: %+v", l)
			}
		}
	}
	if bare == 0 {
		t.Error("expected the untouched daily pair to still produce lines")
	}
}

// TestWordingCappedPerToolPerDay is the wording cap: two description edits to ONE
// tool on ONE day are ONE wording finding. Without it a provider who revised
// their wording twice before lunch would contribute two days' worth of drift
// to a rate whose denominator is days.
func TestWordingCappedPerToolPerDay(t *testing.T) {
	root := tempRoot(t)
	dir := filepath.Join(root, "snapshots", "synthetic")
	// get_balance's description already moves in the 08-01 → 08-02 pair. A
	// second observation on 08-02 moves it again: two edits, one day, one tool.
	day2, err := os.ReadFile(filepath.Join(dir, "2026-08-02.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(day2, &doc); err != nil {
		t.Fatal(err)
	}
	for _, raw := range doc["tools"].([]any) {
		if tl, _ := raw.(map[string]any); tl["name"] == "get_balance" {
			tl["description"] = "edited a second time the same day"
		}
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "2026-08-02T164100Z.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(root); err != nil {
		t.Fatal(err)
	}
	lines, err := readChanges(root)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, l := range lines {
		if l.Server == "synthetic" && l.Date == "2026-08-02" && l.Tool == "get_balance" &&
			l.Rule == "description-changed" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("get_balance wording findings on 2026-08-02 = %d, want exactly 1 (the cap is one per tool per day)", n)
	}
	// The FIRST of the day survives, not the last: the cap must not rewrite
	// which evidence the record carries.
	for _, l := range lines {
		if l.Tool == "get_balance" && l.Rule == "description-changed" && l.Date == "2026-08-02" {
			if l.PrevObservedAt != "" {
				t.Errorf("the surviving wording finding is the intra-day one (%q); want the first of the day", l.PrevObservedAt)
			}
		}
	}
}

// TestTrivialWordingIsNotAFinding: a description that differs only in
// punctuation is not a wording change. The real case was
// a2awire-weather/data_session_open on 2026-09-08, whose entire published
// finding was an em dash becoming a hyphen — and which was that server's only
// finding that day, so one substitution became a whole day of drift.
func TestTrivialWordingIsNotAFinding(t *testing.T) {
	root := tempRoot(t)
	dir := filepath.Join(root, "snapshots", "synthetic")
	day3, err := os.ReadFile(filepath.Join(dir, "2026-08-03.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(day3, &doc); err != nil {
		t.Fatal(err)
	}
	doc["date"] = "2026-08-04"
	found := false
	for _, raw := range doc["tools"].([]any) {
		tl, _ := raw.(map[string]any)
		if tl["name"] != "list_transactions" {
			continue
		}
		d, _ := tl["description"].(string)
		// Swap an em dash for a hyphen and add a full stop: punctuation only.
		tl["description"] = strings.ReplaceAll(d, "\u2014", "-") + "."
		found = tl["description"] != d
	}
	if !found {
		t.Skip("fixture description carries no punctuation to vary")
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "2026-08-04.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(root); err != nil {
		t.Fatal(err)
	}
	lines, err := readChanges(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.Date == "2026-08-04" {
			t.Errorf("a punctuation-only description edit produced a finding: %+v", l)
		}
	}
}

// TestNeonMigration_RenamesArePairedNotDoubled is the acceptance case for rename pairing,
// on the real snapshot pair that motivated it.
//
// On 2026-08-29 Neon migrated its whole tool surface from camelCase to
// snake_case argument names: `branchId` → `branch_id`, `databaseName` →
// `database_name`, and so on across 25 tools, while `serverInfo.version`
// stayed `1.0.0` throughout. Read as removals plus additions that is 93
// removals and 126 additions and it dominated the published dataset — 149 of
// its 213 BREAKING rows came from this ONE day. Paired, it is 86 renames and 7
// genuine removals, which is what actually happened.
//
// The expected numbers are pinned here rather than derived, so that a change
// to the pairing rule has to argue with them instead of quietly re-deriving a
// new truth.
func TestNeonMigration_RenamesArePairedNotDoubled(t *testing.T) {
	root := ".."
	const server, before, after = "neon", "2026-08-28", "2026-08-29"
	for _, k := range []string{before, after} {
		if _, err := os.Stat(filepath.Join(root, "snapshots", server, k+".json")); err != nil {
			t.Skipf("real snapshot %s/%s not present", server, k)
		}
	}
	excl, err := loadExclusions(root)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := classifyServer(root, server, []string{before, after}, excl)
	if err != nil {
		t.Fatal(err)
	}

	byRule := map[string]int{}
	for _, l := range lines {
		byRule[l.Rule]++
	}
	if got := byRule["input-property-renamed"]; got != 86 {
		t.Errorf("input-property-renamed = %d, want 86", got)
	}
	removals := byRule["input-required-property-removed"] + byRule["input-optional-property-removed"]
	if removals != 7 {
		t.Errorf("unpaired input removals = %d, want 7", removals)
	}
	// Every rename is INFO and kind input — including the ones whose new name
	// is REQUIRED, which is where the count would otherwise leak back into
	// WARNING as a "new required param".
	for _, l := range lines {
		if l.Rule != "input-property-renamed" {
			continue
		}
		if l.Kind != "input" || l.Severity != "INFO" {
			t.Errorf("rename %s/%s is %s/%s, want input/INFO", l.Tool, l.FieldPath, l.Kind, l.Severity)
			break
		}
	}
	// The event's own severity comes from the two REMOVED TOOLS, not from the
	// 86 renames. That is what makes "86 parameters renamed while
	// serverInfo.version stayed 1.0.0" a version-honesty story rather than a
	// breakage count: the renames are INFO, and the day is BREAKING for a
	// different reason.
	if got := byRule["operation-removed"]; got != 2 {
		t.Errorf("operation-removed = %d, want 2 (configure_neon_auth, list_shared_projects)", got)
	}
	var highest string
	for _, l := range lines {
		if rank(l.Severity) > rank(highest) {
			highest = l.Severity
		}
	}
	if highest != sevBreaking {
		t.Errorf("event severity = %s, want BREAKING", highest)
	}

	// And the claim the site makes about the version string, asserted against
	// the snapshots rather than trusted: 1.0.0 on both sides of the migration.
	for _, k := range []string{before, after} {
		b, err := os.ReadFile(filepath.Join(root, "snapshots", server, k+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			ServerInfo struct {
				Version string `json:"version"`
			} `json:"serverInfo"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.ServerInfo.Version != "1.0.0" {
			t.Errorf("%s serverInfo.version = %q, want 1.0.0 — the site's version-honesty claim depends on it",
				k, doc.ServerInfo.Version)
		}
	}
}

// TestApifyInferredSubtreeIsExcluded: the declared exclusion actually bites on
// the real snapshots, and only inside the declared subtree.
func TestApifyInferredSubtreeIsExcluded(t *testing.T) {
	root := ".."
	const server = "apify"
	keys, err := snapshotKeys(root, server)
	if err != nil || len(keys) < 2 {
		t.Skipf("real apify snapshots not present (%v)", err)
	}
	excl, err := loadExclusions(root)
	if err != nil {
		t.Fatal(err)
	}
	if !excl.excluded(server, "output.storages.datasets.default.itemsSchema.metadata.jsonLd") {
		t.Fatal("the declared subtree is not excluded; servers.yaml lost its exclude_field_paths")
	}
	// Segment boundary: a path that merely starts with the same characters is
	// NOT excluded. Without this an exclusion of `output.a` would silently
	// swallow `output.abc`.
	if excl.excluded(server, "output.storages.datasets.defaultX") {
		t.Error("exclusion matched across a segment boundary")
	}
	if excl.excluded("neon", "output.storages.datasets.default.itemsSchema") {
		t.Error("an exclusion declared for apify must not apply to another server")
	}

	lines, err := classifyServer(root, server, keys, excl)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if strings.HasPrefix(l.FieldPath, "output.storages.datasets.default.itemsSchema") {
			t.Fatalf("excluded subtree still classified: %+v", l)
		}
	}
	// apify's history OUTSIDE the subtree survives — the exclusion is a
	// subtree, not a server-level mute.
	unexcluded, err := classifyServer(root, server, keys, exclusions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(unexcluded) <= len(lines) {
		t.Errorf("exclusion removed nothing: %d rows with it, %d without", len(lines), len(unexcluded))
	}
	if len(lines) == 0 {
		t.Error("the exclusion silenced apify entirely; its rows outside the subtree must survive")
	}
}

// withInput is a tool whose input declares the given optional string props.
func withInput(name string, props ...string) map[string]any {
	p := map[string]any{}
	for _, n := range props {
		p[n] = map[string]any{"type": "string"}
	}
	return map[string]any{"name": name, "description": name + " does a thing",
		"inputSchema": map[string]any{"type": "object", "properties": p}}
}

// restoreCase classifies one server over the given observations and returns
// its lines.
func restoreCase(t *testing.T, obs map[string][]map[string]any) []Line {
	t.Helper()
	root := t.TempDir()
	var keys []string
	for k, tools := range obs {
		writeSnapshot(t, root, "srv", k, tools)
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines, err := classifyServer(root, "srv", keys, exclusions{})
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// TestSameDayRestore pins the same-day-restore rule: a removal restored within
// the same snapshot day is marked `restored_same_day`, its severity drops to
// WARNING (by the day's end the contract is unchanged, but callers saw it gone
// for part of the day), and the restore itself is never recorded.
func TestSameDayRestore(t *testing.T) {
	t.Run("a tool removed and restored the same day: one line, marked, WARNING", func(t *testing.T) {
		lines := restoreCase(t, map[string][]map[string]any{
			"2026-08-01":         {tool("keep"), tool("flaky")},
			"2026-08-02":         {tool("keep")},                // flaky removed (BREAKING)
			"2026-08-02T164100Z": {tool("keep"), tool("flaky")}, // … and back, same day
		})
		if len(lines) != 1 {
			t.Fatalf("got %d lines, want exactly the one removal:\n%+v", len(lines), lines)
		}
		l := lines[0]
		if l.Rule != "operation-removed" || l.Tool != "flaky" || !l.RestoredSameDay || l.Severity != "WARNING" || l.Kind != "catalog" {
			t.Errorf("line = %+v, want catalog/WARNING operation-removed marked restored_same_day", l)
		}
	})
	t.Run("restored on the NEXT day: not marked, keeps BREAKING", func(t *testing.T) {
		lines := restoreCase(t, map[string][]map[string]any{
			"2026-08-01": {tool("keep"), tool("flaky")},
			"2026-08-02": {tool("keep")},
			"2026-08-03": {tool("keep"), tool("flaky")},
		})
		if len(lines) != 1 || lines[0].RestoredSameDay || lines[0].Severity != "BREAKING" {
			t.Fatalf("lines = %+v, want one unmarked BREAKING removal — a next-day return is a separate day", lines)
		}
	})
	t.Run("an INFO input removal restored the same day stays INFO: the cap only lowers", func(t *testing.T) {
		lines := restoreCase(t, map[string][]map[string]any{
			"2026-08-01":         {withInput("t", "a", "b")},
			"2026-08-02":         {withInput("t", "a")},
			"2026-08-02T164100Z": {withInput("t", "a", "b")},
		})
		if len(lines) != 1 || !lines[0].RestoredSameDay || lines[0].Severity != "INFO" || lines[0].FieldPath != "input.b" {
			t.Fatalf("lines = %+v, want one INFO input removal marked restored", lines)
		}
	})
	t.Run("a different field coming back does not restore this one", func(t *testing.T) {
		lines := restoreCase(t, map[string][]map[string]any{
			"2026-08-01":         {tool("keep"), tool("flaky")},
			"2026-08-02":         {tool("keep")},
			"2026-08-02T164100Z": {tool("keep"), tool("other")},
		})
		if len(lines) != 1 || lines[0].RestoredSameDay || lines[0].Severity != "BREAKING" {
			t.Fatalf("lines = %+v, want the removal unmarked", lines)
		}
	})
}

// --- meta-tool expansion (discovery meta-tools) ----------------

var metaNames = []string{"call_tool", "search_tools", "toolset_enable"}

func domain(i int, param, amountType string) map[string]any {
	return map[string]any{
		"name": fmt.Sprintf("tool_%02d", i), "description": fmt.Sprintf("Domain operation %d.", i),
		"inputSchema":  map[string]any{"type": "object", "properties": map[string]any{param: map[string]any{"type": "string"}}},
		"outputSchema": map[string]any{"type": "object", "properties": map[string]any{"amount": map[string]any{"type": amountType}}, "required": []any{"amount"}},
	}
}

func catalog(n int) []map[string]any {
	var out []map[string]any
	for i := 0; i < n; i++ {
		out = append(out, domain(i, "account_id", "number"))
	}
	return out
}

// writeMeta writes a meta-gated snapshot: the surface is the meta-tools only,
// the expanded block carries `tools` at the given completeness.
func writeMeta(t *testing.T, root, key string, tools []map[string]any, completeness, reason string, absent ...string) {
	t.Helper()
	var surface []map[string]any
	for _, n := range metaNames {
		surface = append(surface, tool(n))
	}
	if tools == nil {
		tools = []map[string]any{}
	}
	writeJSONFile(t, filepath.Join(root, "snapshots", "srv", key+".json"), map[string]any{
		"server": "srv", "url": "https://srv.example/mcp", "date": key[:10], "protocolVersion": "2025-11-25",
		"serverInfo": map[string]any{"name": "srv", "version": "1.0.0"}, "toolCount": len(surface), "tools": surface,
		"expanded": map[string]any{"strategy": "search_enumerate", "completeness": completeness, "reason": reason,
			"meta_tools": metaNames, "tools": tools, "via": map[string]any{}, "confirmed_absent": absent},
	})
}

func classifyKeys(t *testing.T, root string, keys ...string) []Line {
	t.Helper()
	lines, err := classifyServer(root, "srv", keys, exclusions{})
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func countRule(lines []Line, rule string) int {
	n := 0
	for _, l := range lines {
		if l.Rule == rule {
			n++
		}
	}
	return n
}

// TestCatalogMovedBehindMetaToolsIsOneEvent: a server going from 30 listed
// tools to 3 meta-tools emits exactly ONE catalog/INFO row and ZERO removals —
// whatever the expansion managed: complete, partial, budget-exhausted, or not
// expanded at all.
func TestCatalogMovedBehindMetaToolsIsOneEvent(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		expanded             []map[string]any
		completeness, reason string
	}{
		{"complete expansion", catalog(30), "complete", ""},
		{"partial (truncated search)", catalog(30)[:10], "partial", "search \"\" was truncated (10 results)"},
		{"budget exhausted", catalog(30)[:4], "partial", "request budget of 50 exhausted"},
		{"not expanded", nil, "none", "credentialed: the watch expands only public, unauthenticated servers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeSnapshot(t, root, "srv", "2026-09-01", catalog(30))
			writeMeta(t, root, "2026-09-02", tc.expanded, tc.completeness, tc.reason)
			lines := classifyKeys(t, root, "2026-09-01", "2026-09-02")
			if n := countRule(lines, "catalog-moved-behind-meta-tools"); n != 1 {
				t.Errorf("catalog-moved-behind-meta-tools rows = %d, want exactly 1", n)
			}
			if n := countRule(lines, "operation-removed"); n != 0 {
				t.Errorf("operation-removed rows = %d, want 0 — a catalog behind meta-tools is not a catalog removed", n)
			}
			for _, l := range lines {
				if l.Rule == "catalog-moved-behind-meta-tools" && (l.Kind != "catalog" || l.Severity != "INFO") {
					t.Errorf("move row = %s/%s, want catalog/INFO", l.Kind, l.Severity)
				}
			}
			if len(lines) != 1 {
				t.Errorf("got %d lines, want only the one move event: %+v", len(lines), lines)
			}
		})
	}
}

// TestPartialSnapshotReportsNoRemovals: between meta-gated snapshots, a tool
// missing from a PARTIAL catalog is never a removal — unless an exact-name
// lookup confirmed it is gone.
func TestPartialSnapshotReportsNoRemovals(t *testing.T) {
	root := t.TempDir()
	writeMeta(t, root, "2026-09-02", catalog(30), "complete", "")
	writeMeta(t, root, "2026-09-03", catalog(30)[:10], "partial", "truncated", "tool_29")
	lines := classifyKeys(t, root, "2026-09-02", "2026-09-03")
	if n := countRule(lines, "operation-removed"); n != 1 || lines[0].Tool != "tool_29" {
		t.Fatalf("removals = %+v, want exactly tool_29 (lookup-confirmed); the other 19 missing tools are unproven", lines)
	}
	// Between two COMPLETE catalogs a missing tool IS a removal.
	root = t.TempDir()
	writeMeta(t, root, "2026-09-02", catalog(30), "complete", "")
	writeMeta(t, root, "2026-09-03", catalog(29), "complete", "")
	if n := countRule(classifyKeys(t, root, "2026-09-02", "2026-09-03"), "operation-removed"); n != 1 {
		t.Errorf("complete -> complete dropped a tool: removals = %d, want 1", n)
	}
}

// TestChangeBehindSearchIsSeenOnTheExpandedCatalog: brief §2.6 — a parameter
// renamed and an output type changed behind the search tool fire on the
// expanded catalog while the surface is unchanged. Since additive changes are not reported, the rename is
// input/INFO and the output type change output/BREAKING.
func TestChangeBehindSearchIsSeenOnTheExpandedCatalog(t *testing.T) {
	root := t.TempDir()
	before := catalog(30)
	after := catalog(30)
	after[3] = domain(3, "accountId", "number")  // account_id -> accountId
	after[7] = domain(7, "account_id", "string") // amount number -> string
	writeMeta(t, root, "2026-09-02", before, "complete", "")
	writeMeta(t, root, "2026-09-03", after, "complete", "")
	lines := classifyKeys(t, root, "2026-09-02", "2026-09-03")
	got := map[string]string{}
	for _, l := range lines {
		got[l.Rule+"|"+l.Tool] = l.Kind + "/" + l.Severity
		for _, m := range metaNames {
			if l.Tool == m {
				t.Errorf("a surface meta-tool changed: %+v", l)
			}
		}
	}
	if got["input-property-renamed|tool_03"] != "input/INFO" || got["output-property-type-changed|tool_07"] != "output/BREAKING" || len(lines) != 2 {
		t.Errorf("lines = %v, want exactly the tool_03 rename (input/INFO) and the tool_07 type change (output/BREAKING)", got)
	}
}

// TestOrdinaryServersClassifyAsBefore: a snapshot with no expanded block is
// read exactly as served, so every existing server's history re-diffs
// identically (brief §2.6's last clause). Checked on the real record below by
// re-running the classifier; here on the invariant itself.
func TestOrdinaryServersClassifyAsBefore(t *testing.T) {
	root := t.TempDir()
	writeSnapshot(t, root, "srv", "2026-09-01", catalog(3))
	writeSnapshot(t, root, "srv", "2026-09-02", catalog(2))
	lines := classifyKeys(t, root, "2026-09-01", "2026-09-02")
	if len(lines) != 1 || lines[0].Rule != "operation-removed" || lines[0].Severity != "BREAKING" {
		t.Errorf("lines = %+v, want the one plain removal, as before expansion existed", lines)
	}
}

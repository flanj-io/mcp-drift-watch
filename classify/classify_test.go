package classify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vinifera-io/collector/contract"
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
	return strings.Join([]string{l.Date, l.PrevDate, l.Server, l.Class, l.Rule, l.Tool, l.FieldPath}, "|")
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

	want := []string{
		// pair 2026-08-01 → 2026-08-02, classifier's deterministic order
		"2026-08-02|2026-08-01|synthetic|BREAKING|operation-renamed|create_refund|",
		"2026-08-02|2026-08-01|synthetic|DESCRIPTION|description-changed|get_balance|description",
		"2026-08-02|2026-08-01|synthetic|BREAKING|input-required-property-added|get_balance|input.currency_filter",
		"2026-08-02|2026-08-01|synthetic|BREAKING|output-property-type-changed|get_balance|output.amount",
		"2026-08-02|2026-08-01|synthetic|NON_BREAKING|output-enum-value-added|get_balance|output.currency",
		"2026-08-02|2026-08-01|synthetic|NON_BREAKING|input-optional-property-added|list_transactions|input.cursor",
		"2026-08-02|2026-08-01|synthetic|NON_BREAKING|output-schema-declared|list_transactions|output",
		"2026-08-02|2026-08-01|synthetic|NON_BREAKING|operation-added|new_tool|",
		"2026-08-02|2026-08-01|synthetic|BREAKING|operation-removed|old_tool|",
		// rename co-occurrence: description + output diffs under the NEW id
		"2026-08-02|2026-08-01|synthetic|DESCRIPTION|description-changed|refund_create|description",
		"2026-08-02|2026-08-01|synthetic|NON_BREAKING|output-optional-property-added|refund_create|output.status",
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
	wantClasses := map[string]int{"BREAKING": 4, "NON_BREAKING": 5, "DESCRIPTION": 2}
	if !reflect.DeepEqual(syn.ChangesByClass, wantClasses) {
		t.Fatalf("changes_by_class = %v, want %v", syn.ChangesByClass, wantClasses)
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
		"| synthetic | 3 | 2 | 4 | 5 | 2 | 75% | no |",
		"classifier `github.com/vinifera-io/collector`@",
		// 11 changes over 2 server-days compared, 1 of which carried them.
		"**11 classified changes across 2 server-days compared**",
		"1 of 2 server-days carried at least one change (50%)",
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
			if !dateFile.MatchString(f.Name()) {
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

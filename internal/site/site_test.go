package site

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixtureRoot builds the two derived files the site reads. It deliberately
// does NOT need snapshots or the classifier: the site is a rendering of what
// classify already committed.
func fixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	summary := map[string]any{
		"as_of_date":         "2026-08-27",
		"classifier_module":  "github.com/vinifera-io/collector",
		"classifier_version": "v0.0.0-test",
		"servers": []map[string]any{
			{"server": "loud", "status": "reachable", "days_observed": 4, "comparison_pairs": 3,
				"output_schema_coverage_pct": 100.0, "protocol_version": "2025-11-25",
				"changes_by_class": map[string]int{"BREAKING": 2, "NON_BREAKING": 6}, "total_changes": 8},
			{"server": "quiet", "status": "reachable", "days_observed": 4, "comparison_pairs": 3,
				"output_schema_coverage_pct": 0.0, "protocol_version": "2025-06-18",
				"changes_by_class": map[string]int{}, "total_changes": 0},
			{"server": "fresh", "status": "reachable", "days_observed": 1, "comparison_pairs": 0,
				"changes_by_class": map[string]int{}, "total_changes": 0},
			{"server": "locked", "status": "auth_required", "days_observed": 0, "comparison_pairs": 0,
				"changes_by_class": map[string]int{}, "total_changes": 0},
		},
		"totals": map[string]any{
			"servers": 4, "reachable": 3, "auth_required": 1, "dead": 0,
			"snapshot_days": 9, "comparison_pairs": 6, "total_changes": 8,
			"changes_by_class": map[string]int{"BREAKING": 2, "NON_BREAKING": 6},
			"reported": map[string]any{"servers": 3, "comparison_pairs": 6, "pairs_with_changes": 2,
				"changes": 8, "changes_by_class": map[string]int{"BREAKING": 2, "NON_BREAKING": 6}},
			"candidates": map[string]any{"total": 4, "reachable": 3, "auth_required": 1, "dead": 0,
				"snapshotting_with_credentials": 1},
		},
	}
	b, _ := json.MarshalIndent(summary, "", " ")
	write(t, filepath.Join(root, "data", "summary.json"), string(b))

	lines := []string{
		`{"date":"2026-08-26","prev_date":"2026-08-25","server":"loud","class":"NON_BREAKING","rule":"output-optional-property-added","tool":"a","field_path":"output.x"}`,
		`{"date":"2026-08-26","prev_date":"2026-08-25","server":"loud","class":"BREAKING","rule":"output-property-type-changed","tool":"a","field_path":"output.y","before":{"type":"number"},"after":{"type":"string"}}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","class":"BREAKING","rule":"operation-removed","tool":"gone"}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","class":"NON_BREAKING","rule":"output-optional-property-added","tool":"b","field_path":"output.z"}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","class":"NON_BREAKING","rule":"output-optional-property-added","tool":"c","field_path":"output.z"}`,
	}
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	write(t, filepath.Join(root, "data", "changes.jsonl"), body)
	return root
}

func TestBuildRollup(t *testing.T) {
	p, err := Build(fixtureRoot(t))
	if err != nil {
		t.Fatal(err)
	}

	if p.AsOfDate != "2026-08-27" {
		t.Errorf("as-of = %q", p.AsOfDate)
	}
	// Headline numbers come from the reported set, never the whole roster.
	if p.Reported.Servers != 3 || p.Reported.ComparisonPairs != 6 || p.Reported.Changes != 8 {
		t.Errorf("reported = %+v", p.Reported)
	}
	if got := p.PairsChangedPct; got != "33.33" {
		t.Errorf("pairs-changed pct = %q, want 33.33", got)
	}

	// Concentration is the honesty stat: one server owning the findings must be
	// stated, not averaged away.
	if p.Concentration.Server != "loud" || p.Concentration.Findings != 5 {
		t.Errorf("concentration = %+v", p.Concentration)
	}
	if p.Concentration.Pct != "100" {
		t.Errorf("concentration pct = %q, want 100", p.Concentration.Pct)
	}

	// Findings are newest first; within a date the file's order is preserved.
	if len(p.Findings) != 5 {
		t.Fatalf("findings = %d, want 5", len(p.Findings))
	}
	if p.Findings[0].Date != "2026-08-27" || p.Findings[len(p.Findings)-1].Date != "2026-08-26" {
		t.Errorf("findings not newest-first: %s .. %s", p.Findings[0].Date, p.Findings[len(p.Findings)-1].Date)
	}

	// Before/after render as compact JSON, never as Go map syntax.
	var typed *Finding
	for i := range p.Findings {
		if p.Findings[i].Rule == "output-property-type-changed" {
			typed = &p.Findings[i]
		}
	}
	if typed == nil {
		t.Fatal("type-change finding missing")
	}
	if typed.Before != `{"type":"number"}` || typed.After != `{"type":"string"}` {
		t.Errorf("fragments rendered as %q -> %q", typed.Before, typed.After)
	}

	// Rules ranked by frequency.
	if len(p.Rules) == 0 || p.Rules[0].Rule != "output-optional-property-added" || p.Rules[0].Count != 3 {
		t.Errorf("top rule = %+v", p.Rules)
	}

	// Server rows: only the reported set, ranked by findings then name, and a
	// server observed but never changed must still be listed (that is a result).
	var names []string
	for _, s := range p.Servers {
		names = append(names, s.Server)
	}
	if len(names) != 3 || names[0] != "loud" {
		t.Errorf("server rows = %v, want 3 with loud first", names)
	}
	for _, n := range names {
		if n == "locked" {
			t.Error("auth_required server must not appear in the site's table")
		}
	}
}

func TestBuildEmptyDataset(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "data", "summary.json"), `{
	  "as_of_date":"2026-08-27","classifier_module":"m","classifier_version":"v",
	  "servers":[],
	  "totals":{"servers":0,"reported":{"servers":0,"comparison_pairs":0,"pairs_with_changes":0,"changes":0},
	            "candidates":{"total":0,"auth_required":0,"dead":0}}}`)
	p, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	if !p.NoRateYet {
		t.Error("an empty dataset must flag that no rate is computable")
	}
	if p.PairsChangedPct != "—" {
		t.Errorf("pct = %q, want em dash", p.PairsChangedPct)
	}
	if p.Concentration.Server != "" {
		t.Errorf("concentration on empty dataset: %+v", p.Concentration)
	}
}

// TestRenderCarriesTheEvidence: the whole reason the page exists is that
// REPORT.md's per-class counts cannot show WHAT changed. The rendered page must
// carry the tool, the field path and the before/after fragments, and it must
// state the concentration caveat rather than leading with a bare mean.
func TestRenderCarriesTheEvidence(t *testing.T) {
	p, err := Build(fixtureRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		"<title>MCP Contract Drift</title>",
		"output-property-type-changed",      // the rule
		"output.y",                          // the field path
		`{&#34;type&#34;:&#34;number&#34;}`, // before fragment, HTML-escaped
		`{&#34;type&#34;:&#34;string&#34;}`, // after fragment
		"is-breaking",                       // BREAKING rows are marked in form, not only colour
		"100% of all findings come from one server",
		"2 of 6 (33.33%)",
		"1 of 4</strong> watched servers refuse",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered page missing %q", want)
		}
	}
	// An auth_required server is not in the reported set and must not be listed.
	if strings.Contains(out, ">locked<") {
		t.Error("auth_required server rendered in the page")
	}
	// Fragment mode must not emit a document wrapper (the Artifact host adds it).
	for _, unwanted := range []string{"<!doctype", "<html", "<body"} {
		if strings.Contains(strings.ToLower(out), unwanted) {
			t.Errorf("fragment output contains %q", unwanted)
		}
	}

	var full bytes.Buffer
	if err := Render(&full, p, true); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(full.String(), "<!doctype html>") {
		t.Error("standalone output is missing its document shell")
	}
}

// A page built from an empty dataset must still render, and must say so.
func TestRenderEmptyDataset(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "data", "summary.json"), `{
	  "as_of_date":"2026-08-27","classifier_module":"m","classifier_version":"v","servers":[],
	  "totals":{"servers":0,"reported":{"servers":0,"comparison_pairs":0,"pairs_with_changes":0,"changes":0},
	            "candidates":{"total":0,"auth_required":0,"dead":0}}}`)
	p, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "No drift rate is computable yet") {
		t.Errorf("empty dataset page does not say the rate is uncomputable:\n%s", buf.String())
	}
}

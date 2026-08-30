package site

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
		"first_date":         "2026-08-25",
		"classifier_module":  "github.com/flanj-io/collector",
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
			"calendar_days": 3,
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
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","class":"DESCRIPTION","rule":"description-changed","tool":"save_document","field_path":"description","before":"Create or update a document. If id is provided, updates the existing document.","after":"Create or update a document. If id is provided, edits the existing document."}`,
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
	// 3 calendar days across 3 servers yields 6 server-days: the age and the
	// sum are different numbers and must not be reported as one.
	if p.CalendarDays != 3 || p.FirstDate != "2026-08-25" {
		t.Errorf("calendar age = %s / %d days, want 2026-08-25 / 3", p.FirstDate, p.CalendarDays)
	}
	// The rate counts comparisons carrying a BREAKING or DESCRIPTION change,
	// not any change at all: additive churn is not what breaks an agent.
	// loud 25->26, loud 26->27, quiet 26->27 = 3 of 6.
	if p.SignalPairs != 3 {
		t.Errorf("signal pairs = %d, want 3", p.SignalPairs)
	}
	if got := p.PairsChangedPct; got != "50" {
		t.Errorf("pairs-changed pct = %q, want 50", got)
	}

	// NON_BREAKING is excluded from the page but its volume is still stated.
	if p.ExcludedNonBreaking != 3 {
		t.Errorf("excluded non-breaking = %d, want 3", p.ExcludedNonBreaking)
	}
	for _, f := range p.Findings {
		if f.Class == "NON_BREAKING" {
			t.Errorf("NON_BREAKING finding %s reached the page", f.Rule)
		}
	}

	// Severity mirrors the collector's local store, not the class name.
	sev := map[string]string{}
	for _, f := range p.Findings {
		sev[f.Class] = f.Severity
	}
	if sev["BREAKING"] != SeverityBreaking || sev["DESCRIPTION"] != SeverityWarning {
		t.Errorf("severity mapping = %v", sev)
	}

	// Concentration is the honesty stat, computed over what is reported.
	if p.Concentration.Server != "loud" || p.Concentration.Findings != 2 {
		t.Errorf("concentration = %+v", p.Concentration)
	}
	if p.Concentration.Pct != "66.67" {
		t.Errorf("concentration pct = %q, want 66.67", p.Concentration.Pct)
	}

	// A description change carries a word diff instead of JSON fragments, and
	// isolates the edited word.
	var desc *Finding
	for i := range p.Findings {
		if p.Findings[i].Class == "DESCRIPTION" {
			desc = &p.Findings[i]
		}
	}
	if desc == nil {
		t.Fatal("description finding missing")
	}
	if desc.Before != "" || desc.After != "" {
		t.Errorf("description finding kept raw fragments: %q -> %q", desc.Before, desc.After)
	}
	var del, ins string
	for _, sp := range desc.DescDiff {
		if sp.Op == OpDelete {
			del = sp.Text
		}
		if sp.Op == OpInsert {
			ins = sp.Text
		}
	}
	if del != "updates" || ins != "edits" {
		t.Errorf("description diff isolated %q -> %q, want updates -> edits", del, ins)
	}

	// Findings are newest first; within a date the file's order is preserved.
	if len(p.Findings) != 3 {
		t.Fatalf("findings = %d, want 3", len(p.Findings))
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
	for _, r := range p.Rules {
		if r.Rule == "output-optional-property-added" {
			t.Errorf("additive rule reached the distribution: %+v", r)
		}
	}
	if len(p.Rules) != 3 {
		t.Errorf("rules = %+v, want 3", p.Rules)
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
		"output-property-type-changed",
		"output.y",
		`{&#34;type&#34;:&#34;number&#34;}`,
		`{&#34;type&#34;:&#34;string&#34;}`,
		`class="finding s-breaking"`,
		`class="finding s-warning"`,
		`<span class="chip s-breaking">breaking</span>`,
		`<span class="chip s-warning">warning</span>`,
		"<del>updates</del>",
		"<ins>edits</ins>",
		"66.67% of reported findings come from one server",
		"3 of 6 (50%)",
		// Calendar age is shown as its own number, not implied by a sum.
		"<span>watching since 2026-08-25</span>",
		"days watched",
		"of server-days changed",
		"<strong>3 additive changes</strong>",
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

// writeSeedList writes a valid servers.yaml so the page can read tiers.
func writeSeedList(t *testing.T, root string, tiers map[string]string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("servers:\n")
	names := make([]string, 0, len(tiers))
	for n := range tiers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "  - name: %s\n    url: https://%s.example/mcp\n    transport: streamable-http\n"+
			"    auth: none\n    first_seen: \"2026-08-27\"\n    tier: %s\n    status: reachable\n", n, n, tiers[n])
	}
	write(t, filepath.Join(root, "servers.yaml"), b.String())
}

// TestTiersOrderTheTable: a reader judges the dataset by whether the names at
// the top of the table mean anything, so recognisable operators sort first
// regardless of how noisy the long tail is.
func TestTiersOrderTheTable(t *testing.T) {
	root := fixtureRoot(t)
	// "loud" owns every finding but is long-tail; "quiet" and "fresh" are vendors.
	writeSeedList(t, root, map[string]string{
		"loud": "long-tail", "quiet": "vendor", "fresh": "vendor",
	})

	p, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	if p.VendorServers != 2 || p.LongTailServers != 1 {
		t.Errorf("tier counts = %d vendor / %d long-tail, want 2/1", p.VendorServers, p.LongTailServers)
	}
	if p.Servers[0].Tier != "vendor" || p.Servers[len(p.Servers)-1].Server != "loud" {
		var got []string
		for _, s := range p.Servers {
			got = append(got, s.Server+":"+s.Tier)
		}
		t.Errorf("vendor tier did not sort first: %v", got)
	}

	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `class="tier t-vendor">vendor<`) {
		t.Error("tier not rendered in the table")
	}
}

// A malformed seed list must fail loudly: a silently untiered table
// misrepresents which operators the sample is made of.
func TestBuildRejectsBrokenSeedList(t *testing.T) {
	root := fixtureRoot(t)
	write(t, filepath.Join(root, "servers.yaml"),
		"servers:\n  - name: loud\n    url: https://loud.example/mcp\n    auth: none\n    tier: nonsense\n    status: reachable\n")
	if _, err := Build(root); err == nil {
		t.Fatal("expected an error for an invalid tier")
	}
}

// TestPageHasTabsAndPagination: servers open by default and findings are
// paginated from day one, because the feed only ever grows.
func TestPageHasTabsAndPagination(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	if p.FindingsPerPage <= 0 {
		t.Fatalf("page size = %d", p.FindingsPerPage)
	}
	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		`id="panel-servers" role="tabpanel"`,
		`id="panel-findings" role="tabpanel" aria-labelledby="tab-findings" hidden`,
		`aria-controls="panel-servers" aria-selected="true"`,
		`aria-controls="panel-findings" aria-selected="false"`,
		`id="feed" data-page-size="25"`,
		`id="pager"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// The servers panel must not be the hidden one.
	if strings.Contains(out, `id="panel-servers" role="tabpanel" aria-labelledby="tab-servers" hidden`) {
		t.Error("servers panel is hidden; it is the default view")
	}
}

// TestWaitlistCapture: the page carries the "add a server" capture — the
// public-endpooint issue-template link and the authenticated-server mailto.
// The mailto's inbox volume IS the demand signal that gates the hosted tier,
// so the copy stays a capture, never a product promise: no tier, no pricing,
// no feature list.
func TestWaitlistCapture(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		`https://github.com/flanj-io/mcp-drift-watch/issues/new?template=server-submission.yml`,
		`mailto:watch@flanj.io?subject=Watch%20my%20MCP%20server`,
		"Submit it",
		"Email us",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// The ceiling on the copy: a capture, not an announcement.
	for _, unwanted := range []string{"hosted tier", "free tier", "pricing", "sign up", "waitlist"} {
		if strings.Contains(strings.ToLower(out), unwanted) {
			t.Errorf("page copy oversells: contains %q", unwanted)
		}
	}
}

package site

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// renderFixture builds the standard fixture and renders it, so the pins below
// read as assertions about the page rather than as setup.
func renderFixture(t *testing.T, standalone, public bool) string {
	t.Helper()
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	p.Public = public
	var buf bytes.Buffer
	if err := Render(&buf, p, standalone); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// reconciled derives the event and row totals of a fixture's summary.json from
// its own changes.jsonl, exactly as classify computes them, and returns root.
//
// Build refuses to render when the page's counts disagree with the summary's
// (a page that disagrees with the file it cites is worse than no page), so
// every hand-built fixture has to carry a summary consistent with its lines.
// Deriving the totals here keeps each fixture about what it tests rather than
// about arithmetic; classify's own tests pin that arithmetic, and
// TestBuildRefusesSummaryDisagreement pins the guard itself. schema_version
// is deliberately left alone so the version-guard tests still test the guard.
func reconciled(t *testing.T, root string) string {
	t.Helper()
	sumPath := filepath.Join(root, "data", "summary.json")
	b, err := os.ReadFile(sumPath)
	if err != nil {
		return root // a fixture without a summary is testing that failure
	}
	var sum map[string]any
	if err := json.Unmarshal(b, &sum); err != nil {
		return root
	}
	reported := map[string]bool{}
	if servers, ok := sum["servers"].([]any); ok {
		for _, raw := range servers {
			m, _ := raw.(map[string]any)
			days, _ := m["days_observed"].(float64)
			if m["status"] == "reachable" && days >= 1 {
				name, _ := m["server"].(string)
				reported[name] = true
			}
		}
	}
	rank := map[string]int{"INFO": 1, "WARNING": 2, "BREAKING": 3}
	highest := map[string]string{}
	rowsBy, rowsKS := map[string]any{}, map[string]any{}
	rows := 0
	signal := map[string]bool{}
	if cb, err := os.ReadFile(filepath.Join(root, "data", "changes.jsonl")); err == nil {
		for _, ln := range strings.Split(string(cb), "\n") {
			if strings.TrimSpace(ln) == "" {
				continue
			}
			var l struct{ Server, Date, Kind, Severity string }
			if json.Unmarshal([]byte(ln), &l) != nil || !reported[l.Server] || rank[l.Severity] == 0 {
				continue
			}
			rows++
			rowsBy[l.Severity] = intOf(rowsBy[l.Severity]) + 1
			rowsKS[l.Kind+"/"+l.Severity] = intOf(rowsKS[l.Kind+"/"+l.Severity]) + 1
			k := l.Server + "|" + l.Date
			if rank[l.Severity] > rank[highest[k]] {
				highest[k] = l.Severity
			}
			if l.Severity != "INFO" {
				signal[k] = true
			}
		}
	}
	evBy := map[string]any{}
	for _, sev := range highest {
		evBy[sev] = intOf(evBy[sev]) + 1
	}
	totals, _ := sum["totals"].(map[string]any)
	if totals == nil {
		totals = map[string]any{}
		sum["totals"] = totals
	}
	rep, _ := totals["reported"].(map[string]any)
	if rep == nil {
		rep = map[string]any{}
		totals["reported"] = rep
	}
	rep["change_events"] = len(highest)
	rep["events_by_severity"] = evBy
	rep["signal_events"] = len(signal)
	rep["rows"] = rows
	rep["rows_by_severity"] = rowsBy
	rep["rows_by_kind_severity"] = rowsKS
	out, _ := json.MarshalIndent(sum, "", " ")
	if err := os.WriteFile(sumPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func intOf(v any) int {
	n, _ := v.(int)
	return n
}

// buildFixture reconciles and builds, failing the test on error.
func buildFixture(t *testing.T, root string) *Page {
	t.Helper()
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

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
		"schema_version":     SupportedSummarySchema,
		"as_of_date":         "2026-08-27",
		"first_date":         "2026-08-25",
		"classifier_module":  "github.com/flanj-io/collector",
		"classifier_version": "v0.0.0-test",
		"servers": []map[string]any{
			{"server": "loud", "url": "https://loud.example/mcp", "status": "reachable", "days_observed": 4, "comparison_pairs": 3,
				"output_schema_coverage_pct": 100.0, "protocol_version": "2025-11-25",
			},
			{"server": "quiet", "url": "https://quiet.example/mcp", "status": "reachable", "days_observed": 4, "comparison_pairs": 3,
				"output_schema_coverage_pct": 0.0, "protocol_version": "2025-06-18",
			},
			{"server": "fresh", "url": "https://fresh.example/mcp", "status": "reachable", "days_observed": 1, "comparison_pairs": 0},
			{"server": "locked", "status": "auth_required", "days_observed": 0, "comparison_pairs": 0},
		},
		"totals": map[string]any{
			"servers": 4, "reachable": 3, "auth_required": 1, "dead": 0,
			"calendar_days": 3,
			"snapshot_days": 9, "comparison_pairs": 6,
			"reported": map[string]any{"servers": 3, "comparison_pairs": 6, "pairs_with_changes": 2},
			"candidates": map[string]any{"total": 4, "reachable": 3, "auth_required": 1, "dead": 0,
				"snapshotting_with_credentials": 1},
		},
	}
	b, _ := json.MarshalIndent(summary, "", " ")
	write(t, filepath.Join(root, "data", "summary.json"), string(b))

	lines := []string{
		`{"date":"2026-08-26","prev_date":"2026-08-25","server":"loud","kind":"output","severity":"BREAKING","rule":"output-property-type-changed","tool":"a","field_path":"output.y","before":{"type":"number"},"after":{"type":"string"}}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","kind":"catalog","severity":"BREAKING","rule":"operation-removed","tool":"gone"}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"wording","severity":"WARNING","rule":"description-changed","tool":"save_document","field_path":"description","before":"Create or update a document. If id is provided, updates the existing document.","after":"Create or update a document. If id is provided, edits the existing document."}`,
	}
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	write(t, filepath.Join(root, "data", "changes.jsonl"), body)
	return root
}

func TestBuildRollup(t *testing.T) {
	p, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}

	if p.AsOfDate != "2026-08-27" {
		t.Errorf("as-of = %q", p.AsOfDate)
	}
	// Headline numbers come from the reported set, never the whole roster.
	if p.Reported.Servers != 3 || p.Reported.ComparisonPairs != 6 {
		t.Errorf("reported = %+v", p.Reported)
	}
	// 3 calendar days across 3 servers yields 6 server-days: the age and the
	// sum are different numbers and must not be reported as one.
	if p.CalendarDays != 3 || p.FirstDate != "2026-08-25" {
		t.Errorf("calendar age = %s / %d days, want 2026-08-25 / 3", p.FirstDate, p.CalendarDays)
	}
	// The rate counts change EVENTS (server, day) carrying a WARNING or
	// BREAKING finding (R-D): loud 25->26, loud 26->27, quiet 26->27 = 3 of 6.
	if p.SignalEvents != 3 {
		t.Errorf("signal events = %d, want 3", p.SignalEvents)
	}
	if got := p.RatePct; got != "50" {
		t.Errorf("rate pct = %q, want 50", got)
	}
	// Events are partitioned by their HIGHEST severity; rows are detail.
	if p.EventsTotal != 3 || p.EventsBreaking != 2 || p.EventsWarning != 1 || p.EventsInfo != 0 {
		t.Errorf("events = %d (%d breaking / %d warning / %d info), want 3 (2 / 1 / 0)",
			p.EventsTotal, p.EventsBreaking, p.EventsWarning, p.EventsInfo)
	}
	if p.RowsBreaking != 2 || p.RowsWarning != 1 || p.RowsInfo != 0 || p.FindingsTotal != 3 {
		t.Errorf("rows = %d breaking / %d warning / %d info over %d, want 2 / 1 / 0 over 3",
			p.RowsBreaking, p.RowsWarning, p.RowsInfo, p.FindingsTotal)
	}

	// Kind and severity are TWO fields on every row (R-A), and the severity is
	// the classifier's, lower-cased to the collector store's vocabulary.
	for _, f := range p.Findings {
		if f.ChangeKind == "" || f.Severity == "" {
			t.Errorf("%s carries kind %q severity %q; both are required", f.Rule, f.ChangeKind, f.Severity)
		}
	}
	got := map[string]string{}
	for _, f := range p.Findings {
		got[f.Rule] = f.ChangeKind + "/" + f.Severity
	}
	for rule, want := range map[string]string{
		"output-property-type-changed": "output/breaking",
		"operation-removed":            "catalog/breaking",
		"description-changed":          "wording/warning",
	} {
		if got[rule] != want {
			t.Errorf("%s = %q, want %q", rule, got[rule], want)
		}
	}
	// The kind x severity matrix lists only kinds that occur, in fixed order.
	if len(p.KindSeverity) != 3 || p.KindSeverity[0].Kind != "catalog" || p.KindSeverity[2].Kind != "wording" {
		t.Errorf("kind x severity = %+v", p.KindSeverity)
	}

	// A description change carries a word diff instead of JSON fragments, and
	// isolates the edited word.
	var desc *Finding
	for i := range p.Findings {
		if p.Findings[i].ChangeKind == "wording" {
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

	// Rules ranked by frequency, each with its kind and severity.
	for _, r := range p.Rules {
		if r.Kind == "" || r.Severity == "" {
			t.Errorf("rule without kind/severity in the distribution: %+v", r)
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
	  "schema_version":3,"as_of_date":"2026-08-27","classifier_module":"m","classifier_version":"v",
	  "servers":[],
	  "totals":{"servers":0,"reported":{"servers":0,"comparison_pairs":0,"pairs_with_changes":0,"changes":0},
	            "candidates":{"total":0,"auth_required":0,"dead":0}}}`)
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if !p.NoRateYet {
		t.Error("an empty dataset must flag that no rate is computable")
	}
	if p.RatePct != "—" {
		t.Errorf("pct = %q, want em dash", p.RatePct)
	}
	if p.EventsTotal != 0 || p.EventsBreaking != 0 {
		t.Errorf("events on an empty dataset: %d (%d breaking)", p.EventsTotal, p.EventsBreaking)
	}
}

// TestRenderCarriesTheEvidence: the whole reason the page exists is that
// REPORT.md's per-class counts cannot show WHAT changed. The rendered page must
// carry the tool, the field path and the before/after fragments, and it must
// state the concentration caveat rather than leading with a bare mean.
func TestRenderCarriesTheEvidence(t *testing.T) {
	p, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		"<title>Flanj — Daily MCP Contract Drift Watch</title>",
		"output-property-type-changed",
		"output.y",
		`{&#34;type&#34;:&#34;number&#34;}`,
		`{&#34;type&#34;:&#34;string&#34;}`,
		`class="finding s-breaking"`,
		`class="finding s-warning"`,
		// Severity and kind are two separate labels on every row (R-A).
		`<span class="chip s-breaking" title="Severity: how much it matters."><svg class="hx sm" aria-hidden="true"><use href="#hxbolt"/></svg>breaking<svg`,
		`<span class="chip s-warning" title="Severity: how much it matters."><svg class="hx sm" aria-hidden="true"><use href="#hxbolt"/></svg>warning<svg`,
		`<span class="chip is-kind" title="Kind: what moved. A kind never implies a severity.">output</span>`,
		`<span class="chip is-kind" title="Kind: what moved. A kind never implies a severity.">wording</span>`,
		"<del>updates</del>",
		"<ins>edits</ins>",
		// Rows are grouped into one event per server per day.
		`<details class="event has-breaking" id="e-loud-2026-08-27"`,
		`<details class="event has-breaking" id="e-loud-2026-08-26"`,
		`<details class="event has-warning" id="e-quiet-2026-08-27"`,
		// The rule's consequence sits beside its id, in words.
		`<a class="f-rule" href="rules/#output-property-type-changed">output-property-type-changed</a>`,
		`<span class="f-why">Consumer code that parsed the old type breaks on the new one, silently if it does not validate.</span>`,
		// The framed diff reads their contract · T1 ≠ their contract · T2, with the location.
		`<div class="k">their contract &middot; 2026-08-25</div>`,
		`<div class="k">their contract &middot; 2026-08-26</div>`,
		`<div class="k">location</div><div class="v">output.y</div>`,
		// Every row is addressable and names the two contracts it was
		// classified between, as links to the published copies.
		`id="f-loud-2026-08-26-`,
		`<a class="f-anchor" href="#f-loud-2026-08-26-`,
		`<a href="snapshots/loud/2026-08-25.json">2026-08-25</a>`,
		`<a href="snapshots/loud/2026-08-26.json">2026-08-26</a>`,
		`<a href="snapshots/quiet/2026-08-27.json">2026-08-27</a>`,
		// The honesty block names the one server on one day, not a mean.
		"<strong>One server on one day</strong> &mdash; loud on 2026-08-27 &mdash; is 1 of the 3 rows",
		// The headline states the fraction the rate divides.
		"50% of comparison days carried a warning-or-breaking change event &mdash; 3 of 6.",
		// The BREAKING event count is its own tile, shown plainly.
		`<span class="stat-num is-breaking">2</span>`,
		`<span class="stat-label">breaking events</span>`,
		"3 of 6 server-days with a previous observation",
		// Calendar age is shown as its own number, not implied by a sum.
		"<span>watching since 2026-08-25</span>",
		"3 of 3 days observed",
		"<strong>Additive changes are not reported at all</strong>",
		// The add-a-server path is linked from the masthead, above the fold.
		`<p class="cta-row"><a class="btn cta" href="#add-server">Add a server to the watch</a></p>`,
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
	  "schema_version":3,"as_of_date":"2026-08-27","classifier_module":"m","classifier_version":"v","servers":[],
	  "totals":{"servers":0,"reported":{"servers":0,"comparison_pairs":0,"pairs_with_changes":0,"changes":0},
	            "candidates":{"total":0,"auth_required":0,"dead":0}}}`)
	p, err := Build(reconciled(t, root))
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
		// Operator is the capitalised name; kind is docs for "quiet" and api
		// otherwise, so the fixture exercises both the operator column and
		// the kind counts without a second helper.
		kind := "api"
		if n == "quiet" {
			kind = "docs"
		}
		fmt.Fprintf(&b, "  - name: %s\n    url: https://%s.example/mcp\n    transport: streamable-http\n"+
			"    auth: none\n    first_seen: \"2026-08-27\"\n    tier: %s\n    operator: \"%s Inc\"\n    kind: %s\n    status: reachable\n",
			n, n, tiers[n], strings.ToUpper(n[:1])+n[1:], kind)
	}
	write(t, filepath.Join(root, "servers.yaml"), b.String())
}

// TestMethodStatesTheSplitRateOnce: the tier's one honest use is the
// ecosystem-vs-vendor sentence in the method section — the headline statistic
// computed per tier. It is stated there, once; the table carries no tier
// column and does not rank servers by how well known they are.
func TestMethodStatesTheSplitRateOnce(t *testing.T) {
	root := fixtureRoot(t)
	// "loud" owns two of the three signal days but is long-tail; "quiet" and
	// "fresh" are vendors, and quiet owns the third.
	writeSeedList(t, root, map[string]string{
		"loud": "long-tail", "quiet": "vendor", "fresh": "vendor",
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if p.VendorServers != 2 || p.LongTailServers != 1 {
		t.Errorf("tier counts = %d vendor / %d long-tail, want 2/1", p.VendorServers, p.LongTailServers)
	}
	v, l := p.Split.Vendor, p.Split.LongTail
	if v.Servers != 2 || v.SignalEvents != 1 || v.ComparisonDays != 3 || v.Pct != "33.33%" {
		t.Errorf("vendor split = %+v, want 2 servers, 1 of 3 (33.33%%)", v)
	}
	if l.Servers != 1 || l.SignalEvents != 2 || l.ComparisonDays != 3 || l.Pct != "66.67%" {
		t.Errorf("long-tail split = %+v, want 1 server, 2 of 3 (66.67%%)", l)
	}

	out := renderPage(t, p)
	for _, want := range []string{
		"<b>33.33%</b> over the 2 recognisable operators (1 of 3 comparison days)",
		"<b>66.67%</b> over the 1 long-tail servers (2 of 3)",
		"a claim about the ecosystem, not about the operators a reader recognises",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("method section missing %q", want)
		}
	}
	// Once: the split appears in the method section and nowhere else, and
	// nothing else on the page ranks or labels a server by tier.
	if n := strings.Count(out, "recognisable operators ("); n != 1 {
		t.Errorf("split rate stated %d times, want exactly once", n)
	}
	for _, unwanted := range []string{"Operator tier", `class="tier t-vendor"`, `class="tier t-longtail"`, `data-tier="`, ">long-tail<", ">vendor<"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("page still carries the tier as a column or badge: %q", unwanted)
		}
	}
	// The table is ordered by events, not by tier: loud (2 events) first.
	if p.Servers[0].Server != "loud" || p.Servers[0].Events != 2 {
		t.Errorf("servers[0] = %s with %d events, want loud with 2", p.Servers[0].Server, p.Servers[0].Events)
	}
}

// A malformed seed list must fail loudly: a silently untiered table
// misrepresents which operators the sample is made of.
func TestBuildRejectsBrokenSeedList(t *testing.T) {
	root := fixtureRoot(t)
	write(t, filepath.Join(root, "servers.yaml"),
		"servers:\n  - name: loud\n    url: https://loud.example/mcp\n    auth: none\n    tier: nonsense\n    status: reachable\n")
	if _, err := Build(reconciled(t, root)); err == nil {
		t.Fatal("expected an error for an invalid tier")
	}
}

// TestEventsListAndServersSection: the flat feed is gone. Findings are grouped
// into change events — one native <details> per server per day, paginated
// over events — and the servers table is a section of its own; both are
// reachable from the section nav and by hash.
func TestEventsListAndServersSection(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if p.EventsPerPage <= 0 || p.EventsTotal != 3 {
		t.Fatalf("events = %d per page, %d total", p.EventsPerPage, p.EventsTotal)
	}
	out := renderPage(t, p)
	for _, want := range []string{
		`<section id="events" aria-labelledby="h-events">`,
		`<div class="events" id="eventlist" data-page-size="20">`,
		`<details class="event has-breaking" id="e-loud-2026-08-27"`,
		`id="e-pager"`, `id="e-prev"`, `id="e-next"`, `id="e-pageinfo"`,
		`<section id="servers" aria-labelledby="h-servers">`,
		`<tbody id="srows" data-page-size="25">`,
		`id="s-pager"`,
		`<a class="tab" href="#events">Change events<span class="count">3</span></a>`,
		`<a class="tab" href="#servers">Servers<span class="count">3</span></a>`,
		"3 change events across 3 servers.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// Events are newest first, and every finding row sits inside its event.
	if p.Events[0].Date != "2026-08-27" || p.Events[len(p.Events)-1].Date != "2026-08-26" {
		t.Errorf("events not newest-first: %s .. %s", p.Events[0].Date, p.Events[len(p.Events)-1].Date)
	}
	rows := 0
	for _, e := range p.Events {
		rows += len(e.Rows)
	}
	if rows != p.FindingsTotal {
		t.Errorf("events hold %d rows, page has %d", rows, p.FindingsTotal)
	}
	for _, stale := range []string{`role="tablist"`, `id="panel-findings"`, `id="feed"`, `id="q-findings"`} {
		if strings.Contains(out, stale) {
			t.Errorf("page still carries the old tab structure: %q", stale)
		}
	}
}

// TestWaitlistCapture: the page carries the "add a server" capture — the
// public-endpoint submission mailto and the authenticated-server mailto.
// The mailto's inbox volume IS the demand signal that gates the hosted tier,
// so the copy stays a capture, never a product promise: no tier, no pricing,
// no feature list.
func TestWaitlistCapture(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	for _, want := range []string{
		`mailto:watch@flanj.io?subject=Submit%20a%20public%20MCP%20server`,
		`mailto:watch@flanj.io?subject=Watch%20my%20MCP%20server`,
		"Submit it",
		"Email us",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// This repository is private, so a link into it (issue form, file, tree)
	// is a 404 for every public reader. Submissions go by email until the
	// repository is public; flip this assertion in the same change that
	// flips the repository.
	if strings.Contains(out, "github.com/flanj-io/mcp-drift-watch") {
		t.Errorf("page links into the private mcp-drift-watch repository — a 404 for the public")
	}
	// The ceiling on the copy: a capture, not an announcement.
	for _, unwanted := range []string{"hosted tier", "free tier", "pricing", "sign up", "waitlist"} {
		if strings.Contains(strings.ToLower(out), unwanted) {
			t.Errorf("page copy oversells: contains %q", unwanted)
		}
	}
}

// stylesheetLink matches every external stylesheet the page pulls in.
var stylesheetLink = regexp.MustCompile(`<link[^>]*rel="stylesheet"[^>]*>`)

// scriptSrc matches an external script include. Inline <script> is fine — the
// tabs, pager and theme toggle are progressive enhancements over a page that
// renders fully without them.
var scriptSrc = regexp.MustCompile(`<script[^>]*\ssrc=`)

// TestPageIsSelfContained: the page is emitted by a Go template with no build
// step and is hosted as a single file, so it may not depend on assets it does
// not carry. Exactly one external request is permitted — the webfont stylesheet
// — and the type stacks are written so the page still reads correctly when that
// request fails. Everything else (tokens, page CSS, the mark, the favicon) is
// inlined.
func TestPageIsSelfContained(t *testing.T) {
	for _, mode := range []struct {
		name       string
		standalone bool
	}{{"fragment", false}, {"standalone", true}} {
		t.Run(mode.name, func(t *testing.T) {
			out := renderFixture(t, mode.standalone, false)

			if m := scriptSrc.FindString(out); m != "" {
				t.Errorf("page loads an external script: %s", m)
			}

			links := stylesheetLink.FindAllString(out, -1)
			if len(links) != 1 {
				t.Fatalf("page has %d stylesheet links, want exactly 1 (the webfonts):\n%s",
					len(links), strings.Join(links, "\n"))
			}
			if !strings.Contains(links[0], `href="https://fonts.googleapis.com/`) {
				t.Errorf("the one permitted stylesheet link is not the webfont one: %s", links[0])
			}

			// A stylesheet pulled in from inside the CSS would dodge the check above.
			if strings.Contains(out, "@import") {
				t.Error("page CSS uses @import, which fetches an external stylesheet")
			}
			// Images and fonts must be inlined; url(https://…) inside CSS is not.
			if strings.Contains(out, "url(http") || strings.Contains(out, "url(&#39;http") {
				t.Error("page CSS references a remote asset via url()")
			}
			if strings.Contains(out, `<img`) {
				t.Error("page uses <img>; the mark and favicon are inlined SVG/data URI")
			}
		})
	}
}

// TestTokensAreInlined: the page carries the vendored Flanj token layer rather
// than redefining colour and type values locally. If the vendored file stops
// reaching the output, every surface silently drifts off the design system.
func TestTokensAreInlined(t *testing.T) {
	out := renderFixture(t, true, false)
	for _, want := range []string{
		"vendored from docs/design/tokens.css — do not edit here",
		"--sev-breaking: #b03a43;", // light severity red, the product-fixed tier
		"--sev-warning: #9d6428;",  // warning is copper: the accent's hue, on purpose
		"--sev-warning-edge: #9d6428;",
		"--accent: #9d6428;",
		"--accent-bolt: #ecc48f;",
		"--ok: #2f7a5a;",
		"--grid-line: #dfe5eb;",
		`--font-display: "Space Grotesk"`,
		`--font-mono: "IBM Plex Mono"`,
		`--f-mono: var(--font-mono);`,
		"--border-w: 2px;",
		`[data-flanj-theme="dark"] {`,
		"@media (prefers-color-scheme: dark)",
		`:root:not([data-flanj-theme="light"])`,
		"--sev-breaking: #e06e7a;", // dark counterpart
	} {
		if !strings.Contains(out, want) {
			t.Errorf("inlined token layer missing %q", want)
		}
	}
	// The old attribute must be gone everywhere: a selector or a script still
	// on data-theme is a toggle that silently stopped working.
	for _, stale := range []string{`[data-theme=`, `'data-theme'`, `"data-theme"`, "IBM+Plex+Sans", "IBM+Plex+Serif", "#d1ac1f"} {
		if strings.Contains(out, stale) {
			t.Errorf("page still carries the pre-Blueprint literal %q", stale)
		}
	}
	// The page must not carry a second, hand-maintained copy of the palette.
	if n := strings.Count(out, "--sev-breaking-wash:"); n != 3 {
		t.Errorf("--sev-breaking-wash defined %d times, want 3 (light, data-flanj-theme dark, auto-dark)", n)
	}
}

// TestSitePublicSwitch: launch is a repository-variable flip, not a code change.
// SITE_PUBLIC=false deploys a real page that search engines are told to skip and
// that does not yet advertise flanj.io; SITE_PUBLIC=true flips exactly those two
// things and nothing else.
func TestSitePublicSwitch(t *testing.T) {
	t.Run("gated", func(t *testing.T) {
		out := renderFixture(t, true, false)
		if !strings.Contains(out, `<meta name="robots" content="noindex,nofollow">`) {
			t.Error("a pre-launch page must tell crawlers not to index it")
		}
		if strings.Contains(out, `content="index,follow"`) {
			t.Error("a pre-launch page must not also carry an index directive")
		}
		if strings.Contains(out, `href="https://flanj.io"`) {
			t.Error("a pre-launch page must not carry the flanj.io cross-link")
		}
		// The page says out loud what it is, rather than looking launched.
		if !strings.Contains(out, "not yet announced") {
			t.Error("a pre-launch page must state that it is not yet announced")
		}
	})

	t.Run("public", func(t *testing.T) {
		out := renderFixture(t, true, true)
		if !strings.Contains(out, `<meta name="robots" content="index,follow">`) {
			t.Error("a launched page must be indexable")
		}
		if strings.Contains(out, "noindex") {
			t.Error("a launched page must not carry a noindex directive")
		}
		if !strings.Contains(out, `href="https://flanj.io"`) {
			t.Error("a launched page must carry the flanj.io cross-link")
		}
		if strings.Contains(out, "not yet announced") {
			t.Error("a launched page must drop the pre-launch badge")
		}
	})
}

// TestStandaloneHeadIsCrawlable: the head material a crawler and a link unfurl
// read has to be in <head>, not stranded in the body. The fragment mode has no
// head at all, so these belong to standalone output only.
func TestStandaloneHeadIsCrawlable(t *testing.T) {
	out := renderFixture(t, true, true)

	head := out[:strings.Index(out, "</head>")]
	for _, want := range []string{
		"<title>Flanj — Daily MCP Contract Drift Watch</title>",
		`<meta name="description" content="A daily record of how often MCP tool contracts change`,
		`<link rel="canonical" href="https://drift.flanj.io/">`,
		`<meta property="og:title" content="Flanj — Daily MCP Contract Drift Watch">`,
		`<meta property="og:url" content="https://drift.flanj.io/">`,
		`<meta name="twitter:card" content="summary">`,
		`<meta name="robots" content="index,follow">`,
		`<script type="application/ld+json">`,
		`<html lang="en" data-flanj-theme="light">`, // the shell, matched before </head>
	} {
		if !strings.Contains(head, want) && !strings.Contains(out[:strings.Index(out, "<body>")], want) {
			t.Errorf("standalone <head> missing %q", want)
		}
	}
	// Exactly one title, and it is not duplicated into the body.
	if n := strings.Count(out, "<title>"); n != 1 {
		t.Errorf("document has %d <title> elements, want 1", n)
	}
	if body := out[strings.Index(out, "<body>"):]; strings.Contains(body, "<title>") {
		t.Error("<title> leaked into the body, where crawlers do not expect it")
	}

	// The structured data must be valid JSON describing a Dataset — an invalid
	// blob is worse than none, because it is silently dropped.
	start := strings.Index(out, `<script type="application/ld+json">`) + len(`<script type="application/ld+json">`)
	end := strings.Index(out[start:], "</script>") + start
	var ld map[string]any
	if err := json.Unmarshal([]byte(out[start:end]), &ld); err != nil {
		t.Fatalf("JSON-LD is not valid JSON: %v\n%s", err, out[start:end])
	}
	if ld["@type"] != "Dataset" {
		t.Errorf("JSON-LD @type = %v, want Dataset", ld["@type"])
	}
	if ld["temporalCoverage"] != "2026-08-25/2026-08-27" {
		t.Errorf("JSON-LD temporalCoverage = %v", ld["temporalCoverage"])
	}
}

// TestDocumentOutline: one h1, and every section beneath it introduced by an h2
// — including the ones whose heading is visually hidden because the design does
// not show a label there. A page that jumps h1 -> h3 reads as broken structure
// to a screen reader and to a crawler alike.
func TestDocumentOutline(t *testing.T) {
	out := renderFixture(t, true, true)

	if n := strings.Count(out, "<h1>"); n != 1 {
		t.Errorf("page has %d h1 elements, want exactly 1", n)
	}
	if h3, h2 := strings.Index(out, "<h3"), strings.Index(out, "<h2"); h3 >= 0 && h3 < h2 {
		t.Error("page uses h3 before any h2 level")
	}
	// Every section is introduced by a visible h2 — the sections ARE the
	// page now, and a reader navigates by them.
	for _, want := range []string{
		`<h2 id="h-lead">`,
		`<h2 id="h-headline">`,
		`<h2 id="h-events">`,
		`<h2 id="h-servers">`,
		`<h2 id="h-coverage">`,
		`<h2 id="h-reach">`,
		`<h2 id="h-protocol">`,
		`<h2 id="h-method">`,
		`<h2 id="h-add">Add a server to the watch</h2>`,
		`<h3 id="h-trust">How far to trust these numbers</h3>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("document outline missing %q", want)
		}
	}
	if strings.Contains(out, `<h2 class="vh"`) {
		t.Error("a section heading is visually hidden; the design shows every section label")
	}
	// Landmarks: a crawler and a keyboard user both navigate by these.
	for _, want := range []string{`<header class="topbar">`, `<main class="wrap" id="top">`, `<footer class="sitefoot">`} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing landmark %q", want)
		}
	}
}

// TestJumpToCapture: the add-a-server capture sits at the foot of a long page,
// so the header carries a link straight to it. A jump link whose target id does
// not exist scrolls nowhere and fails silently, so both halves are pinned.
func TestJumpToCapture(t *testing.T) {
	out := renderFixture(t, true, true)
	if !strings.Contains(out, `<a class="tab" href="#add-server">Add a server</a>`) {
		t.Error("the section nav is missing the jump link to the capture")
	}
	if !strings.Contains(out, `class="capture" id="add-server"`) {
		t.Error("the capture section is missing the id the jump link targets")
	}
}

// TestFilterControls: both lists carry a search box and facets, and every row
// carries the metadata those controls filter on. The controls are inert
// without JS — every row renders — but a row missing data-q would silently
// vanish from every search, which is worse than having no search at all.
func TestFilterControls(t *testing.T) {
	out := renderFixture(t, true, true)

	for _, want := range []string{
		// events: text, severity, rule, anonymous-only, live count
		`<input type="search" id="q-events"`,
		`class="chipf" data-sev="breaking"`,
		`class="chipf" data-sev="warning"`,
		`<select id="rule-filter" class="filter-select"><option value="">Every rule</option><option value="description-changed">description-changed</option><option value="operation-removed">operation-removed</option>`,
		`id="e-anon"`,
		`id="e-count" aria-live="polite"`,
		`id="e-nomatch"`,
		// servers: text, kind, with-events, anonymous-only, live count
		`<input type="search" id="q-servers"`,
		`class="chipf" data-kind="docs"`,
		`class="chipf" data-kind="api"`,
		`id="s-changed"`,
		`id="s-anon"`,
		`id="s-count" aria-live="polite"`,
		`id="s-nomatch"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing filter control %q", want)
		}
	}
	// Every finding row is searchable and facetable by severity and rule.
	findings := strings.Count(out, `<article class="finding s-`)
	if got := strings.Count(out, ` data-rule="`); got < findings {
		t.Errorf("%d finding rows but only %d carry data-rule", findings, got)
	}
	if !strings.Contains(out, `data-q="quiet Quiet Inc save_document description-changed description"`) {
		t.Error("finding rows do not carry a searchable haystack of server/operator/tool/rule/path")
	}
	// Server rows carry name+operator, kind, access and a has-events flag.
	if !strings.Contains(out, `data-q="loud Loud Inc" data-kind="api" data-auth="0" data-changed="1"`) {
		t.Error("server rows do not carry name/kind/access/changed metadata")
	}
	if !strings.Contains(out, `data-q="quiet Quiet Inc" data-kind="docs" data-auth="0" data-changed="1"`) ||
		!strings.Contains(out, `data-q="fresh Fresh Inc" data-kind="api" data-auth="0" data-changed="0"`) {
		t.Error("a server with no events must be flagged unchanged, and one with events changed")
	}
}

// TestCategoryLanguage: the page states the product category in the brief's
// words. "integration reliability" is the locked category; "AI reliability" is
// explicitly not the product category and must never appear as one.
func TestCategoryLanguage(t *testing.T) {
	out := strings.ToLower(renderFixture(t, true, true))
	if !strings.Contains(out, "integration reliability") {
		t.Error("page never states the integration-reliability category")
	}
	if strings.Contains(out, "ai reliability") {
		t.Error("page uses AI reliability as a product category")
	}
}

// flapRoot builds a dataset where one field changed and changed back within a
// single day — the case the per-observation snapshot chain now makes visible,
// and the one the old per-date key silently erased.
func flapRoot(t *testing.T) string {
	t.Helper()
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	extra := []string{
		// object -> string in the morning...
		`{"date":"2026-08-27","prev_date":"2026-08-26","observed_at":"2026-08-27","prev_observed_at":"2026-08-26","server":"loud","kind":"output","severity":"BREAKING","rule":"output-property-type-changed","tool":"flip","field_path":"output.k","before":{"type":"object"},"after":{"type":"string"}}`,
		// ...and back again by the evening.
		`{"date":"2026-08-27","prev_date":"2026-08-27","observed_at":"2026-08-27T164100Z","prev_observed_at":"2026-08-27","server":"loud","kind":"output","severity":"BREAKING","rule":"output-property-type-changed","tool":"flip","field_path":"output.k","before":{"type":"string"},"after":{"type":"object"}}`,
	}
	path := filepath.Join(root, "data", "changes.jsonl")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, []byte(strings.Join(extra, "\n")+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestFlapCollapsesToOneRow: a change and its revert on the same day are one
// event. Two rows would read as two independent breakages, would double the
// server's weight in the concentration caveat, and would make a server that
// ended the day exactly where it started look like the noisiest on the page.
func TestFlapCollapsesToOneRow(t *testing.T) {
	p, err := Build(reconciled(t, flapRoot(t)))
	if err != nil {
		t.Fatal(err)
	}

	var flip *Finding
	for i := range p.Findings {
		if p.Findings[i].Tool == "flip" {
			if flip != nil {
				t.Fatal("the flap rendered as more than one row")
			}
			flip = &p.Findings[i]
		}
	}
	if flip == nil {
		t.Fatal("the flap produced no row at all")
	}
	if flip.Observations != 2 {
		t.Errorf("Observations = %d, want 2", flip.Observations)
	}
	if !flip.Unstable {
		t.Error("a field that ended the day where it started must be marked unstable")
	}
	// Severity stays breaking: the vocabulary is product-fixed, and a contract
	// that is briefly incompatible breaks callers while it is.
	if flip.Severity != SeverityBreaking {
		t.Errorf("severity = %q, want breaking", flip.Severity)
	}
	want := []string{`{"type":"object"}`, `{"type":"string"}`, `{"type":"object"}`}
	if len(flip.Sequence) != len(want) {
		t.Fatalf("sequence = %v, want %v", flip.Sequence, want)
	}
	for i := range want {
		if flip.Sequence[i] != want[i] {
			t.Errorf("sequence[%d] = %s, want %s", i, flip.Sequence[i], want[i])
		}
	}
	if p.ComparisonsCollapsed != 1 {
		t.Errorf("ComparisonsCollapsed = %d, want 1", p.ComparisonsCollapsed)
	}

	out := renderPage(t, p)
	if !strings.Contains(out, `<span class="chip is-unstable"`) {
		t.Error("the unstable marker is not rendered")
	}
	if !strings.Contains(out, "2 observations on 2026-08-27") {
		t.Error("the row does not say how many observations it folds")
	}
	if strings.Contains(out, "classifier lines") {
		t.Error("two observations of one line each must not be reported as extra classifier lines")
	}
	if !strings.Contains(out, `folded into the rows above rather than counted again`) {
		t.Error("the page does not state that observations were folded")
	}
}

// TestRateIsCadenceInvariant: the headline is a share of SERVER-DAYS, which is
// what the copy has always said. Two observations of the same server on one day
// must not count as two changed days — otherwise running the job more often
// moves the published number on its own.
func TestRateIsCadenceInvariant(t *testing.T) {
	base, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	flap, err := Build(reconciled(t, flapRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	// loud already carries signal on 2026-08-27 in the fixture, so observing it
	// twice more that day must not move the headline at all. That is the whole
	// property: fetching more often buys resolution, never a bigger number.
	if flap.SignalEvents != base.SignalEvents {
		t.Errorf("signal days = %d, want %d — an extra observation of an already-changed day moved the rate",
			flap.SignalEvents, base.SignalEvents)
	}
	if flap.RatePct != base.RatePct {
		t.Errorf("headline rate moved from %s%% to %s%% on cadence alone",
			base.RatePct, flap.RatePct)
	}
	if flap.Reported.ComparisonDays != base.Reported.ComparisonDays {
		t.Errorf("denominator moved with cadence: %d -> %d",
			base.Reported.ComparisonDays, flap.Reported.ComparisonDays)
	}
	// And the second observation of that same day must not add another.
	seen := map[string]bool{}
	for _, f := range flap.Findings {
		seen[f.Server+"|"+f.Date] = true
	}
	if n := len(seen); n != flap.SignalEvents {
		t.Errorf("rendered %d distinct server-days but the rate counted %d", n, flap.SignalEvents)
	}
}

func renderPage(t *testing.T, p *Page) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Render(&buf, p, false); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// TestFlapWithinDay: a field that changes and changes BACK within one day is
// one row, marked unstable, at the severity it had while it lasted.
//
// This test used to exercise the 2026-08-28 neon shape — a required input
// removed, then restored by an ADDITIVE line the same day, the restore joining
// the row as its return leg. Since ruling R-B (2026-09-17) additive changes
// never reach the record, so that return leg no longer exists to join, and a
// field removed and restored within a day now reads as a plain removal. That
// gap is recorded as an open question for the ruling's owner (docs session
// note 2026-09-17, "same-day restore"), not papered over here: this test pins
// what the page can still do honestly, which is fold a flap whose BOTH legs are
// reported findings.
func TestFlapWithinDay(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		`{"date":"2026-08-27","prev_date":"2026-08-26","observed_at":"2026-08-27","prev_observed_at":"2026-08-26","server":"loud","kind":"output","severity":"BREAKING","rule":"output-property-type-changed","tool":"charge","field_path":"output.amount","before":{"type":"number"},"after":{"type":"string"}}`,
		`{"date":"2026-08-27","prev_date":"2026-08-27","observed_at":"2026-08-27T164100Z","prev_observed_at":"2026-08-27","server":"loud","kind":"output","severity":"BREAKING","rule":"output-property-type-changed","tool":"charge","field_path":"output.amount","before":{"type":"string"},"after":{"type":"number"}}`,
	)
	p := buildFixture(t, root)
	var row *Finding
	for i := range p.Findings {
		if p.Findings[i].Tool == "charge" {
			row = &p.Findings[i]
		}
	}
	if row == nil {
		t.Fatal("the flap produced no row")
	}
	if row.Observations != 2 {
		t.Errorf("Observations = %d, want 2 — both legs of the flap are one row", row.Observations)
	}
	if !row.Unstable {
		t.Error("a field that changed and changed back the same day is unstable")
	}
	if row.Severity != SeverityBreaking || row.ChangeKind != "output" {
		t.Errorf("row = %s/%s, want output/breaking — it was incompatible while it lasted", row.ChangeKind, row.Severity)
	}
}

// --- coverage + version census in the structured data ---------------------

// writeSummary writes a summary.json with the given totals patched in, so a
// test can vary one thing without restating the whole fixture.
func censusRoot(t *testing.T, patch map[string]any) string {
	t.Helper()
	root := fixtureRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "data", "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sum map[string]any
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	totals := sum["totals"].(map[string]any)
	for k, v := range patch {
		totals[k] = v
	}
	out, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "data", "summary.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCoverageCarriesItsDenominator(t *testing.T) {
	root := censusRoot(t, map[string]any{
		"schema_census": map[string]any{
			"tools": 200, "with_output_schema": 50,
			"output_schema_composed": 7, "output_schema_non_object_root": 3,
		},
		"census_servers": 20,
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if p.Coverage.Pct != "25%" {
		t.Errorf("Coverage.Pct = %q, want 25%%", p.Coverage.Pct)
	}
	if p.Coverage.Tools != 200 || p.Coverage.Servers != 20 {
		t.Errorf("denominators = %d tools / %d servers", p.Coverage.Tools, p.Coverage.Servers)
	}
	if p.Coverage.SmallDenominator {
		t.Error("20 servers is not a small denominator")
	}

	ld, err := p.JSONLD()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		VariableMeasured []struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"variableMeasured"`
	}
	if err := json.Unmarshal([]byte(ld), &doc); err != nil {
		t.Fatalf("JSON-LD is not valid JSON: %v", err)
	}
	got := map[string]any{}
	for _, v := range doc.VariableMeasured {
		got[v.Name] = v.Value
	}
	// The percentage must never travel through structured data without the
	// denominator it was computed over.
	for _, name := range []string{"outputSchema coverage", "tools surveyed", "servers surveyed"} {
		if _, ok := got[name]; !ok {
			t.Errorf("JSON-LD variableMeasured missing %q; has %v", name, got)
		}
	}
	if got["outputSchema coverage"] != "25%" {
		t.Errorf("coverage value = %v", got["outputSchema coverage"])
	}
}

func TestSmallDenominatorIsFlagged(t *testing.T) {
	root := censusRoot(t, map[string]any{
		"schema_census":  map[string]any{"tools": 12, "with_output_schema": 6},
		"census_servers": 3,
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if !p.Coverage.SmallDenominator {
		t.Error("3 servers must be flagged as a small denominator")
	}
}

// No census at all must render as "—", never as a measured 0%.
func TestAbsentCoverageIsNotZeroPercent(t *testing.T) {
	p, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	if p.Coverage.Pct != "—" {
		t.Errorf("Coverage.Pct = %q, want an em dash for no data", p.Coverage.Pct)
	}
	if p.Coverage.SmallDenominator {
		t.Error("no data is not a small denominator")
	}
	ld, err := p.JSONLD()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ld), "outputSchema coverage") {
		t.Error("a coverage variable must not be published when nothing was measured")
	}
}

func TestVersionCensusOrderedAndDescribed(t *testing.T) {
	root := censusRoot(t, map[string]any{
		"versions": map[string]any{
			"by_version": map[string]int{"2025-11-25": 4, "2026-07-28": 9, "2025-06-18": 4},
			"servers":    17, "declared": 2,
		},
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Versions) != 3 {
		t.Fatalf("got %d version rows", len(p.Versions))
	}
	if p.Versions[0].Version != "2026-07-28" || p.Versions[0].Servers != 9 {
		t.Errorf("first row = %+v, want the most common revision", p.Versions[0])
	}
	if p.Versions[1].Version != "2025-11-25" {
		t.Errorf("tie order = %q, want newest first", p.Versions[1].Version)
	}
	ld, err := p.JSONLD()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ld), "servers on protocol revision 2026-07-28") {
		t.Error("the version census must reach the structured data")
	}
}

// A summary written by a newer classifier must fail loudly, not render a page
// whose missing numbers look like zeroes.
func TestBuildRefusesNewerSchemaVersion(t *testing.T) {
	root := censusRoot(t, nil)
	b, _ := os.ReadFile(filepath.Join(root, "data", "summary.json"))
	var sum map[string]any
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	sum["schema_version"] = SupportedSummarySchema + 1
	out, _ := json.Marshal(sum)
	if err := os.WriteFile(filepath.Join(root, "data", "summary.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(reconciled(t, root)); err == nil {
		t.Fatal("want an error for a summary shape from the future")
	} else if !strings.Contains(err.Error(), "schema_version") {
		t.Errorf("error = %v, want it to name schema_version", err)
	}
}

// Only the current shape renders. An unversioned (v1) or v2 file is REFUSED:
// its changes_by_class mixed kind and severity in one label, and reading it
// under the R-A model would mean guessing which axis each class belonged to.
func TestBuildAcceptsOnlyTheCurrentSchema(t *testing.T) {
	for _, tc := range []struct {
		v    any // nil = remove the field
		want bool
	}{{SupportedSummarySchema, true}, {nil, false}, {2, false}} {
		root := censusRoot(t, nil)
		patchSummary(t, root, func(sum map[string]any) {
			if tc.v == nil {
				delete(sum, "schema_version")
			} else {
				sum["schema_version"] = tc.v
			}
		})
		_, err := Build(reconciled(t, root))
		if tc.want && err != nil {
			t.Errorf("schema_version %v: %v", tc.v, err)
		}
		if !tc.want && (err == nil || !strings.Contains(err.Error(), "schema_version")) {
			t.Errorf("schema_version %v: want a refusal naming schema_version, got %v", tc.v, err)
		}
	}
}

// TestBuildRefusesSummaryDisagreement: the page and data/summary.json are
// computed by two programs from one record, and the page cites the file. When
// they disagree the build refuses rather than publish two numbers.
func TestBuildRefusesSummaryDisagreement(t *testing.T) {
	for _, field := range []string{"signal_events", "change_events", "rows"} {
		root := reconciled(t, fixtureRoot(t))
		patchSummary(t, root, func(sum map[string]any) {
			rep := sum["totals"].(map[string]any)["reported"].(map[string]any)
			rep[field] = rep[field].(float64) + 1
		})
		_, err := Build(root) // NOT reconciled: the disagreement is the point
		if err == nil || !strings.Contains(err.Error(), "refusing to publish two numbers") {
			t.Errorf("%s off by one: want a refusal, got %v", field, err)
		}
	}
}

// TestInfoOnlyEventIsAnEventButNotSignal: R-D counts an event for any
// reported finding, but the headline rate counts only WARNING-or-BREAKING
// events. An INFO-only day is shown and counted as an event, never in the rate.
func TestInfoOnlyEventIsAnEventButNotSignal(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		`{"date":"2026-08-26","prev_date":"2026-08-25","server":"quiet","kind":"input","severity":"INFO","rule":"input-property-renamed","tool":"t","field_path":"input.fooBar","before":{"name":"fooBar","schema":{"type":"string"}},"after":{"name":"foo_bar","schema":{"type":"string"}}}`,
	)
	p := buildFixture(t, root)
	base := buildFixture(t, fixtureRoot(t))
	if p.EventsTotal != base.EventsTotal+1 || p.EventsInfo != 1 {
		t.Errorf("events = %d (%d info), base %d — an INFO-only day is an event", p.EventsTotal, p.EventsInfo, base.EventsTotal)
	}
	if p.SignalEvents != base.SignalEvents || p.RatePct != base.RatePct {
		t.Errorf("rate = %s (%d), base %s (%d) — an INFO-only day moved the headline", p.RatePct, p.SignalEvents, base.RatePct, base.SignalEvents)
	}
	if !strings.Contains(renderPage(t, p), "1 event carried info findings only.") {
		t.Error("the matrix caption must say when an event carried info findings only")
	}
}

// TestExclusionsArePublished: every declared exclusion is listed in the
// method section with its server, subtree and reason (ruling 2) — an
// exclusion nobody can see is indistinguishable from a silent filter.
func TestExclusionsArePublished(t *testing.T) {
	root := fixtureRoot(t)
	patchSummary(t, root, func(sum map[string]any) {
		sum["totals"].(map[string]any)["exclusions"] = []any{map[string]any{
			"server": "loud", "path": "output.storages.datasets.default.itemsSchema",
			"reason": "provider declares this subtree inferred from historical runs",
		}}
	})
	p := buildFixture(t, root)
	if len(p.Exclusions) != 1 {
		t.Fatalf("exclusions = %+v", p.Exclusions)
	}
	out := renderPage(t, p)
	for _, want := range []string{
		`<div id="exclusions">`,
		"<b>Excluded from classification.</b>",
		"<td>loud</td><td><code>output.storages.datasets.default.itemsSchema</code></td><td>provider declares this subtree inferred from historical runs</td>",
		`<strong>1 declared exclusion</strong> keeps a schema subtree out of classification`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(renderPage(t, buildFixture(t, fixtureRoot(t))), `<div id="exclusions">`) {
		t.Error("the exclusions block renders with no exclusions declared")
	}
}

// TestDenominatorIsTheOnePrinted: the rate divides signal days by comparison
// DAYS, so every place the page states the fraction must print that same
// denominator. Pairs and days differ the moment a day is re-observed, and a
// page that divides by one and prints the other is wrong in the one number it
// exists to publish.
func TestDenominatorIsTheOnePrinted(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	// Six pairs but only five days: one day was observed twice.
	patchSummary(t, root, func(sum map[string]any) {
		rep := sum["totals"].(map[string]any)["reported"].(map[string]any)
		rep["comparison_pairs"] = 6
		rep["comparison_days"] = 5
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if p.Reported.ComparisonDays != 5 || p.RatePct != "60" {
		t.Fatalf("rate = %s%% over %d days, want 60%% over 5", p.RatePct, p.Reported.ComparisonDays)
	}
	out := renderPage(t, p)
	for _, want := range []string{
		"60% of comparison days carried a warning-or-breaking change event &mdash; 3 of 5.",
		"3 of 5 server-days with a previous observation",
		"<span>5 comparison days</span>",
		"(6 observation pairs sit behind the 5 days.)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(out, "3 of 6") {
		t.Error("the page prints the pair count where the rate was divided by days")
	}
}

// patchSummary applies f to the fixture's summary.json in place.
func patchSummary(t *testing.T, root string, f func(map[string]any)) {
	t.Helper()
	path := filepath.Join(root, "data", "summary.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var sum map[string]any
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	f(sum)
	out, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestServersTableShowsComparisonDays: the column is days, because that is the
// unit the headline is measured in. A server observed twice on one of its
// four days has three comparison days and four pairs; four next to four days
// observed would be impossible by the page's own definition.
func TestServersTableShowsComparisonDays(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	patchSummary(t, root, func(sum map[string]any) {
		for _, srv := range sum["servers"].([]any) {
			row := srv.(map[string]any)
			if row["server"] == "loud" {
				row["comparison_pairs"] = 4
				row["comparison_days"] = 3
			}
		}
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var loud, quiet ServerRow
	for _, r := range p.Servers {
		switch r.Server {
		case "loud":
			loud = r
		case "quiet":
			quiet = r
		}
	}
	if loud.ComparisonDays != 3 || loud.ComparisonPairs != 4 {
		t.Errorf("loud = %d days / %d pairs, want 3 / 4", loud.ComparisonDays, loud.ComparisonPairs)
	}
	// A summary without comparison_days (pre-2026-09) falls back to pairs,
	// which are equal at daily cadence.
	if quiet.ComparisonDays != 3 {
		t.Errorf("quiet = %d comparison days, want the pair count 3 as fallback", quiet.ComparisonDays)
	}
	out := renderPage(t, p)
	if !strings.Contains(out, `<button type="button" class="sort-btn">Comparison days</button>`) {
		t.Error("the column is not labelled as days")
	}
	if !regexp.MustCompile(`<td class="num">4</td>\s*<td class="num">3</td>`).MatchString(out) {
		t.Error("loud's row does not show 4 days observed / 3 comparison days")
	}
}

// TestOneRowSet: a server that refused the latest run is not in the table, so
// its history must not reach the feed, the tiles, the rule bar or the
// concentration caveat either. Before this, one such line was in the feed
// while its server was absent from the table, and the concentration divided
// by a count no tile showed.
func TestOneRowSet(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	// "locked" is auth_required in the summary but has an old wording change.
	appendChanges(t, root,
		`{"date":"2026-08-26","prev_date":"2026-08-25","server":"locked","kind":"wording","severity":"WARNING","rule":"description-changed","tool":"secret","field_path":"description","before":"Old words.","after":"New words."}`,
		`{"date":"2026-08-26","prev_date":"2026-08-25","server":"locked","kind":"catalog","severity":"BREAKING","rule":"operation-removed","tool":"gone-too"}`,
	)
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	base, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	if p.FindingsTotal != base.FindingsTotal || p.RowsBreaking != base.RowsBreaking || p.RowsWarning != base.RowsWarning {
		t.Errorf("rows = %d (%d/%d), base %d (%d/%d) — an unreported server's lines reached the row set",
			p.FindingsTotal, p.RowsBreaking, p.RowsWarning, base.FindingsTotal, base.RowsBreaking, base.RowsWarning)
	}
	if p.SignalEvents != base.SignalEvents {
		t.Errorf("signal events = %d, base %d — an unreported server moved the rate", p.SignalEvents, base.SignalEvents)
	}
	if p.EventsTotal != base.EventsTotal || p.EventsBreaking != base.EventsBreaking {
		t.Errorf("events = %d (%d breaking), base %d (%d) — an unreported server added events",
			p.EventsTotal, p.EventsBreaking, base.EventsTotal, base.EventsBreaking)
	}
	total := 0
	for _, r := range p.Rules {
		total += r.Count
		if r.Rule == "operation-removed" && r.Count != 1 {
			t.Errorf("rule bar counts %d operation-removed, want 1", r.Count)
		}
	}
	if total != p.FindingsTotal {
		t.Errorf("rule bar sums to %d, feed has %d rows — two units on one page", total, p.FindingsTotal)
	}
	if out := renderPage(t, p); strings.Contains(out, "gone-too") || strings.Contains(out, "New words") {
		t.Error("an unreported server's finding was rendered")
	}
}

func appendChanges(t *testing.T, root string, lines ...string) {
	t.Helper()
	path := filepath.Join(root, "data", "changes.jsonl")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, []byte(strings.Join(lines, "\n")+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestObservationsCountSnapshotKeys: two classifier lines from ONE comparison
// — an enum value removed and another added, both filed against the same field
// with identical fragments — are one observation of one field. Counting lines
// said "2 observations" of a server that was looked at once, and inflated the
// folded-comparisons figure with it.
func TestObservationsCountSnapshotKeys(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"output","severity":"BREAKING","rule":"output-enum-value-removed","tool":"list_cities","field_path":"output.kind","before":{"enum":["city","region"]},"after":{"enum":["city","state"]}}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"output","severity":"WARNING","rule":"output-enum-value-added","tool":"list_cities","field_path":"output.kind","before":{"enum":["city","region"]},"after":{"enum":["city","state"]}}`,
	)
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var row *Finding
	for i := range p.Findings {
		if p.Findings[i].Tool == "list_cities" {
			if row != nil {
				t.Fatal("one field on one day rendered as two rows")
			}
			row = &p.Findings[i]
		}
	}
	if row == nil {
		t.Fatal("the enum change produced no row")
	}
	if row.Observations != 1 || row.Lines != 2 {
		t.Errorf("Observations = %d, Lines = %d, want 1 observation folding 2 lines", row.Observations, row.Lines)
	}
	if row.Sequence != nil || row.Unstable || row.LatestTime != "" {
		t.Errorf("a single observation must not carry a sequence: %+v", row)
	}
	if row.Severity != SeverityBreaking || row.Rule != "output-enum-value-removed" {
		t.Errorf("row = %s / %s, want the breaking line to name the row", row.Severity, row.Rule)
	}
	if p.ComparisonsCollapsed != 0 {
		t.Errorf("ComparisonsCollapsed = %d, want 0 — nothing was observed twice", p.ComparisonsCollapsed)
	}
	// Both lines are counted under their own severity in the rows, while the
	// folded row shows the higher one.
	if p.RowsBreaking != 3 || p.RowsWarning != 2 {
		t.Errorf("rows = %d breaking / %d warning, want 3 / 2 — each line counts under its own severity", p.RowsBreaking, p.RowsWarning)
	}
	out := renderPage(t, p)
	if strings.Contains(out, "2 observations on 2026-08-27") {
		t.Error("the page claims two observations for one comparison")
	}
	if !strings.Contains(out, "2 classifier lines on one observation, shown as one row") {
		t.Error("the page does not say the row folds two lines")
	}
}

// TestCalendarCoverageNamesTheMissedDay: the watch's age is its span, and the
// days without a run are named. "19 days watched" beside "since 2026-08-24 ·
// as of 2026-09-12" was a 20-day span with one day lost to a billing block,
// and the page did not say which.
func TestCalendarCoverageNamesTheMissedDay(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	patchSummary(t, root, func(sum map[string]any) {
		sum["first_date"] = "2026-08-24"
		sum["as_of_date"] = "2026-08-28"
		sum["totals"].(map[string]any)["calendar_days"] = 4
	})
	for _, d := range []string{"2026-08-24", "2026-08-25", "2026-08-27", "2026-08-28"} {
		write(t, filepath.Join(root, "data", "status", d+".json"), "[]")
	}
	// Not a run record: must be ignored.
	write(t, filepath.Join(root, "data", "status", "notes.txt"), "x")
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if p.DaysObserved != 4 || p.DaysSpan != 5 {
		t.Errorf("coverage = %d of %d, want 4 of 5", p.DaysObserved, p.DaysSpan)
	}
	if len(p.MissedDates) != 1 || p.MissedDates[0] != "2026-08-26" {
		t.Errorf("missed = %v, want [2026-08-26]", p.MissedDates)
	}
	out := renderPage(t, p)
	if !strings.Contains(out, "4 of 5 days observed (2026-08-26 missed)") {
		t.Error("the meta strip does not name the missed day")
	}
	if !strings.Contains(out, "<strong>5 calendar days old</strong>, 4 of them observed") {
		t.Error("the caveat does not state the span as the watch's age")
	}

	// Without a status directory the summary's count stands in and no day is
	// named — never a fabricated one.
	bare, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	if bare.DaysObserved != 3 || bare.DaysSpan != 3 || bare.MissedDates != nil {
		t.Errorf("bare fixture coverage = %d of %d (%v), want 3 of 3 with nothing named",
			bare.DaysObserved, bare.DaysSpan, bare.MissedDates)
	}
}

// TestWebfontLinkIsTheSystemsOwn: the one stylesheet the page fetches is the
// design system's webfont pair, Space Grotesk + IBM Plex Mono, exactly as
// tokens.json names it. The token stacks reference no other family, so
// fetching Plex Sans/Serif was a request whose result nothing used.
func TestWebfontLinkIsTheSystemsOwn(t *testing.T) {
	out := renderFixture(t, true, false)
	links := stylesheetLink.FindAllString(out, -1)
	if len(links) != 1 {
		t.Fatalf("stylesheet links = %v", links)
	}
	for _, want := range []string{"family=Space+Grotesk:", "family=IBM+Plex+Mono:", "display=swap"} {
		if !strings.Contains(links[0], want) {
			t.Errorf("webfont link missing %q: %s", want, links[0])
		}
	}
	for _, stale := range []string{"Plex+Sans", "Plex+Serif"} {
		if strings.Contains(links[0], stale) {
			t.Errorf("webfont link still requests %s: %s", stale, links[0])
		}
	}
}

// TestThemeIsLightStampedDarkByChoice: the served document stamps the light
// scheme, so a dark-OS visitor sees the page as published; dark is only ever a
// stored choice made with the toggle, whose served label and aria-label
// already describe what it does before any script runs.
func TestThemeIsLightStampedDarkByChoice(t *testing.T) {
	out := renderFixture(t, true, false)
	if !strings.HasPrefix(out, "<!doctype html>\n<html lang=\"en\" data-flanj-theme=\"light\">") {
		t.Errorf("standalone shell does not stamp the light theme:\n%s", out[:80])
	}
	if !strings.Contains(out, `<button class="tbtn" id="themeflip" type="button" aria-label="Switch to dark theme" aria-pressed="false">dark</button>`) {
		t.Error("the theme button's served label and aria-label do not describe the switch from the stamped default")
	}
	for _, want := range []string{"localStorage.getItem('flanj.theme')", "setAttribute('data-flanj-theme', theme)"} {
		if !strings.Contains(out, want) {
			t.Errorf("theme script missing %q", want)
		}
	}
	if strings.Contains(out, "prefers-color-scheme: dark').matches") || strings.Contains(out, "systemDark") {
		t.Error("the toggle consults the OS scheme; dark is a choice, not an inference")
	}
}

// TestFeedCapIsStated: when the feed cap truncates what is shown, the page
// says so with both numbers; when it does not bite, it says nothing.
func TestFeedCapIsStated(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	var lines []string
	for i := 0; i < maxFindings+5; i++ {
		lines = append(lines, fmt.Sprintf(`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","kind":"catalog","severity":"BREAKING","rule":"operation-removed","tool":"t%d"}`, i))
	}
	appendChanges(t, root, lines...)
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if !p.FindingsCapped || p.FindingsShown != maxFindings || p.FindingsTotal != maxFindings+5+3 {
		t.Errorf("capped=%v shown=%d total=%d", p.FindingsCapped, p.FindingsShown, p.FindingsTotal)
	}
	if out := renderPage(t, p); !strings.Contains(out, fmt.Sprintf("Only the newest %d of %d rows are rendered here", maxFindings, maxFindings+8)) {
		t.Error("the cap is not stated on the page")
	}
	if out := renderFixture(t, true, false); strings.Contains(out, "rows are rendered here") {
		t.Error("the cap sentence appears when the cap did not bite")
	}
}

// snapshotFixture writes the snapshot files and run records behind the
// standard fixture, so the exports have something real to publish.
func snapshotFixture(t *testing.T, root string) {
	t.Helper()
	for _, sd := range []struct{ server, key string }{
		{"loud", "2026-08-25"}, {"loud", "2026-08-26"}, {"loud", "2026-08-27"},
		{"quiet", "2026-08-25"}, {"quiet", "2026-08-26"}, {"quiet", "2026-08-27"},
		{"fresh", "2026-08-27"},
	} {
		write(t, filepath.Join(root, "snapshots", sd.server, sd.key+".json"),
			fmt.Sprintf(`{"server":%q,"date":%q,"tools":[]}`, sd.server, sd.key))
	}
	for _, d := range []string{"2026-08-25", "2026-08-26", "2026-08-27"} {
		write(t, filepath.Join(root, "data", "status", d+".json"), "[]")
	}
	write(t, filepath.Join(root, "data", "status", "README.txt"), "not a run record")
}

// TestAnchorsAreDeterministic: a finding's anchor is derived from its row key
// alone, so a link to a row keeps resolving as the record grows, and two
// fields of one server on one day never share one.
func TestAnchorsAreDeterministic(t *testing.T) {
	a, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i := range a.Findings {
		if a.Findings[i].Anchor != b.Findings[i].Anchor {
			t.Errorf("anchor changed between two builds of the same record: %s vs %s", a.Findings[i].Anchor, b.Findings[i].Anchor)
		}
		if seen[a.Findings[i].Anchor] {
			t.Errorf("duplicate anchor %s", a.Findings[i].Anchor)
		}
		seen[a.Findings[i].Anchor] = true
		if !regexp.MustCompile(`^f-[a-z0-9-]+-\d{4}-\d{2}-\d{2}-[0-9a-f]{8}$`).MatchString(a.Findings[i].Anchor) {
			t.Errorf("anchor %q is not of the form f-<server>-<date>-<8 hex>", a.Findings[i].Anchor)
		}
	}
	// Same field, same day, different tool: different anchor.
	if anchorFor(rowKey{"loud", "2026-08-26", "a", "output.y"}) == anchorFor(rowKey{"loud", "2026-08-26", "b", "output.y"}) {
		t.Error("two rows with different keys share an anchor")
	}
}

// TestRowsNameTheirSnapshots: every row carries the two snapshot keys it was
// classified between — the full observation key when a day held several,
// else the date — and the published path of each.
func TestRowsNameTheirSnapshots(t *testing.T) {
	p, err := Build(reconciled(t, flapRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Findings {
		if f.Key == "" || f.PrevKey == "" || f.Snapshot == "" || f.PrevSnapshot == "" {
			t.Errorf("row %s is missing its snapshot keys: %+v", f.Anchor, f)
		}
		if f.Snapshot != "snapshots/"+f.Server+"/"+f.Key+".json" {
			t.Errorf("row %s snapshot path = %s", f.Anchor, f.Snapshot)
		}
		if f.Tool == "flip" && (f.PrevKey != "2026-08-26" || f.Key != "2026-08-27T164100Z") {
			t.Errorf("flap row keys = %s -> %s, want 2026-08-26 -> 2026-08-27T164100Z", f.PrevKey, f.Key)
		}
	}
}

// TestExportsArePublished: the multi-file emit. Beside the page: the record and
// the rollup verbatim, the rendered rows and tables as JSON, every run record,
// and both snapshots behind every rendered finding — nothing more from
// snapshots/, because the repository is private until launch.
func TestExportsArePublished(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	snapshotFixture(t, root)
	// An extra snapshot no finding references must NOT be published.
	write(t, filepath.Join(root, "snapshots", "loud", "2026-08-24.json"), `{"server":"loud","date":"2026-08-24","tools":[]}`)

	out := filepath.Join(t.TempDir(), "site")
	p, err := WriteFile(reconciled(t, root), filepath.Join(out, "index.html"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExports(root, out, p); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"index.html", "changes.jsonl", "findings.json", "summary.json", "servers.json", "rules.json",
		"status/2026-08-25.json", "status/2026-08-26.json", "status/2026-08-27.json",
		"snapshots/loud/2026-08-25.json", "snapshots/loud/2026-08-26.json", "snapshots/loud/2026-08-27.json",
		"snapshots/quiet/2026-08-26.json", "snapshots/quiet/2026-08-27.json",
	} {
		if _, err := os.Stat(filepath.Join(out, want)); err != nil {
			t.Errorf("export missing: %s", want)
		}
	}
	for _, unwanted := range []string{"snapshots/loud/2026-08-24.json", "snapshots/quiet/2026-08-25.json", "snapshots/fresh/2026-08-27.json", "status/README.txt"} {
		if _, err := os.Stat(filepath.Join(out, unwanted)); err == nil {
			t.Errorf("published a file no finding references: %s", unwanted)
		}
	}
	// Verbatim means byte-identical.
	for _, name := range []string{"changes.jsonl", "summary.json"} {
		a, _ := os.ReadFile(filepath.Join(root, "data", name))
		b, _ := os.ReadFile(filepath.Join(out, name))
		if !bytes.Equal(a, b) {
			t.Errorf("%s is not a verbatim copy", name)
		}
	}

	// findings.json is the rendered row set, with raw fragments and anchors.
	var fj struct {
		RowsTotal      int    `json:"rows_total"`
		ComparisonDays int    `json:"comparison_days"`
		SignalEvents   int    `json:"signal_events"`
		Pct            string `json:"signal_events_pct"`
		Rows           []struct {
			Anchor, Server, Rule, Tool, Snapshot, Severity, URL string
			Key                                                 string `json:"snapshot_key"`
			PrevKey                                             string `json:"prev_snapshot_key"`
			Before                                              any
			Credentialed                                        bool
		} `json:"rows"`
	}
	b, _ := os.ReadFile(filepath.Join(out, "findings.json"))
	if err := json.Unmarshal(b, &fj); err != nil {
		t.Fatalf("findings.json: %v", err)
	}
	if fj.RowsTotal != 3 || len(fj.Rows) != 3 || fj.ComparisonDays != 6 || fj.SignalEvents != 3 || fj.Pct != "50" {
		t.Errorf("findings.json header = %+v", fj)
	}
	for _, r := range fj.Rows {
		if r.Anchor == "" || r.Key == "" || r.PrevKey == "" || r.Snapshot == "" || !strings.HasPrefix(r.URL, "https://drift.flanj.io/#f-") {
			t.Errorf("findings.json row lacks anchor/keys/url: %+v", r)
		}
		if r.Rule == "output-property-type-changed" {
			if m, ok := r.Before.(map[string]any); !ok || m["type"] != "number" {
				t.Errorf("findings.json carries the fragment as %v, want raw JSON", r.Before)
			}
		}
		if r.Rule == "description-changed" {
			if _, ok := r.Before.(string); !ok {
				t.Errorf("a wording row's before is %T, want the description string", r.Before)
			}
		}
	}

	// servers.json: every reported server, with the probe on anonymous rows.
	var sj []struct {
		Server, URL, Probe string
		Credentialed       bool
		ComparisonDays     int `json:"comparison_days"`
	}
	b, _ = os.ReadFile(filepath.Join(out, "servers.json"))
	if err := json.Unmarshal(b, &sj); err != nil {
		t.Fatalf("servers.json: %v", err)
	}
	if len(sj) != 3 {
		t.Errorf("servers.json has %d rows, want 3", len(sj))
	}
	for _, r := range sj {
		if r.Credentialed || !strings.Contains(r.Probe, "curl -sS 'https://"+r.Server+".example/mcp'") || !strings.Contains(r.Probe, `"method":"tools/list"`) {
			t.Errorf("servers.json row %s: credentialed=%v probe=%q", r.Server, r.Credentialed, r.Probe)
		}
	}

	// rules.json: the whole vocabulary, with counts from the rendered rows.
	var rj []struct {
		Rule, Kind, Severity, Trigger, Consequence string
		Reported                                   bool
		Count                                      int
	}
	b, _ = os.ReadFile(filepath.Join(out, "rules.json"))
	if err := json.Unmarshal(b, &rj); err != nil {
		t.Fatalf("rules.json: %v", err)
	}
	if len(rj) != len(AllRules()) || len(rj) < 17 {
		t.Errorf("rules.json has %d rules, want the classifier's %d", len(rj), len(AllRules()))
	}
	counts := map[string]int{}
	for _, r := range rj {
		if r.Consequence == "" || r.Trigger == "" || r.Kind == "" || (r.Reported && r.Severity == "") || (!r.Reported && r.Severity != "") {
			t.Errorf("rule %s is missing a sentence: %+v", r.Rule, r)
		}
		counts[r.Rule] = r.Count
		if r.Rule == "output-optional-property-added" && r.Reported {
			t.Error("an additive rule is marked as reported")
		}
	}
	if counts["operation-removed"] != 1 || counts["output-property-type-changed"] != 1 || counts["description-changed"] != 1 || counts["operation-added"] != 0 {
		t.Errorf("rules.json counts = %v", counts)
	}
}

// A snapshot referenced by a rendered finding that is not on disk is
// corruption of a record that derives from disk, and must not be papered
// over with a page that links to a 404.
func TestExportsRefuseMissingSnapshot(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	snapshotFixture(t, root)
	if err := os.Remove(filepath.Join(root, "snapshots", "quiet", "2026-08-27.json")); err != nil {
		t.Fatal(err)
	}
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExports(root, t.TempDir(), p); err == nil || !strings.Contains(err.Error(), "snapshot behind a rendered finding") {
		t.Errorf("err = %v, want a refusal naming the missing snapshot", err)
	}
}

// TestJSONLDDistribution: the structured data lists the published files, so
// the Dataset is downloadable in the sense schema.org means it.
func TestJSONLDDistribution(t *testing.T) {
	p, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	ld, err := p.JSONLD()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Distribution []struct {
			Type, Name, ContentURL, EncodingFormat string `json:",omitempty"`
		} `json:"distribution"`
	}
	if err := json.Unmarshal([]byte(ld), &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range doc.Distribution {
		got[d.Name] = d.ContentURL
	}
	for _, want := range []string{"changes.jsonl", "findings.json", "summary.json", "servers.json", "rules.json", "status/", "snapshots/"} {
		if got[want] != "https://drift.flanj.io/"+want {
			t.Errorf("distribution missing %s (got %v)", want, got)
		}
	}
}

// TestCredentialedRowsAreMarked: nine servers answer only with a credential
// attached; every row from one says so, in the table and in the feed, and the
// probe is offered only where it would answer.
func TestCredentialedRowsAreMarked(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	patchSummary(t, root, func(sum map[string]any) {
		for _, srv := range sum["servers"].([]any) {
			row := srv.(map[string]any)
			if row["server"] == "loud" {
				row["authed"] = true
			}
		}
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range p.Servers {
		if s.Server == "loud" && (!s.Authed || s.Probe != "") {
			t.Errorf("loud: authed=%v probe=%q, want credentialed with no probe", s.Authed, s.Probe)
		}
		if s.Server == "quiet" && (s.Authed || s.Probe == "") {
			t.Errorf("quiet: authed=%v probe=%q, want anonymous with a probe", s.Authed, s.Probe)
		}
	}
	for _, f := range p.Findings {
		if (f.Server == "loud") != f.Authed {
			t.Errorf("finding %s from %s: Authed=%v", f.Anchor, f.Server, f.Authed)
		}
	}
	out := renderPage(t, p)
	for _, want := range []string{
		`data-q="loud Loud Inc" data-kind="api" data-auth="1"`,
		`data-q="quiet Quiet Inc" data-kind="docs" data-auth="0"`,
		`<span class="chip is-cred">credentialed</span>`,
		`<span class="tier">anonymous</span>`,
		`<a class="endpoint" href="https://quiet.example/mcp" title="https://quiet.example/mcp">https://quiet.example/mcp</a>`,
		`<details class="probe"><summary>probe</summary><pre>curl -sS &#39;https://quiet.example/mcp&#39;`,
		`| jq &#39;.result.tools[].name&#39;</pre></details>`,
		`<span class="chip is-cred" title="This server answers tools/list only with a credential attached`,
		`id="s-anon"`, `id="e-anon"`,
		`id="e-count" aria-live="polite"`, `id="s-count" aria-live="polite"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Count(out, `<details class="probe">`) != 2 {
		t.Errorf("probe rendered %d times, want 2 (the anonymous rows only)", strings.Count(out, `<details class="probe">`))
	}
}

// TestHashSyncAndProvenance: views and anchors are in the URL, and the footer
// tells the truth about where the evidence lives.
func TestHashSyncAndProvenance(t *testing.T) {
	out := renderFixture(t, true, false)
	for _, want := range []string{
		"window.addEventListener('hashchange', showHash)",
		"lists.eventlist.reveal(event); event.open = true; current('events');",
		"var sections = ['lead', 'headline', 'events', 'servers', 'coverage', 'reachability', 'protocol', 'method', 'add-server'];",
		`<a href="https://github.com/flanj-io/collector">flanj-io/collector</a>`,
		"pinned at <code>v0.0.0-test</code>",
		`<a href="changes.jsonl" title="`,
		`<a href="findings.json" title="`,
		"is private until launch",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(out, "kept per server per day under <code>snapshots/</code>") {
		t.Error("the footer still points readers at a private directory as if it were published")
	}
}

// leadRoot builds a record whose largest event is a Neon-shaped release: two
// camelCase inputs renamed to snake_case (each ONE input-property-renamed row,
// as the classifier records it since 2026-09-17), an integer input removed
// whose string namesake is therefore NOT a rename, a tool removed, the
// fixture's wording change, and the two snapshot headers behind it — with
// serverInfo.version unchanged across them.
func leadRoot(t *testing.T) string {
	t.Helper()
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"input","severity":"INFO","rule":"input-property-renamed","tool":"compare","field_path":"input.branchId","before":{"name":"branchId","schema":{"type":"string"}},"after":{"name":"branch_id","schema":{"type":"string"}}}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"input","severity":"INFO","rule":"input-property-renamed","tool":"compare","field_path":"input.databaseName","before":{"name":"databaseName","schema":{"type":"string"}},"after":{"name":"database_name","schema":{"type":"string"}}}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"input","severity":"INFO","rule":"input-optional-property-removed","tool":"compare","field_path":"input.limit","before":{"type":"integer"}}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"catalog","severity":"BREAKING","rule":"operation-removed","tool":"old_tool"}`,
	)
	write(t, filepath.Join(root, "snapshots", "quiet", "2026-08-26.json"),
		`{"server":"quiet","date":"2026-08-26","protocolVersion":"2025-11-25","serverInfo":{"name":"quiet","version":"1.0.0"},"toolCount":35,"tools":[]}`)
	write(t, filepath.Join(root, "snapshots", "quiet", "2026-08-27.json"),
		`{"server":"quiet","date":"2026-08-27","protocolVersion":"2025-11-25","serverInfo":{"name":"quiet","version":"1.0.0"},"toolCount":101,"tools":[]}`)
	return root
}

// TestLeadIsTheLargestEvent: the lead is chosen by the data — the event with
// the most rows — and reads the two snapshot headers behind it. When the event
// renamed parameters and serverInfo.version did not move, the lead is told as
// a version-honesty story ("N parameters renamed while serverInfo.version
// stayed X"), not as a breakage count: a rename is INFO. Renames are read off
// the classifier's own rename rows; the page no longer pairs anything itself.
func TestLeadIsTheLargestEvent(t *testing.T) {
	p := buildFixture(t, leadRoot(t))
	if p.Lead == nil {
		t.Fatal("no lead event")
	}
	e := p.Lead
	if e.Server != "quiet" || e.Date != "2026-08-27" || len(e.Rows) != 5 ||
		e.Breaking != 1 || e.Warning != 1 || e.Info != 3 || e.Highest != SeverityBreaking {
		t.Fatalf("lead = %s %s, %d rows (%d breaking, %d warning, %d info, highest %s)",
			e.Server, e.Date, len(e.Rows), e.Breaking, e.Warning, e.Info, e.Highest)
	}
	if !e.HasHeaders || e.ToolsBefore != 35 || e.ToolsAfter != 101 || e.VersionBefore != "1.0.0" || e.VersionAfter != "1.0.0" || e.ProtocolAfter != "2025-11-25" {
		t.Errorf("lead headers = %+v", e)
	}
	if len(e.Renames) != 2 {
		t.Fatalf("renames = %+v, want branchId->branch_id and databaseName->database_name; the integer limit is a removal, not a rename", e.Renames)
	}
	byFrom := map[string]Rename{}
	for _, r := range e.Renames {
		byFrom[r.From] = r
	}
	if r := byFrom["branchId"]; r.To != "branch_id" || r.Anchor == "" || r.Tool != "compare" {
		t.Errorf("branchId rename = %+v", r)
	}
	if r := byFrom["databaseName"]; r.To != "database_name" || r.Anchor == "" {
		t.Errorf("databaseName rename = %+v", r)
	}

	out := renderPage(t, p)
	for _, want := range []string{
		`<section id="lead" aria-labelledby="h-lead">`,
		"Quiet Inc on 2026-08-27: 2 parameters renamed while <code>serverInfo.version</code> stayed <code>1.0.0</code>.",
		"so this is not a breakage count",
		`<span class="v"><span class="was">35</span> &rarr; 101</span><span class="k">tools listed</span>`,
		`<span class="k">serverInfo.version &middot; unchanged</span>`,
		`<span class="k">parameters renamed &middot; info</span>`,
		`>branchId</a> <span class="arrow">&rarr;</span> <span class="now">branch_id</span>`,
		`>databaseName</a> <span class="arrow">&rarr;</span> <span class="now">database_name</span>`,
		"Each pair is one <code>input-property-renamed</code> row from the classifier",
		`<a href="#e-quiet-2026-08-27">e-quiet-2026-08-27</a>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("lead section missing %q", want)
		}
	}
	for _, gone := range []string{"the pairing is only a reading of them", "a property with the same type was"} {
		if strings.Contains(out, gone) {
			t.Errorf("page still carries the retired page-side pairing copy %q", gone)
		}
	}
}

// TestLeadWithoutRenamesIsNotAVersionStory: an event with no rename rows
// keeps the plain count headline even when the version did not move — the
// version-honesty line is only true when something was renamed under it.
func TestLeadWithoutRenamesIsNotAVersionStory(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"catalog","severity":"BREAKING","rule":"operation-removed","tool":"t1"}`,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"quiet","kind":"catalog","severity":"BREAKING","rule":"operation-removed","tool":"t2"}`,
	)
	write(t, filepath.Join(root, "snapshots", "quiet", "2026-08-26.json"),
		`{"server":"quiet","date":"2026-08-26","protocolVersion":"2025-11-25","serverInfo":{"name":"quiet","version":"2.0.0"},"toolCount":5,"tools":[]}`)
	write(t, filepath.Join(root, "snapshots", "quiet", "2026-08-27.json"),
		`{"server":"quiet","date":"2026-08-27","protocolVersion":"2025-11-25","serverInfo":{"name":"quiet","version":"2.0.0"},"toolCount":3,"tools":[]}`)
	out := renderPage(t, buildFixture(t, root))
	if strings.Contains(out, "renamed while") {
		t.Error("a lead with no rename rows must not be told as a rename/version story")
	}
	if !strings.Contains(out, "Quiet Inc on 2026-08-27: 3 findings across 3 tools, with no version bump.") {
		t.Error("plain lead headline missing")
	}
}

// TestCrossDayFlapIsMarked: the fold key is date-scoped, so a field that
// oscillates across days is a row per day; the later row is marked as having
// returned to the earlier shape, with a link to the earlier row.
func TestCrossDayFlapIsMarked(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		// output.y: number -> string on the 26th (fixture), string -> number on the 27th: a flap.
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","kind":"output","severity":"BREAKING","rule":"output-property-type-changed","tool":"a","field_path":"output.y","before":{"type":"string"},"after":{"type":"number"}}`,
		// output.z: object -> string on the 27th, nothing earlier: not a flap.
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","kind":"output","severity":"BREAKING","rule":"output-property-type-changed","tool":"a","field_path":"output.z","before":{"type":"object"},"after":{"type":"string"}}`,
	)
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var back, first, other *Finding
	for i := range p.Findings {
		f := &p.Findings[i]
		switch {
		case f.FieldPath == "output.y" && f.Date == "2026-08-27":
			back = f
		case f.FieldPath == "output.y" && f.Date == "2026-08-26":
			first = f
		case f.FieldPath == "output.z":
			other = f
		}
	}
	if back == nil || first == nil || other == nil {
		t.Fatal("rows missing")
	}
	if back.Flap == nil || back.Flap.Date != "2026-08-25" || back.Flap.Anchor != first.Anchor {
		t.Errorf("the returning row is not marked: %+v", back.Flap)
	}
	if first.Flap != nil || other.Flap != nil {
		t.Error("a first change, or an unrelated one, must not be marked as a flap")
	}
	out := renderPage(t, p)
	if !strings.Contains(out, `returned to the 2026-08-25 shape &mdash; <a href="#`+first.Anchor+`">the earlier change</a>`) {
		t.Error("the flap marker is not rendered with its link")
	}
	if strings.Count(out, `class="chip is-flap"`) != 1 {
		t.Errorf("flap chip rendered %d times, want 1", strings.Count(out, `class="chip is-flap"`))
	}
}

// TestFragmentsAreDepthLimited: a row shows a fragment shallow enough to stay
// a row — nesting collapsed, long strings shortened — and offers the full
// fragment on disclosure; a small fragment is shown whole with no disclosure.
func TestFragmentsAreDepthLimited(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		`{"date":"2026-08-27","prev_date":"2026-08-26","server":"loud","kind":"input","severity":"INFO","rule":"input-property-removed","tool":"deep","field_path":"input.cfg","before":{"type":"object","description":"A very long description that goes on and on well past the point where a row can show it in full without wrapping badly","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}}}}}}`,
	)
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var deep, small *Finding
	for i := range p.Findings {
		switch p.Findings[i].Tool {
		case "deep":
			deep = &p.Findings[i]
		case "a":
			small = &p.Findings[i]
		}
	}
	if deep == nil || small == nil {
		t.Fatal("rows missing")
	}
	if !deep.Truncated || !strings.Contains(deep.BeforeShort, `"a":{…}`) || strings.Contains(deep.BeforeShort, `"b"`) {
		t.Errorf("deep fragment not depth-limited: %q", deep.BeforeShort)
	}
	if !strings.Contains(deep.BeforeShort, "…\"") && !strings.Contains(deep.BeforeShort, "…") {
		t.Errorf("long string not shortened: %q", deep.BeforeShort)
	}
	if small.Truncated || small.BeforeShort != `{"type":"number"}` {
		t.Errorf("small fragment altered: %q truncated=%v", small.BeforeShort, small.Truncated)
	}
	out := renderPage(t, p)
	if strings.Count(out, `<details class="full"><summary>full fragment</summary>`) != 1 {
		t.Errorf("full-fragment disclosure rendered %d times, want 1", strings.Count(out, `<details class="full">`))
	}
	if !strings.Contains(out, `<pre class="was">{&#34;description&#34;:&#34;A very long description`) {
		t.Error("the full fragment is not offered on disclosure")
	}
	// The path wraps by segment.
	if !strings.Contains(out, `<span class="f-path"><span class="seg">input</span><span class="seg">cfg</span></span>`) {
		t.Error("the field path is not segmented for wrapping")
	}
}

// TestCopyJSONCarriesTheRecordLine: every row offers its classifier line(s)
// exactly as recorded, so what a reader copies is what changes.jsonl holds.
func TestCopyJSONCarriesTheRecordLine(t *testing.T) {
	p, err := Build(reconciled(t, fixtureRoot(t)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Findings {
		if !strings.HasPrefix(f.JSONLines, `{"date":"`+f.Date+`"`) || !strings.Contains(f.JSONLines, `"rule":"`+f.Rule+`"`) {
			t.Errorf("row %s JSONLines = %q", f.Anchor, f.JSONLines)
		}
	}
	out := renderPage(t, p)
	if !strings.Contains(out, `<button type="button" class="copy" data-copy="{&#34;date&#34;:&#34;2026-08-27&#34;,&#34;prev_date&#34;:&#34;2026-08-26&#34;,&#34;server&#34;:&#34;loud&#34;,&#34;kind&#34;:&#34;catalog&#34;,&#34;severity&#34;:&#34;BREAKING&#34;,&#34;rule&#34;:&#34;operation-removed&#34;`) {
		t.Error("the copy button does not carry the record line")
	}
	if strings.Count(out, `class="copy"`) != p.FindingsTotal {
		t.Errorf("%d copy buttons for %d rows", strings.Count(out, `class="copy"`), p.FindingsTotal)
	}
}

// TestServersTableColumns: the rebuilt table — operator, kind, access, tools,
// days, comparison days, events, breaking, wording, outputSchema as n / N,
// the negotiated revision — sortable, served in events-descending order, with
// the endpoint and probe on anonymous rows and no tier anywhere.
func TestServersTableColumns(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	patchSummary(t, root, func(sum map[string]any) {
		for _, srv := range sum["servers"].([]any) {
			row := srv.(map[string]any)
			if row["server"] == "loud" {
				row["tool_count"] = 4
				row["schema_census"] = map[string]any{"tools": 4, "with_output_schema": 3}
			}
		}
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	loud := p.Servers[0]
	if loud.Server != "loud" || loud.Events != 2 || loud.EventsBreaking != 2 || loud.EventsWarning != 0 || loud.Rows != 2 || loud.Tools != 4 || loud.CoverageN != 3 || loud.CoverageD != 4 {
		t.Errorf("loud row = %+v", loud)
	}
	out := renderPage(t, p)
	for _, want := range []string{
		`<th scope="col" data-key="operator" data-type="text"><button type="button" class="sort-btn">Operator</button></th>`,
		`<th scope="col" data-key="kind" data-type="text"><button type="button" class="sort-btn">Kind</button></th>`,
		`data-key="auth"`, `data-key="tools"`, `data-key="days"`, `data-key="cdays"`,
		`<th scope="col" class="num" data-key="events" data-type="num" aria-sort="descending">`,
		`data-key="breaking"`, `data-key="warning"`, `data-key="coverage"`,
		`data-key="protocol" data-type="text" title="The revision a session negotiated — a floor, not a ceiling`,
		`<td class="name"><a href="s/loud/">loud</a><a class="endpoint" href="https://loud.example/mcp" title="https://loud.example/mcp">https://loud.example/mcp</a>`,
		`<td>Loud Inc</td>`,
		`<td><span class="chip is-kind">api</span></td>`,
		`<td><span class="chip is-kind">docs</span></td>`,
		`<td class="num">3 / 4</td>`,
		`data-server="loud" data-operator="Loud Inc" data-tools="4" data-days="4" data-cdays="3" data-events="2" data-breaking="2" data-warning="0" data-coverage="3" data-protocol="2025-11-25"`,
		`<tr class="has-hot" data-q="loud Loud Inc"`,
		"The MCP revision is the one a session negotiated: a floor, not a ceiling.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("servers table missing %q", want)
		}
	}
	if strings.Contains(out, "Operator tier") || strings.Contains(out, `data-tier=`) {
		t.Error("the tier column survived")
	}
}

// TestCensusSections: the three published numbers are visible sections, each
// beside its denominator, with the unknowns shown rather than dropped.
func TestCensusSections(t *testing.T) {
	root := censusRoot(t, map[string]any{
		"schema_census": map[string]any{
			"tools": 200, "with_output_schema": 50, "with_non_trivial_input_schema": 180,
			"output_schema_composed": 7, "output_schema_non_object_root": 3, "coverage_disagreements": 0,
		},
		"census_servers": 20,
		"tiers": map[string]any{
			"ok": 14, "discover_only": 0, "auth_required": 4, "unsupported": 1, "unreachable": 1, "unknown": 0,
			"discover_attempted": 6, "discover_answered": 0,
		},
		"versions": map[string]any{
			"by_version": map[string]int{"2025-11-25": 8, "2026-07-28": 5, "2025-06-18": 4},
			"servers":    17, "unknown": 3, "declared": 0,
		},
	})
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if p.Tiers.Total != 20 || p.Tiers.OK != 14 || p.Tiers.DiscoverAttempted != 6 || p.VersionsUnknown != 3 || p.Coverage.NonTrivialInput != 180 {
		t.Errorf("census = tiers %+v, unknown versions %d, non-trivial input %d", p.Tiers, p.VersionsUnknown, p.Coverage.NonTrivialInput)
	}
	out := renderPage(t, p)
	for _, want := range []string{
		`<section id="coverage" aria-labelledby="h-coverage">`,
		"25% of published MCP tools declare an outputSchema &mdash; 50 of 200, across 20 servers.",
		`<span class="stat-num">7</span><span class="stat-label">compose</span>`,
		`<span class="stat-num">3</span><span class="stat-label">non-object root</span>`,
		`<span class="stat-num">180</span><span class="stat-label">non-trivial inputSchema</span>`,
		`<section id="reachability" aria-labelledby="h-reach">`,
		"14 of 20 watched servers answered tools/list; 4 refused without credentials; 1 did not answer at all.",
		"Refused is not dead.",
		`<div class="dist-seg t-ok" style="width:70%" title="ok: 14"></div>`,
		"Attempted, unauthenticated, on <b>6</b> servers that did not answer <code>tools/list</code>; answered by <b>0</b>. The yield is zero:",
		`<section id="protocol" aria-labelledby="h-protocol">`,
		"over 20 servers.",
		"<b>floor, not a ceiling</b>",
		`title="2025-11-25: 8"`,
		`<span><svg class="hx sm sw unknown" aria-hidden="true"><use href="#hxbolt"/></svg>no evidence <b>3</b> (15%)</span>`,
		// Legend markers are the hex bolt, coloured by tone, never a flat clip-path hexagon.
		`<span><svg class="hx sm sw t-ok" aria-hidden="true"><use href="#hxbolt"/></svg>ok <b>14</b>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("census sections missing %q", want)
		}
	}
	if strings.Contains(out, `class="swatch`) || strings.Contains(out, ".swatch") {
		t.Errorf("a legend still draws a flat swatch instead of the hex bolt")
	}
}

// TestKindsAndOperatorsInTheMethod: the method section counts the sample by
// kind and says why documentation servers are over-represented.
func TestKindsAndOperatorsInTheMethod(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Kinds) != 2 || p.Kinds[0].Kind != "docs" || p.Kinds[0].Servers != 1 || p.Kinds[1].Kind != "api" || p.Kinds[1].Servers != 2 {
		t.Errorf("kinds = %+v", p.Kinds)
	}
	out := renderPage(t, p)
	for _, want := range []string{
		`<section id="method" aria-labelledby="h-method">`,
		"<b>1</b> are documentation servers, <b>2</b> are product APIs",
		"Documentation servers are over-represented because they are what answers anonymously.",
		"answering <code>initialize</code> + <code>tools/list</code> with <b>no credentials</b>",
		"<b>without looking at outputSchema</b>",
		`<span class="e-server"><a href="s/loud/">Loud Inc</a><small>loud</small></span>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("method section missing %q", want)
		}
	}
}

// TestSeverityWithoutHue: forced-colours and print rules exist, so severity
// survives where colour does not; the chip label carries it everywhere.
func TestSeverityWithoutHue(t *testing.T) {
	out := renderFixture(t, true, false)
	for _, want := range []string{
		"@media (forced-colors: active)",
		".chip, .tier, .chipf, .tbtn, .btn, .copy { border: 2px solid; }",
		".chip.s-warning, .chip.is-unstable, .chip.is-flap { border-style: dashed; }",
		"@media print",
		".chip.s-breaking::before { content: '■ '; }",
		"window.addEventListener('beforeprint'",
		// The Blueprint idiom: grid ground, bolted eyebrows, the symbol they use.
		`<symbol id="hxbolt" viewBox="0 0 24 24">`,
		"background-size: var(--grid-size) var(--grid-size);",
		`<span>Fig. 01 &mdash; daily contract watch`,
		`<span>02 / the largest change event in the window`,
		"box-shadow: var(--shadow-lift);",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// The pre-launch banner sits below the h1, not above it.
	h1, banner := strings.Index(out, "<h1>"), strings.Index(out, `<p class="private">`)
	if banner >= 0 && banner < h1 {
		t.Error("the pre-launch banner is above the h1")
	}
}

// TestNarrowViewportGuards: a flex column child's default minimum width is
// its min-content, so an unbreakable mono span — the pinned classifier
// version in the meta strip, a snapshot key, a URL — is the kind of content
// that can push a column wider than a phone. Measured in mobile emulation at
// 375px the page did not overflow before or after these rules (the meta
// strip already shrank); they are kept as guards so that a longer key or URL
// never can, and pinned here so they are not tidied away.
func TestNarrowViewportGuards(t *testing.T) {
	out := renderFixture(t, true, false)
	for _, want := range []string{
		".wrap > *, section > *, .masthead > *, .lead > *, .e-body > *, .finding > *, .caveat > * { min-width: 0; }",
		".meta, .e-line, .rulecounts, .f-keys, .f-marks, .crumb, .dist-legend { overflow-wrap: anywhere; }",
		"max-width: 100%; min-width: 0; overflow-x: auto; white-space: nowrap;",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page CSS missing the overflow guard %q", want)
		}
	}
}

// TestSiteIsADirectory: cmd/site emits a directory — the index, the exports,
// one page per reported server under s/<server>/ and the glossary under
// rules/ — and every subpage is a full, self-contained, light-stamped
// document whose links resolve from its own depth.
func TestSiteIsADirectory(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	snapshotFixture(t, root)
	out := filepath.Join(t.TempDir(), "site")
	p, err := WriteFile(reconciled(t, root), filepath.Join(out, "index.html"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExports(root, out, p); err != nil {
		t.Fatal(err)
	}
	n, err := WritePages(root, out, p)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("wrote %d server pages, want 3", n)
	}
	for _, want := range []string{
		"index.html", "changes.jsonl", "findings.json", "rules.json",
		"s/loud/index.html", "s/quiet/index.html", "s/fresh/index.html", "rules/index.html",
	} {
		if _, err := os.Stat(filepath.Join(out, want)); err != nil {
			t.Errorf("site missing %s", want)
		}
	}
	for _, path := range []string{"s/loud/index.html", "rules/index.html"} {
		b, err := os.ReadFile(filepath.Join(out, path))
		if err != nil {
			t.Fatal(err)
		}
		doc := string(b)
		if !strings.HasPrefix(doc, "<!doctype html>\n<html lang=\"en\" data-flanj-theme=\"light\">") {
			t.Errorf("%s is not a light-stamped document", path)
		}
		if m := scriptSrc.FindString(doc); m != "" {
			t.Errorf("%s loads an external script: %s", path, m)
		}
		if links := stylesheetLink.FindAllString(doc, -1); len(links) != 1 || !strings.Contains(links[0], "fonts.googleapis.com") {
			t.Errorf("%s stylesheet links = %v", path, links)
		}
		if strings.Contains(doc, "<img") || strings.Contains(doc, "@import") || strings.Contains(doc, "url(http") {
			t.Errorf("%s is not self-contained", path)
		}
		if n := strings.Count(doc, "<title>"); n != 1 || strings.Contains(doc[strings.Index(doc, "<body>"):], "<title>") {
			t.Errorf("%s has %d titles or a title in the body", path, n)
		}
		if !strings.Contains(doc, `<meta name="robots" content="noindex,nofollow">`) {
			t.Errorf("%s is not gated like the index", path)
		}
		if !strings.Contains(doc, `id="themeflip"`) || !strings.Contains(doc, "localStorage.getItem('flanj.theme')") {
			t.Errorf("%s lacks the theme toggle", path)
		}
	}
}

// TestSitemapAndRobots: robots.txt and sitemap.xml are gated exactly like
// the page's own <meta name="robots"> — disallowed and empty when not
// public, allowed and fully listed when public — and sitemap.xml only lists
// the subpages WritePages actually wrote.
func TestSitemapAndRobots(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	snapshotFixture(t, root)
	out := filepath.Join(t.TempDir(), "site")

	gated, err := WriteFile(reconciled(t, root), filepath.Join(out, "index.html"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WritePages(root, out, gated); err != nil {
		t.Fatal(err)
	}
	if err := WriteRobots(out, gated); err != nil {
		t.Fatal(err)
	}
	if err := WriteSitemap(out, gated, true); err != nil {
		t.Fatal(err)
	}
	robots, err := os.ReadFile(filepath.Join(out, "robots.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(robots) != "User-agent: *\nDisallow: /\n" {
		t.Errorf("gated robots.txt = %q", robots)
	}

	public, err := WriteFile(reconciled(t, root), filepath.Join(out, "index.html"), true, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRobots(out, public); err != nil {
		t.Fatal(err)
	}
	if err := WriteSitemap(out, public, true); err != nil {
		t.Fatal(err)
	}
	robots2, err := os.ReadFile(filepath.Join(out, "robots.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(robots2), "Allow: /") ||
		!strings.Contains(string(robots2), "Sitemap: "+public.SiteURL+"sitemap.xml") {
		t.Errorf("public robots.txt = %q", robots2)
	}
	sitemap, err := os.ReadFile(filepath.Join(out, "sitemap.xml"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(sitemap)
	for _, want := range []string{
		"<loc>" + public.SiteURL + "</loc>",
		"<loc>" + public.SiteURL + "rules/</loc>",
		"<loc>" + public.SiteURL + "s/loud/</loc>",
		"<loc>" + public.SiteURL + "s/quiet/</loc>",
		"<loc>" + public.SiteURL + "s/fresh/</loc>",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("sitemap missing %s in:\n%s", want, doc)
		}
	}

	// withPages=false (what -pages=false leaves main.go passing) lists only
	// the index: rules/ and every s/<server>/ were never written to disk.
	if err := WriteSitemap(out, public, false); err != nil {
		t.Fatal(err)
	}
	bare, err := os.ReadFile(filepath.Join(out, "sitemap.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bare), "rules/") || strings.Contains(string(bare), "s/loud/") {
		t.Errorf("withPages=false still listed subpages: %s", bare)
	}
}

// TestServerPage: /s/<server>/ carries the sheet (operator, kind, endpoint,
// auth posture, tools, days, revision, coverage n/N), every event of the
// server expanded with its rows, and the tool inventory from the latest
// snapshot — with every link resolving from two directories down.
func TestServerPage(t *testing.T) {
	root := leadRoot(t)
	snapshotFixture(t, root)
	// quiet's latest snapshot, with two tools and a re-observation key that
	// must win over the plain date.
	write(t, filepath.Join(root, "snapshots", "quiet", "2026-08-27T164100Z.json"), `{"server":"quiet","date":"2026-08-27","protocolVersion":"2025-11-25","serverInfo":{"name":"quiet","version":"1.0.0"},"toolCount":2,"tools":[
	  {"name":"save_document","description":"Create or update a document. If id is provided, edits the existing document.","inputSchema":{"type":"object","properties":{"id":{"type":"string"},"body":{"type":"string"}},"required":["body"]},"outputSchema":{"type":"object","properties":{"id":{"type":"string"}}},"annotations":{"readOnlyHint":false,"idempotentHint":true}},
	  {"name":"compare","description":"Compare two branches.","inputSchema":{"type":"object","properties":{"branch_id":{"type":"string"}}}}
	]}`)
	patchSummary(t, root, func(sum map[string]any) {
		for _, srv := range sum["servers"].([]any) {
			row := srv.(map[string]any)
			if row["server"] == "quiet" {
				row["tool_count"] = 2
				row["schema_census"] = map[string]any{"tools": 2, "with_output_schema": 1}
			}
		}
	})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	pages := ServerPages(root, p)
	var quiet *ServerPage
	for i := range pages {
		if pages[i].Row.Server == "quiet" {
			quiet = &pages[i]
		}
	}
	if quiet == nil {
		t.Fatal("no page for quiet")
	}
	if quiet.SnapshotKey != "2026-08-27T164100Z" || !quiet.ToolsKnown || len(quiet.Tools) != 2 {
		t.Fatalf("inventory = key %s, known %v, %d tools", quiet.SnapshotKey, quiet.ToolsKnown, len(quiet.Tools))
	}
	if len(quiet.Events) != 1 || quiet.Breaking != 1 || quiet.Warning != 1 || quiet.Info != 3 {
		t.Errorf("quiet page events = %d (%d breaking, %d warning, %d info)", len(quiet.Events), quiet.Breaking, quiet.Warning, quiet.Info)
	}
	var save, cmp ToolRow
	for _, tr := range quiet.Tools {
		if tr.Name == "save_document" {
			save = tr
		}
		if tr.Name == "compare" {
			cmp = tr
		}
	}
	if save.Inputs != 2 || save.Required != 1 || !save.HasOutput || save.Changes != 1 || strings.Join(save.Annotations, ",") != "idempotent" || save.Description != "Create or update a document." {
		t.Errorf("save_document row = %+v", save)
	}
	// compare carries three rows: two renames and one removal (the page no
	// longer carries a separate addition row per rename).
	if cmp.HasOutput || cmp.Changes != 3 {
		t.Errorf("compare row = %+v, want no outputSchema and 3 changes", cmp)
	}

	var buf bytes.Buffer
	if err := RenderServer(&buf, p, *quiet); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"<title>Quiet Inc · quiet — Flanj — Daily MCP Contract Drift Watch</title>",
		`<link rel="canonical" href="https://drift.flanj.io/s/quiet/">`,
		`<span class="v small"><a href="https://quiet.example/mcp">https://quiet.example/mcp</a></span><span class="k">endpoint</span>`,
		`<span class="v">Quiet Inc</span><span class="k">operator</span>`,
		`<span class="v">docs</span><span class="k">kind</span>`,
		`<span class="v">anonymous</span><span class="k">auth posture</span>`,
		`<span class="v">2</span><span class="k">tools listed</span>`,
		`<span class="v">2025-06-18</span><span class="k">MCP revision &middot; floor, not ceiling</span>`,
		`<span class="v">1 / 2</span><span class="k">outputSchema declared</span>`,
		`<details class="probe" open><summary>probe</summary><pre>curl -sS &#39;https://quiet.example/mcp&#39;`,
		// every event expanded, with its rows and links two levels up
		`<details class="event has-breaking has-warning" id="e-quiet-2026-08-27" open>`,
		`<a href="../../snapshots/quiet/2026-08-26.json">2026-08-26</a>`,
		`<a href="../../#e-quiet-2026-08-27">on the index</a>`,
		`<a class="f-rule" href="../../rules/#input-property-renamed">input-property-renamed</a>`,
		`<b>1</b> breaking, <b>1</b> warning and <b>3</b> info findings`,
		`<a class="lockup" href="../../#top"`,
		// the inventory
		`<td class="name">save_document</td>`,
		`<td class="desc">Create or update a document.</td>`,
		`<span class="chip is-ok">declared</span>`,
		`<td class="mono">idempotent</td>`,
		`<a href="../../snapshots/quiet/2026-08-27T164100Z.json">the snapshot as served</a>`,
		"2 tools in the latest contract.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("server page missing %q", want)
		}
	}
	if strings.Count(out, `<article class="finding`) != 5 {
		t.Errorf("server page renders %d rows, want all 5", strings.Count(out, `<article class="finding`))
	}
}

// TestRulesGlossary: /rules/ lists every rule the classifier can emit with
// its class, trigger and consequence, and one worked example from the record
// where the page has a row — the newest — linking back to it.
func TestRulesGlossary(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	p, err := Build(reconciled(t, root))
	if err != nil {
		t.Fatal(err)
	}
	rp := RulesGlossary(p)
	if len(rp.Entries) != len(AllRules()) {
		t.Fatalf("glossary has %d entries, want %d", len(rp.Entries), len(AllRules()))
	}
	byID := map[string]RuleEntry{}
	for _, e := range rp.Entries {
		byID[e.ID] = e
	}
	if ex := byID["output-property-type-changed"].Example; ex == nil || ex.Tool != "a" || ex.FieldPath != "output.y" || ex.BeforeShort != `{"type":"number"}` {
		t.Errorf("type-change example = %+v", ex)
	}
	if ex := byID["description-changed"].Example; ex == nil || ex.DescDiff == nil {
		t.Errorf("wording example lacks its word diff: %+v", ex)
	}
	if byID["operation-renamed"].Example != nil || byID["operation-renamed"].Count != 0 {
		t.Error("a rule with no row must have no example")
	}
	if byID["output-optional-property-added"].Reported {
		t.Error("an additive rule is marked as reported")
	}

	var buf bytes.Buffer
	if err := RenderRules(&buf, p, rp); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"<title>Rules — Flanj — Daily MCP Contract Drift Watch</title>",
		`<link rel="canonical" href="https://drift.flanj.io/rules/">`,
		`<article class="rule s-breaking" id="operation-removed">`,
		`<article class="rule s-warning" id="description-changed">`,
		// An additive rule carries no severity: it is listed, never reported.
		`<article class="rule s-additive" id="output-optional-property-added">`,
		`<article class="rule s-info" id="input-property-renamed">`,
		`<span class="chip is-kind">catalog</span>`,
		"<p><b>Triggers when</b> A tool present in the earlier contract is absent from the later one.</p>",
		"<p><b>Consequence.</b> Every call to that tool now fails; an agent that learned it yesterday has nothing to call today.</p>",
		`<span class="e-tools">1 row on the index</span>`,
		`<span class="e-tools">not reported</span>`,
		`worked example &middot; Loud Inc &middot; 2026-08-26 &middot; <a href="../#f-loud-2026-08-26-`,
		"<del>updates</del>", "<ins>edits</ins>",
		"No row under this rule in the record yet.",
		`<a href="../changes.jsonl">changes.jsonl</a>`,
		`<a href="../rules.json"><code>rules.json</code></a>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("glossary missing %q", want)
		}
	}
	if strings.Count(out, `<article class="rule `) != len(AllRules()) {
		t.Errorf("glossary renders %d rules", strings.Count(out, `<article class="rule `))
	}
}

// TestIndexLinksToThePages: the index reaches the subpages — the server name
// links to its sheet, every rule id to its glossary entry, and the section
// strip carries the glossary.
func TestIndexLinksToThePages(t *testing.T) {
	out := renderFixture(t, true, false)
	for _, want := range []string{
		`<a class="tab" href="rules/">Rules</a>`,
		`<td class="name"><a href="s/quiet/">quiet</a>`,
		`<a class="f-rule" href="rules/#description-changed">description-changed</a>`,
		`<span class="e-server"><a href="s/quiet/">Quiet Inc</a><small>quiet</small></span>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("index missing %q", want)
		}
	}
}

// TestHeroCarriesTheRuledStandfirst: the hero's standfirst is ruled copy
// (Idan, 2026-09-17), verbatim, above the headline figures — and the line it
// replaced ("Nothing threw. Nothing 500'd. The response was 200 OK and a field
// was renamed.") is RETIRED everywhere, in any of its variants: it restated
// one point three times, spoke REST (threw, 500) on an MCP page, and buried
// its one new idea at the end. The retired-line half is the guard: it fails
// the moment any variant comes back, anywhere on the page.
func TestHeroCarriesTheRuledStandfirst(t *testing.T) {
	out := renderPage(t, buildFixture(t, fixtureRoot(t)))
	h := strings.Index(out, `id="h-headline"`)
	prev := -1
	for _, line := range []string{
		"Your integration didn&rsquo;t break. It started being wrong.",
		"Every call succeeded. That&rsquo;s why nothing caught it.",
		"Flanj watches the calls your agents and services already make &mdash; agents most of all, since an",
		"agent reads a tool&rsquo;s description to decide what to do. It catches the moment the other",
		"side&rsquo;s contract moves, and carries evidence that organization can check against its own systems.",
	} {
		i := strings.Index(out, line)
		if i < 0 {
			t.Fatalf("hero lacks the ruled standfirst line %q", line)
		}
		if i < prev || (h >= 0 && i > h) {
			t.Errorf("standfirst line %q is out of order or below the headline figures", line)
		}
		prev = i
	}
	if !strings.Contains(out, "<h1>Flanj &mdash; Daily MCP Contract Drift Watch</h1>") {
		t.Error("the headline changed; the ruling keeps it exactly as it was")
	}
	lower := strings.ToLower(out)
	for _, retired := range []string{"nothing threw", "500&rsquo;d", "500'd", "nothing 500", "200 ok and a field", "a field was renamed"} {
		if strings.Contains(lower, strings.ToLower(retired)) {
			t.Errorf("the retired lead line is back (%q)", retired)
		}
	}
}

// TestRestoredSameDayIsLabelled: a removal the classifier marked restored the
// same day renders with the label, at the (already capped) warning severity.
func TestRestoredSameDayIsLabelled(t *testing.T) {
	root := fixtureRoot(t)
	writeSeedList(t, root, map[string]string{"loud": "long-tail", "quiet": "vendor", "fresh": "vendor"})
	appendChanges(t, root,
		`{"date":"2026-08-26","prev_date":"2026-08-25","server":"quiet","kind":"catalog","severity":"WARNING","restored_same_day":true,"rule":"operation-removed","tool":"flaky"}`)
	p := buildFixture(t, root)
	var row *Finding
	for i := range p.Findings {
		if p.Findings[i].Tool == "flaky" {
			row = &p.Findings[i]
		}
	}
	if row == nil || !row.RestoredSameDay || row.Severity != SeverityWarning {
		t.Fatalf("row = %+v, want a warning row marked restored same day", row)
	}
	if !strings.Contains(renderPage(t, p), `>restored same day</span>`) {
		t.Error("the restored-same-day label is not rendered")
	}
	// An unmarked removal carries no such label.
	if strings.Count(renderPage(t, p), `>restored same day</span>`) != 1 {
		t.Error("the label appears on a row that was not restored")
	}
}

// TestExclusionNoteSitsByTheHeadline: an exclusion that removes most of the
// record must be visible from the headline, not only in the method section
// (Idan, 2026-09-17), with its size computed from the record.
func TestExclusionNoteSitsByTheHeadline(t *testing.T) {
	root := fixtureRoot(t)
	patchSummary(t, root, func(sum map[string]any) {
		sum["totals"].(map[string]any)["exclusions"] = []any{map[string]any{
			"server": "loud", "path": "output.x", "reason": "inferred",
			"changes_excluded": 20, "findings_excluded": 9,
		}}
	})
	out := renderPage(t, buildFixture(t, root))
	note := strings.Index(out, `class="note excl-note"`)
	stats := strings.Index(out, `<div class="stats">`)
	if note < 0 || stats < 0 || note > stats || note < strings.Index(out, `id="h-headline"`) {
		t.Fatalf("exclusion note at %d, headline stats at %d: want it in the headline section, before the figures", note, stats)
	}
	// 9 excluded against the fixture's 3 reported findings = 9 / 12 = 75%.
	for _, want := range []string{"9 findings that would otherwise be 75% of all findings", `<a href="#exclusions">Why it is excluded &rarr;</a>`} {
		if !strings.Contains(out, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

// TestInternalMetaGatedFieldsAreNeverPublished: which servers sit behind
// meta-tools is tracked internally and NOT published (R-E). The fetcher's day
// records carry per-server meta-gated fields, so the exported status/ files
// have them stripped, at any depth, with every other field kept; and the
// classifier's data/internal/ file is never exported at all.
func TestInternalMetaGatedFieldsAreNeverPublished(t *testing.T) {
	root := fixtureRoot(t)
	snapshotFixture(t, root)
	write(t, filepath.Join(root, "data", "status", "2026-08-27.json"),
		`[{"server":"loud","status":"ok","tier":"ok","meta_gated":"meta_gated_partial","meta_reason":"truncated","discovery_requests":12,"discovery_budget":50}]`)
	write(t, filepath.Join(root, "data", "internal", "meta-gated.json"), `{"meta_gated":{"meta_gated_partial":1}}`)
	out := t.TempDir()
	if err := WriteExports(root, out, buildFixture(t, root)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(out, "status", "2026-08-27.json"))
	if err != nil {
		t.Fatal(err)
	}
	for k := range internalKeys {
		if strings.Contains(string(b), `"`+k+`"`) {
			t.Errorf("status/2026-08-27.json publishes internal field %q", k)
		}
	}
	if !strings.Contains(string(b), `"tier": "ok"`) {
		t.Errorf("stripping removed a public field: %s", b)
	}
	if _, err := os.Stat(filepath.Join(out, "internal")); err == nil {
		t.Error("data/internal/ was exported")
	}
}

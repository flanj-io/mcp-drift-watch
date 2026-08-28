// Package site turns what `driftwatch classify` already committed into a
// single self-contained HTML page.
//
// It reads only the derived artifacts (data/summary.json, data/changes.jsonl),
// never the snapshots and never the classifier — so it stays in the root module
// with no dependency on the private collector module, exactly like the fetch
// path. The JSON files are the seam.
//
// The page's job is to make individual findings visible: REPORT.md rolls them
// up to counts per class, which cannot show that a vendor flipped a field from
// object to string.
package site

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/vinifera-io/mcp-drift-watch/internal/config"
)

// maxFindings caps the rendered feed so the page stays a page. The full record
// is always data/changes.jsonl.
const maxFindings = 1000

// findingsPerPage is the client-side page size for the findings tab. The feed
// only grows, so it is paginated from day one rather than when it hurts.
const findingsPerPage = 25

// summaryFile mirrors the fields of data/summary.json this package needs. It is
// a local struct on purpose: importing the classify module would drag the
// private collector dependency into the root module.
type summaryFile struct {
	AsOfDate          string `json:"as_of_date"`
	FirstDate         string `json:"first_date"`
	ClassifierModule  string `json:"classifier_module"`
	ClassifierVersion string `json:"classifier_version"`
	Servers           []struct {
		Server                  string         `json:"server"`
		URL                     string         `json:"url"`
		Status                  string         `json:"status"`
		DaysObserved            int            `json:"days_observed"`
		ComparisonPairs         int            `json:"comparison_pairs"`
		ProtocolVersion         string         `json:"protocol_version"`
		ToolCount               *int           `json:"tool_count"`
		OutputSchemaCoveragePct *float64       `json:"output_schema_coverage_pct"`
		ChangesByClass          map[string]int `json:"changes_by_class"`
		TotalChanges            int            `json:"total_changes"`
	} `json:"servers"`
	Totals struct {
		Servers      int `json:"servers"`
		CalendarDays int `json:"calendar_days"`
		SnapshotDays int `json:"snapshot_days"`
		Reported     struct {
			Servers          int            `json:"servers"`
			ComparisonPairs  int            `json:"comparison_pairs"`
			PairsWithChanges int            `json:"pairs_with_changes"`
			Changes          int            `json:"changes"`
			ChangesByClass   map[string]int `json:"changes_by_class"`
		} `json:"reported"`
		Candidates struct {
			Total                       int `json:"total"`
			Reachable                   int `json:"reachable"`
			AuthRequired                int `json:"auth_required"`
			Dead                        int `json:"dead"`
			SnapshottingWithCredentials int `json:"snapshotting_with_credentials"`
		} `json:"candidates"`
	} `json:"totals"`
}

// changeLine mirrors one data/changes.jsonl record.
type changeLine struct {
	Date      string `json:"date"`
	PrevDate  string `json:"prev_date"`
	Server    string `json:"server"`
	Class     string `json:"class"`
	Rule      string `json:"rule"`
	Tool      string `json:"tool"`
	FieldPath string `json:"field_path"`
	Before    any    `json:"before"`
	After     any    `json:"after"`
}

// Finding is one rendered row of the feed. Before/After are pre-rendered as
// compact JSON so the template never has to format an `any`.
type Finding struct {
	Date, PrevDate, Server, Class, Rule, Tool, FieldPath string
	// Severity mirrors the collector's own mapping for a definition change
	// (internal/drift.definitionChangeFinding): BREAKING -> breaking,
	// DESCRIPTION -> warning, NON_BREAKING -> info. Same vocabulary as the
	// local store, so the page and the product agree on what is serious.
	Severity      string
	Before, After string
	// DescDiff is the word-level diff of a description change; nil otherwise.
	// A reworded description is invisible unless the exact edit is shown.
	DescDiff []Span
}

// Severity vocabulary, matching collector/internal/model.
const (
	SeverityBreaking = "breaking" // red
	SeverityWarning  = "warning"  // yellow
	SeverityInfo     = "info"
)

// severityFor maps a classifier class onto the store's severity.
func severityFor(class string) string {
	switch class {
	case "BREAKING":
		return SeverityBreaking
	case "DESCRIPTION":
		return SeverityWarning
	}
	return SeverityInfo
}

// reportable reports whether a finding belongs on the page. NON_BREAKING is
// excluded by design: a hub adding tools to its list is expected behaviour and
// swamps everything that is not. The count of what was excluded is still shown.
func reportable(class string) bool {
	return severityFor(class) != SeverityInfo
}

type ServerRow struct {
	Server string
	URL    string
	// Tier is vendor | long-tail, from servers.yaml. A reader judges the table
	// by whether the names on it mean anything, so it is shown, not implied.
	Tier            string
	DaysObserved    int
	ComparisonPairs int
	Breaking        int
	NonBreaking     int
	Description     int
	TotalChanges    int
	Coverage        string
	ProtocolVersion string
}

type RuleCount struct {
	Rule  string
	Count int
	Class string
	Pct   float64 // share of all findings, for the distribution bar
}

// Concentration names the server responsible for the largest share of
// findings. A young dataset is usually dominated by one noisy server, and a
// headline rate that hides this is misleading — so the page states it.
type Concentration struct {
	Server   string
	Findings int
	Pct      string
}

type ReportedTotals struct {
	Servers          int
	ComparisonPairs  int
	PairsWithChanges int
	Changes          int
	Breaking         int
	NonBreaking      int
	Description      int
}

type Candidates struct {
	Total                       int
	Reachable                   int
	AuthRequired                int
	Dead                        int
	SnapshottingWithCredentials int
}

// Page is everything the template renders.
type Page struct {
	AsOfDate string
	// FirstDate and CalendarDays are the dataset's AGE. Everything else
	// counted here is a sum across servers; conflating the two makes a young
	// dataset look long-running.
	FirstDate         string
	CalendarDays      int
	ClassifierModule  string
	ClassifierVersion string
	SnapshotDays      int
	Reported          ReportedTotals
	Candidates        Candidates
	Servers           []ServerRow
	VendorServers     int
	LongTailServers   int
	Findings          []Finding
	FindingsShown     int
	FindingsTotal     int
	FindingsPerPage   int
	Rules             []RuleCount
	Concentration     Concentration
	// SignalPairs is how many comparisons carried a breaking or wording
	// change; ExcludedNonBreaking is what the page deliberately leaves out.
	SignalPairs         int
	ExcludedNonBreaking int
	// PairsChangedPct is the share of comparison pairs that carried at least
	// one BREAKING or DESCRIPTION change — the statistic that survives a
	// lopsided dataset, unlike a mean per pair. "—" when there is no
	// denominator.
	PairsChangedPct string
	// NoRateYet is set when the reported set has no comparison pairs at all.
	NoRateYet bool
}

// Build assembles the page model from the committed artifacts under root.
func Build(root string) (*Page, error) {
	var sum summaryFile
	b, err := os.ReadFile(filepath.Join(root, "data", "summary.json"))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &sum); err != nil {
		return nil, fmt.Errorf("data/summary.json: %w", err)
	}
	changes, err := readChanges(root)
	if err != nil {
		return nil, err
	}
	tiers, err := seedTiers(root)
	if err != nil {
		return nil, err
	}

	p := &Page{
		AsOfDate:          sum.AsOfDate,
		FirstDate:         sum.FirstDate,
		CalendarDays:      sum.Totals.CalendarDays,
		ClassifierModule:  sum.ClassifierModule,
		ClassifierVersion: sum.ClassifierVersion,
		SnapshotDays:      sum.Totals.SnapshotDays,
		FindingsPerPage:   findingsPerPage,
	}
	r := sum.Totals.Reported
	p.Reported = ReportedTotals{
		Servers: r.Servers, ComparisonPairs: r.ComparisonPairs,
		PairsWithChanges: r.PairsWithChanges, Changes: r.Changes,
		Breaking:    r.ChangesByClass["BREAKING"],
		NonBreaking: r.ChangesByClass["NON_BREAKING"],
		Description: r.ChangesByClass["DESCRIPTION"],
	}
	c := sum.Totals.Candidates
	p.Candidates = Candidates{c.Total, c.Reachable, c.AuthRequired, c.Dead, c.SnapshottingWithCredentials}

	p.NoRateYet = r.ComparisonPairs == 0

	// Server rows: the reported set only, most active first.
	for _, s := range sum.Servers {
		if s.Status != "reachable" || s.DaysObserved < 1 {
			continue
		}
		cov := "—"
		if s.OutputSchemaCoveragePct != nil {
			cov = trimFloat(*s.OutputSchemaCoveragePct) + "%"
		}
		p.Servers = append(p.Servers, ServerRow{
			Server: s.Server, URL: s.URL, Tier: tiers[s.Server],
			DaysObserved: s.DaysObserved, ComparisonPairs: s.ComparisonPairs,
			Breaking:     s.ChangesByClass["BREAKING"],
			NonBreaking:  s.ChangesByClass["NON_BREAKING"],
			Description:  s.ChangesByClass["DESCRIPTION"],
			TotalChanges: s.TotalChanges, Coverage: cov,
			ProtocolVersion: s.ProtocolVersion,
		})
	}
	// Recognisable operators first: the table is read top-down, and the names
	// at the top are what a reader judges the dataset by.
	sort.SliceStable(p.Servers, func(i, j int) bool {
		a, b := p.Servers[i], p.Servers[j]
		if (a.Tier == config.TierVendor) != (b.Tier == config.TierVendor) {
			return a.Tier == config.TierVendor
		}
		if a.TotalChanges != b.TotalChanges {
			return a.TotalChanges > b.TotalChanges
		}
		return a.Server < b.Server
	})
	for _, row := range p.Servers {
		if row.Tier == config.TierVendor {
			p.VendorServers++
		} else {
			p.LongTailServers++
		}
	}

	// Keep only what the page reports on: breaking changes and wording changes.
	var signal []changeLine
	reportedServer := map[string]bool{}
	for _, row := range p.Servers {
		reportedServer[row.Server] = true
	}
	for _, l := range changes {
		if !reportable(l.Class) {
			p.ExcludedNonBreaking++
			continue
		}
		signal = append(signal, l)
	}
	p.FindingsTotal = len(signal)

	// The rate is over comparisons that carried SIGNAL, not any change at all.
	pairs := map[string]bool{}
	for _, l := range signal {
		if reportedServer[l.Server] {
			pairs[l.Server+"|"+l.PrevDate+"|"+l.Date] = true
		}
	}
	p.SignalPairs = len(pairs)
	if p.NoRateYet {
		p.PairsChangedPct = "—"
	} else {
		p.PairsChangedPct = trimFloat(round2(100 * float64(p.SignalPairs) / float64(r.ComparisonPairs)))
	}

	// Findings feed, newest first, file order preserved within a date.
	ordered := make([]changeLine, len(signal))
	copy(ordered, signal)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Date > ordered[j].Date })
	for i, l := range ordered {
		if i >= maxFindings {
			break
		}
		f := Finding{
			Date: l.Date, PrevDate: l.PrevDate, Server: l.Server, Class: l.Class,
			Severity: severityFor(l.Class),
			Rule:     l.Rule, Tool: l.Tool, FieldPath: l.FieldPath,
			Before: fragment(l.Before), After: fragment(l.After),
		}
		// A description change is only legible as a diff of the wording.
		if f.Severity == SeverityWarning {
			if bs, ok := l.Before.(string); ok {
				as, _ := l.After.(string)
				f.DescDiff = DiffWords(bs, as)
				f.Before, f.After = "", ""
			}
		}
		p.Findings = append(p.Findings, f)
	}
	p.FindingsShown = len(p.Findings)

	// Rule frequency and per-server concentration, over the reported findings.
	ruleCount, ruleClass, byServer := map[string]int{}, map[string]string{}, map[string]int{}
	for _, l := range signal {
		ruleCount[l.Rule]++
		ruleClass[l.Rule] = l.Class
		byServer[l.Server]++
	}
	for rule, n := range ruleCount {
		pct := 0.0
		if len(signal) > 0 {
			pct = round2(100 * float64(n) / float64(len(signal)))
		}
		p.Rules = append(p.Rules, RuleCount{Rule: rule, Count: n, Class: ruleClass[rule], Pct: pct})
	}
	sort.SliceStable(p.Rules, func(i, j int) bool {
		if p.Rules[i].Count != p.Rules[j].Count {
			return p.Rules[i].Count > p.Rules[j].Count
		}
		return p.Rules[i].Rule < p.Rules[j].Rule
	})

	for srv, n := range byServer {
		if n > p.Concentration.Findings || (n == p.Concentration.Findings && srv < p.Concentration.Server) {
			p.Concentration = Concentration{Server: srv, Findings: n}
		}
	}
	if p.Concentration.Findings > 0 {
		p.Concentration.Pct = trimFloat(round2(100 * float64(p.Concentration.Findings) / float64(len(signal))))
	} else {
		p.Concentration = Concentration{}
	}
	return p, nil
}

func readChanges(root string) ([]changeLine, error) {
	b, err := os.ReadFile(filepath.Join(root, "data", "changes.jsonl"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []changeLine
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var l changeLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return nil, fmt.Errorf("data/changes.jsonl: %w", err)
		}
		out = append(out, l)
	}
	return out, sc.Err()
}

// fragment renders a before/after schema fragment as compact JSON.
func fragment(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

func trimFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// --- rendering --------------------------------------------------------------

//go:embed page.html.tmpl
var pageTemplate string

// Render writes the page. The default output is an Artifact-ready fragment
// (title + styles + content, no document wrapper); standalone adds the document
// shell for hosting the same page as a file.
func Render(w io.Writer, p *Page, standalone bool) error {
	t, err := template.New("page").
		Funcs(template.FuncMap{"severity": severityFor}).
		Parse(pageTemplate)
	if err != nil {
		return err
	}
	if !standalone {
		return t.Execute(w, p)
	}
	var body bytes.Buffer
	if err := t.Execute(&body, p); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "<!doctype html>\n<html lang=\"en\">\n<head>\n"+
		"<meta charset=\"utf-8\">\n"+
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n"+
		"%s\n</head>\n<body>\n%s\n</body>\n</html>\n", "", body.String())
	return err
}

// WriteFile renders the page to path, creating parent directories.
func WriteFile(root, path string, standalone bool) (*Page, error) {
	p, err := Build(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := Render(&buf, p, standalone); err != nil {
		return nil, err
	}
	return p, os.WriteFile(path, buf.Bytes(), 0o644)
}

// seedTiers reads each entry's tier from servers.yaml. A missing seed file is
// not an error (the renderer is also used over bare fixtures); a malformed one
// is, because a silently untiered table misrepresents the sample.
func seedTiers(root string) (map[string]string, error) {
	path := filepath.Join(root, "servers.yaml")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(cfg.Servers))
	for _, s := range cfg.Servers {
		out[s.Name] = s.Tier
	}
	return out, nil
}

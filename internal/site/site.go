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
	"strings"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
)

// maxFindings caps the rendered feed so the page stays a page. The full record
// is always data/changes.jsonl.
const maxFindings = 1000

// siteURL is where the page is served once published. It is the canonical URL
// and the base for the social cards; it is emitted whether or not the page is
// public, because the robots directive — not the absence of metadata — is what
// keeps an unlaunched page out of an index.
const siteURL = "https://drift.flanj.io/"

// pageTitle is the document title and the social-card title. Kept short: it is
// the name of the thing, not a description of it.
const pageTitle = "Flanj — Daily MCP Contract Drift Watch"

// pageDescription is the meta description and the social-card body. It states
// the method and the unit, because the claim this dataset makes is only as good
// as the reader's ability to see how it was measured.
const pageDescription = "A daily record of how often MCP tool contracts change underneath the agents " +
	"calling them: breaking schema changes and reworded tool descriptions, classified and dated, " +
	"with the contracts as served kept for every server every day."

// findingsPerPage is the client-side page size for the findings tab. The feed
// only grows, so it is paginated from day one rather than when it hurts.
const findingsPerPage = 25

// serversPerPage is the same for the server table, which grows with every
// promotion out of the candidate pool.
const serversPerPage = 25

// SupportedSummarySchema is the highest data/summary.json shape this renderer
// understands (classify.SummarySchemaVersion). A file that declares a NEWER
// shape is refused rather than rendered: the failure mode this guards against
// is a page that silently drops a section because the field it reads moved,
// which looks exactly like "the number is zero".
const SupportedSummarySchema = 2

// summaryFile mirrors the fields of data/summary.json this package needs. It is
// a local struct on purpose: importing the classify module would drag the
// private collector dependency into the root module.
type summaryFile struct {
	// SchemaVersion is absent (0) in every file written before 2026-09-02;
	// that is shape 1 and renders fine.
	SchemaVersion     int    `json:"schema_version"`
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
			ComparisonDays   int            `json:"comparison_days"`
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
		SchemaCensus struct {
			Tools                     int `json:"tools"`
			WithOutputSchema          int `json:"with_output_schema"`
			OutputSchemaComposed      int `json:"output_schema_composed"`
			OutputSchemaNonObjectRoot int `json:"output_schema_non_object_root"`
		} `json:"schema_census"`
		CensusServers int `json:"census_servers"`
		Versions      struct {
			ByVersion map[string]int `json:"by_version"`
			Servers   int            `json:"servers"`
			Declared  int            `json:"declared"`
		} `json:"versions"`
	} `json:"totals"`
}

// changeLine mirrors one data/changes.jsonl record.
type changeLine struct {
	Date           string `json:"date"`
	PrevDate       string `json:"prev_date"`
	ObservedAt     string `json:"observed_at"`
	PrevObservedAt string `json:"prev_observed_at"`
	Server         string `json:"server"`
	Class          string `json:"class"`
	Rule           string `json:"rule"`
	Tool           string `json:"tool"`
	FieldPath      string `json:"field_path"`
	Before         any    `json:"before"`
	After          any    `json:"after"`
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

	// Observations is how many comparisons this row collapses — 1 for an
	// ordinary finding, more when a day held several observations of the same
	// field. The record keeps every comparison; only the page folds them, so a
	// server that changed and changed back is not counted as two breakages.
	Observations int
	// Sequence is the values in observation order: the first Before, then each
	// After. Set only when Observations > 1.
	Sequence []string
	// LatestTime is the time of day of the last observation in the row, "16:41",
	// when the day held more than one. Empty otherwise — the date is already on
	// the row, and repeating it reads as two different dates.
	LatestTime string
	// Unstable marks a row whose value returned to where it started — the
	// surface flapped rather than moved. Severity stays `breaking` (the
	// vocabulary is product-fixed and has no fourth tier): an intermittent
	// contract breaks callers too, and is harder to diagnose than a clean one.
	Unstable bool
}

// obsKey is the observation a line was classified AT — the full snapshot key
// when a day held more than one, else just the date.
func (l changeLine) obsKey() string {
	if l.ObservedAt != "" {
		return l.ObservedAt
	}
	return l.Date
}

// timeOfDay renders the clock part of an observation key ("2026-08-28T164100Z"
// -> "16:41"), or "" for a key that is just a date.
func timeOfDay(key string) string {
	i := strings.IndexByte(key, 'T')
	if i < 0 || len(key) < i+5 {
		return ""
	}
	return key[i+1:i+3] + ":" + key[i+3:i+5]
}

// rowKey groups the comparisons that describe the same field on the same day.
type rowKey struct{ server, date, tool, path string }

func keyOf(l changeLine) rowKey {
	return rowKey{l.Server, l.Date, l.Tool, l.FieldPath}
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
	Servers int
	// ComparisonPairs counts observation transitions; ComparisonDays counts the
	// DAYS that carried a comparison. The headline rate is measured over days,
	// so it does not move when the job runs more often — the page has always
	// said "of server-days changed", and this is the number that makes that
	// sentence true at any cadence.
	ComparisonPairs  int
	ComparisonDays   int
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

// CoverageTotals is the outputSchema census as the page describes it. Every
// count travels with the denominator it was computed over: a coverage
// percentage without its denominator is not a claim anyone should repeat.
type CoverageTotals struct {
	Tools            int
	WithOutputSchema int
	Composed         int
	NonObjectRoot    int
	// Servers is the denominator in servers — how many contributed tools.
	Servers int
	// Pct is the headline share, or "—" when there is no denominator.
	Pct string
	// SmallDenominator marks a corpus too small for the percentage to be read
	// as a population estimate.
	SmallDenominator bool
}

// VersionRow is one protocol revision in the census.
type VersionRow struct {
	Version string
	Servers int
	Pct     string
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
	ServersPerPage    int
	Rules             []RuleCount
	Concentration     Concentration
	// ComparisonsCollapsed is how many extra comparisons were folded into
	// same-day rows (a flap contributes one). Stated on the page, never hidden.
	ComparisonsCollapsed int
	// SignalPairs is how many server-days carried a breaking or wording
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

	// Coverage and Versions carry the coverage and protocol-version census
	// into the structured data. They are NOT rendered as page sections — this
	// slice changes the data the page describes, not its design — but they are
	// described in the Dataset JSON-LD, which is what makes the artifact
	// citable.
	Coverage CoverageTotals
	Versions []VersionRow

	// Public is the pre-launch switch, supplied by the caller rather than the
	// data: false emits noindex,nofollow and withholds the flanj.io cross-link,
	// true flips both. Launch is a repository-variable change, not a code change.
	Public bool
	// Standalone tells the template it is being rendered into a full document,
	// so head-only material (canonical URL, social cards, structured data) is
	// emitted once, in the head, rather than stranded inside a fragment.
	Standalone bool

	// SiteURL, Title and Description are the constants above, surfaced so the
	// template never hardcodes a second copy of them.
	SiteURL     string
	Title       string
	Description string
}

// TokensCSS is the vendored Flanj token layer, inlined into the page so the
// output needs no external stylesheet. Typed template.CSS because it is a
// build-time asset compiled into the binary, never user input.
func (p *Page) TokensCSS() template.CSS { return template.CSS(tokensCSS) }

// JSONLD describes the page as a schema.org Dataset. It is built in Go and
// marshalled rather than written as template text: html/template escapes script
// bodies for a JavaScript context, which would mangle the JSON.
func (p *Page) JSONLD() (template.JS, error) {
	// Every measured value carries its own denominator as a sibling property.
	// A coverage percentage that travels without one is the exact claim this
	// dataset would be picked apart for, and structured data is precisely the
	// form in which a number travels away from its caveats.
	measured := []any{
		map[string]any{"@type": "PropertyValue", "name": "breaking changes",
			"description": "Contract changes that can break a caller already in production.",
			"value":       p.Reported.Breaking},
		map[string]any{"@type": "PropertyValue", "name": "wording changes",
			"description": "Changes to the tool description an agent reads when choosing a tool.",
			"value":       p.Reported.Description},
		map[string]any{"@type": "PropertyValue", "name": "share of server-days changed",
			"description": "Share of day-over-day comparisons carrying a breaking or wording change, in percent.",
			"value":       p.PairsChangedPct},
	}
	if p.Coverage.Tools > 0 {
		measured = append(measured,
			map[string]any{"@type": "PropertyValue", "name": "outputSchema coverage",
				"description": "Share of published MCP tools declaring an outputSchema, in percent. " +
					"An outputSchema of {} is not counted: it constrains nothing.",
				"value": p.Coverage.Pct},
			map[string]any{"@type": "PropertyValue", "name": "tools surveyed",
				"description": "Denominator of the coverage figures: tools in the latest snapshot of every reachable server.",
				"value":       p.Coverage.Tools},
			map[string]any{"@type": "PropertyValue", "name": "servers surveyed",
				"description": "Servers contributing tools to the coverage figures.",
				"value":       p.Coverage.Servers},
			map[string]any{"@type": "PropertyValue", "name": "tools with a composing outputSchema",
				"description": "Tools whose outputSchema uses oneOf, allOf, conditionals or $ref — " +
					"legal since protocol revision 2026-07-28, and harder to validate against than a flat object.",
				"value": p.Coverage.Composed},
			map[string]any{"@type": "PropertyValue", "name": "tools with a non-object outputSchema root",
				"description": "Tools whose outputSchema declares a root type other than object — newly legal.",
				"value":       p.Coverage.NonObjectRoot},
		)
	}
	for _, v := range p.Versions {
		measured = append(measured, map[string]any{
			"@type": "PropertyValue", "name": "servers on protocol revision " + v.Version,
			"description": "Servers evidencing MCP protocol revision " + v.Version + " in the latest run.",
			"value":       v.Servers,
		})
	}

	doc := map[string]any{
		"@context":            "https://schema.org",
		"@type":               "Dataset",
		"name":                p.Title,
		"description":         p.Description,
		"url":                 p.SiteURL,
		"license":             "https://opensource.org/licenses/Apache-2.0",
		"isAccessibleForFree": true,
		"creator": map[string]any{
			"@type": "Organization",
			"name":  "Flanj",
			"url":   "https://flanj.io",
		},
		"measurementTechnique": "MCP tools/list (server/discover where tools/list is refused), captured " +
			"daily and diffed against the previous day, each difference classified by the collector's " +
			"contract-diff rules. Schema coverage is counted over each server's latest snapshot, from " +
			"the schema as published.",
		"variableMeasured": measured,
	}
	if p.FirstDate != "" && p.AsOfDate != "" {
		doc["temporalCoverage"] = p.FirstDate + "/" + p.AsOfDate
	}
	if p.AsOfDate != "" {
		doc["dateModified"] = p.AsOfDate
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return template.JS(b), nil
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
	// Refuse a shape from the future rather than rendering a page whose
	// missing sections are indistinguishable from zeroes.
	if sum.SchemaVersion > SupportedSummarySchema {
		return nil, fmt.Errorf("data/summary.json: schema_version %d is newer than this renderer supports (%d) — rebuild cmd/site",
			sum.SchemaVersion, SupportedSummarySchema)
	}
	changes, err := readChanges(root)
	if err != nil {
		return nil, err
	}
	tiers, err := seedTiers(root)
	if err != nil {
		return nil, err
	}

	cen := sum.Totals.SchemaCensus
	coverage := CoverageTotals{
		Tools:            cen.Tools,
		WithOutputSchema: cen.WithOutputSchema,
		Composed:         cen.OutputSchemaComposed,
		NonObjectRoot:    cen.OutputSchemaNonObjectRoot,
		Servers:          sum.Totals.CensusServers,
		Pct:              sharePct(cen.WithOutputSchema, cen.Tools),
		SmallDenominator: sum.Totals.CensusServers > 0 && sum.Totals.CensusServers < smallDenominator,
	}

	var versions []VersionRow
	for v, n := range sum.Totals.Versions.ByVersion {
		versions = append(versions, VersionRow{
			Version: v, Servers: n, Pct: sharePct(n, sum.Totals.Versions.Servers),
		})
	}
	sort.Slice(versions, func(i, j int) bool {
		if versions[i].Servers != versions[j].Servers {
			return versions[i].Servers > versions[j].Servers
		}
		return versions[i].Version > versions[j].Version
	})

	p := &Page{
		AsOfDate:          sum.AsOfDate,
		FirstDate:         sum.FirstDate,
		CalendarDays:      sum.Totals.CalendarDays,
		ClassifierModule:  sum.ClassifierModule,
		ClassifierVersion: sum.ClassifierVersion,
		SnapshotDays:      sum.Totals.SnapshotDays,
		Coverage:          coverage,
		Versions:          versions,
		FindingsPerPage:   findingsPerPage,
		ServersPerPage:    serversPerPage,
		SiteURL:           siteURL,
		Title:             pageTitle,
		Description:       pageDescription,
	}
	r := sum.Totals.Reported
	p.Reported = ReportedTotals{
		Servers: r.Servers, ComparisonPairs: r.ComparisonPairs,
		ComparisonDays:   r.ComparisonDays,
		PairsWithChanges: r.PairsWithChanges, Changes: r.Changes,
		Breaking:    r.ChangesByClass["BREAKING"],
		NonBreaking: r.ChangesByClass["NON_BREAKING"],
		Description: r.ChangesByClass["DESCRIPTION"],
	}
	c := sum.Totals.Candidates
	p.Candidates = Candidates{c.Total, c.Reachable, c.AuthRequired, c.Dead, c.SnapshottingWithCredentials}

	// Older summaries predate comparison_days; at daily cadence the two are
	// equal, so falling back keeps a stale summary rendering the same number.
	if p.Reported.ComparisonDays == 0 {
		p.Reported.ComparisonDays = r.ComparisonPairs
	}
	p.NoRateYet = p.Reported.ComparisonDays == 0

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
		if reportable(l.Class) {
			signal = append(signal, l)
		}
	}

	// The rate is over SERVER-DAYS that carried signal, not over comparisons.
	// Keying the numerator on (server, day) and the denominator on comparison
	// days makes the headline independent of cadence: fetching more often buys
	// resolution, and cannot move the number by itself. Signal is breaking or
	// wording changes only — additive churn is not what breaks an agent.
	days := map[string]bool{}
	for _, l := range signal {
		if reportedServer[l.Server] {
			days[l.Server+"|"+l.Date] = true
		}
	}
	p.SignalPairs = len(days)
	if p.NoRateYet {
		p.PairsChangedPct = "—"
	} else {
		p.PairsChangedPct = trimFloat(round2(100 * float64(p.SignalPairs) / float64(p.Reported.ComparisonDays)))
	}

	// Findings feed, newest first, file order preserved within a date.
	ordered := make([]changeLine, len(signal))
	copy(ordered, signal)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Date > ordered[j].Date })
	// Several observations of the SAME field on the SAME day are one event, not
	// several: a server that changed and changed back within a day flapped
	// once. The record keeps every comparison — only the presentation folds
	// them — so the feed states what happened without double-counting it.
	// Grouped over EVERY change, not just the reported ones: a field that goes
	// away and comes back returns via an ADDITIVE step, which is filtered out
	// of the feed. Grouping only the reported half would show the breakage and
	// silently drop the recovery — the opposite of the honest reading.
	groups := map[rowKey][]changeLine{}
	for _, l := range changes {
		k := keyOf(l)
		groups[k] = append(groups[k], l)
	}
	// The row set is decided before rendering, so the feed cap truncates what is
	// SHOWN without changing what the page reports as the total.
	rows := map[rowKey]bool{}
	for _, l := range ordered {
		rows[keyOf(l)] = true
	}
	emitted := map[rowKey]bool{}
	for _, l := range ordered {
		if len(p.Findings) >= maxFindings {
			break
		}
		k := keyOf(l)
		if emitted[k] {
			continue
		}
		emitted[k] = true

		g := groups[k]
		// Within a day, order by observation so the sequence reads forwards.
		sort.SliceStable(g, func(i, j int) bool { return g[i].obsKey() < g[j].obsKey() })
		first, last := g[0], g[len(g)-1]

		f := Finding{
			Date: last.Date, PrevDate: first.PrevDate, Server: k.server, Class: last.Class,
			Severity: severityFor(last.Class),
			Rule:     last.Rule, Tool: k.tool, FieldPath: k.path,
			Before: fragment(first.Before), After: fragment(last.After),
			Observations: len(g),
		}
		if len(g) > 1 {
			p.ComparisonsCollapsed += len(g) - 1
			// A breaking step anywhere in the day sets the row's severity: a
			// field that was briefly incompatible broke callers while it was.
			for _, l := range g {
				if severityFor(l.Class) == SeverityBreaking {
					f.Severity, f.Class, f.Rule = SeverityBreaking, l.Class, l.Rule
					break
				}
			}
			f.Sequence = append(f.Sequence, fragment(first.Before))
			for _, l := range g {
				f.Sequence = append(f.Sequence, fragment(l.After))
			}
			f.LatestTime = timeOfDay(last.obsKey())
			f.Unstable = fragment(first.Before) == fragment(last.After)
		}

		// A description change is only legible as a diff of the wording, and
		// across a flap the useful diff is first-seen against last-seen.
		if f.Severity == SeverityWarning {
			if bs, ok := first.Before.(string); ok {
				as, _ := last.After.(string)
				f.DescDiff = DiffWords(bs, as)
				f.Before, f.After, f.Sequence = "", "", nil
			}
		}
		p.Findings = append(p.Findings, f)
	}
	p.FindingsShown = len(p.Findings)
	// The tab count and the pager describe ROWS, so the total is rows too; the
	// comparisons folded into them are stated separately rather than hidden.
	p.FindingsTotal = len(rows)
	// Additive churn is excluded from the feed — except where it is part of a
	// row that IS shown, which is no longer "not reported".
	for _, l := range changes {
		if !reportable(l.Class) && !rows[keyOf(l)] {
			p.ExcludedNonBreaking++
		}
	}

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

// smallDenominator matches classify's threshold: below it, a percentage is
// flagged as an indication rather than a population estimate.
const smallDenominator = 10

// sharePct renders n/total as a percentage, or "—" when there is no
// denominator — never "0%", which would read as a measured zero.
func sharePct(n, total int) string {
	if total == 0 {
		return "—"
	}
	return trimFloat(round2(100*float64(n)/float64(total))) + "%"
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

func trimFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// --- rendering --------------------------------------------------------------

//go:embed page.html.tmpl
var pageTemplate string

// tokensCSS is the Flanj design system's token layer, vendored from
// docs/design/tokens.css. It is inlined into the page rather than linked: the
// output has to stand alone as a single file, so the only network request the
// page may make is the one webfont stylesheet.
//
//go:embed tokens.css
var tokensCSS string

// Render writes the page. The default output is an Artifact-ready fragment
// (title + styles + content, no document wrapper); standalone adds the document
// shell for hosting the same page as a file.
//
// The template is split into a "head" and a "body" block so standalone output
// can put head material where it belongs. Concatenated in that order, the two
// blocks reproduce the fragment exactly.
func Render(w io.Writer, p *Page, standalone bool) error {
	t, err := template.New("page").
		Funcs(template.FuncMap{
			"severity": severityFor,
			"isLast":   func(i int, xs []string) bool { return i == len(xs)-1 },
		}).
		Parse(pageTemplate)
	if err != nil {
		return err
	}
	p.Standalone = standalone

	var head, body bytes.Buffer
	if err := t.ExecuteTemplate(&head, "head", p); err != nil {
		return err
	}
	if err := t.ExecuteTemplate(&body, "body", p); err != nil {
		return err
	}
	if !standalone {
		if _, err := w.Write(head.Bytes()); err != nil {
			return err
		}
		_, err = w.Write(body.Bytes())
		return err
	}
	_, err = fmt.Fprintf(w, "<!doctype html>\n<html lang=\"en\">\n<head>\n"+
		"<meta charset=\"utf-8\">\n"+
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n"+
		"%s\n</head>\n<body>\n%s\n</body>\n</html>\n", head.String(), body.String())
	return err
}

// WriteFile renders the page to path, creating parent directories. public is
// the pre-launch switch described on Page.Public.
func WriteFile(root, path string, standalone, public bool) (*Page, error) {
	p, err := Build(root)
	if err != nil {
		return nil, err
	}
	p.Public = public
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

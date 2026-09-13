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
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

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
		Authed                  bool           `json:"authed"`
		DaysObserved            int            `json:"days_observed"`
		ComparisonPairs         int            `json:"comparison_pairs"`
		ComparisonDays          int            `json:"comparison_days"`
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

	// Observations is how many DISTINCT observations of the server this row
	// spans on its day — 1 at daily cadence, more when the day held several
	// snapshots of the same field. It counts snapshot keys, never classifier
	// lines: two rules firing on one field in one comparison (an enum value
	// removed and another added) are one observation, not two. The record
	// keeps every line; only the page folds them, so a server that changed
	// and changed back is not counted as two breakages.
	Observations int
	// Lines is how many classifier lines the row folds — stated separately
	// from Observations because they answer different questions.
	Lines int
	// Sequence is the values in observation order: the first Before, then each
	// After. Set only when Observations > 1.
	Sequence []string
	// Anchor is the row's stable id: f-<server>-<date>-<8 hex of the row key>.
	// Deterministic across renders, so a link to a finding keeps resolving
	// as the record grows.
	Anchor string
	// Key and PrevKey are the two snapshot keys the row was classified
	// between — the later observation and the earlier one — and Snapshot /
	// PrevSnapshot the published paths of those two contracts as served.
	Key, PrevKey           string
	Snapshot, PrevSnapshot string
	// BeforeValue, AfterValue and SequenceValues are the raw fragments behind
	// Before, After and Sequence, for the JSON export.
	BeforeValue, AfterValue any
	SequenceValues          []any
	// Authed marks a finding from a server the watch reaches only with a
	// credential: a reader cannot reproduce it anonymously.
	Authed bool
	// Consequence is the rule's one-sentence consequence for a caller, from
	// the page's rule table; "" for an id the table does not know.
	Consequence string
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

// prevKey is the observation a line was classified AGAINST.
func (l changeLine) prevKey() string {
	if l.PrevObservedAt != "" {
		return l.PrevObservedAt
	}
	return l.PrevDate
}

// anchorFor derives the row's id from its key: readable prefix, then eight
// hex characters of a hash over the whole key so that two fields of one
// server on one day never collide.
func anchorFor(k rowKey) string {
	sum := sha256.Sum256([]byte(k.server + "\x00" + k.date + "\x00" + k.tool + "\x00" + k.path))
	return "f-" + k.server + "-" + k.date + "-" + hex.EncodeToString(sum[:4])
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
	Tier string
	// Authed marks a server the daily run reaches only with a credential
	// attached. Probe is the anonymous check for the others — empty when
	// Authed, because a bare curl would only reproduce the refusal.
	Authed       bool
	Probe        string
	DaysObserved int
	// ComparisonPairs counts observation transitions; ComparisonDays counts
	// the DAYS that carried a comparison. They differ only where a day was
	// re-observed, and the table shows days because the headline rate is
	// measured over days.
	ComparisonPairs int
	ComparisonDays  int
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
	// Consequence is the rule's one-sentence consequence for a caller, or
	// "" for an id the page's table does not know.
	Consequence string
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
	// Everything below the line is derived from ONE row set — the folded
	// breaking-or-wording findings over the reported servers — so the tiles,
	// the tab count, the rule bar and the concentration caveat cannot disagree
	// with each other or with the feed.
	Findings      []Finding
	FindingsShown int
	FindingsTotal int
	// FindingsCapped is set when the feed cap truncated what is SHOWN; the
	// page then says so rather than letting the pager imply completeness.
	FindingsCapped bool
	// Breaking and Wording count rows by severity — the two tiles.
	Breaking int
	Wording  int
	// FindingsPerPage and ServersPerPage are the client-side page sizes.
	FindingsPerPage int
	ServersPerPage  int
	Rules           []RuleCount
	Concentration   Concentration
	// ComparisonsCollapsed is how many extra observations were folded into
	// same-day rows (a flap contributes one). Stated on the page, never hidden.
	ComparisonsCollapsed int
	// SignalDays is how many server-days carried a breaking or wording change:
	// the numerator of the headline rate. Its denominator is
	// Reported.ComparisonDays, and the page prints exactly that pair.
	SignalDays int
	// Additive is how many additive (NON_BREAKING) lines the record holds —
	// what the page deliberately leaves out, counted the way a reader would
	// count them in data/changes.jsonl. AdditiveFolded is how many of those are
	// nevertheless visible, as the return leg of a row that is shown.
	Additive       int
	AdditiveFolded int
	// PairsChangedPct is SignalDays over Reported.ComparisonDays, in percent —
	// the statistic that survives a lopsided dataset, unlike a mean per pair.
	// "—" when there is no denominator.
	PairsChangedPct string
	// NoRateYet is set when the reported set has no comparison days at all.
	NoRateYet bool
	// DaysObserved is how many calendar days actually have a run; DaysSpan is
	// the calendar span from FirstDate to AsOfDate inclusive. They differ by
	// the days the job did not run, which are named in MissedDates so the age
	// of the watch never reads as more coverage than it has.
	DaysObserved int
	DaysSpan     int
	MissedDates  []string

	// Coverage and Versions carry the coverage and protocol-version census
	// into the structured data. They are NOT rendered as page sections — this
	// slice changes the data the page describes, not its design — but they are
	// described in the Dataset JSON-LD, which is what makes the artifact
	// citable.
	Coverage CoverageTotals
	Versions []VersionRow

	// Base prefixes every link to a published file (snapshots, exports). ""
	// for the index page at the site root; a page in a subdirectory sets it.
	Base string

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
			"value":       p.Breaking},
		map[string]any{"@type": "PropertyValue", "name": "wording changes",
			"description": "Changes to the tool description an agent reads when choosing a tool.",
			"value":       p.Wording},
		map[string]any{"@type": "PropertyValue", "name": "share of server-days changed",
			"description": "Share of comparison days carrying a breaking or wording change, in percent.",
			"value":       p.PairsChangedPct},
		map[string]any{"@type": "PropertyValue", "name": "comparison days",
			"description": "Denominator of the share above: server-days with a previous observation to compare against.",
			"value":       p.Reported.ComparisonDays},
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
	// The files published beside the page, so the Dataset is downloadable in
	// the sense structured data means it and not only described.
	var dist []any
	for _, e := range exports {
		dist = append(dist, map[string]any{
			"@type":          "DataDownload",
			"name":           e.Path,
			"contentUrl":     p.SiteURL + e.Path,
			"encodingFormat": e.Format,
			"description":    e.Description,
		})
	}
	doc["distribution"] = dist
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
		// Older summaries predate comparison_days; at daily cadence the two
		// are equal, so the fallback renders the same number a stale summary
		// always meant.
		days := s.ComparisonDays
		if days == 0 {
			days = s.ComparisonPairs
		}
		probe := ""
		if !s.Authed {
			probe = probeCommand(s.URL)
		}
		p.Servers = append(p.Servers, ServerRow{
			Server: s.Server, URL: s.URL, Tier: tiers[s.Server], Authed: s.Authed, Probe: probe,
			DaysObserved: s.DaysObserved, ComparisonPairs: s.ComparisonPairs,
			ComparisonDays: days,
			Breaking:       s.ChangesByClass["BREAKING"],
			NonBreaking:    s.ChangesByClass["NON_BREAKING"],
			Description:    s.ChangesByClass["DESCRIPTION"],
			TotalChanges:   s.TotalChanges, Coverage: cov,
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

	// Calendar coverage: the span the watch has existed for, against the days
	// a run actually happened. The difference is named, never rounded away.
	p.DaysObserved, p.DaysSpan, p.MissedDates = calendarCoverage(root, sum.FirstDate, sum.AsOfDate, sum.Totals.CalendarDays)

	// ---- the one row set ----------------------------------------------------
	// Everything the page counts is derived from here: the reported servers'
	// breaking and wording lines, folded so that several observations of the
	// same field on the same day are one row. Filtering by reported server
	// first matters — a server that refused the latest run still has history
	// in the record, and a row from it would otherwise reach the feed while
	// its server is absent from the table.
	reportedServer, authed := map[string]bool{}, map[string]bool{}
	for _, row := range p.Servers {
		reportedServer[row.Server] = true
		authed[row.Server] = row.Authed
	}
	var signal []changeLine
	for _, l := range changes {
		if reportable(l.Class) && reportedServer[l.Server] {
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
		days[l.Server+"|"+l.Date] = true
	}
	p.SignalDays = len(days)
	if p.NoRateYet {
		p.PairsChangedPct = "—"
	} else {
		p.PairsChangedPct = trimFloat(round2(100 * float64(p.SignalDays) / float64(p.Reported.ComparisonDays)))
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
	var all []Finding
	for _, l := range ordered {
		k := keyOf(l)
		if emitted[k] {
			continue
		}
		emitted[k] = true
		f := foldRow(k, groups[k])
		f.Authed = authed[k.server]
		all = append(all, f)
	}
	for i := range all {
		p.ComparisonsCollapsed += all[i].Observations - 1
	}
	p.FindingsTotal = len(all)
	if len(all) > maxFindings {
		all = all[:maxFindings]
		p.FindingsCapped = true
	}
	p.Findings = all
	p.FindingsShown = len(p.Findings)

	// The tiles, the rule bar and the concentration caveat all count ROWS from
	// the same set as the feed and its tab — one unit, one number.
	ruleCount, ruleClass, byServer := map[string]int{}, map[string]string{}, map[string]int{}
	for i := range all {
		f := &all[i]
		switch f.Severity {
		case SeverityBreaking:
			p.Breaking++
		case SeverityWarning:
			p.Wording++
		}
		ruleCount[f.Rule]++
		ruleClass[f.Rule] = f.Class
		byServer[f.Server]++
	}
	// Additive churn is excluded from the feed. The count stated is the
	// record's own — every NON_BREAKING line, the number a reader gets by
	// counting data/changes.jsonl — and the ones that are visible anyway, as
	// the return leg of a shown row, are stated beside it rather than
	// subtracted in silence.
	for _, l := range changes {
		if reportable(l.Class) {
			continue
		}
		p.Additive++
		if rows[keyOf(l)] {
			p.AdditiveFolded++
		}
	}

	for rule, n := range ruleCount {
		pct := 0.0
		if p.FindingsTotal > 0 {
			pct = round2(100 * float64(n) / float64(p.FindingsTotal))
		}
		rc := RuleCount{Rule: rule, Count: n, Class: ruleClass[rule], Pct: pct}
		if r, ok := ruleByID(rule); ok {
			rc.Consequence = r.Consequence
		}
		p.Rules = append(p.Rules, rc)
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
		p.Concentration.Pct = trimFloat(round2(100 * float64(p.Concentration.Findings) / float64(p.FindingsTotal)))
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

// foldRow turns the classifier lines sharing one rowKey into one rendered row.
// g is every line for that key, of every class: the additive return leg of a
// flap belongs to the row even though it would never be shown on its own.
func foldRow(k rowKey, g []changeLine) Finding {
	// Within a day, order by observation so the sequence reads forwards.
	sort.SliceStable(g, func(i, j int) bool { return g[i].obsKey() < g[j].obsKey() })
	first, last := g[0], g[len(g)-1]

	// Observations are DISTINCT snapshot keys. Two lines from one comparison
	// (an enum value removed and another added, both filed against the same
	// field) are one observation; the row folds them without claiming the
	// server was looked at twice.
	seen := map[string]bool{}
	for _, l := range g {
		seen[l.obsKey()] = true
	}

	f := Finding{
		Date: last.Date, PrevDate: first.PrevDate, Server: k.server, Class: last.Class,
		Severity: severityFor(last.Class),
		Rule:     last.Rule, Tool: k.tool, FieldPath: k.path,
		Before: fragment(first.Before), After: fragment(last.After),
		BeforeValue: first.Before, AfterValue: last.After,
		Observations: len(seen), Lines: len(g),
		Anchor: anchorFor(k),
		Key:    last.obsKey(), PrevKey: first.prevKey(),
	}
	f.Snapshot = "snapshots/" + k.server + "/" + f.Key + ".json"
	f.PrevSnapshot = "snapshots/" + k.server + "/" + f.PrevKey + ".json"
	if len(g) > 1 {
		// A breaking step anywhere in the day sets the row's severity: a
		// field that was briefly incompatible broke callers while it was.
		for _, l := range g {
			if severityFor(l.Class) == SeverityBreaking {
				f.Severity, f.Class, f.Rule = SeverityBreaking, l.Class, l.Rule
				break
			}
		}
	}
	if r, ok := ruleByID(f.Rule); ok {
		f.Consequence = r.Consequence
	}
	if f.Observations > 1 {
		f.Sequence = append(f.Sequence, fragment(first.Before))
		f.SequenceValues = append(f.SequenceValues, first.Before)
		for _, l := range g {
			f.Sequence = append(f.Sequence, fragment(l.After))
			f.SequenceValues = append(f.SequenceValues, l.After)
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
			f.Before, f.After, f.Sequence, f.SequenceValues = "", "", nil, nil
		}
	}
	return f
}

// calendarCoverage reports how many days of the watch's span actually have a
// run, and names the ones that do not. Runs are evidenced by
// data/status/<date>.json — one per day the job ran, whatever it found. Where
// that directory is absent (bare fixtures) the summary's calendar_days stands
// in and no date can be named.
func calendarCoverage(root, first, asOf string, calendarDays int) (observed, span int, missed []string) {
	from, err1 := time.Parse("2006-01-02", first)
	to, err2 := time.Parse("2006-01-02", asOf)
	if err1 != nil || err2 != nil || to.Before(from) {
		return calendarDays, calendarDays, nil
	}
	span = int(to.Sub(from).Hours()/24) + 1

	ran := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(root, "data", "status"))
	if err != nil {
		return calendarDays, span, nil
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if len(name) == len("2006-01-02") && name != e.Name() {
			ran[name] = true
		}
	}
	if len(ran) == 0 {
		return calendarDays, span, nil
	}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		if ran[key] {
			observed++
		} else {
			missed = append(missed, key)
		}
	}
	return observed, span, missed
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
// page may make is the one webfont stylesheet (Space Grotesk + IBM Plex Mono).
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
	// The served markup stamps the light scheme. Dark is a choice made with
	// the toggle (storage key flanj.theme), never inferred from the OS: the
	// token layer's auto-dark block is written to yield to a stamped light
	// value, so a dark-OS visitor sees the page as published, with no flash.
	_, err = fmt.Fprintf(w, "<!doctype html>\n<html lang=\"en\" data-flanj-theme=\"light\">\n<head>\n"+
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

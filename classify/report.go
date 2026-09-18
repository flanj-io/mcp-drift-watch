package classify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// collectorModule is the module whose contract + diff packages do the
// classifying; its pinned pseudo-version is recorded in every report.
const collectorModule = "github.com/flanj-io/collector"

// One status vocabulary is used everywhere a server's reachability is
// reported: the probe's verdicts (internal/probe). The daily fetcher still
// writes its own older spelling into data/status/<date>.json — normalizeStatus
// maps it, so stored history stays readable without being rewritten.
const (
	statusReachable    = "reachable"
	statusAuthRequired = "auth_required"
	statusDead         = "dead"
	statusUnknown      = "unknown"
)

func normalizeStatus(s string) string {
	switch s {
	case "ok", statusReachable:
		return statusReachable
	case "auth-required", statusAuthRequired:
		return statusAuthRequired
	case "unreachable", statusDead:
		return statusDead
	case "":
		return ""
	}
	return statusUnknown
}

// ServerSummary is one row of data/summary.json (and, when it qualifies, of
// REPORT.md's main table).
type ServerSummary struct {
	Server string `json:"server"`
	URL    string `json:"url,omitempty"`
	// Status is the latest observed reachability from data/status/<latest>.json
	// — honest, per run, never assumed. It reflects the credentials the daily
	// job actually used, so an authenticated server reads "reachable" here even
	// though it refuses anonymous callers; ProbeVerdict is the unauthenticated
	// fact. StatusDetail carries the short error for non-reachable servers.
	Status       string `json:"status"`
	StatusDetail string `json:"status_detail,omitempty"`
	Authed       bool   `json:"authed"`
	// ProbeVerdict is the last UNAUTHENTICATED verdict recorded for this entry
	// in servers.yaml (reachable | auth_required | dead). It is what the report
	// footer counts; empty when the entry predates a probe run.
	ProbeVerdict string `json:"probe_verdict,omitempty"`
	DaysObserved int    `json:"days_observed"`
	// ComparisonPairs is how many consecutive snapshot pairs this server has
	// contributed — the denominator of any drift-frequency statement about it.
	ComparisonPairs int `json:"comparison_pairs"`
	// ComparisonDays is how many DAYS carried a comparison — days observed
	// minus the first. It equals ComparisonPairs at daily cadence and stays put
	// when a day holds several observations, which is what makes a rate
	// measured over it independent of how often the job runs.
	ComparisonDays int    `json:"comparison_days"`
	FirstDate      string `json:"first_date,omitempty"`
	LastDate       string `json:"last_date,omitempty"`
	// Latest-snapshot facts (absent when the server has no snapshot yet).
	ProtocolVersion         string   `json:"protocol_version,omitempty"`
	ToolCount               *int     `json:"tool_count,omitempty"`
	OutputSchemaCoveragePct *float64 `json:"output_schema_coverage_pct,omitempty"`
	ListChangedDeclared     *bool    `json:"list_changed_declared,omitempty"`
	// Reported findings over the full stored history. `rows_by_severity` and
	// `rows_by_kind` are the two INDEPENDENT axes of ruling R-A; they replace
	// `changes_by_class`, which mixed them. Additive changes are not counted
	// at all (R-B), so TotalRows is smaller than the old TotalChanges by every
	// new tool, new optional param, widened input and newly declared output
	// schema in the history.
	RowsBySeverity map[string]int `json:"rows_by_severity"`
	RowsByKind     map[string]int `json:"rows_by_kind"`
	TotalRows      int            `json:"total_rows"`
	// ChangeEvents is ruling R-D's unit: ONE server x ONE day with at least
	// one reported finding. Per-field rows remain as detail underneath, but
	// every PUBLISHED number is an event count. EventsBySeverity keys each
	// event by its HIGHEST severity, so the buckets partition ChangeEvents
	// and cannot double-count a day that carried findings at two severities.
	ChangeEvents     int            `json:"change_events"`
	EventsBySeverity map[string]int `json:"events_by_severity"`
	// Tier is the latest run's reachability tier (ok | discover_only |
	// auth_required | unsupported | unreachable). For runs predating the tier
	// field it is derived from Status — see tierOf.
	Tier string `json:"tier,omitempty"`
	// Census is the schema census over this server's LATEST snapshot: what its
	// published tool surface declares today. Absent when the server has never
	// been snapshotted.
	Census *SchemaCensus `json:"schema_census,omitempty"`
	// DiscoverOutcome is the outcome of the latest unauthenticated
	// server/discover attempt, when one was made (i.e. tools/list did not
	// return a catalog). Empty when the server answered tools/list.
	DiscoverOutcome string `json:"discover_outcome,omitempty"`
	// DiscoverSupportedVersions is the version list the server DECLARED via
	// server/discover — stronger evidence than a negotiated version.
	DiscoverSupportedVersions []string `json:"discover_supported_versions,omitempty"`
	// ProtocolVersionSource says which evidence decided ProtocolVersion (see
	// VersionSourceDiscover and friends).
	ProtocolVersionSource string `json:"protocol_version_source,omitempty"`
	// CatalogSource is which layer the census counted: "surface" (tools/list
	// as served) or "expanded" (the catalog behind discovery meta-tools).
	CatalogSource string `json:"catalog_source,omitempty"`
	// MetaGated is set for a server with a `discovery:` block in
	// servers.yaml: meta_gated_expanded | meta_gated_partial |
	// meta_gated_unexpanded, from its latest snapshot (a configured server not
	// yet snapshotted with the block reads unexpanded). INTERNAL: never in
	// summary.json, which the site publishes verbatim; written to
	// data/internal/meta-gated.json instead (R-E: tracked, not published).
	MetaGated string `json:"-"`
}

// reportable reports whether this server belongs in REPORT.md's main table: it
// is reachable AND has at least one observation day. A server with zero
// observations contributes nothing to a drift-frequency number, so listing it
// would only dilute the table.
func (r ServerSummary) reportable() bool {
	return r.Status == statusReachable && r.DaysObserved >= 1
}

// SummarySchemaVersion versions the shape of data/summary.json. The file is
// the machine-readable contract the site renders from, so a consumer must be
// able to tell a shape change from a data change rather than discovering it as
// a missing field at render time.
//
//	1 — the original shape (unversioned on disk; absent field means 1)
//	2 — adds totals.schema_census, totals.tiers, totals.versions and the
//	    per-server census/tier fields
//	3 — ruling R-A/R-B/R-D (2026-09-17). REPLACES changes_by_class /
//	    total_changes with rows_by_severity + rows_by_kind + total_rows (the
//	    two axes, counted separately), adds change_events +
//	    events_by_severity (R-D's unit: one server x one day), replaces
//	    reported.signal_days with reported.signal_events, and adds
//	    totals.exclusions. This is a BREAKING shape change, deliberately: a
//	    consumer still reading changes_by_class would otherwise keep rendering
//	    a number whose meaning moved under it, and the site's own check
//	    asserts the page matches this file exactly.
const SummarySchemaVersion = 3

// Summary is data/summary.json: the whole dataset, derived deterministically
// from snapshots/ + data/status/ + data/changes.jsonl + servers.yaml.
type Summary struct {
	// SchemaVersion is SummarySchemaVersion — see there.
	SchemaVersion int `json:"schema_version"`
	// AsOfDate is the latest date observed anywhere in the dataset.
	AsOfDate string `json:"as_of_date"`
	// FirstDate is the earliest date observed anywhere — when the watch
	// started. Calendar age is the scarce thing this dataset accrues, so it is
	// recorded explicitly rather than inferred from a sum.
	FirstDate         string          `json:"first_date"`
	ClassifierModule  string          `json:"classifier_module"`
	ClassifierVersion string          `json:"classifier_version"`
	Servers           []ServerSummary `json:"servers"`
	Totals            Totals          `json:"totals"`
}

type Totals struct {
	Servers      int `json:"servers"`
	Reachable    int `json:"reachable"`
	AuthRequired int `json:"auth_required"`
	Dead         int `json:"dead"`
	// CalendarDays is how many distinct dates the watch has data for — the
	// dataset's age. SnapshotDays and ComparisonPairs are SUMS ACROSS SERVERS
	// (server-days stored, server-days compared): useful as denominators,
	// misleading as a measure of how long this has been running.
	CalendarDays    int            `json:"calendar_days"`
	SnapshotDays    int            `json:"snapshot_days"`
	ComparisonPairs int            `json:"comparison_pairs"`
	ComparisonDays  int            `json:"comparison_days"`
	RowsBySeverity  map[string]int `json:"rows_by_severity"`
	RowsByKind      map[string]int `json:"rows_by_kind"`
	TotalRows       int            `json:"total_rows"`
	// RowsByKindSeverity is the kind x severity matrix, keyed "kind/severity"
	// so JSON stays flat. It is the detail table under the headline; a reader
	// who wants "how many input WARNINGs" must not have to intersect two
	// one-dimensional counts, because they cannot.
	RowsByKindSeverity map[string]int `json:"rows_by_kind_severity"`
	ChangeEvents       int            `json:"change_events"`
	EventsBySeverity   map[string]int `json:"events_by_severity"`
	// Reported covers only the servers in REPORT.md's main table — the subset
	// any drift rate may honestly be computed over.
	Reported ReportedTotals `json:"reported"`
	// Candidates counts the whole seed roster by its last UNAUTHENTICATED
	// probe verdict. This is what the report footer states.
	Candidates CandidateTotals `json:"candidates"`
	// Tiers counts the LATEST run's roster by reachability tier. Unlike
	// Candidates (which reports the recorded unauthenticated probe verdict),
	// this is what actually happened on the most recent run.
	Tiers TierTotals `json:"tiers"`
	// SchemaCensus is the corpus-level census over every server's latest
	// snapshot — the dataset's headline number and its denominator.
	SchemaCensus SchemaCensus `json:"schema_census"`
	// CensusServers is how many servers contributed to SchemaCensus. A
	// coverage percentage means nothing without it, so it travels with it.
	CensusServers int `json:"census_servers"`
	// Versions is the protocol-version distribution over the corpus.
	Versions VersionCensus `json:"versions"`
	// Exclusions lists every declared field-path exclusion, with the reason.
	// Publishing it is half the mechanism (ruling 2, 2026-09-17): an exclusion
	// nobody can see is indistinguishable from a silent filter, so the site's
	// methodology note renders this list verbatim.
	Exclusions []DeclaredExclusion `json:"exclusions,omitempty"`
	// MetaGated counts servers by meta-gated sub-tier; MetaGatedCandidates
	// lists servers the heuristic NOMINATES for a `discovery:` block (never a
	// reclassification: only config decides, R-E). Both INTERNAL — tracked,
	// never published.
	MetaGated           map[string]int `json:"-"`
	MetaGatedCandidates []Nomination   `json:"-"`
}

// TierTotals counts the latest run by reachability tier, plus the explicit
// server/discover yield.
type TierTotals struct {
	OK           int `json:"ok"`
	DiscoverOnly int `json:"discover_only"`
	AuthRequired int `json:"auth_required"`
	Unsupported  int `json:"unsupported"`
	Unreachable  int `json:"unreachable"`
	// Unknown counts entries whose tier could not be established at all.
	Unknown int `json:"unknown"`
	// DiscoverAttempted / DiscoverAnswered are the server/discover yield. The
	// yield is reported even when it is zero — a zero yield is itself the
	// finding that would justify credentialed fetch later.
	DiscoverAttempted int `json:"discover_attempted"`
	DiscoverAnswered  int `json:"discover_answered"`
}

func (t *TierTotals) count(tier string) {
	switch tier {
	case tierOK:
		t.OK++
	case tierDiscoverOnly:
		t.DiscoverOnly++
	case tierAuthRequired:
		t.AuthRequired++
	case tierUnsupported:
		t.Unsupported++
	case tierUnreachable:
		t.Unreachable++
	default:
		t.Unknown++
	}
}

func (t TierTotals) of(tier string) int {
	switch tier {
	case tierOK:
		return t.OK
	case tierDiscoverOnly:
		return t.DiscoverOnly
	case tierAuthRequired:
		return t.AuthRequired
	case tierUnsupported:
		return t.Unsupported
	case tierUnreachable:
		return t.Unreachable
	}
	return t.Unknown
}

type ReportedTotals struct {
	Servers         int `json:"servers"`
	ComparisonPairs int `json:"comparison_pairs"`
	ComparisonDays  int `json:"comparison_days"`
	// PairsWithChanges is how many of those pairs carried at least one
	// reported finding. Kept as a property of the record; the headline is an
	// event count, not a pair count.
	PairsWithChanges int `json:"pairs_with_changes"`
	// ChangeEvents is R-D's unit over the reported set: server-days carrying
	// at least one reported finding, keyed on (server, day) so a day observed
	// twice cannot count twice. EventsBySeverity partitions it by each
	// event's HIGHEST severity.
	ChangeEvents     int            `json:"change_events"`
	EventsBySeverity map[string]int `json:"events_by_severity"`
	// SignalEvents is the PUBLISHED numerator: change events carrying at
	// least one WARNING or BREAKING finding, over ComparisonDays. It replaces
	// SignalDays, whose numerator was "BREAKING or DESCRIPTION" — a mixture of
	// one severity and one kind, which is precisely what R-A abolished.
	SignalEvents       int            `json:"signal_events"`
	Rows               int            `json:"rows"`
	RowsBySeverity     map[string]int `json:"rows_by_severity"`
	RowsByKind         map[string]int `json:"rows_by_kind"`
	RowsByKindSeverity map[string]int `json:"rows_by_kind_severity"`
}

type CandidateTotals struct {
	Total        int `json:"total"`
	Reachable    int `json:"reachable"`
	AuthRequired int `json:"auth_required"`
	Dead         int `json:"dead"`
	// SnapshottingWithCredentials counts entries that refuse anonymous callers
	// yet are reachable in the daily run because a credential is attached.
	SnapshottingWithCredentials int `json:"snapshotting_with_credentials"`
}

// statusEntry mirrors internal/fetch.Status as written to data/status/<date>.json.
// (A JSON shape, not code, is the seam between the two modules — the root
// module stays free of any collector dependency.)
type statusEntry struct {
	Server    string `json:"server"`
	URL       string `json:"url"`
	Status    string `json:"status"`
	Detail    string `json:"detail,omitempty"`
	ToolCount int    `json:"toolCount,omitempty"`
	Authed    bool   `json:"authed"`
	// Tier is the five-value reachability tier. It is absent from every status
	// file written before 2026-09-02; tierOf falls back to the legacy Status
	// for those, so stored history stays readable without being rewritten.
	Tier                  string         `json:"tier,omitempty"`
	ProtocolVersionHeader string         `json:"protocolVersionHeader,omitempty"`
	Discover              *discoverEntry `json:"discover,omitempty"`
}

// discoverEntry mirrors internal/fetch.DiscoverRecord.
type discoverEntry struct {
	Outcome           string   `json:"outcome"`
	Detail            string   `json:"detail,omitempty"`
	SupportedVersions []string `json:"supportedVersions,omitempty"`
	HeaderVersion     string   `json:"headerVersion,omitempty"`
	ServerName        string   `json:"serverName,omitempty"`
	ServerVersion     string   `json:"serverVersion,omitempty"`
	JSONRPCCode       int      `json:"jsonrpcCode,omitempty"`
}

// tierOf reports an entry's reachability tier, deriving it from the legacy
// three-value status when the run predates the tier field. The derived value
// is deliberately coarse — an old "unreachable" cannot be resolved into
// discover_only or unsupported after the fact, and guessing would fabricate
// history the run never measured.
func tierOf(st statusEntry) string {
	if st.Tier != "" {
		return st.Tier
	}
	switch normalizeStatus(st.Status) {
	case statusReachable:
		return tierOK
	case statusAuthRequired:
		return tierAuthRequired
	case statusDead:
		return tierUnreachable
	}
	return statusUnknown
}

// The reachability tiers, mirroring internal/config. They are duplicated as
// string constants rather than imported for the same reason statusEntry is:
// the JSON file, not the Go type, is the seam between the modules.
const (
	tierOK           = "ok"
	tierDiscoverOnly = "discover_only"
	tierAuthRequired = "auth_required"
	tierUnsupported  = "unsupported"
	tierUnreachable  = "unreachable"
)

// tiersInReportOrder is the fixed rendering order: most informative first.
var tiersInReportOrder = []string{
	tierOK, tierDiscoverOnly, tierAuthRequired, tierUnsupported, tierUnreachable,
}

// latestStatus loads the newest data/status/<date>.json.
func latestStatus(root string) (date string, entries []statusEntry, err error) {
	dir := filepath.Join(root, "data", "status")
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	for _, e := range files {
		if !e.IsDir() && snapFileRe.MatchString(e.Name()) {
			if d := dateOf(e.Name()[:len(e.Name())-len(".json")]); d > date {
				date = d
			}
		}
	}
	if date == "" {
		return "", nil, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, date+".json"))
	if err != nil {
		return "", nil, err
	}
	if err := json.Unmarshal(b, &entries); err != nil {
		return "", nil, fmt.Errorf("status %s: %w", date, err)
	}
	return date, entries, nil
}

// seedVerdicts reads the last unauthenticated probe verdict per entry from
// servers.yaml. Only the two fields the report needs are decoded, so the seed
// file's schema stays owned by the root module's config package. A missing
// file is not an error: the footer then falls back to live status.
func seedVerdicts(root string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(root, "servers.yaml"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f struct {
		Servers []struct {
			Name   string `yaml:"name"`
			Status string `yaml:"status"`
		} `yaml:"servers"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("servers.yaml: %w", err)
	}
	out := make(map[string]string, len(f.Servers))
	for _, s := range f.Servers {
		if s.Name != "" {
			out[s.Name] = normalizeStatus(s.Status)
		}
	}
	return out, nil
}

func buildSummary(root string, excl exclusions) (*Summary, error) {
	statusDate, statuses, err := latestStatus(root)
	if err != nil {
		return nil, err
	}
	changes, err := readChanges(root)
	if err != nil {
		return nil, err
	}
	verdicts, err := seedVerdicts(root)
	if err != nil {
		return nil, err
	}
	gated, err := discoveryServers(root)
	if err != nil {
		return nil, err
	}

	var nominations []Nomination

	// Roster: union of the latest status run and the snapshot directories.
	rows := map[string]*ServerSummary{}
	rowFor := func(name string) *ServerSummary {
		if r, ok := rows[name]; ok {
			return r
		}
		r := &ServerSummary{Server: name,
			RowsBySeverity: map[string]int{}, RowsByKind: map[string]int{},
			EventsBySeverity: map[string]int{}}
		rows[name] = r
		return r
	}
	// headerVersions carries the latest run's transport-level version evidence
	// into the census below, keyed by server. It is the weakest of the three
	// sources and is only consulted when nothing better exists.
	headerVersions := map[string]string{}
	for _, st := range statuses {
		r := rowFor(st.Server)
		r.URL, r.StatusDetail, r.Authed = st.URL, st.Detail, st.Authed
		r.Status = normalizeStatus(st.Status)
		r.Tier = tierOf(st)
		if st.ProtocolVersionHeader != "" {
			headerVersions[st.Server] = st.ProtocolVersionHeader
		}
		if st.Discover != nil {
			r.DiscoverOutcome = st.Discover.Outcome
			r.DiscoverSupportedVersions = st.Discover.SupportedVersions
			if st.Discover.HeaderVersion != "" && headerVersions[st.Server] == "" {
				headerVersions[st.Server] = st.Discover.HeaderVersion
			}
		}
	}

	asOf := statusDate
	allDates := map[string]bool{}
	snapDirs, err := os.ReadDir(filepath.Join(root, "snapshots"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range snapDirs {
		if !e.IsDir() {
			continue
		}
		keys, err := snapshotKeys(root, e.Name())
		if err != nil {
			return nil, err
		}
		if len(keys) == 0 {
			continue
		}
		for _, k := range keys {
			allDates[dateOf(k)] = true
		}
		r := rowFor(e.Name())
		// Days observed counts DAYS; comparison pairs count OBSERVATION
		// transitions. They are equal at daily cadence and diverge the moment a
		// day holds more than one observation — at which point conflating them
		// would either inflate "server-days" or hide a real comparison.
		r.DaysObserved = distinctDates(keys)
		if len(keys) > 1 {
			r.ComparisonPairs = len(keys) - 1
		}
		if r.DaysObserved > 1 {
			r.ComparisonDays = r.DaysObserved - 1
		}
		// lastKey is the latest OBSERVATION, which is not the same file as the
		// latest DATE once a day holds more than one: the first observation of
		// a day is <date>.json and later ones are <date>T<HHMMSS>Z.json. The
		// "latest snapshot facts" below — and the schema census, whose
		// correctness is this dataset's headline claim — must describe the
		// newest surface actually seen, so they key off the observation.
		lastKey := keys[len(keys)-1]
		r.FirstDate, r.LastDate = dateOf(keys[0]), dateOf(lastKey)
		if r.LastDate > asOf {
			asOf = r.LastDate
		}
		_, meta, err := loadContract(root, e.Name(), lastKey)
		if err != nil {
			return nil, err
		}
		if r.URL == "" {
			r.URL = meta.URL
		}
		if r.Status == "" {
			r.Status = statusUnknown // snapshots exist but no status file covers it
		}
		tc, cov, lc := meta.ToolCount, meta.OutputSchemaCoveragePct, meta.ListChangedDeclared
		r.ProtocolVersion = meta.ProtocolVersion
		r.ToolCount, r.OutputSchemaCoveragePct, r.ListChangedDeclared = &tc, &cov, &lc

		// The census is recomputed from the tools AS PUBLISHED in the latest
		// snapshot, never read back from the snapshot's stored percentage —
		// one implementation, so the headline number cannot drift away from
		// the file it claims to describe. checkCoverageAgreement below proves
		// the two still agree.
		tools, source, err := censusTools(root, e.Name(), lastKey)
		if err != nil {
			return nil, err
		}
		c := censusOfTools(tools)
		r.Census = &c
		r.CatalogSource = source
		if gated[e.Name()] {
			r.MetaGated = metaTier(meta.Expanded)
		} else if hits := nominate(root, e.Name(), lastKey); len(hits) > 0 {
			nominations = append(nominations, Nomination{Server: e.Name(), Tools: hits})
		}
	}

	// Rows on both R-A axes, then R-D events. An event is (server, day); its
	// severity is the HIGHEST of the findings in it, so the per-severity
	// buckets partition the event count instead of overlapping.
	eventHighest := map[string]string{} // "server|date" -> highest severity
	for _, l := range changes {
		r := rowFor(l.Server)
		r.RowsBySeverity[l.Severity]++
		r.RowsByKind[l.Kind]++
		r.TotalRows++
		k := l.Server + "|" + l.Date
		if rank(l.Severity) > rank(eventHighest[k]) {
			eventHighest[k] = l.Severity
		}
	}
	for k, sev := range eventHighest {
		server := k[:strings.IndexByte(k, '|')]
		r := rowFor(server)
		r.ChangeEvents++
		r.EventsBySeverity[sev]++
	}
	for name, v := range verdicts {
		rowFor(name).ProbeVerdict = v
	}

	names := make([]string, 0, len(rows))
	for n := range rows {
		names = append(names, n)
	}
	sort.Strings(names)

	first := ""
	for d := range allDates {
		if first == "" || d < first {
			first = d
		}
	}
	sum := &Summary{
		SchemaVersion:     SummarySchemaVersion,
		AsOfDate:          asOf,
		FirstDate:         first,
		ClassifierModule:  collectorModule,
		ClassifierVersion: classifierVersion(),
	}
	tot := Totals{
		RowsBySeverity: map[string]int{}, RowsByKind: map[string]int{},
		RowsByKindSeverity: map[string]int{}, EventsBySeverity: map[string]int{},
		CalendarDays: len(allDates),
	}
	tot.Exclusions = excl.Declared()
	tot.Versions = VersionCensus{ByVersion: map[string]int{}, BySource: map[string]int{}}
	tot.Reported.RowsBySeverity = map[string]int{}
	tot.Reported.RowsByKind = map[string]int{}
	tot.Reported.RowsByKindSeverity = map[string]int{}
	tot.Reported.EventsBySeverity = map[string]int{}
	reported := map[string]bool{}
	for _, n := range names {
		r := rows[n]

		// --- reachability tiers, schema census, version census -------------
		tot.Tiers.count(r.Tier)
		if r.DiscoverOutcome != "" {
			tot.Tiers.DiscoverAttempted++
			if r.DiscoverOutcome == "ok" {
				tot.Tiers.DiscoverAnswered++
			}
		}
		if r.Census != nil {
			tot.SchemaCensus.add(*r.Census)
			tot.CensusServers++
			// The snapshot's own coverage figure describes its SURFACE; a
			// census over the expanded catalog is a different denominator, so
			// the two are compared only when they describe the same tools.
			if r.CatalogSource != CatalogExpanded && coverageDisagreement(r.Census, r.OutputSchemaCoveragePct) {
				tot.SchemaCensus.CoverageDisagreements++
			}
		}
		// Version evidence, strongest first: a list the server DECLARED via
		// server/discover beats the version a session negotiated, which in
		// turn beats a bare transport header.
		switch {
		case len(r.DiscoverSupportedVersions) > 0:
			r.ProtocolVersionSource = VersionSourceDiscover
			r.ProtocolVersion = newestVersion(r.DiscoverSupportedVersions)
			tot.Versions.Declared++
		case r.ProtocolVersion != "":
			r.ProtocolVersionSource = VersionSourceNegotiated
		case headerVersions[n] != "":
			r.ProtocolVersion = headerVersions[n]
			r.ProtocolVersionSource = VersionSourceHeader
		}
		if r.ProtocolVersion != "" {
			tot.Versions.ByVersion[r.ProtocolVersion]++
			tot.Versions.BySource[r.ProtocolVersionSource]++
			tot.Versions.Servers++
		} else {
			tot.Versions.Unknown++
		}

		sum.Servers = append(sum.Servers, *r)
		tot.Servers++
		switch r.Status {
		case statusReachable:
			tot.Reachable++
		case statusAuthRequired:
			tot.AuthRequired++
		case statusDead:
			tot.Dead++
		}
		tot.SnapshotDays += r.DaysObserved
		tot.ComparisonPairs += r.ComparisonPairs
		tot.ComparisonDays += r.ComparisonDays
		for c, n := range r.RowsBySeverity {
			tot.RowsBySeverity[c] += n
		}
		for c, n := range r.RowsByKind {
			tot.RowsByKind[c] += n
		}
		for c, n := range r.EventsBySeverity {
			tot.EventsBySeverity[c] += n
		}
		tot.TotalRows += r.TotalRows
		tot.ChangeEvents += r.ChangeEvents

		if r.reportable() {
			reported[r.Server] = true
			tot.Reported.Servers++
			tot.Reported.ComparisonPairs += r.ComparisonPairs
			tot.Reported.ComparisonDays += r.ComparisonDays
			tot.Reported.Rows += r.TotalRows
			tot.Reported.ChangeEvents += r.ChangeEvents
			for c, n := range r.RowsBySeverity {
				tot.Reported.RowsBySeverity[c] += n
			}
			for c, n := range r.RowsByKind {
				tot.Reported.RowsByKind[c] += n
			}
			for c, n := range r.EventsBySeverity {
				tot.Reported.EventsBySeverity[c] += n
			}
		}

		// Candidate counters use the recorded unauthenticated probe verdict;
		// entries never probed fall back to their live status so the footer is
		// still computed, never guessed.
		verdict := r.ProbeVerdict
		if verdict == "" {
			verdict = r.Status
		}
		tot.Candidates.Total++
		switch verdict {
		case statusReachable:
			tot.Candidates.Reachable++
		case statusAuthRequired:
			tot.Candidates.AuthRequired++
			if r.Status == statusReachable {
				tot.Candidates.SnapshottingWithCredentials++
			}
		case statusDead:
			tot.Candidates.Dead++
		}
	}

	// The published numerator (R-D): change EVENTS carrying at least one
	// WARNING or BREAKING finding. The old numerator was "BREAKING or
	// DESCRIPTION" days — one severity OR-ed with one kind, which is the
	// confusion R-A was issued to end, and which quietly excluded a
	// WARNING-severity input change while including a harmless re-wording.
	//
	// The kind x severity matrix is built over the reported set here too, so
	// the detail table under the headline is computable without intersecting
	// two one-dimensional counts.
	pairs, signalEvents := map[string]bool{}, map[string]bool{}
	for _, l := range changes {
		if !reported[l.Server] {
			continue
		}
		pairs[l.Server+"|"+l.PrevDate+"|"+l.Date] = true
		tot.Reported.RowsByKindSeverity[l.Kind+"/"+l.Severity]++
		if l.Severity == sevWarning || l.Severity == sevBreaking {
			signalEvents[l.Server+"|"+l.Date] = true
		}
	}
	for _, l := range changes {
		tot.RowsByKindSeverity[l.Kind+"/"+l.Severity]++
	}
	tot.Reported.PairsWithChanges = len(pairs)
	tot.Reported.SignalEvents = len(signalEvents)

	// Meta-gated servers are counted INTERNALLY (R-E: the share is tracked,
	// never published — the site does not read these fields).
	tot.MetaGated = map[string]int{}
	for _, r := range sum.Servers {
		if r.MetaGated != "" {
			tot.MetaGated[r.MetaGated]++
		}
	}
	sort.Slice(nominations, func(i, j int) bool { return nominations[i].Server < nominations[j].Server })
	tot.MetaGatedCandidates = nominations
	sum.Totals = tot
	return sum, nil
}

// classifierVersion reports the linked collector module version (the pinned
// pseudo-version) from build info — the truth about what actually classified,
// not a string copied from go.mod.
func classifierVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, d := range bi.Deps {
			if d.Path == collectorModule {
				if d.Replace != nil {
					return d.Replace.Version + " (replaced: " + d.Replace.Path + ")"
				}
				return d.Version
			}
		}
	}
	return "(unknown)"
}

func writeSummary(root string, s *Summary) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "data", "summary.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	return writeInternal(root, s)
}

// writeInternal records what R-E says to TRACK but not publish: which servers
// are meta-gated, at which sub-tier, and which the heuristic nominates. It
// lives outside summary.json because the site publishes that file verbatim,
// and a published per-server tier is the forbidden share with the division
// left to the reader. data/internal/ is never exported.
func writeInternal(root string, s *Summary) error {
	servers := map[string]string{}
	for _, r := range s.Servers {
		if r.MetaGated != "" {
			servers[r.Server] = r.MetaGated
		}
	}
	doc := map[string]any{
		"as_of_date":            s.AsOfDate,
		"meta_gated":            s.Totals.MetaGated,
		"meta_gated_servers":    servers,
		"meta_gated_candidates": s.Totals.MetaGatedCandidates,
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "data", "internal")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "meta-gated.json"), append(b, '\n'), 0o644)
}

func writeReport(root string, s *Summary) error {
	return os.WriteFile(filepath.Join(root, "REPORT.md"), []byte(renderReport(s)), 0o644)
}

// renderReport builds REPORT.md from the summary alone, so the filtering and
// the footer arithmetic are testable without a snapshot tree.
func renderReport(s *Summary) string {
	var b strings.Builder
	rep := s.Totals.Reported

	fmt.Fprintf(&b, `# MCP contract drift — daily report

**Private until launch. Internal doc.** Generated by %s over the stored
snapshots — do not edit by hand; a re-run regenerates it. Publishing this
dataset is a manual, deliberate act at launch; nothing here publishes anything.

Watching since **%s**, %d calendar days · as of **%s** · classifier %s@%s · %d candidate servers · %d server-days stored · **%d classified changes** (%s)

The table below lists only servers that are reachable in the latest run and
have at least one observation day — a server with no observations contributes
nothing to a drift-frequency number. Every other candidate is retained as data
in `+"`servers.yaml`"+` and `+"`data/summary.json`"+`; the footer counts them.

`,
		"`driftwatch classify`", s.FirstDate, s.Totals.CalendarDays, s.AsOfDate,
		"`"+s.ClassifierModule+"`", s.ClassifierVersion,
		s.Totals.Servers, s.Totals.SnapshotDays, s.Totals.TotalRows,
		severityCounts(s.Totals.RowsBySeverity))

	if rep.Servers == 0 {
		b.WriteString("**No server currently qualifies for the table** " +
			"(none is both reachable and observed at least once).\n")
	} else {
		// Events first, then rows. R-D makes the event the unit, so the
		// column a reader's eye lands on must be the event count, not the row
		// count that used to inflate one server's one bad day into 149.
		b.WriteString("| Server | Observation days | Server-days compared | Change events | BREAKING ev | WARNING ev | INFO ev | Rows | outputSchema coverage | listChanged |\n")
		b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---|\n")
		for _, r := range s.Servers {
			if !r.reportable() {
				continue
			}
			cov, lc := "—", "—"
			if r.OutputSchemaCoveragePct != nil {
				cov = trimFloat(*r.OutputSchemaCoveragePct) + "%"
			}
			if r.ListChangedDeclared != nil {
				if *r.ListChangedDeclared {
					lc = "yes"
				} else {
					lc = "no"
				}
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d | %d | %s | %s |\n",
				r.Server, r.DaysObserved, r.ComparisonPairs,
				r.ChangeEvents,
				r.EventsBySeverity[sevBreaking], r.EventsBySeverity[sevWarning], r.EventsBySeverity[sevInfo],
				r.TotalRows,
				cov, lc)
		}
	}

	b.WriteString("\n")
	if rep.ComparisonPairs == 0 {
		b.WriteString("**No drift rate computable yet** — the reported servers have 0 server-days compared " +
			"between them, so there is no denominator. Zeros above mean \"no history\", not \"no drift\".\n")
	} else {
		// ONE published rate, in R-D's unit: the share of comparison DAYS that
		// carried a change EVENT of WARNING or BREAKING severity. Rows stay
		// underneath as detail. A mean per server-day is deliberately not
		// stated, because on a lopsided record it describes the noisiest
		// server rather than the corpus.
		days := rep.ComparisonDays
		if days == 0 {
			days = rep.ComparisonPairs
		}
		fmt.Fprintf(&b, "Drift rate over the reported set: **%d of %d comparison days carried a WARNING-or-BREAKING change event (%s)** "+
			"— the published rate, one count per server per day. "+
			"Of the %d change events in the record, **%d are BREAKING**, %d WARNING and %d INFO, counted by each event's HIGHEST severity. "+
			"Underneath them sit %d reported findings: %s. "+
			"Additive changes — a new tool, a new optional parameter, a widened input, a newly declared output schema — are not reported at all.\n",
			rep.SignalEvents, days, pct(rep.SignalEvents, days),
			rep.ChangeEvents,
			rep.EventsBySeverity[sevBreaking], rep.EventsBySeverity[sevWarning], rep.EventsBySeverity[sevInfo],
			rep.Rows, kindSeverityCounts(rep.RowsByKindSeverity))
		if len(s.Totals.Exclusions) > 0 {
			b.WriteString("\n" + renderExclusions(s) + "\n")
		}
	}

	b.WriteString(renderCoverage(s))
	b.WriteString(renderReachability(s))
	b.WriteString(renderVersions(s))

	// Footer: computed, factual, no commentary.
	c := s.Totals.Candidates
	fmt.Fprintf(&b, "\n%d of %d candidate servers refuse unauthenticated `tools/list` (OAuth/401/403). %d unreachable.\n",
		c.AuthRequired, c.Total, c.Dead)
	if c.SnapshottingWithCredentials > 0 {
		fmt.Fprintf(&b, "%d of those %d are snapshotted daily with credentials attached.\n",
			c.SnapshottingWithCredentials, c.AuthRequired)
	}

	b.WriteString("\nPer-change evidence: `data/changes.jsonl` (one line per classified change:" +
		" date, prev_date, server, class, rule, tool, field_path, before/after fragments)." +
		" Machine-readable rollup: `data/summary.json`.\n")

	return b.String()
}

// smallDenominator is the point below which a percentage gets an explicit
// caveat in the rendered text rather than only a stated denominator. A
// coverage percentage over a handful of servers presented as a clean number is
// the kind of claim that gets picked apart on first contact.
const smallDenominator = 10

// renderCoverage writes the headline section: what fraction of published MCP
// tools declare an output schema, always with its denominator.
func renderCoverage(s *Summary) string {
	var b strings.Builder
	c := s.Totals.SchemaCensus

	b.WriteString("\n## outputSchema coverage\n\n")
	if c.Tools == 0 {
		b.WriteString("**No coverage number yet** — no snapshot in the corpus declares any tool, " +
			"so there is no denominator.\n")
		return b.String()
	}

	fmt.Fprintf(&b, "**%s of published MCP tools declare an `outputSchema`** — %d of %d tools, "+
		"across %d servers reachable in the latest run.\n",
		pct(c.WithOutputSchema, c.Tools), c.WithOutputSchema, c.Tools, s.Totals.CensusServers)
	if s.Totals.CensusServers < smallDenominator {
		fmt.Fprintf(&b, "\n**Small denominator: %d servers.** Read this as an indication, not a population estimate.\n",
			s.Totals.CensusServers)
	}

	b.WriteString("\n| Measure | Tools | Share of all tools |\n|---|---:|---:|\n")
	rows := []struct {
		label string
		n     int
	}{
		{"declares an `outputSchema`", c.WithOutputSchema},
		{"declares a non-trivial `inputSchema`", c.WithNonTrivialInputSchema},
		{"`outputSchema` composes (`oneOf`/`allOf`/conditionals/`$ref`)", c.OutputSchemaComposed},
		{"`outputSchema` has a non-object root", c.OutputSchemaNonObjectRoot},
	}
	for _, r := range rows {
		fmt.Fprintf(&b, "| %s | %d | %s |\n", r.label, r.n, pct(r.n, c.Tools))
	}

	b.WriteString("\nCounted over each server's latest snapshot, from the schema AS PUBLISHED. " +
		"An `outputSchema` of `{}` is not counted as coverage: it constrains nothing. " +
		"A non-object root is counted only where a root `type` is actually declared — " +
		"an absent type is ambiguous, not evidence.\n")

	if c.CoverageDisagreements > 0 {
		fmt.Fprintf(&b, "\n⚠️ **%d server(s) disagree** between the coverage recomputed here and the "+
			"percentage stored in their snapshot. The two are computed by different code; "+
			"a disagreement means one of them is wrong and the headline number above is not trustworthy "+
			"until it is resolved.\n", c.CoverageDisagreements)
	}
	return b.String()
}

// renderReachability writes the tier breakdown and the server/discover yield.
func renderReachability(s *Summary) string {
	var b strings.Builder
	t := s.Totals.Tiers

	b.WriteString("\n## Reachability\n\nWhat the latest run could actually survey, without OAuth or per-vendor auth flows.\n\n")
	b.WriteString("| Tier | Servers | Meaning |\n|---|---:|---|\n")
	meanings := map[string]string{
		tierOK:           "`tools/list` returned a catalog — the only tier that yields a snapshot",
		tierDiscoverOnly: "`tools/list` refused, `server/discover` answered — identity and versions, no tool surface",
		tierAuthRequired: "refused with 401/403 or an auth challenge",
		tierUnsupported:  "answered, but rejected the method or the protocol version",
		tierUnreachable:  "DNS/TLS/timeout/5xx — no answer at all",
	}
	for _, tier := range tiersInReportOrder {
		fmt.Fprintf(&b, "| `%s` | %d | %s |\n", tier, t.of(tier), meanings[tier])
	}
	if t.Unknown > 0 {
		fmt.Fprintf(&b, "| `unknown` | %d | no status recorded for this entry in the latest run |\n", t.Unknown)
	}

	// The yield is stated unconditionally, including when it is zero: a zero
	// yield is the finding that would justify credentialed fetch later, and
	// omitting it would silently turn "we tried and got nothing" into "we
	// never tried".
	fmt.Fprintf(&b, "\n`server/discover` (mandatory for servers under protocol revision 2026-07-28) was attempted "+
		"on **%d** servers that did not answer `tools/list`, and answered by **%d**",
		t.DiscoverAttempted, t.DiscoverAnswered)
	nonOK := t.DiscoverOnly + t.AuthRequired + t.Unsupported + t.Unreachable + t.Unknown
	switch {
	case t.DiscoverAttempted == 0 && nonOK == 0:
		b.WriteString(" — every server in the roster answered `tools/list`, so there was nothing to fall back on.\n")
	case t.DiscoverAttempted == 0:
		// The probe post-dates these status files. Saying "attempted on 0"
		// without this would read as "we tried and nothing needed it", which
		// is the opposite of the truth: nothing was tried yet.
		fmt.Fprintf(&b, " — but **%d server(s) did not answer `tools/list` in this run and were never probed**: "+
			"the latest stored run predates the `server/discover` fallback. This figure only becomes a finding "+
			"after the next daily run.\n", nonOK)
	case t.DiscoverAnswered == 0:
		b.WriteString(".\n\n**The discover yield is zero.** Every gated server refuses the stateless discovery " +
			"call as well, so it does not widen the surveyable corpus. Any further widening has to come from " +
			"the seed list or from credentialed fetch — a positioning call, not an engineering one.\n")
	default:
		fmt.Fprintf(&b, " (%s).\n", pct(t.DiscoverAnswered, t.DiscoverAttempted))
	}
	return b.String()
}

// renderVersions writes the protocol-version census.
func renderVersions(s *Summary) string {
	var b strings.Builder
	v := s.Totals.Versions

	b.WriteString("\n## Protocol-version census\n\n")
	if v.Servers == 0 {
		b.WriteString("**No version evidence yet.**\n")
		return b.String()
	}
	fmt.Fprintf(&b, "What revision servers actually run, over the %d servers that evidenced one", v.Servers)
	if v.Unknown > 0 {
		fmt.Fprintf(&b, " (%d evidenced none)", v.Unknown)
	}
	b.WriteString(".\n\n| Protocol revision | Servers | Share |\n|---|---:|---:|\n")
	for _, row := range v.Versions() {
		fmt.Fprintf(&b, "| `%s` | %d | %s |\n", row.Version, row.Servers, pct(row.Servers, v.Servers))
	}
	fmt.Fprintf(&b, "\n%d of %d were DECLARED via `server/discover` `supportedVersions`; "+
		"the rest are the version a session negotiated, which is a floor, not a ceiling — "+
		"a server may support a newer revision than the one this client settled on.\n",
		v.Declared, v.Servers)
	return b.String()
}

// severityCounts renders the severity axis of R-A. INFO is printed even at
// zero: a reader must be able to tell "no INFO findings" from "INFO not
// counted here", which the old single-class line could not express.
func severityCounts(m map[string]int) string {
	return fmt.Sprintf("%d BREAKING · %d WARNING · %d INFO",
		m[sevBreaking], m[sevWarning], m[sevInfo])
}

// kindSeverityCounts renders the kind x severity matrix as a flat list, in a
// fixed order so the line is diffable between runs. Only non-zero cells are
// printed — the full matrix is in data/summary.json.
func kindSeverityCounts(m map[string]int) string {
	var parts []string
	for _, k := range []string{"catalog", "input", "output", "wording", "value", "observed_failure"} {
		for _, sv := range []string{sevBreaking, sevWarning, sevInfo} {
			if n := m[k+"/"+sv]; n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s/%s", n, k, sv))
			}
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " · ")
}

// renderExclusions publishes every declared field-path exclusion with its
// reason. Ruling 2 (2026-09-17) requires it in the site's methodology note,
// and it belongs here for the same reason: an exclusion nobody can see is
// indistinguishable from a silent filter.
func renderExclusions(s *Summary) string {
	var b strings.Builder
	b.WriteString("### Excluded from classification\n\n")
	b.WriteString("Declared per server in `servers.yaml`, never inferred. Each row says why, and the reason is\n")
	b.WriteString("checkable against the server's own published schema.\n\n")
	b.WriteString("| Server | Subtree | Why |\n|---|---|---|\n")
	for _, e := range s.Totals.Exclusions {
		fmt.Fprintf(&b, "| %s | `%s` | %s |\n", e.Server, e.Path, e.Reason)
	}
	return b.String()
}

func pct(n, d int) string {
	if d == 0 {
		return "—"
	}
	return trimFloat(round2(100*float64(n)/float64(d))) + "%"
}

// round2 keeps two decimals without float drift in the rendered string.
func round2(f float64) float64 {
	return float64(int(f*100+0.5)) / 100
}

func trimFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// Severity spellings, as the classifier emits them (R-B is written in upper
// case and this dataset publishes it that way).
const (
	sevInfo     = "INFO"
	sevWarning  = "WARNING"
	sevBreaking = "BREAKING"
)

// rank orders severities so "the highest severity in this set" is a total
// order. An unknown or empty severity ranks below INFO — a row with no
// severity must never win a comparison and silently set an event's headline.
func rank(s string) int {
	switch s {
	case sevInfo:
		return 1
	case sevWarning:
		return 2
	case sevBreaking:
		return 3
	}
	return 0
}

// Nomination is one server the meta-tool heuristic flags for a human to look
// at: "possible meta-gated surface, unconfigured" (brief §2.1).
type Nomination struct {
	Server string   `json:"server"`
	Tools  []string `json:"tools"`
}

// Meta-gated sub-tiers (the fetcher's vocabulary, internal/fetch).
const (
	metaGatedExpanded   = "meta_gated_expanded"
	metaGatedPartial    = "meta_gated_partial"
	metaGatedUnexpanded = "meta_gated_unexpanded"
)

func metaTier(x *expandedBlock) string {
	switch {
	case x == nil:
		return metaGatedUnexpanded // configured, not yet snapshotted with the block
	case x.Completeness == "complete":
		return metaGatedExpanded
	case x.Completeness == "partial":
		return metaGatedPartial
	}
	return metaGatedUnexpanded
}

// discoveryServers reads which servers.yaml entries carry a `discovery:`
// block. Only the name is decoded; the block's schema belongs to the root
// module's config package.
func discoveryServers(root string) (map[string]bool, error) {
	b, err := os.ReadFile(filepath.Join(root, "servers.yaml"))
	if os.IsNotExist(err) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f struct {
		Servers []struct {
			Name      string         `yaml:"name"`
			Discovery map[string]any `yaml:"discovery"`
		} `yaml:"servers"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("servers.yaml: %w", err)
	}
	out := map[string]bool{}
	for _, s := range f.Servers {
		if s.Discovery != nil {
			out[s.Name] = true
		}
	}
	return out, nil
}

var (
	nomSearch   = regexp.MustCompile(`(?i)(search|find|discover|lookup)`)
	nomToolset  = regexp.MustCompile(`(?i)(toolset|group|categor|capabilit)`)
	nomAct      = regexp.MustCompile(`(?i)(list|enable|activate)`)
	nomDescribe = regexp.MustCompile(`(?i)(not exposed as top-level tools|additional tools|more tools|tool catalog)`)
)

// nominate applies the brief's §2.1 heuristic to a latest surface — a search
// tool over TOOLS, a toolset switch, a {name, arguments} dispatcher — plus the
// description phrases a name-only match misses (redpanda-docs'
// get_more_tools says so only in its description). It NOMINATES; it never
// reclassifies anything.
func nominate(root, server, key string) []string {
	b, err := os.ReadFile(filepath.Join(root, "snapshots", server, key+".json"))
	if err != nil {
		return nil
	}
	var f struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if json.Unmarshal(b, &f) != nil {
		return nil
	}
	var hits []string
	for _, t := range f.Tools {
		_, hasName := t.InputSchema.Properties["name"]
		_, hasTool := t.InputSchema.Properties["tool"]
		_, hasArgs := t.InputSchema.Properties["arguments"]
		switch {
		case nomSearch.MatchString(t.Name) && strings.Contains(strings.ToLower(t.Name), "tool"),
			nomToolset.MatchString(t.Name) && nomAct.MatchString(t.Name),
			(hasName || hasTool) && hasArgs && len(t.InputSchema.Properties) <= 4,
			nomDescribe.MatchString(t.Description):
			hits = append(hits, t.Name)
		}
	}
	sort.Strings(hits)
	return hits
}

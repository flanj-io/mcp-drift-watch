package classify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	// Classified changes over the full stored history, by class.
	ChangesByClass map[string]int `json:"changes_by_class"`
	TotalChanges   int            `json:"total_changes"`
}

// reportable reports whether this server belongs in REPORT.md's main table: it
// is reachable AND has at least one observation day. A server with zero
// observations contributes nothing to a drift-frequency number, so listing it
// would only dilute the table.
func (r ServerSummary) reportable() bool {
	return r.Status == statusReachable && r.DaysObserved >= 1
}

// Summary is data/summary.json: the whole dataset, derived deterministically
// from snapshots/ + data/status/ + data/changes.jsonl + servers.yaml.
type Summary struct {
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
	ChangesByClass  map[string]int `json:"changes_by_class"`
	TotalChanges    int            `json:"total_changes"`
	// Reported covers only the servers in REPORT.md's main table — the subset
	// any drift rate may honestly be computed over.
	Reported ReportedTotals `json:"reported"`
	// Candidates counts the whole seed roster by its last UNAUTHENTICATED
	// probe verdict. This is what the report footer states.
	Candidates CandidateTotals `json:"candidates"`
}

type ReportedTotals struct {
	Servers         int `json:"servers"`
	ComparisonPairs int `json:"comparison_pairs"`
	ComparisonDays  int `json:"comparison_days"`
	// PairsWithChanges is how many of those pairs carried at least one
	// classified change.
	PairsWithChanges int            `json:"pairs_with_changes"`
	Changes          int            `json:"changes"`
	ChangesByClass   map[string]int `json:"changes_by_class"`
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

func buildSummary(root string) (*Summary, error) {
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

	// Roster: union of the latest status run and the snapshot directories.
	rows := map[string]*ServerSummary{}
	rowFor := func(name string) *ServerSummary {
		if r, ok := rows[name]; ok {
			return r
		}
		r := &ServerSummary{Server: name, ChangesByClass: map[string]int{}}
		rows[name] = r
		return r
	}
	for _, st := range statuses {
		r := rowFor(st.Server)
		r.URL, r.StatusDetail, r.Authed = st.URL, st.Detail, st.Authed
		r.Status = normalizeStatus(st.Status)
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
		r.FirstDate, r.LastDate = dateOf(keys[0]), dateOf(keys[len(keys)-1])
		if r.LastDate > asOf {
			asOf = r.LastDate
		}
		_, meta, err := loadContract(root, e.Name(), r.LastDate)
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
	}

	for _, l := range changes {
		r := rowFor(l.Server)
		r.ChangesByClass[l.Class]++
		r.TotalChanges++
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
		AsOfDate:          asOf,
		FirstDate:         first,
		ClassifierModule:  collectorModule,
		ClassifierVersion: classifierVersion(),
	}
	tot := Totals{ChangesByClass: map[string]int{}, CalendarDays: len(allDates)}
	tot.Reported.ChangesByClass = map[string]int{}
	reported := map[string]bool{}
	for _, n := range names {
		r := rows[n]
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
		for c, n := range r.ChangesByClass {
			tot.ChangesByClass[c] += n
		}
		tot.TotalChanges += r.TotalChanges

		if r.reportable() {
			reported[r.Server] = true
			tot.Reported.Servers++
			tot.Reported.ComparisonPairs += r.ComparisonPairs
			tot.Reported.ComparisonDays += r.ComparisonDays
			tot.Reported.Changes += r.TotalChanges
			for c, n := range r.ChangesByClass {
				tot.Reported.ChangesByClass[c] += n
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

	// How many reported comparison pairs actually carried a change.
	pairs := map[string]bool{}
	for _, l := range changes {
		if reported[l.Server] {
			pairs[l.Server+"|"+l.PrevDate+"|"+l.Date] = true
		}
	}
	tot.Reported.PairsWithChanges = len(pairs)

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
	return os.WriteFile(filepath.Join(root, "data", "summary.json"), append(b, '\n'), 0o644)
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
		s.Totals.Servers, s.Totals.SnapshotDays, s.Totals.TotalChanges,
		classCounts(s.Totals.ChangesByClass))

	if rep.Servers == 0 {
		b.WriteString("**No server currently qualifies for the table** " +
			"(none is both reachable and observed at least once).\n")
	} else {
		b.WriteString("| Server | Observation days | Server-days compared | BREAKING | NON_BREAKING | DESCRIPTION | outputSchema coverage | listChanged |\n")
		b.WriteString("|---|---:|---:|---:|---:|---:|---:|---|\n")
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
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %s | %s |\n",
				r.Server, r.DaysObserved, r.ComparisonPairs,
				r.ChangesByClass["BREAKING"], r.ChangesByClass["NON_BREAKING"], r.ChangesByClass["DESCRIPTION"],
				cov, lc)
		}
	}

	b.WriteString("\n")
	if rep.ComparisonPairs == 0 {
		b.WriteString("**No drift rate computable yet** — the reported servers have 0 server-days compared " +
			"between them, so there is no denominator. Zeros above mean \"no history\", not \"no drift\".\n")
	} else {
		fmt.Fprintf(&b, "Drift rate over the reported set: **%d classified changes across %d server-days compared** "+
			"(%s per server-day) · %d of %d server-days carried at least one change (%s) · %s.\n",
			rep.Changes, rep.ComparisonPairs, trimFloat(round2(float64(rep.Changes)/float64(rep.ComparisonPairs))),
			rep.PairsWithChanges, rep.ComparisonPairs,
			pct(rep.PairsWithChanges, rep.ComparisonPairs), classCounts(rep.ChangesByClass))
	}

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

func classCounts(m map[string]int) string {
	return fmt.Sprintf("%d BREAKING · %d NON_BREAKING · %d DESCRIPTION",
		m["BREAKING"], m["NON_BREAKING"], m["DESCRIPTION"])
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

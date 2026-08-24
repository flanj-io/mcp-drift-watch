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
)

// collectorModule is the module whose contract + diff packages do the
// classifying; its pinned pseudo-version is recorded in every report.
const collectorModule = "github.com/vinifera-io/collector"

// ServerSummary is one row of data/summary.json (and of REPORT.md).
type ServerSummary struct {
	Server string `json:"server"`
	URL    string `json:"url,omitempty"`
	// Status is the latest observed reachability (ok | auth-required |
	// unreachable) from data/status/<latest>.json — honest, per run, never
	// assumed. StatusDetail carries the short error for non-ok servers.
	Status       string `json:"status"`
	StatusDetail string `json:"status_detail,omitempty"`
	Authed       bool   `json:"authed"`
	DaysObserved int    `json:"days_observed"`
	FirstDate    string `json:"first_date,omitempty"`
	LastDate     string `json:"last_date,omitempty"`
	// Latest-snapshot facts (absent when the server has no snapshot yet).
	ProtocolVersion         string   `json:"protocol_version,omitempty"`
	ToolCount               *int     `json:"tool_count,omitempty"`
	OutputSchemaCoveragePct *float64 `json:"output_schema_coverage_pct,omitempty"`
	ListChangedDeclared     *bool    `json:"list_changed_declared,omitempty"`
	// Classified changes over the full stored history, by class.
	ChangesByClass map[string]int `json:"changes_by_class"`
	TotalChanges   int            `json:"total_changes"`
}

// Summary is data/summary.json: the whole dataset, derived deterministically
// from snapshots/ + data/status/ + data/changes.jsonl.
type Summary struct {
	// AsOfDate is the latest date observed anywhere in the dataset.
	AsOfDate          string          `json:"as_of_date"`
	ClassifierModule  string          `json:"classifier_module"`
	ClassifierVersion string          `json:"classifier_version"`
	Servers           []ServerSummary `json:"servers"`
	Totals            Totals          `json:"totals"`
}

type Totals struct {
	Servers        int            `json:"servers"`
	OK             int            `json:"ok"`
	AuthRequired   int            `json:"auth_required"`
	Unreachable    int            `json:"unreachable"`
	SnapshotDays   int            `json:"snapshot_days"` // sum of days observed across servers
	ClassifiedDays int            `json:"classified_pairs"`
	ChangesByClass map[string]int `json:"changes_by_class"`
	TotalChanges   int            `json:"total_changes"`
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
		if !e.IsDir() && dateFile.MatchString(e.Name()) {
			if d := e.Name()[:len(e.Name())-len(".json")]; d > date {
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

func buildSummary(root string) (*Summary, error) {
	statusDate, statuses, err := latestStatus(root)
	if err != nil {
		return nil, err
	}
	changes, err := readChanges(root)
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
		r.URL, r.Status, r.StatusDetail, r.Authed = st.URL, st.Status, st.Detail, st.Authed
	}

	asOf := statusDate
	snapDirs, err := os.ReadDir(filepath.Join(root, "snapshots"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range snapDirs {
		if !e.IsDir() {
			continue
		}
		dates, err := snapshotDates(root, e.Name())
		if err != nil {
			return nil, err
		}
		if len(dates) == 0 {
			continue
		}
		r := rowFor(e.Name())
		r.DaysObserved = len(dates)
		r.FirstDate, r.LastDate = dates[0], dates[len(dates)-1]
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
			r.Status = "unknown" // snapshots exist but no status file covers it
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

	names := make([]string, 0, len(rows))
	for n := range rows {
		names = append(names, n)
	}
	sort.Strings(names)

	sum := &Summary{
		AsOfDate:          asOf,
		ClassifierModule:  collectorModule,
		ClassifierVersion: classifierVersion(),
	}
	tot := Totals{ChangesByClass: map[string]int{}}
	for _, n := range names {
		r := rows[n]
		sum.Servers = append(sum.Servers, *r)
		tot.Servers++
		switch r.Status {
		case "ok":
			tot.OK++
		case "auth-required":
			tot.AuthRequired++
		case "unreachable":
			tot.Unreachable++
		}
		tot.SnapshotDays += r.DaysObserved
		if r.DaysObserved > 1 {
			tot.ClassifiedDays += r.DaysObserved - 1
		}
		for c, n := range r.ChangesByClass {
			tot.ChangesByClass[c] += n
		}
		tot.TotalChanges += r.TotalChanges
	}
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
	var b strings.Builder
	fmt.Fprintf(&b, `# MCP contract drift — daily report

**Private until launch. Internal doc.** Generated by %s over the stored
snapshots — do not edit by hand; a re-run regenerates it. Publishing this
dataset is a manual, deliberate act at launch; nothing here publishes anything.

As of **%s** · classifier %s@%s · %d servers watched (%d ok · %d auth-required · %d unreachable) · %d snapshot-days stored · %d snapshot pairs classified · **%d classified changes** (%s)

Changes require at least 2 snapshot days for a server; a server below that
line has no classifiable pair yet, and its zeros mean "no history", not "no
drift". Non-ok statuses are the honest per-run reachability — an endpoint
moving, opening up, or breaking is drift signal too.

| Server | Status (latest) | Days observed | BREAKING | NON_BREAKING | DESCRIPTION | outputSchema coverage | listChanged |
|---|---|---:|---:|---:|---:|---:|---|
`,
		"`driftwatch classify`", s.AsOfDate, "`"+s.ClassifierModule+"`", s.ClassifierVersion,
		s.Totals.Servers, s.Totals.OK, s.Totals.AuthRequired, s.Totals.Unreachable,
		s.Totals.SnapshotDays, s.Totals.ClassifiedDays, s.Totals.TotalChanges,
		classCounts(s.Totals.ChangesByClass))

	for _, r := range s.Servers {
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
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %s | %s |\n",
			r.Server, r.Status, r.DaysObserved,
			r.ChangesByClass["BREAKING"], r.ChangesByClass["NON_BREAKING"], r.ChangesByClass["DESCRIPTION"],
			cov, lc)
	}

	var nonOK []ServerSummary
	for _, r := range s.Servers {
		if r.Status != "ok" && r.StatusDetail != "" {
			nonOK = append(nonOK, r)
		}
	}
	if len(nonOK) > 0 {
		b.WriteString("\n## Non-ok servers, latest run detail\n\n")
		for _, r := range nonOK {
			fmt.Fprintf(&b, "- **%s** (`%s`): %s — %s\n", r.Server, r.URL, r.Status, r.StatusDetail)
		}
	}

	b.WriteString("\nPer-change evidence: `data/changes.jsonl` (one line per classified change:" +
		" date, prev_date, server, class, rule, tool, field_path, before/after fragments)." +
		" Machine-readable rollup: `data/summary.json`.\n")

	return os.WriteFile(filepath.Join(root, "REPORT.md"), []byte(b.String()), 0o644)
}

func classCounts(m map[string]int) string {
	return fmt.Sprintf("%d BREAKING · %d NON_BREAKING · %d DESCRIPTION",
		m["BREAKING"], m["NON_BREAKING"], m["DESCRIPTION"])
}

func trimFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

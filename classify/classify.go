// Package classify runs the retroactive definition-diff classification over
// the stored snapshots (v0.5 spec §4 Step F).
//
// It imports the collector's transport-neutral contract + diff packages — the
// SINGLE implementation of the classifier (spec §5 "Classifier placement").
// Nothing in this module re-implements, copies, or approximates any
// classification rule; every judgment call is contract.FromToolsList +
// diff.Classify.
//
// Per run it walks snapshots/<server>/ in observation order, classifies every
// consecutive pair — the latest against the one before it, whatever the cadence
// — and REWRITES data/changes.jsonl, REPORT.md and data/summary.json from what
// it derived. Everything is derived deterministically from the files on disk,
// so the run is idempotent by construction and every published line is
// reproducible from snapshots/ by construction too.
package classify

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/flanj-io/collector/contract"
	"github.com/flanj-io/collector/contract/diff"
)

// Line is one classified change in data/changes.jsonl. The schema is stable —
// consumers (the launch dataset) parse these fields:
//
//	date        the date of the snapshot that introduced the change
//	prev_date   the date of the previous snapshot it was classified against
//	            (not always date-1: unreachable days leave gaps)
//	observed_at      present ONLY when a day holds more than one observation,
//	prev_observed_at carrying the full snapshot key so the two are told apart.
//	                 Absent at daily cadence, which keeps every existing line
//	                 byte-identical to the schema published before.
//	server      servers.yaml name == snapshots/<server>/
//	class       BREAKING | NON_BREAKING | DESCRIPTION (diff.Class)
//	rule        the classifier's stable rule id (diff.Rule*)
//	tool        the operation id (MCP: the tool name; renames: the OLD name)
//	field_path  dotted path into the schema ("input.currency", "output.amount");
//	            empty for operation-level rules
//	before/after the classifier's schema FRAGMENTS, never whole schemas
type Line struct {
	Date           string `json:"date"`
	PrevDate       string `json:"prev_date"`
	ObservedAt     string `json:"observed_at,omitempty"`
	PrevObservedAt string `json:"prev_observed_at,omitempty"`
	Server         string `json:"server"`
	Class          string `json:"class"`
	Rule           string `json:"rule"`
	Tool           string `json:"tool"`
	FieldPath      string `json:"field_path,omitempty"`
	Before         any    `json:"before,omitempty"`
	After          any    `json:"after,omitempty"`
}

// snapFile is the subset of the snapshot format the classifier and report
// need. Tools are NOT decoded here — the raw file bytes go through the
// collector's contract.ParseToolsList (the snapshot object is the "wrapped"
// {"tools": [...]} shape), so parsing lives in one place too.
type snapFile struct {
	Server                  string  `json:"server"`
	URL                     string  `json:"url"`
	Date                    string  `json:"date"`
	ProtocolVersion         string  `json:"protocolVersion"`
	ListChangedDeclared     bool    `json:"listChangedDeclared"`
	ToolCount               int     `json:"toolCount"`
	OutputSchemaCoveragePct float64 `json:"outputSchemaCoveragePct"`
}

// snapFileRe matches a snapshot key: a date, optionally followed by a
// time-of-day when that day holds more than one observation.
var snapFileRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(T\d{6}Z)?\.json$`)

// snapshotKeys lists the snapshot keys stored for one server in OBSERVATION
// order. Plain lexicographic sort is that order: "2026-08-28" sorts before
// "2026-08-28T164100Z", and both before "2026-08-29".
func snapshotKeys(root, server string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "snapshots", server))
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range entries {
		if !e.IsDir() && snapFileRe.MatchString(e.Name()) {
			keys = append(keys, e.Name()[:len(e.Name())-len(".json")])
		}
	}
	sort.Strings(keys)
	return keys, nil
}

// dateOf strips the optional time-of-day from a snapshot key.
func dateOf(key string) string {
	if i := strings.IndexByte(key, 'T'); i > 0 {
		return key[:i]
	}
	return key
}

// distinctDates counts calendar days covered by a set of observation keys.
// Days observed must stay a count of DAYS even when a day holds several
// observations — it is what "server-days" on the public page means.
func distinctDates(keys []string) int {
	seen := map[string]bool{}
	for _, k := range keys {
		seen[dateOf(k)] = true
	}
	return len(seen)
}

// loadContract reads one snapshot file and normalizes it into a Contract via
// the collector's loader (contract.ParseToolsList → contract.FromToolsList).
func loadContract(root, server, key string) (*contract.Contract, *snapFile, error) {
	rel := filepath.Join("snapshots", server, key+".json")
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return nil, nil, err
	}
	var meta snapFile
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", rel, err)
	}
	tools, err := contract.ParseToolsList(b)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", rel, err)
	}
	c, err := contract.FromToolsList(tools, server, key, "snapshot "+filepath.ToSlash(rel))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", rel, err)
	}
	return c, &meta, nil
}

// classifyServer classifies every consecutive observation pair of one server —
// each snapshot against the one immediately before it, regardless of how many
// fall on the same day.
func classifyServer(root, server string, keys []string) ([]Line, error) {
	var out []Line
	if len(keys) < 2 {
		return nil, nil
	}
	prev, _, err := loadContract(root, server, keys[0])
	if err != nil {
		return nil, err
	}
	for i := 1; i < len(keys); i++ {
		cur, _, err := loadContract(root, server, keys[i])
		if err != nil {
			return nil, err
		}
		curDate, prevDate := dateOf(keys[i]), dateOf(keys[i-1])
		// The full keys are carried only when they add information — i.e. when
		// a day holds more than one observation on either side of the pair.
		var obs, prevObs string
		if curDate != keys[i] || prevDate != keys[i-1] {
			obs, prevObs = keys[i], keys[i-1]
		}
		for _, ch := range diff.Classify(prev, cur) {
			out = append(out, Line{
				Date:           curDate,
				PrevDate:       prevDate,
				ObservedAt:     obs,
				PrevObservedAt: prevObs,
				Server:         server,
				Class:          string(ch.Class),
				Rule:           ch.Rule,
				Tool:           ch.OperationID,
				FieldPath:      ch.FieldPath,
				Before:         ch.Before,
				After:          ch.After,
			})
		}
		prev = cur
	}
	return out, nil
}

// Result summarizes one classification run.
type Result struct {
	LinesTotal   int // classified changes over the full history
	LinesAdded   int // lines this run derived that were not in the file before
	LinesRemoved int // lines the file held that are no longer derivable
	Summary      *Summary
}

// Run executes the full classification pass over <root> and regenerates the
// derived artifacts. See the package comment for the exact pipeline.
func Run(root string) (*Result, error) {
	serverDirs, err := os.ReadDir(filepath.Join(root, "snapshots"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var servers []string
	for _, e := range serverDirs {
		if e.IsDir() {
			servers = append(servers, e.Name())
		}
	}
	sort.Strings(servers)

	var lines []Line
	for _, s := range servers {
		keys, err := snapshotKeys(root, s)
		if err != nil {
			return nil, err
		}
		ls, err := classifyServer(root, s, keys)
		if err != nil {
			return nil, err
		}
		lines = append(lines, ls...)
	}
	// Chronological file order: by date, then server; within one (date, server)
	// pair the classifier's own deterministic order is preserved.
	sort.SliceStable(lines, func(i, j int) bool {
		if lines[i].Date != lines[j].Date {
			return lines[i].Date < lines[j].Date
		}
		return lines[i].Server < lines[j].Server
	})

	added, removed, err := writeChanges(root, lines)
	if err != nil {
		return nil, err
	}
	sum, err := buildSummary(root)
	if err != nil {
		return nil, err
	}
	if err := writeSummary(root, sum); err != nil {
		return nil, err
	}
	if err := writeReport(root, sum); err != nil {
		return nil, err
	}
	return &Result{LinesTotal: len(lines), LinesAdded: added, LinesRemoved: removed, Summary: sum}, nil
}

// writeChanges REWRITES data/changes.jsonl from the lines just derived, and
// reports how many appeared and how many disappeared relative to the previous
// contents.
//
// The file is derived, not accumulated. Run re-classifies every consecutive
// snapshot pair on disk, so what it computes IS the complete record; writing it
// makes "every published line is reproducible from snapshots/" true by
// construction instead of by hope.
//
// It used to append with exact-line dedup, which cannot express a retraction:
// a line outlived the snapshot it came from. On 2026-08-28 a same-day re-fetch
// replaced neon's snapshot after 323 changes had already been classified
// against it, so those lines stayed in the record with no evidence behind them
// while the next day's pair recorded the same migration again — inflating
// breaking findings from 173 to 322. Snapshots are no longer overwritten, so
// that particular loss cannot recur; rewriting the file is the second half of
// the guarantee, and it is what lets a correction land at all.
func writeChanges(root string, lines []Line) (added, removed int, err error) {
	dir := filepath.Join(root, "data")
	if mkerr := os.MkdirAll(dir, 0o755); mkerr != nil {
		return 0, 0, mkerr
	}
	path := filepath.Join(dir, "changes.jsonl")

	before := map[string]bool{}
	if existing, rerr := os.ReadFile(path); rerr == nil {
		sc := bufio.NewScanner(bytes.NewReader(existing))
		sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
		for sc.Scan() {
			if len(sc.Bytes()) > 0 {
				before[sc.Text()] = true
			}
		}
		if serr := sc.Err(); serr != nil {
			return 0, 0, fmt.Errorf("read %s: %w", path, serr)
		}
	} else if !os.IsNotExist(rerr) {
		return 0, 0, rerr
	}

	var buf bytes.Buffer
	now := map[string]bool{}
	for _, l := range lines {
		b, merr := json.Marshal(l)
		if merr != nil {
			return 0, 0, merr
		}
		if now[string(b)] {
			continue // the same change derived twice is one record
		}
		now[string(b)] = true
		buf.Write(append(b, '\n'))
		if !before[string(b)] {
			added++
		}
	}
	for line := range before {
		if !now[line] {
			removed++
		}
	}
	if werr := os.WriteFile(path, buf.Bytes(), 0o644); werr != nil {
		return 0, 0, werr
	}
	return added, removed, nil
}

// readChanges reads data/changes.jsonl back (for the summary counters).
func readChanges(root string) ([]Line, error) {
	b, err := os.ReadFile(filepath.Join(root, "data", "changes.jsonl"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Line
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var l Line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return nil, fmt.Errorf("changes.jsonl: %w", err)
		}
		out = append(out, l)
	}
	return out, sc.Err()
}

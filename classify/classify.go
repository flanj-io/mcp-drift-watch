// Package classify runs the retroactive definition-diff classification over
// the stored snapshots (v0.5 spec §4 Step F).
//
// It imports the collector's transport-neutral contract + diff packages — the
// SINGLE implementation of the classifier (spec §5 "Classifier placement").
// Nothing in this module re-implements, copies, or approximates any
// classification rule; every judgment call is contract.FromToolsList +
// diff.Classify.
//
// Per run it walks snapshots/<server>/<date>.json in date order, classifies
// every consecutive pair, appends one JSONL line per change to
// data/changes.jsonl (append-only with exact-line dedup, so a re-run within a
// day adds nothing), then regenerates REPORT.md and data/summary.json from
// the full stored history. Everything is derived deterministically from the
// files on disk — the run is idempotent by construction.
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

	"github.com/vinifera-io/collector/contract"
	"github.com/vinifera-io/collector/contract/diff"
)

// Line is one classified change in data/changes.jsonl. The schema is stable —
// consumers (the launch dataset) parse these fields:
//
//	date        the date of the snapshot that introduced the change
//	prev_date   the date of the previous snapshot it was classified against
//	            (not always date-1: unreachable days leave gaps)
//	server      servers.yaml name == snapshots/<server>/
//	class       BREAKING | NON_BREAKING | DESCRIPTION (diff.Class)
//	rule        the classifier's stable rule id (diff.Rule*)
//	tool        the operation id (MCP: the tool name; renames: the OLD name)
//	field_path  dotted path into the schema ("input.currency", "output.amount");
//	            empty for operation-level rules
//	before/after the classifier's schema FRAGMENTS, never whole schemas
type Line struct {
	Date      string `json:"date"`
	PrevDate  string `json:"prev_date"`
	Server    string `json:"server"`
	Class     string `json:"class"`
	Rule      string `json:"rule"`
	Tool      string `json:"tool"`
	FieldPath string `json:"field_path,omitempty"`
	Before    any    `json:"before,omitempty"`
	After     any    `json:"after,omitempty"`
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

var dateFile = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\.json$`)

// snapshotDates lists the snapshot dates stored for one server, ascending.
func snapshotDates(root, server string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "snapshots", server))
	if err != nil {
		return nil, err
	}
	var dates []string
	for _, e := range entries {
		if !e.IsDir() && dateFile.MatchString(e.Name()) {
			dates = append(dates, e.Name()[:len(e.Name())-len(".json")])
		}
	}
	sort.Strings(dates)
	return dates, nil
}

// loadContract reads one snapshot file and normalizes it into a Contract via
// the collector's loader (contract.ParseToolsList → contract.FromToolsList).
func loadContract(root, server, date string) (*contract.Contract, *snapFile, error) {
	rel := filepath.Join("snapshots", server, date+".json")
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
	c, err := contract.FromToolsList(tools, server, date, "snapshot "+filepath.ToSlash(rel))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", rel, err)
	}
	return c, &meta, nil
}

// classifyServer classifies every consecutive snapshot pair of one server.
func classifyServer(root, server string, dates []string) ([]Line, error) {
	var out []Line
	if len(dates) < 2 {
		return nil, nil
	}
	prev, _, err := loadContract(root, server, dates[0])
	if err != nil {
		return nil, err
	}
	for i := 1; i < len(dates); i++ {
		cur, _, err := loadContract(root, server, dates[i])
		if err != nil {
			return nil, err
		}
		for _, ch := range diff.Classify(prev, cur) {
			out = append(out, Line{
				Date:      dates[i],
				PrevDate:  dates[i-1],
				Server:    server,
				Class:     string(ch.Class),
				Rule:      ch.Rule,
				Tool:      ch.OperationID,
				FieldPath: ch.FieldPath,
				Before:    ch.Before,
				After:     ch.After,
			})
		}
		prev = cur
	}
	return out, nil
}

// Result summarizes one classification run.
type Result struct {
	LinesTotal int // classified changes over the full history
	LinesAdded int // lines newly appended this run (0 on a same-day re-run)
	Summary    *Summary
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
		dates, err := snapshotDates(root, s)
		if err != nil {
			return nil, err
		}
		ls, err := classifyServer(root, s, dates)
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

	added, err := appendChanges(root, lines)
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
	return &Result{LinesTotal: len(lines), LinesAdded: added, Summary: sum}, nil
}

// appendChanges appends the lines not already present in data/changes.jsonl
// (exact-line dedup — marshaling is deterministic, so a re-classified change
// re-serializes byte-identically and is skipped). The file is append-only:
// existing lines are never rewritten or reordered.
func appendChanges(root string, lines []Line) (added int, err error) {
	dir := filepath.Join(root, "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	path := filepath.Join(dir, "changes.jsonl")

	seen := map[string]bool{}
	if existing, err := os.ReadFile(path); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(existing))
		sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
		for sc.Scan() {
			if len(sc.Bytes()) > 0 {
				seen[sc.Text()] = true
			}
		}
		if err := sc.Err(); err != nil {
			return 0, fmt.Errorf("read %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return 0, err
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	for _, l := range lines {
		b, merr := json.Marshal(l)
		if merr != nil {
			return added, merr
		}
		if seen[string(b)] {
			continue
		}
		if _, werr := f.Write(append(b, '\n')); werr != nil {
			return added, werr
		}
		seen[string(b)] = true
		added++
	}
	return added, nil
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

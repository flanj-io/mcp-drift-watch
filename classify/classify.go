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
//	kind        wording | input | output | catalog (diff.Kind) — WHAT moved
//	severity    INFO | WARNING | BREAKING (diff.Severity) — HOW MUCH it matters
//
//	            The two REPLACE the single `class` field (ruling R-A, Idan
//	            2026-09-17), which mixed them: "DESCRIPTION" named a kind
//	            while "BREAKING" named a severity. A kind never implies a
//	            severity. Consumers that read `class` must move; the field is
//	            gone rather than kept as a derived alias, because any mapping
//	            back onto it would have to pick one axis and drop the other,
//	            which is the bug R-A was issued to end.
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
	Kind           string `json:"kind"`
	Severity       string `json:"severity"`
	Rule           string `json:"rule"`
	Tool           string `json:"tool"`
	FieldPath      string `json:"field_path,omitempty"`
	Before         any    `json:"before,omitempty"`
	After          any    `json:"after,omitempty"`
	// Detail is the classifier's one sentence where the rule id alone does
	// not say it: "renamed <old> → <new>" on a rename, the consequence on an
	// optional input removal.
	Detail string `json:"detail,omitempty"`
	// RestoredSameDay marks a REMOVAL whose subject came back later on the
	// same snapshot day (Idan, 2026-09-17). The restore itself is never
	// recorded; this flag is how the record says the removal did not last.
	// Its severity is capped at WARNING: by the day's end the contract is
	// unchanged, but for part of the day callers saw it gone — the flap is
	// real. The cap only lowers: an INFO removal stays INFO.
	RestoredSameDay bool `json:"restored_same_day,omitempty"`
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
	// Expanded is the catalog resolved behind discovery meta-tools; nil for
	// every ordinary server.
	Expanded *expandedBlock `json:"expanded"`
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

// expandedBlock is the part of a snapshot's `expanded` block the classifier
// reads (mcp-drift-watch internal/expand.Result).
type expandedBlock struct {
	Strategy        string            `json:"strategy"`
	Completeness    string            `json:"completeness"`
	Reason          string            `json:"reason"`
	MetaTools       []string          `json:"meta_tools"`
	Tools           []json.RawMessage `json:"tools"`
	ConfirmedAbsent []string          `json:"confirmed_absent"`
}

// complete reports whether a snapshot's catalog is known in full: a plain
// tools/list answer is, and an expansion is only when it says so. A partial
// or unexpanded catalog never supports a removal (brief §2.4).
func (m *snapFile) complete() bool {
	return m.Expanded == nil || m.Expanded.Completeness == "complete"
}

// effectiveTools is the catalog a snapshot stands for: the surface as served,
// plus the expanded domain catalog when there is one (an expanded definition
// wins over a surface one of the same name). For every ordinary server this
// is exactly the surface, byte for byte, so its classification cannot move.
func effectiveTools(b []byte, meta *snapFile) ([]byte, error) {
	if meta.Expanded == nil || len(meta.Expanded.Tools) == 0 {
		return b, nil
	}
	var surface struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(b, &surface); err != nil {
		return nil, err
	}
	byName := map[string]json.RawMessage{}
	var order []string
	put := func(raw json.RawMessage) {
		var n struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &n) != nil || n.Name == "" {
			return
		}
		if _, ok := byName[n.Name]; !ok {
			order = append(order, n.Name)
		}
		byName[n.Name] = raw
	}
	for _, t := range surface.Tools {
		put(t)
	}
	for _, t := range meta.Expanded.Tools {
		put(t)
	}
	sort.Strings(order)
	out := make([]json.RawMessage, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return json.Marshal(map[string]any{"tools": out})
}

// loadContract reads one snapshot file and normalizes it into a Contract via
// the collector's loader (contract.ParseToolsList → contract.FromToolsList).
// For a meta-gated server the contract is the EFFECTIVE catalog (surface ∪
// expanded) — see effectiveTools.
func loadContract(root, server, key string) (*contract.Contract, *snapFile, error) {
	rel := filepath.Join("snapshots", server, key+".json")
	raw, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return nil, nil, err
	}
	var meta snapFile
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", rel, err)
	}
	b, err := effectiveTools(raw, &meta)
	if err != nil {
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
func classifyServer(root, server string, keys []string, excl exclusions) ([]Line, error) {
	var out []Line
	if len(keys) < 2 {
		return nil, nil
	}
	prev, prevMeta, err := loadContract(root, server, keys[0])
	if err != nil {
		return nil, err
	}
	for i := 1; i < len(keys); i++ {
		cur, curMeta, err := loadContract(root, server, keys[i])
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
		// Exclusions first, counted over the raw diff (additive included), so
		// an excluded subtree can neither be reported nor take part in a
		// same-day restore.
		var all []diff.Change
		// A catalog that moved behind meta-tools is ONE event, never one
		// removal per tool no longer listed (R-B). The move is known only
		// here — the diff sees two tool lists, not how they were obtained —
		// so it is emitted here, graded by the collector's own table.
		if prevMeta.Expanded == nil && curMeta.Expanded != nil {
			all = append(all, diff.Change{
				Rule:   diff.RuleCatalogMovedBehindMetaTools,
				Before: map[string]any{"tools_listed": prevMeta.ToolCount},
				After: map[string]any{"meta_tools": curMeta.Expanded.MetaTools,
					"strategy": curMeta.Expanded.Strategy, "completeness": curMeta.Expanded.Completeness},
			})
			k, sv, rep, _ := diff.Grade(diff.RuleCatalogMovedBehindMetaTools)
			all[0].Kind, all[0].Severity, all[0].Reported = k, sv, rep
		}
		// Removals are reported only between two COMPLETE catalogs, or when an
		// exact-name lookup confirmed the tool is gone (brief §2.4). Search is
		// ranked and truncated: a tool missing from a page is not a removed
		// tool, and an unexpanded meta-gated surface lists no domain tools at
		// all.
		bothComplete := prevMeta.complete() && curMeta.complete()
		confirmed := map[string]bool{}
		if curMeta.Expanded != nil {
			for _, n := range curMeta.Expanded.ConfirmedAbsent {
				confirmed[n] = true
			}
		}
		for _, ch := range diff.Classify(prev, cur) {
			if ch.Rule == diff.RuleOperationRemoved && !bothComplete && !confirmed[ch.OperationID] {
				continue
			}
			if !excl.drop(server, ch.FieldPath, ch.Reported) {
				all = append(all, ch)
			}
		}
		// A same-day restore is decided on the RAW diff, before Reportable:
		// the change that brings a field back is usually additive (a tool or
		// an optional property added), which Reportable would drop before we
		// could see it.
		restoring := map[int]bool{}
		for j, ch := range all {
			if i := findRestorable(out, server, curDate, ch); i >= 0 {
				out[i].RestoredSameDay = true
				if rank(out[i].Severity) > rank(sevWarning) {
					out[i].Severity = sevWarning
				}
				restoring[j] = true
			}
		}
		var kept []diff.Change
		for j, ch := range all {
			if !restoring[j] {
				kept = append(kept, ch)
			}
		}
		for _, ch := range diff.Reportable(kept) {
			// R-B's additive cells are dropped by Reportable, not filtered
			// here: a new tool, a new optional param, a widened input and a
			// newly declared output schema are real changes but not findings,
			// and they must never reach a published count. They were 1,507 of
			// the 1,934 rows this file used to carry.
			if ch.Kind == diff.KindWording && diff.TrivialWordingChange(str(ch.Before), str(ch.After)) {
				// R-B: a diff that is whitespace-, case- or punctuation-only
				// is not a wording change. One published finding's entire
				// content was an em dash becoming a hyphen.
				continue
			}
			out = append(out, Line{
				Date:           curDate,
				PrevDate:       prevDate,
				ObservedAt:     obs,
				PrevObservedAt: prevObs,
				Server:         server,
				Kind:           string(ch.Kind),
				Severity:       string(ch.Severity),
				Rule:           ch.Rule,
				Tool:           ch.OperationID,
				FieldPath:      ch.FieldPath,
				Before:         ch.Before,
				After:          ch.After,
				Detail:         ch.Detail,
			})
		}
		prev, prevMeta = cur, curMeta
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

	excl, err := loadExclusions(root)
	if err != nil {
		return nil, err
	}

	var lines []Line
	for _, s := range servers {
		keys, err := snapshotKeys(root, s)
		if err != nil {
			return nil, err
		}
		ls, err := classifyServer(root, s, keys, excl)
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

	// R-B's wording cap is applied LAST, because it is the only rule that
	// spans comparisons: "at most ONE wording finding per tool per day". A day
	// can hold several observations of one server (an unreachable re-fetch, a
	// same-day retry), so two edits to one description can arrive as two
	// separate comparison pairs on the same date. The cap must therefore run
	// over the whole day's lines in chronological order, which is exactly what
	// the sort above just produced — the FIRST wording finding for a
	// (server, date, tool) is kept and any later one that day is dropped.
	lines = capWordingPerToolPerDay(lines)

	added, removed, err := writeChanges(root, lines)
	if err != nil {
		return nil, err
	}
	sum, err := buildSummary(root, excl)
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

// capWordingPerToolPerDay enforces R-B's "at most ONE wording finding per tool
// per day". Input must already be in chronological order; the first finding
// for a (server, date, tool) survives and later ones that day are dropped.
//
// Two description edits on one day would otherwise read as two days' worth of
// drift on the published rate for a provider who simply revised their wording
// twice before lunch.
func capWordingPerToolPerDay(lines []Line) []Line {
	type key struct{ server, date, tool string }
	seen := map[key]bool{}
	out := make([]Line, 0, len(lines))
	for _, l := range lines {
		if l.Kind == string(diff.KindWording) {
			k := key{l.Server, l.Date, l.Tool}
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, l)
	}
	return out
}

// str renders a classifier fragment as the string it was. A description
// fragment is always a string; anything else compares as its Go rendering,
// which can never make two different values look equal.
func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

// restoredBy maps each REMOVAL rule to the rules that bring its subject back.
// An output property can only come back as an optional addition (the diff has
// no "required output added" cell), and a required input can come back
// either way.
var restoredBy = map[string][]string{
	diff.RuleOperationRemoved:              {diff.RuleOperationAdded},
	diff.RuleInputRequiredPropertyRemoved:  {diff.RuleInputRequiredPropertyAdded, diff.RuleInputOptionalPropertyAdded},
	diff.RuleInputOptionalPropertyRemoved:  {diff.RuleInputOptionalPropertyAdded, diff.RuleInputRequiredPropertyAdded},
	diff.RuleOutputRequiredPropertyRemoved: {diff.RuleOutputOptionalPropertyAdded},
	diff.RuleOutputOptionalPropertyRemoved: {diff.RuleOutputOptionalPropertyAdded},
	diff.RuleOutputSchemaRemoved:           {diff.RuleOutputSchemaDeclared},
}

// findRestorable returns the index of the most recent line in out that ch
// restores — a removal of the same server, date, tool and field path, not
// already marked restored — or -1. "Same snapshot day" is the line's Date:
// a restore observed on the next day is a separate change on a separate day.
func findRestorable(out []Line, server, date string, ch diff.Change) int {
	for i := len(out) - 1; i >= 0; i-- {
		l := out[i]
		if l.Server != server || l.Date != date {
			break // out is per-server and chronological: nothing earlier is the same day
		}
		if l.RestoredSameDay || l.Tool != ch.OperationID || l.FieldPath != ch.FieldPath {
			continue
		}
		for _, r := range restoredBy[l.Rule] {
			if r == ch.Rule {
				return i
			}
		}
	}
	return -1
}

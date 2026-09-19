package site

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// eventsPerPage is the client-side page size for the change-events list. A
// page of events is a page of mornings, not a page of rows: one Neon release
// is one entry however many fields it touched.
const eventsPerPage = 20

// Event is every reported finding of one server on one day — the unit a
// reader thinks in ("Neon shipped a release on the 29th"), and the unit the
// feed paginates over. The rows keep their own rule ids and severities; the
// event only groups them.
type Event struct {
	Server, Operator, Kind string
	Date, PrevDate         string
	// Key and PrevKey are the outermost snapshot keys the event's rows were
	// classified between.
	Key, PrevKey string
	Authed       bool
	// Anchor is e-<server>-<date>; stable, like the rows'.
	Anchor string
	Rows   []Finding
	// Breaking, Warning and Info count the event's rows by severity; Tools
	// counts distinct tools touched. Highest is the event's own severity —
	// the highest of its rows (ruling R-D) — which is what the event list,
	// the headline and the per-server table count the event under.
	Breaking, Warning, Info, Tools int
	Highest                        string
	// RuleCounts is the event's rows by rule, most frequent first.
	RuleCounts []RuleCount
	// Renames lists the event's input-property-renamed rows as old -> new.
	// Since 2026-09-17 the CLASSIFIER pairs renames (ruling 1: same tool, same
	// comparison, same declared type, names equal after folding case and
	// `_`/`-`) and records each as ONE row; the page used to pair a removal
	// with an addition itself, which was a second, unrecorded classification.
	// This is now only a reading of rows the record already holds.
	Renames []Rename
	// Snapshot header facts for the two observations, from the snapshot
	// files when they are on disk: tool counts, serverInfo.version and the
	// negotiated protocol revision. Zero / empty when not read.
	ToolsBefore, ToolsAfter       int
	VersionBefore, VersionAfter   string
	ProtocolBefore, ProtocolAfter string
	HasHeaders                    bool
}

// Rename is one input-property-renamed row, read as old -> new.
type Rename struct {
	Tool, From, To string
	// Anchor links to the rename row.
	Anchor string
}

// Flap marks a row whose value returned to a shape the field had on an
// earlier day: the surface oscillated rather than moved. The fold key is
// date-scoped, so each day's change is its own row; the marker is what
// tells a reader the rows are one field flapping.
type Flap struct {
	// Date is the day whose shape the value returned to (the earlier row's
	// PrevDate); Anchor links to the earlier row.
	Date, Anchor string
}

// snapshotHeader is the part of a snapshot file the page reads: the facts
// about the observation, never the tools.
type snapshotHeader struct {
	Date            string `json:"date"`
	ProtocolVersion string `json:"protocolVersion"`
	ServerInfo      struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"serverInfo"`
	ToolCount int `json:"toolCount"`
}

func readSnapshotHeader(root, server, key string) (snapshotHeader, bool) {
	var h snapshotHeader
	b, err := os.ReadFile(filepath.Join(root, "snapshots", server, key+".json"))
	if err != nil {
		return h, false
	}
	if err := json.Unmarshal(b, &h); err != nil {
		return h, false
	}
	return h, true
}

// buildEvents groups the row set by (server, date), newest first, and
// returns the events plus the index of the largest one — the lead — by rows,
// then severity, then recency.
func buildEvents(rows []Finding, meta map[string]seedMeta) ([]Event, int) {
	byKey := map[string]*Event{}
	var order []string
	for i := range rows {
		f := &rows[i]
		k := f.Server + "|" + f.Date
		e, ok := byKey[k]
		if !ok {
			m := meta[f.Server]
			if m.Operator == "" {
				m.Operator = f.Server // a server absent from servers.yaml is named by its key
			}
			e = &Event{
				Server: f.Server, Operator: m.Operator, Kind: m.Kind,
				Date: f.Date, PrevDate: f.PrevDate, Key: f.Key, PrevKey: f.PrevKey,
				Authed: f.Authed, Anchor: "e-" + f.Server + "-" + f.Date,
			}
			byKey[k] = e
			order = append(order, k)
		}
		if f.PrevDate < e.PrevDate {
			e.PrevDate = f.PrevDate
		}
		if f.PrevKey < e.PrevKey {
			e.PrevKey = f.PrevKey
		}
		if f.Key > e.Key {
			e.Key = f.Key
		}
		e.Rows = append(e.Rows, *f)
	}

	events := make([]Event, 0, len(order))
	for _, k := range order {
		e := byKey[k]
		tools := map[string]bool{}
		rc := map[string]int{}
		rkind, rsev := map[string]string{}, map[string]string{}
		for _, f := range e.Rows {
			switch f.Severity {
			case SeverityBreaking:
				e.Breaking++
			case SeverityWarning:
				e.Warning++
			case SeverityInfo:
				e.Info++
			}
			if sevRank(f.Severity) > sevRank(e.Highest) {
				e.Highest = f.Severity
			}
			tools[f.Tool] = true
			rc[f.Rule]++
			rkind[f.Rule], rsev[f.Rule] = f.ChangeKind, f.Severity
			if f.Rule == ruleInputPropertyRenamed {
				e.Renames = append(e.Renames, renameOf(f))
			}
		}
		e.Tools = len(tools)
		for rule, n := range rc {
			r := RuleCount{Rule: rule, Count: n, Kind: rkind[rule], Severity: rsev[rule]}
			if known, ok := ruleByID(rule); ok {
				r.Consequence = known.Consequence
			}
			e.RuleCounts = append(e.RuleCounts, r)
		}
		sort.SliceStable(e.RuleCounts, func(i, j int) bool {
			if e.RuleCounts[i].Count != e.RuleCounts[j].Count {
				return e.RuleCounts[i].Count > e.RuleCounts[j].Count
			}
			return e.RuleCounts[i].Rule < e.RuleCounts[j].Rule
		})
		events = append(events, *e)
	}
	// Newest first; within a day, the larger event first, then by name.
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].Date != events[j].Date {
			return events[i].Date > events[j].Date
		}
		if len(events[i].Rows) != len(events[j].Rows) {
			return len(events[i].Rows) > len(events[j].Rows)
		}
		return events[i].Server < events[j].Server
	})

	lead := -1
	for i := range events {
		if lead < 0 || larger(events[i], events[lead]) {
			lead = i
		}
	}
	return events, lead
}

// larger orders events for the lead: most rows, then the higher severity,
// then most breaking rows, then the most recent.
func larger(a, b Event) bool {
	if len(a.Rows) != len(b.Rows) {
		return len(a.Rows) > len(b.Rows)
	}
	if sevRank(a.Highest) != sevRank(b.Highest) {
		return sevRank(a.Highest) > sevRank(b.Highest)
	}
	if a.Breaking != b.Breaking {
		return a.Breaking > b.Breaking
	}
	return a.Date > b.Date
}

// ruleInputPropertyRenamed is the classifier's rename rule id.
const ruleInputPropertyRenamed = "input-property-renamed"

// renameOf reads one rename row. The classifier's fragments are
// {"name": old, "schema": …} before and {"name": new, "schema": …} after, and
// the row's field path is the OLD path.
func renameOf(f Finding) Rename {
	name := func(v any) string {
		if m, ok := v.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				return n
			}
		}
		return ""
	}
	from, to := name(f.BeforeValue), name(f.AfterValue)
	if from == "" {
		from = f.FieldPath[strings.LastIndex(f.FieldPath, ".")+1:]
	}
	return Rename{Tool: f.Tool, From: from, To: to, Anchor: f.Anchor}
}

// markFlaps walks the rows per (server, tool, path) oldest first and marks a
// row whose After equals the Before of an earlier row on that field — the
// value came back to a shape it had. Description rows compare their text.
func markFlaps(rows []Finding) {
	type seen struct {
		before, after string
		prevDate      string
		anchor        string
	}
	idx := make([]int, len(rows))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		ra, rb := rows[idx[a]], rows[idx[b]]
		if ra.Date != rb.Date {
			return ra.Date < rb.Date
		}
		return ra.Key < rb.Key
	})
	hist := map[string][]seen{}
	for _, i := range idx {
		f := &rows[i]
		key := f.Server + "|" + f.Tool + "|" + f.FieldPath
		before, after := fragment(f.BeforeValue), fragment(f.AfterValue)
		if after != "" {
			h := hist[key]
			for j := len(h) - 1; j >= 0; j-- {
				if h[j].before == after && h[j].after != after {
					f.Flap = &Flap{Date: h[j].prevDate, Anchor: h[j].anchor}
					break
				}
			}
		}
		hist[key] = append(hist[key], seen{before: before, after: after, prevDate: f.PrevDate, anchor: f.Anchor})
	}
}

// shallowLimit is the character budget of a depth-limited fragment. Beyond
// it the row shows a prefix and offers the full fragment on disclosure.
const shallowLimit = 160

// shallowDepth is how many levels of nesting a row shows inline.
const shallowDepth = 2

// shallow renders a schema fragment as compact JSON with nesting below
// shallowDepth collapsed to {…} / […] and long strings shortened, so a row
// stays a row. The full fragment is always available beside it.
func shallow(v any) string {
	s := shallowJSON(v, shallowDepth)
	if len(s) > shallowLimit {
		s = s[:shallowLimit] + "…"
	}
	return s
}

func shallowJSON(v any, depth int) string {
	switch x := v.(type) {
	case nil:
		return ""
	case map[string]any:
		if depth == 0 {
			return "{…}"
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("{")
		for i, k := range keys {
			if i > 0 {
				b.WriteString(",")
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteString(":")
			b.WriteString(shallowJSON(x[k], depth-1))
		}
		b.WriteString("}")
		return b.String()
	case []any:
		if depth == 0 {
			return "[…]"
		}
		var b strings.Builder
		b.WriteString("[")
		for i, e := range x {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(shallowJSON(e, depth-1))
		}
		b.WriteString("]")
		return b.String()
	case string:
		if len(x) > 48 {
			x = x[:48] + "…"
		}
		b, _ := json.Marshal(x)
		return string(b)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

// segments splits a dotted field path for wrapping, keeping the dots.
func segments(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(path, ".")
}

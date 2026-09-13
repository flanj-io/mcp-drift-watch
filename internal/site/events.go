package site

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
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
	// Breaking and Wording count rows by severity; Tools counts distinct
	// tools touched.
	Breaking, Wording, Tools int
	// RuleCounts is the event's rows by rule, most frequent first.
	RuleCounts []RuleCount
	// Renames pairs a removed input property with a same-typed property
	// added to the same tool on the same day under a normalised name
	// (camelCase, snake_case, kebab-case read as one). The addition may be a
	// required one (a rendered breaking row) or an optional one (an additive
	// line the page does not otherwise show). It is a presentation of two
	// classified lines side by side — each keeps its rule id and class —
	// never a third classification.
	Renames []Rename
	// Snapshot header facts for the two observations, from the snapshot
	// files when they are on disk: tool counts, serverInfo.version and the
	// negotiated protocol revision. Zero / empty when not read.
	ToolsBefore, ToolsAfter       int
	VersionBefore, VersionAfter   string
	ProtocolBefore, ProtocolAfter string
	HasHeaders                    bool
}

// Rename is one presentational pair — see Event.Renames.
type Rename struct {
	Tool, From, To string
	// Required says whether the added twin is required.
	Required bool
	// FromAnchor links to the removal row; ToAnchor to the addition row when
	// it is rendered (a required addition), "" when the twin is an additive
	// line the page does not show.
	FromAnchor, ToAnchor string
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
// then breaking rows, then recency.
// additive holds, per server|date, the additive property additions of that
// day, so a removed property can be paired with an optional twin too.
func buildEvents(rows []Finding, meta map[string]seedMeta, additive map[string][]changeLine) ([]Event, int) {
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
		rclass := map[string]string{}
		for _, f := range e.Rows {
			switch f.Severity {
			case SeverityBreaking:
				e.Breaking++
			case SeverityWarning:
				e.Wording++
			}
			tools[f.Tool] = true
			rc[f.Rule]++
			rclass[f.Rule] = f.Class
		}
		e.Tools = len(tools)
		for rule, n := range rc {
			r := RuleCount{Rule: rule, Count: n, Class: rclass[rule]}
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
		e.Renames = pairRenames(e.Rows, additive[e.Server+"|"+e.Date])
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

// larger orders events for the lead: most rows, then most breaking rows, then
// the most recent.
func larger(a, b Event) bool {
	if len(a.Rows) != len(b.Rows) {
		return len(a.Rows) > len(b.Rows)
	}
	if a.Breaking != b.Breaking {
		return a.Breaking > b.Breaking
	}
	return a.Date > b.Date
}

// normaliseName reads camelCase, snake_case and kebab-case as one name.
func normaliseName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// fragmentType reads the "type" of a schema fragment, "" when it has none.
func fragmentType(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	t, _ := m["type"].(string)
	return t
}

// pairRenames finds, within one event, each removed input property whose
// normalised name matches a property added to the same tool that day, with
// the same declared type where both declare one. The addition is either a
// rendered row (required) or one of the day's additive lines (optional). It
// writes the pairing onto the rows it can (Twin) and returns the pairs.
func pairRenames(rows []Finding, extra []changeLine) []Rename {
	type added struct {
		row      int // index into rows, or -1 for an additive line
		path     string
		value    any
		required bool
		anchor   string
	}
	addedBy := map[string]added{} // tool|normalised leaf name
	leafOf := func(path string) string { return path[strings.LastIndex(path, ".")+1:] }
	for _, l := range extra {
		if l.Rule != "input-optional-property-added" {
			continue
		}
		addedBy[l.Tool+"|"+normaliseName(leafOf(l.FieldPath))] = added{row: -1, path: l.FieldPath, value: l.After}
	}
	for i, f := range rows {
		if f.Rule != "input-required-property-added" && f.Rule != "input-optional-property-added" {
			continue
		}
		addedBy[f.Tool+"|"+normaliseName(leafOf(f.FieldPath))] = added{
			row: i, path: f.FieldPath, value: f.AfterValue,
			required: f.Rule == "input-required-property-added", anchor: f.Anchor,
		}
	}
	var out []Rename
	for i := range rows {
		f := &rows[i]
		if f.Rule != "input-property-removed" {
			continue
		}
		a, ok := addedBy[f.Tool+"|"+normaliseName(leafOf(f.FieldPath))]
		if !ok || a.path == f.FieldPath {
			continue // no twin, or the same name: a flap, not a rename
		}
		bt, at := fragmentType(f.BeforeValue), fragmentType(a.value)
		if bt != "" && at != "" && bt != at {
			continue
		}
		f.Twin, f.TwinKind = a.path, "added"
		if a.row >= 0 {
			rows[a.row].Twin, rows[a.row].TwinKind = f.FieldPath, "removed"
		}
		out = append(out, Rename{
			Tool: f.Tool, From: leafOf(f.FieldPath), To: leafOf(a.path),
			Required: a.required, FromAnchor: f.Anchor, ToAnchor: a.anchor,
		})
	}
	return out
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

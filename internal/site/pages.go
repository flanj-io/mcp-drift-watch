package site

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ToolRow is one tool of a server's latest snapshot, as the server page lists
// it: the inventory a reader checks a finding against.
type ToolRow struct {
	Name        string
	Description string
	// Inputs and Required count the input schema's properties; HasOutput
	// says whether a non-empty outputSchema is declared.
	Inputs, Required int
	HasOutput        bool
	// Changes counts this page's rows that touched the tool.
	Changes int
	// Annotations lists the MCP annotation hints the tool sets (readOnlyHint,
	// destructiveHint, …), by name, those set to true.
	Annotations []string
}

// ServerPage is /s/<server>/: everything the index knows about one server,
// plus its event timeline in full and its tool inventory.
type ServerPage struct {
	Row    ServerRow
	Events []Event
	// Tools is the latest snapshot's inventory; ToolsKnown is false when no
	// snapshot is on disk (bare fixtures), so the page says so rather than
	// listing nothing.
	Tools       []ToolRow
	ToolsKnown  bool
	SnapshotKey string
	// Breaking, Warning and Info count this server's rows by severity; Path is the page's
	// site-relative path.
	Breaking, Warning, Info int
	Path                    string
	Title                   string
	Description             string
}

// RuleExample is the worked example beside a rule in the glossary: the newest
// row on the page under that rule.
type RuleExample struct {
	Anchor, Server, Operator, Date, Tool, FieldPath string
	BeforeShort, AfterShort                         string
	DescDiff                                        []Span
}

// RuleEntry is one glossary entry.
type RuleEntry struct {
	Rule
	Count   int
	Example *RuleExample
}

// RulesPage is /rules/.
type RulesPage struct {
	Entries     []RuleEntry
	Path        string
	Title       string
	Description string
}

// snapshotTools is the part of a snapshot file the inventory reads.
type snapshotTools struct {
	Tools []struct {
		Name         string         `json:"name"`
		Description  string         `json:"description"`
		InputSchema  map[string]any `json:"inputSchema"`
		OutputSchema map[string]any `json:"outputSchema"`
		Annotations  map[string]any `json:"annotations"`
	} `json:"tools"`
}

// latestSnapshotKey finds the newest observation key on disk for a server:
// keys sort lexically, and a re-observation (<date>T<HHMMSS>Z) sorts after
// its plain date.
func latestSnapshotKey(root, server string) string {
	entries, err := os.ReadDir(filepath.Join(root, "snapshots", server))
	if err != nil {
		return ""
	}
	key := ""
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if k := strings.TrimSuffix(e.Name(), ".json"); k > key {
			key = k
		}
	}
	return key
}

// inventory reads a server's latest snapshot into tool rows.
func inventory(root, server, key string, changes map[string]int) ([]ToolRow, bool) {
	b, err := os.ReadFile(filepath.Join(root, "snapshots", server, key+".json"))
	if err != nil {
		return nil, false
	}
	var snap snapshotTools
	if err := json.Unmarshal(b, &snap); err != nil {
		return nil, false
	}
	rows := make([]ToolRow, 0, len(snap.Tools))
	for _, t := range snap.Tools {
		r := ToolRow{Name: t.Name, Description: firstSentence(t.Description), Changes: changes[t.Name]}
		if props, ok := t.InputSchema["properties"].(map[string]any); ok {
			r.Inputs = len(props)
		}
		if req, ok := t.InputSchema["required"].([]any); ok {
			r.Required = len(req)
		}
		r.HasOutput = len(t.OutputSchema) > 0
		for _, k := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
			if v, ok := t.Annotations[k].(bool); ok && v {
				r.Annotations = append(r.Annotations, strings.TrimSuffix(k, "Hint"))
			}
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows, true
}

// firstSentence shortens a description to its first sentence, at most 180
// characters. The full text is in the snapshot the page links to.
func firstSentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if i := strings.Index(s, ". "); i > 0 && i < 180 {
		s = s[:i+1]
	}
	if len(s) > 180 {
		s = s[:180] + "…"
	}
	return s
}

// ServerPages builds one page per reported server.
func ServerPages(root string, p *Page) []ServerPage {
	byServer := map[string][]Event{}
	for _, e := range p.Events {
		byServer[e.Server] = append(byServer[e.Server], e)
	}
	var out []ServerPage
	for _, row := range p.Servers {
		sp := ServerPage{
			Row: row, Events: byServer[row.Server],
			Path:  "s/" + row.Server + "/",
			Title: row.Operator + " · " + row.Server + " — " + pageTitle,
		}
		if row.Operator == "" {
			sp.Title = row.Server + " — " + pageTitle
		}
		touched := map[string]int{}
		for _, e := range sp.Events {
			sp.Breaking += e.Breaking
			sp.Warning += e.Warning
			sp.Info += e.Info
			for _, f := range e.Rows {
				touched[f.Tool]++
			}
		}
		sp.Description = fmt.Sprintf("%s (%s): %d change events over %d comparison days — %d BREAKING, %d WARNING and %d INFO findings — with the contracts as served behind every one.",
			sp.Row.Operator, row.Server, len(sp.Events), row.ComparisonDays, sp.Breaking, sp.Warning, sp.Info)
		if key := latestSnapshotKey(root, row.Server); key != "" {
			sp.SnapshotKey = key
			sp.Tools, sp.ToolsKnown = inventory(root, row.Server, key, touched)
		}
		out = append(out, sp)
	}
	return out
}

// RulesGlossary builds /rules/ from the vocabulary and the page's rows.
func RulesGlossary(p *Page) RulesPage {
	counts := map[string]int{}
	example := map[string]*RuleExample{}
	for _, r := range p.Rules {
		counts[r.Rule] = r.Count
	}
	// Findings are newest first, so the first row seen per rule is the
	// newest example.
	for _, f := range p.Findings {
		if _, ok := example[f.Rule]; ok {
			continue
		}
		operator := f.Operator
		if operator == "" {
			operator = f.Server
		}
		example[f.Rule] = &RuleExample{
			Anchor: f.Anchor, Server: f.Server, Operator: operator, Date: f.Date,
			Tool: f.Tool, FieldPath: f.FieldPath,
			BeforeShort: f.BeforeShort, AfterShort: f.AfterShort, DescDiff: f.DescDiff,
		}
	}
	rp := RulesPage{
		Path:        "rules/",
		Title:       "Rules — " + pageTitle,
		Description: "Every rule id the classifier can emit, the class it emits, what triggers it, its consequence for a caller, and one worked example from the record.",
	}
	for _, r := range AllRules() {
		rp.Entries = append(rp.Entries, RuleEntry{Rule: r, Count: counts[r.ID], Example: example[r.ID]})
	}
	return rp
}

// subPage is what a server or rules page renders: the shared page (with
// Base set for its depth) plus its own data.
type subPage struct {
	*Page
	Server *ServerPage
	Rules  *RulesPage
	// Canonical is the page's own URL; Depth its site-relative path.
	Canonical string
}

// withBase copies the page with the link prefix a subdirectory needs.
func withBase(p *Page, base string) *Page {
	q := *p
	q.Base = base
	return &q
}

// RenderServer writes /s/<server>/index.html as a full document.
func RenderServer(w io.Writer, p *Page, sp ServerPage) error {
	q := withBase(p, "../../")
	q.Standalone = true
	return renderSub(w, "server", subPage{Page: q, Server: &sp, Canonical: p.SiteURL + sp.Path})
}

// RenderRules writes /rules/index.html as a full document.
func RenderRules(w io.Writer, p *Page, rp RulesPage) error {
	q := withBase(p, "../")
	q.Standalone = true
	return renderSub(w, "rules", subPage{Page: q, Rules: &rp, Canonical: p.SiteURL + rp.Path})
}

func renderSub(w io.Writer, name string, data subPage) error {
	t, err := pageTmpl()
	if err != nil {
		return err
	}
	var head, body bytes.Buffer
	if err := t.ExecuteTemplate(&head, name+"-head", data); err != nil {
		return err
	}
	if err := t.ExecuteTemplate(&body, name+"-body", data); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "<!doctype html>\n<html lang=\"en\" data-flanj-theme=\"light\">\n<head>\n"+
		"<meta charset=\"utf-8\">\n"+
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n"+
		"%s\n</head>\n<body>\n%s\n</body>\n</html>\n", head.String(), body.String())
	return err
}

// WritePages emits the per-server pages and the rules glossary under dir —
// the directory the index lives in — so the Pages job's directory upload
// carries them. Returns how many server pages were written.
func WritePages(root, dir string, p *Page) (int, error) {
	pages := ServerPages(root, p)
	for _, sp := range pages {
		path := filepath.Join(dir, "s", sp.Row.Server, "index.html")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return 0, err
		}
		var buf bytes.Buffer
		if err := RenderServer(&buf, p, sp); err != nil {
			return 0, fmt.Errorf("server page %s: %w", sp.Row.Server, err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			return 0, err
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o755); err != nil {
		return 0, err
	}
	var buf bytes.Buffer
	if err := RenderRules(&buf, p, RulesGlossary(p)); err != nil {
		return 0, err
	}
	return len(pages), os.WriteFile(filepath.Join(dir, "rules", "index.html"), buf.Bytes(), 0o644)
}

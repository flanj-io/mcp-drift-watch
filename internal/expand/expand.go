// Package expand reaches the catalog behind a server's discovery meta-tools
// (brief 2026-09-17 §2, rulings R-E).
//
// Some MCP servers answer tools/list with a handful of meta-tools — a search
// tool, a toolset switch, a generic dispatcher — instead of their catalog.
// Baselining that surface baselines the wrapper, not the product: the
// product can rename every parameter behind search_tools and the watch would
// report "stable". This package resolves the real catalog, per server, by the
// strategy a human configured in servers.yaml, and says exactly how complete
// the result is.
//
// Three guards hold for every strategy:
//
//   - Only DISCOVERY meta-tools are ever called. The dispatcher and every
//     domain tool are refused by name before a request is built (Call), and
//     the tests assert it on the wire.
//   - Every request counts against the server's budget (default 50, R-E) —
//     initialize, tools/list, search, enable, lookup alike. The counting
//     transport refuses the request past the budget, so the budget cannot be
//     exceeded by a code path that forgot to check it. Hitting it makes the
//     result partial.
//   - Completeness is stated, never assumed. A partial result is recorded as
//     partial, and the classifier reports no removal from it.
package expand

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
)

// Completeness of an expanded catalog.
const (
	// Complete: the strategy has a defined end and reached it.
	Complete = "complete"
	// Partial: some of the catalog was resolved, not provably all of it.
	Partial = "partial"
	// None: the catalog was not expanded at all (strategy none, a credential
	// on the connection, or a strategy that turned out to be unavailable).
	None = "none"
)

// ErrBudget is returned by the counting transport once the budget is spent.
var ErrBudget = errors.New("discovery request budget exhausted")

// Budget is an http.RoundTripper that counts every request and refuses the
// one past the limit. One Budget is shared by the surface fetch and the
// expansion, so "50 requests per server per run" means all of them.
type Budget struct {
	Base  http.RoundTripper
	Limit int

	mu sync.Mutex
	n  int
}

// RoundTrip counts, then forwards or refuses.
func (b *Budget) RoundTrip(req *http.Request) (*http.Response, error) {
	b.mu.Lock()
	if b.Limit > 0 && b.n >= b.Limit {
		b.mu.Unlock()
		return nil, ErrBudget
	}
	b.n++
	b.mu.Unlock()
	return b.Base.RoundTrip(req)
}

// Used is how many requests have been sent.
func (b *Budget) Used() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

// Exhausted reports whether the budget is fully spent.
func (b *Budget) Exhausted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Limit > 0 && b.n >= b.Limit
}

// Result is one expansion.
type Result struct {
	Strategy     string `json:"strategy"`
	Completeness string `json:"completeness"`
	// Reason says why the result is not complete; empty when it is.
	Reason string `json:"reason,omitempty"`
	// MetaTools are the configured meta-tools, as listed on the surface.
	MetaTools []string `json:"meta_tools"`
	// Tools is the resolved DOMAIN catalog, sorted by name; meta-tools are
	// never in it. Never nil, so an empty catalog serializes as [].
	Tools []*mcp.Tool `json:"tools"`
	// Via is each tool's provenance: full_endpoint | selection |
	// toolset:<id> | search:<query> (brief §2.3).
	Via map[string]string `json:"via"`
	// ConfirmedAbsent lists tools an exact-name lookup confirmed are gone —
	// the one way a partial result may still support a removal (§2.4).
	ConfirmedAbsent []string `json:"confirmed_absent,omitempty"`
	// Requests / Budget are the run's request count against its budget.
	// Recorded in the day's status file, NOT the snapshot: a same-day re-run
	// writes a new snapshot only when its bytes differ, and a request count
	// is not a change in the server.
	Requests int `json:"-"`
	Budget   int `json:"-"`
}

// Dial opens a session to an endpoint, with extra request headers. The
// fetcher supplies it so every session rides the same Budget transport.
type Dial func(ctx context.Context, endpoint string, headers map[string]string) (*mcp.ClientSession, error)

// Run expands one server's catalog. surface is the session the surface was
// listed on; prev are the domain tool names of the previous snapshot (for
// exact-name absence confirmation); authed says a credential rides the
// connection.
func Run(ctx context.Context, srv config.Server, surface *mcp.ClientSession, dial Dial, b *Budget, prev []string, authed bool) Result {
	d := srv.Discovery
	r := Result{Strategy: d.Strategy, MetaTools: append([]string(nil), d.MetaTools...), Via: map[string]string{}, Budget: b.Limit}
	finish := func(c, reason string) Result {
		r.Completeness, r.Reason = c, reason
		if r.Tools == nil {
			r.Tools = []*mcp.Tool{}
		}
		sort.Slice(r.Tools, func(i, j int) bool { return r.Tools[i].Name < r.Tools[j].Name })
		r.Requests = b.Used()
		return r
	}
	if d.Strategy == config.StrategyNone {
		return finish(None, d.Reason)
	}
	// The watch expands with no credential (Idan, 2026-09-17: "No
	// credentials for the watch"). A server snapshotted with one keeps its
	// surface; its catalog stays unexpanded.
	if authed {
		return finish(None, "credentialed: the watch expands only public, unauthenticated servers")
	}
	meta := map[string]bool{}
	for _, m := range d.MetaTools {
		meta[m] = true
	}
	g := &guard{allowed: d.DiscoveryTools(), dispatcher: d.Dispatcher}
	add := func(t *mcp.Tool, via string) {
		if t == nil || t.Name == "" || meta[t.Name] {
			return
		}
		for i, have := range r.Tools {
			if have.Name == t.Name {
				r.Tools[i] = t // a later, fuller definition wins
				return
			}
		}
		r.Tools = append(r.Tools, t)
		r.Via[t.Name] = via
	}
	budgetOr := func(err error, fallback string) (string, string) {
		if errors.Is(err, ErrBudget) || b.Exhausted() {
			return Partial, fmt.Sprintf("request budget of %d exhausted", b.Limit)
		}
		return Partial, fallback + ": " + err.Error()
	}

	switch d.Strategy {
	case config.StrategyFullEndpoint, config.StrategyConnectSelection:
		endpoint, headers, via := d.FullEndpoint, map[string]string(nil), "full_endpoint"
		if d.Strategy == config.StrategyConnectSelection {
			endpoint, headers, via = srv.URL, map[string]string{d.Selection.Header: d.Selection.Value}, "selection"
		}
		s, err := dial(ctx, endpoint, headers)
		if err != nil {
			c, why := budgetOr(err, "connect")
			return finish(c, why)
		}
		defer s.Close()
		tools, err := listAll(ctx, s)
		for _, t := range tools {
			add(t, via)
		}
		if err != nil {
			c, why := budgetOr(err, "tools/list")
			return finish(c, why)
		}
		return finish(Complete, "")

	case config.StrategyToolsetEnable:
		ids, err := g.toolsets(ctx, surface, d.ToolsetListTool)
		if err != nil {
			c, why := budgetOr(err, "toolset list")
			return finish(c, why)
		}
		arg := d.ToolsetArg
		if arg == "" {
			arg = "toolset"
		}
		seen := map[string]bool{}
		if base, err := listAll(ctx, surface); err == nil {
			for _, t := range base {
				seen[t.Name] = true
				add(t, "tools_list")
			}
		}
		grew := false
		for _, id := range ids {
			if _, err := g.Call(ctx, surface, d.ToolsetEnableTool, map[string]any{arg: id}); err != nil {
				c, why := budgetOr(err, "enable "+id)
				return finish(c, why)
			}
			tools, err := listAll(ctx, surface)
			if err != nil {
				c, why := budgetOr(err, "tools/list after enable "+id)
				return finish(c, why)
			}
			for _, t := range tools {
				if !seen[t.Name] {
					seen[t.Name] = true
					grew = true
					add(t, "toolset:"+id)
				}
			}
		}
		// A 2026-07-28 server has no protocol session: an enable that does
		// not survive to the next request leaves the listing unchanged. That
		// is the strategy being unavailable, not an empty catalog.
		if len(ids) > 0 && !grew {
			r.Tools = nil
			r.Via = map[string]string{}
			return finish(None, "toolset enable state did not persist across requests: strategy unavailable on this server")
		}
		return finish(Complete, "")

	case config.StrategySearchEnumerate:
		queries := d.SearchQueries
		if len(queries) == 0 {
			queries = []string{""}
		}
		qArg, lArg, limit := d.SearchQueryArg, d.SearchLimitArg, d.SearchLimit
		if qArg == "" {
			qArg = "query"
		}
		if lArg == "" {
			lArg = "limit"
		}
		if limit <= 0 {
			limit = 100
		}
		complete, wildcard, why := true, false, ""
		for _, q := range queries {
			if q == "" {
				wildcard = true
			}
			args := map[string]any{qArg: q, lArg: limit}
			for page := 0; ; page++ {
				res, err := g.Call(ctx, surface, d.SearchTool, args)
				if err != nil {
					_, why = budgetOr(err, "search "+q)
					complete = false
					goto done
				}
				items, next, truncated := searchItems(res)
				for _, t := range items {
					add(t, "search:"+q)
				}
				// Search is ranked and truncated: a page that came back full,
				// or says it was cut, proves nothing about what it left out.
				if truncated || len(items) >= limit {
					if next == "" {
						complete, why = false, fmt.Sprintf("search %q was truncated (%d results)", q, len(items))
						break
					}
				}
				if next == "" {
					break
				}
				args = map[string]any{qArg: q, lArg: limit, "cursor": next}
			}
		}
	done:
		if complete && !wildcard {
			complete, why = false, "no wildcard query: a list of queries cannot prove the whole catalog was found"
		}
		if !complete && len(prev) > 0 && d.LookupTool != "" {
			r.ConfirmedAbsent = g.confirmAbsent(ctx, surface, d, prev, r.Tools)
		}
		if complete {
			return finish(Complete, "")
		}
		return finish(Partial, why)
	}
	return finish(None, "unknown strategy "+d.Strategy)
}

// guard is the ONLY way this package calls a tool. It refuses the dispatcher
// and anything not configured as a discovery meta-tool, before a request is
// built — so a domain tool can never be called, whatever the code path.
type guard struct {
	allowed    map[string]bool
	dispatcher string
}

// ErrForbiddenTool is returned for any call the guard refuses.
var ErrForbiddenTool = errors.New("refused: the watch calls discovery meta-tools only")

// Call calls a discovery meta-tool.
func (g *guard) Call(ctx context.Context, s *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, error) {
	if name == "" || name == g.dispatcher || !g.allowed[name] {
		return nil, fmt.Errorf("%w (%q)", ErrForbiddenTool, name)
	}
	return s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
}

func (g *guard) toolsets(ctx context.Context, s *mcp.ClientSession, tool string) ([]string, error) {
	res, err := g.Call(ctx, s, tool, map[string]any{})
	if err != nil {
		return nil, err
	}
	v := payload(res)
	var ids []string
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case []any:
			for _, e := range t {
				switch it := e.(type) {
				case string:
					ids = append(ids, it)
				case map[string]any:
					for _, k := range []string{"id", "name", "toolset"} {
						if s, ok := it[k].(string); ok && s != "" {
							ids = append(ids, s)
							break
						}
					}
				}
			}
		case map[string]any:
			for _, k := range []string{"toolsets", "items", "results"} {
				if inner, ok := t[k]; ok {
					walk(inner)
					return
				}
			}
		}
	}
	walk(v)
	sort.Strings(ids)
	return ids, nil
}

// confirmAbsent asks the exact-name lookup tool about every previously seen
// tool missing now. Only a not-found from the lookup confirms absence; a tool
// simply not appearing in a search page never does (§2.4).
func (g *guard) confirmAbsent(ctx context.Context, s *mcp.ClientSession, d *config.Discovery, prev []string, now []*mcp.Tool) []string {
	have := map[string]bool{}
	for _, t := range now {
		have[t.Name] = true
	}
	arg := d.LookupArg
	if arg == "" {
		arg = "name"
	}
	var out []string
	for _, name := range prev {
		if have[name] {
			continue
		}
		res, err := g.Call(ctx, s, d.LookupTool, map[string]any{arg: name})
		var werr *jsonrpc.Error
		switch {
		case errors.As(err, &werr) && werr.Code == jsonrpc.CodeInvalidParams:
			out = append(out, name)
		case err == nil && res != nil && res.IsError:
			out = append(out, name)
		}
		if errors.Is(err, ErrBudget) {
			break // no budget left to confirm anything else
		}
	}
	sort.Strings(out)
	return out
}

func listAll(ctx context.Context, s *mcp.ClientSession) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	var cursor string
	for page := 0; page < 50; page++ {
		res, err := s.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return out, err
		}
		out = append(out, res.Tools...)
		if cursor = res.NextCursor; cursor == "" {
			return out, nil
		}
	}
	return out, errors.New("tools/list did not end within 50 pages")
}

// payload is a tool result's data: structuredContent, else the first text
// content parsed as JSON.
func payload(res *mcp.CallToolResult) any {
	if res == nil {
		return nil
	}
	if res.StructuredContent != nil {
		b, err := json.Marshal(res.StructuredContent)
		if err == nil {
			var v any
			if json.Unmarshal(b, &v) == nil {
				return v
			}
		}
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			var v any
			if json.Unmarshal([]byte(tc.Text), &v) == nil {
				return v
			}
		}
	}
	return nil
}

// searchItems reads tool definitions out of a search result: the first array
// of objects carrying a name and an input schema, wherever it sits. It also
// reports the next cursor and whether the result says it was truncated.
func searchItems(res *mcp.CallToolResult) (tools []*mcp.Tool, next string, truncated bool) {
	v := payload(res)
	if m, ok := v.(map[string]any); ok {
		if s, ok := m["nextCursor"].(string); ok {
			next = s
		} else if s, ok := m["next_cursor"].(string); ok {
			next = s
		}
		if b, ok := m["truncated"].(bool); ok {
			truncated = b
		}
	}
	var arr []any
	var find func(any)
	find = func(x any) {
		if arr != nil {
			return
		}
		switch t := x.(type) {
		case []any:
			for _, e := range t {
				if o, ok := e.(map[string]any); ok && o["name"] != nil && (o["inputSchema"] != nil || o["input_schema"] != nil) {
					arr = t
					return
				}
			}
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				find(t[k])
			}
		}
	}
	find(v)
	for _, e := range arr {
		o, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if s, ok := o["input_schema"]; ok && o["inputSchema"] == nil {
			o["inputSchema"] = s
			delete(o, "input_schema")
		}
		if s, ok := o["output_schema"]; ok && o["outputSchema"] == nil {
			o["outputSchema"] = s
			delete(o, "output_schema")
		}
		b, err := json.Marshal(o)
		if err != nil {
			continue
		}
		var t mcp.Tool
		if json.Unmarshal(b, &t) == nil && t.Name != "" {
			tools = append(tools, &t)
		}
	}
	return tools, next, truncated
}

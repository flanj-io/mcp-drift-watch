package expand

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/expand/expandtest"
)

type hdrTransport struct {
	base http.RoundTripper
	h    map[string]string
}

func (t hdrTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.h {
		r.Header.Set(k, v)
	}
	return t.base.RoundTrip(r)
}

// harness connects to the mock's surface through one shared Budget and runs
// an expansion, exactly as the fetcher does.
func harness(t *testing.T, m *expandtest.Mock, d *config.Discovery, prev []string, authed bool) (Result, *Budget) {
	t.Helper()
	ctx := context.Background()
	b := &Budget{Base: http.DefaultTransport, Limit: d.EffectiveBudget()}
	dial := func(ctx context.Context, endpoint string, h map[string]string) (*mcp.ClientSession, error) {
		c := mcp.NewClient(&mcp.Implementation{Name: "mcp-drift-watch", Version: "test"}, nil)
		return c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint,
			HTTPClient: &http.Client{Transport: hdrTransport{base: b, h: h}}, DisableStandaloneSSE: true}, nil)
	}
	s, err := dial(ctx, m.Srv.URL+"/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	surface, err := listAll(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if got := expandtest.Names(surface); !reflect.DeepEqual(got, expandtest.MetaTools) {
		t.Fatalf("surface = %v, want only the meta-tools %v", got, expandtest.MetaTools)
	}
	srv := config.Server{Name: "mock", URL: m.Srv.URL + "/mcp", Auth: "none", Discovery: d}
	return Run(ctx, srv, s, dial, b, prev, authed), b
}

func base(strategy string) *config.Discovery {
	return &config.Discovery{Strategy: strategy, MetaTools: expandtest.MetaTools, Dispatcher: "call_tool",
		SearchTool: "search_tools", ToolsetListTool: "toolsets_list", ToolsetEnableTool: "toolset_enable",
		LookupTool: "lookup_tool"}
}

func wantCatalog(t *testing.T, m *expandtest.Mock, r Result) {
	t.Helper()
	if got, want := expandtest.Names(r.Tools), expandtest.Names(m.Catalog); !reflect.DeepEqual(got, want) {
		t.Errorf("expanded = %d tools %v, want the true catalog of %d", len(got), got, len(want))
	}
	for _, n := range r.MetaTools {
		for _, tl := range r.Tools {
			if tl.Name == n {
				t.Errorf("meta-tool %q leaked into the domain catalog", n)
			}
		}
	}
}

// neverDispatched is the wire assertion: across the run, no tools/call named
// the dispatcher or any domain tool.
func neverDispatched(t *testing.T, m *expandtest.Mock) {
	t.Helper()
	allowed := map[string]bool{"search_tools": true, "toolsets_list": true, "toolset_enable": true, "lookup_tool": true}
	for _, c := range m.Called() {
		if !allowed[c] {
			t.Errorf("the watch called %q on the wire; it may call discovery meta-tools only", c)
		}
	}
}

// TestDeterministicStrategiesYieldTheTrueCatalog: brief §2.6 — full_endpoint,
// connect_selection and toolset_enable each resolve exactly the 30-tool
// catalog, complete, with per-tool provenance, never calling the dispatcher.
func TestDeterministicStrategiesYieldTheTrueCatalog(t *testing.T) {
	for _, tc := range []struct {
		strategy, via string
		tune          func(*config.Discovery, *expandtest.Mock)
	}{
		{config.StrategyFullEndpoint, "full_endpoint", func(d *config.Discovery, m *expandtest.Mock) { d.FullEndpoint = m.Srv.URL + "/full" }},
		{config.StrategyConnectSelection, "selection", func(d *config.Discovery, _ *expandtest.Mock) {
			d.Selection = &config.Selection{Header: "X-MCP-Toolsets", Value: "*"}
		}},
		{config.StrategyToolsetEnable, "toolset:", func(*config.Discovery, *expandtest.Mock) {}},
	} {
		t.Run(tc.strategy, func(t *testing.T) {
			m := expandtest.New(t).Start()
			d := base(tc.strategy)
			tc.tune(d, m)
			r, _ := harness(t, m, d, nil, false)
			if r.Completeness != Complete {
				t.Fatalf("completeness = %s (%s), want complete", r.Completeness, r.Reason)
			}
			wantCatalog(t, m, r)
			for _, tl := range r.Tools {
				if !strings.HasPrefix(r.Via[tl.Name], tc.via) {
					t.Errorf("%s via %q, want %s…", tl.Name, r.Via[tl.Name], tc.via)
				}
			}
			neverDispatched(t, m)
		})
	}
}

// TestSearchEnumerate: an untruncated wildcard search is complete; a
// truncating one is PARTIAL and says why.
func TestSearchEnumerate(t *testing.T) {
	t.Run("wildcard, untruncated: complete", func(t *testing.T) {
		m := expandtest.New(t).Start()
		r, _ := harness(t, m, base(config.StrategySearchEnumerate), nil, false)
		if r.Completeness != Complete {
			t.Fatalf("completeness = %s (%s)", r.Completeness, r.Reason)
		}
		wantCatalog(t, m, r)
		if r.Via["tool_07"] != "search:" {
			t.Errorf("via = %q, want search:", r.Via["tool_07"])
		}
		neverDispatched(t, m)
	})
	t.Run("truncating search: partial", func(t *testing.T) {
		m := expandtest.New(t)
		m.SearchCap = 10
		m.Start()
		r, _ := harness(t, m, base(config.StrategySearchEnumerate), nil, false)
		if r.Completeness != Partial || !strings.Contains(r.Reason, "truncated") {
			t.Fatalf("completeness = %s (%s), want partial: truncated", r.Completeness, r.Reason)
		}
		if len(r.Tools) != 10 {
			t.Errorf("got %d tools, want the 10 the page returned", len(r.Tools))
		}
		neverDispatched(t, m)
	})
	t.Run("no wildcard query: partial", func(t *testing.T) {
		m := expandtest.New(t).Start()
		d := base(config.StrategySearchEnumerate)
		d.SearchQueries = []string{"tool_0"}
		r, _ := harness(t, m, d, nil, false)
		if r.Completeness != Partial {
			t.Fatalf("completeness = %s, want partial — a query list cannot prove the whole catalog", r.Completeness)
		}
	})
}

// TestBudgetExhaustionIsPartial: R-E's budget counts EVERY request; spending
// it makes the result partial, and the transport refuses the request past it.
func TestBudgetExhaustionIsPartial(t *testing.T) {
	m := expandtest.New(t)
	m.Start()
	d := base(config.StrategyToolsetEnable)
	d.Budget = 6 // initialize + initialized + tools/list = 3; the enables run out
	r, b := harness(t, m, d, nil, false)
	if r.Completeness != Partial || !strings.Contains(r.Reason, "budget") {
		t.Fatalf("completeness = %s (%s), want partial: budget", r.Completeness, r.Reason)
	}
	if b.Used() > 6 || r.Requests != b.Used() {
		t.Errorf("used %d requests (result says %d); the budget is 6", b.Used(), r.Requests)
	}
	m.Mu.Lock()
	reqs := m.Reqs
	m.Mu.Unlock()
	if reqs > 6 {
		t.Errorf("the server saw %d JSON-RPC requests; the budget is 6", reqs)
	}
}

// TestGuardRefusesDispatcherAndDomainTools: the guard refuses by name before
// a request is built — the dispatcher, a domain tool, and an empty name.
func TestGuardRefusesDispatcherAndDomainTools(t *testing.T) {
	m := expandtest.New(t).Start()
	d := base(config.StrategySearchEnumerate)
	g := &guard{allowed: d.DiscoveryTools(), dispatcher: d.Dispatcher}
	ctx := context.Background()
	c := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "t"}, nil)
	s, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: m.Srv.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"call_tool", "tool_03", ""} {
		if _, err := g.Call(ctx, s, name, nil); !errors.Is(err, ErrForbiddenTool) {
			t.Errorf("Call(%q) err = %v, want ErrForbiddenTool", name, err)
		}
	}
	if got := m.Called(); len(got) != 0 {
		t.Errorf("refused calls reached the wire: %v", got)
	}
}

// TestLookupConfirmsAbsence: in a PARTIAL result, only an exact-name lookup's
// not-found confirms a tool is gone — never its absence from a search page.
func TestLookupConfirmsAbsence(t *testing.T) {
	m := expandtest.New(t)
	m.SearchCap = 10
	m.Start()
	prev := []string{"tool_05", "tool_25", "retired_tool"}
	r, _ := harness(t, m, base(config.StrategySearchEnumerate), prev, false)
	if r.Completeness != Partial {
		t.Fatalf("completeness = %s", r.Completeness)
	}
	// tool_25 is missing from the truncated page but still exists: NOT
	// confirmed. retired_tool is really gone: confirmed.
	if !reflect.DeepEqual(r.ConfirmedAbsent, []string{"retired_tool"}) {
		t.Errorf("confirmed absent = %v, want [retired_tool]", r.ConfirmedAbsent)
	}
	neverDispatched(t, m)
}

// TestToolsetEnableUnavailableWhenStateDoesNotPersist: on a stateless server
// an enable does not survive to the next request. That is the strategy being
// unavailable — recorded, not faked as an empty catalog.
func TestToolsetEnableUnavailableWhenStateDoesNotPersist(t *testing.T) {
	m := expandtest.New(t)
	m.Stateless = true
	m.Start()
	r, _ := harness(t, m, base(config.StrategyToolsetEnable), nil, false)
	if r.Completeness != None || !strings.Contains(r.Reason, "did not persist") {
		t.Fatalf("completeness = %s (%s), want none: enable did not persist", r.Completeness, r.Reason)
	}
}

// TestNoExpansionWithACredential: "No credentials for the watch" (Idan,
// 2026-09-17). A connection carrying a credential is never expanded, and no
// meta-tool is called on it.
func TestNoExpansionWithACredential(t *testing.T) {
	m := expandtest.New(t).Start()
	r, _ := harness(t, m, base(config.StrategySearchEnumerate), nil, true)
	if r.Completeness != None || !strings.Contains(r.Reason, "credentialed") {
		t.Fatalf("completeness = %s (%s), want none: credentialed", r.Completeness, r.Reason)
	}
	if got := m.Called(); len(got) != 0 {
		t.Errorf("meta-tools called on a credentialed connection: %v", got)
	}
}

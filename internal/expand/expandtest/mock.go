// Package expandtest is a meta-gated MCP server for tests: tools/list returns
// only discovery meta-tools over a 30-tool catalog (brief 2026-09-17 §2.6).
package expandtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Mock is an MCP server whose tools/list returns only meta-tools over a
// 30-tool catalog — the brief's §2.6 acceptance fixture. It serves:
//
//	/mcp        the meta-gated surface: search_tools, toolsets_list,
//	            toolset_enable, lookup_tool, and the dispatcher call_tool.
//	            With header X-MCP-Toolsets: * it serves the whole catalog.
//	/full       the whole catalog (a sibling full endpoint).
//
// Every JSON-RPC request is logged at the HTTP layer, with the tool name of
// every tools/call — the wire record the "never calls the dispatcher"
// assertion reads.
type Mock struct {
	t testing.TB
	// catalog is the true domain catalog.
	Catalog []*mcp.Tool
	// searchCap truncates every search to this many results (0 = no cap).
	SearchCap int
	// stateless serves 2026-07-28-style: no protocol session, so a toolset
	// enable does not survive to the next request.
	Stateless bool

	Mu    sync.Mutex
	calls []string // tools/call names, in order
	Reqs  int      // every JSON-RPC request
	Srv   *httptest.Server
}

const nTools = 30

func DomainTool(i int, param string) *mcp.Tool {
	return &mcp.Tool{
		Name:        fmt.Sprintf("tool_%02d", i),
		Description: fmt.Sprintf("Domain operation %d.", i),
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{param: map[string]any{"type": "string"}}},
		OutputSchema: map[string]any{"type": "object",
			"properties": map[string]any{"amount": map[string]any{"type": "number"}}, "required": []any{"amount"}},
	}
}

func New(t testing.TB) *Mock {
	m := &Mock{t: t}
	for i := 0; i < nTools; i++ {
		m.Catalog = append(m.Catalog, DomainTool(i, "account_id"))
	}
	return m
}

var MetaTools = []string{"call_tool", "lookup_tool", "search_tools", "toolset_enable", "toolsets_list"}

func obj(props ...string) map[string]any {
	p := map[string]any{}
	for _, n := range props {
		p[n] = map[string]any{}
	}
	return map[string]any{"type": "object", "properties": p}
}

func jsonResult(v any) *mcp.CallToolResult {
	b, _ := json.Marshal(v)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}

func noop(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return &mcp.CallToolResult{}, nil
}

// server builds one session's server. all=true serves the whole catalog.
func (m *Mock) server(all bool) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "mock-meta", Version: "1.0.0"}, nil)
	if all {
		for _, t := range m.Catalog {
			s.AddTool(t, noop)
		}
		return s
	}
	s.AddTool(&mcp.Tool{Name: "search_tools", Description: "Search the tool catalog.", InputSchema: obj("query", "limit", "cursor")},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var a struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &a)
			var hits []*mcp.Tool
			for _, t := range m.Catalog {
				if strings.Contains(t.Name, a.Query) {
					hits = append(hits, t)
				}
			}
			truncated := false
			if m.SearchCap > 0 && len(hits) > m.SearchCap {
				hits, truncated = hits[:m.SearchCap], true
			}
			if a.Limit > 0 && len(hits) > a.Limit {
				hits, truncated = hits[:a.Limit], true
			}
			return jsonResult(map[string]any{"tools": hits, "truncated": truncated}), nil
		})
	s.AddTool(&mcp.Tool{Name: "toolsets_list", Description: "List toolsets.", InputSchema: obj()},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return jsonResult(map[string]any{"toolsets": []any{
				map[string]any{"id": "a"}, map[string]any{"id": "b"}, map[string]any{"id": "c"}}}), nil
		})
	s.AddTool(&mcp.Tool{Name: "toolset_enable", Description: "Enable a toolset.", InputSchema: obj("toolset")},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var a struct {
				Toolset string `json:"toolset"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &a)
			lo := map[string]int{"a": 0, "b": 10, "c": 20}[a.Toolset]
			for _, t := range m.Catalog[lo : lo+10] {
				s.AddTool(t, noop)
			}
			return jsonResult(map[string]any{"enabled": a.Toolset}), nil
		})
	s.AddTool(&mcp.Tool{Name: "lookup_tool", Description: "Look up one tool by exact name.", InputSchema: obj("name")},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var a struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &a)
			for _, t := range m.Catalog {
				if t.Name == a.Name {
					return jsonResult(t), nil
				}
			}
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "no such tool: " + a.Name}
		})
	s.AddTool(&mcp.Tool{Name: "call_tool", Description: "Call a catalog tool by name.", InputSchema: obj("name", "arguments")},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return jsonResult(map[string]any{"dispatched": true}), nil
		})
	return s
}

func (m *Mock) Start() *Mock {
	opts := &mcp.StreamableHTTPOptions{Stateless: m.Stateless}
	surface := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return m.server(r.Header.Get("X-MCP-Toolsets") == "*")
	}, opts)
	full := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return m.server(true) }, opts)
	mux := http.NewServeMux()
	mux.Handle("/mcp", surface)
	mux.Handle("/full", full)
	m.Srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var msg struct {
				Method string `json:"method"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			if json.Unmarshal(body, &msg) == nil && msg.Method != "" {
				m.Mu.Lock()
				m.Reqs++
				if msg.Method == "tools/call" {
					m.calls = append(m.calls, msg.Params.Name)
				}
				m.Mu.Unlock()
			}
		}
		mux.ServeHTTP(w, r)
	}))
	m.t.Cleanup(m.Srv.Close)
	return m
}

func (m *Mock) Called() []string {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	return append([]string(nil), m.calls...)
}

func Names(ts []*mcp.Tool) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	sort.Strings(out)
	return out
}

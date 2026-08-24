// Package fetch performs the snapshot-only daily run: initialize + paginated
// tools/list per server via the official MCP Go SDK, one snapshot file per
// server per day, plus an honest per-run status record.
package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vinifera-io/mcp-drift-watch/internal/config"
	"github.com/vinifera-io/mcp-drift-watch/internal/snapshot"
)

const perServerTimeout = 90 * time.Second

type Status struct {
	Server string `json:"server"`
	URL    string `json:"url"`
	Status string `json:"status"` // ok | auth-required | unreachable
	// Detail is a short error summary. It must never contain credentials;
	// tokens are only ever attached as an Authorization header by bearerTransport
	// and are never formatted into errors by this package.
	Detail    string `json:"detail,omitempty"`
	ToolCount int    `json:"toolCount,omitempty"`
	Authed    bool   `json:"authed"` // whether a bearer token was attached this run
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(req)
}

// Run fetches all servers concurrently, writes snapshots for reachable ones,
// and records per-server status at <root>/data/status/<date>.json.
func Run(root string, cfg *config.Config, date string) ([]Status, error) {
	statuses := make([]Status, len(cfg.Servers))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for i, srv := range cfg.Servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			statuses[i] = fetchOne(root, srv, date)
		}()
	}
	wg.Wait()

	sort.Slice(statuses, func(i, j int) bool { return statuses[i].Server < statuses[j].Server })
	dir := filepath.Join(root, "data", "status")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return statuses, err
	}
	b, err := json.MarshalIndent(statuses, "", "  ")
	if err != nil {
		return statuses, err
	}
	return statuses, os.WriteFile(filepath.Join(dir, date+".json"), append(b, '\n'), 0o644)
}

func fetchOne(root string, srv config.Server, date string) Status {
	st := Status{Server: srv.Name, URL: srv.URL}

	httpClient := &http.Client{Timeout: perServerTimeout}
	if secret := srv.BearerSecretName(); secret != "" {
		if token := os.Getenv(secret); token != "" {
			httpClient.Transport = &bearerTransport{token: token, base: http.DefaultTransport}
			st.Authed = true
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), perServerTimeout)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-drift-watch", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             srv.URL,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		st.Status, st.Detail = classifyErr(err)
		return st
	}
	defer session.Close()

	var tools []*mcp.Tool
	var cursor string
	for page := 0; page < 50; page++ {
		res, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			st.Status, st.Detail = classifyErr(err)
			st.Detail = "tools/list: " + st.Detail
			return st
		}
		tools = append(tools, res.Tools...)
		cursor = res.NextCursor
		if cursor == "" {
			break
		}
	}

	snap := snapshot.New(srv.Name, srv.URL, date, session.InitializeResult(), tools)
	if _, err := snap.Write(root); err != nil {
		st.Status = "unreachable"
		st.Detail = "write failed: " + err.Error()
		return st
	}
	st.Status = "ok"
	st.ToolCount = len(tools)
	return st
}

// classifyErr maps a connect/list error to an honest status. Error text from
// the SDK contains the HTTP status but never request headers, so no credential
// can leak into Detail.
func classifyErr(err error) (status, detail string) {
	msg := err.Error()
	if len(msg) > 200 {
		msg = msg[:200]
	}
	lower := strings.ToLower(msg)
	if strings.Contains(msg, "401") || strings.Contains(msg, "403") ||
		strings.Contains(lower, "unauthorized") || strings.Contains(lower, "forbidden") {
		return "auth-required", msg
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "unreachable", "timeout after " + perServerTimeout.String()
	}
	return "unreachable", msg
}

// Summarize renders the run for logs (no secrets: only names, URLs, statuses).
func Summarize(statuses []Status) string {
	var b strings.Builder
	counts := map[string]int{}
	for _, s := range statuses {
		counts[s.Status]++
		extra := ""
		if s.Status == "ok" {
			extra = fmt.Sprintf(" (%d tools)", s.ToolCount)
		} else if s.Detail != "" {
			extra = " — " + s.Detail
		}
		if s.Authed {
			extra += " [bearer]"
		}
		fmt.Fprintf(&b, "%-16s %-14s %s%s\n", s.Server, s.Status, s.URL, extra)
	}
	fmt.Fprintf(&b, "total: %d ok, %d auth-required, %d unreachable\n",
		counts["ok"], counts["auth-required"], counts["unreachable"])
	return b.String()
}

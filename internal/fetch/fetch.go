// Package fetch performs the snapshot-only daily run: initialize + paginated
// tools/list per server via the official MCP Go SDK, one snapshot file per
// server per day, plus an honest per-run status record.
package fetch

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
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

type authTransport struct {
	// value is the full Authorization header value (e.g. "Bearer <token>").
	// It exists only in memory; nothing in this package formats it into
	// errors, logs, or files.
	value string
	base  http.RoundTripper
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", t.value)
	return t.base.RoundTrip(req)
}

// authorization resolves a server's auth config to an Authorization header
// value. Returns "" (unauthenticated attempt) when the needed secrets are not
// set. A mint failure returns an error that carries only an HTTP status code,
// never a response body.
func authorization(srv config.Server) (value string, err error) {
	kind, secretName := srv.AuthParts()
	switch kind {
	case "none":
		return "", nil
	case "bearer", "sentry-bearer":
		v := os.Getenv(secretName)
		if v == "" {
			return "", nil
		}
		scheme := "Bearer"
		if kind == "sentry-bearer" {
			scheme = "Sentry-Bearer"
		}
		return scheme + " " + v, nil
	case "basic":
		v := os.Getenv(secretName)
		if v == "" {
			return "", nil
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(v)), nil
	case "paypal-client-credentials", "paypal-sandbox-client-credentials":
		id, secret := os.Getenv("MCP_PAYPAL_CLIENT_ID"), os.Getenv("MCP_PAYPAL_CLIENT_SECRET")
		if id == "" || secret == "" {
			return "", nil
		}
		host := "api-m.paypal.com"
		if kind == "paypal-sandbox-client-credentials" {
			host = "api-m.sandbox.paypal.com"
		}
		tok, err := mintPayPal(host, id, secret)
		if err != nil {
			return "", err
		}
		return "Bearer " + tok, nil
	case "plaid-client-credentials":
		id, secret := os.Getenv("MCP_PLAID_CLIENT_ID"), os.Getenv("MCP_PLAID_SECRET")
		if id == "" || secret == "" {
			return "", nil
		}
		tok, err := mintPlaid(id, secret)
		if err != nil {
			return "", err
		}
		return "Bearer " + tok, nil
	}
	return "", fmt.Errorf("unknown auth kind %q", kind) // unreachable: config.Load validates
}

// mintPayPal exchanges REST-app client credentials for a short-lived access
// token (developer.paypal.com/api/rest/authentication, ~8h TTL). host selects
// the live vs sandbox environment; credentials are environment-specific.
func mintPayPal(host, id, secret string) (string, error) {
	req, _ := http.NewRequest("POST", "https://"+host+"/v1/oauth2/token",
		strings.NewReader("grant_type=client_credentials"))
	req.SetBasicAuth(id, secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return mintToken(req)
}

// mintPlaid exchanges dashboard credentials for a 15-minute token with the
// mcp:dashboard scope (plaid.com/docs/resources/mcp). Minted fresh per run.
func mintPlaid(id, secret string) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"client_id":     id,
		"client_secret": secret,
		"grant_type":    "client_credentials",
		"scope":         "mcp:dashboard",
	})
	req, _ := http.NewRequest("POST", "https://production.plaid.com/oauth/token", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	return mintToken(req)
}

func mintToken(req *http.Request) (string, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token mint failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token mint failed: HTTP %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.AccessToken == "" {
		return "", errors.New("token mint failed: no access_token in response")
	}
	return out.AccessToken, nil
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

	base := http.DefaultTransport
	if srv.CABundle != "" {
		pem, err := os.ReadFile(filepath.Join(root, srv.CABundle))
		if err != nil {
			st.Status = "unreachable"
			st.Detail = "ca_bundle: " + err.Error()
			return st
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			st.Status = "unreachable"
			st.Detail = "ca_bundle: no certificates parsed from " + srv.CABundle
			return st
		}
		base = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	}

	httpClient := &http.Client{Timeout: perServerTimeout, Transport: base}
	authValue, err := authorization(srv)
	if err != nil {
		st.Status = "auth-required"
		st.Detail = err.Error() // mint errors carry a status code only, never a body or secret
		return st
	}
	if authValue != "" {
		httpClient.Transport = &authTransport{value: authValue, base: base}
		st.Authed = true
	}

	ctx, cancel := context.WithTimeout(context.Background(), perServerTimeout)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-drift-watch", Version: "0.1.0"}, nil)
	var transport mcp.Transport = &mcp.StreamableClientTransport{
		Endpoint:             srv.URL,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}
	if srv.Transport == "sse" { // legacy HTTP+SSE servers (e.g. PayPal)
		transport = &mcp.SSEClientTransport{Endpoint: srv.URL, HTTPClient: httpClient}
	}
	session, err := client.Connect(ctx, transport, nil)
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

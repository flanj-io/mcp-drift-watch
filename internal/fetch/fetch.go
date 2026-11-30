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

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/discover"
	"github.com/flanj-io/mcp-drift-watch/internal/expand"
	"github.com/flanj-io/mcp-drift-watch/internal/probe"
	"github.com/flanj-io/mcp-drift-watch/internal/snapshot"
)

const perServerTimeout = 90 * time.Second

type Status struct {
	Server string `json:"server"`
	URL    string `json:"url"`
	// Status is the ORIGINAL three-value spelling (ok | auth-required |
	// unreachable). It is retained verbatim so the stored history stays
	// readable without being rewritten: every data/status/<date>.json since
	// 2026-08-24 carries it, and the report normalizes it. New analysis should
	// read Tier.
	Status string `json:"status"`
	// Tier is the reachability tier (config.TierOK and friends) — the finer
	// vocabulary the coverage dataset reports. It is always set.
	Tier string `json:"tier"`
	// Detail is a short error summary. It must never contain credentials;
	// tokens are only ever attached as an Authorization header by bearerTransport
	// and are never formatted into errors by this package.
	Detail    string `json:"detail,omitempty"`
	ToolCount int    `json:"toolCount,omitempty"`
	Authed    bool   `json:"authed"` // whether a bearer token was attached this run
	// ProtocolVersionHeader is the Mcp-Protocol-Version RESPONSE header seen
	// during the exchange, when the server sent one. It is independent
	// evidence for the version census: the negotiated version in the snapshot
	// is what the SDK settled on, this is what the transport declared.
	ProtocolVersionHeader string `json:"protocolVersionHeader,omitempty"`
	// Discover records the UNAUTHENTICATED server/discover attempt made when
	// tools/list did not return a catalog. Nil when tools/list succeeded — a
	// server that answered is not probed again.
	Discover *DiscoverRecord `json:"discover,omitempty"`
	// MetaGated is set for a server with a `discovery:` block: the ok tier's
	// sub-tier meta_gated_expanded | meta_gated_partial |
	// meta_gated_unexpanded (brief §2.5). Internal: the share of meta-gated
	// servers is tracked, never published.
	MetaGated string `json:"meta_gated,omitempty"`
	// MetaReason says why the catalog is partial or unexpanded.
	MetaReason string `json:"meta_reason,omitempty"`
	// DiscoveryRequests / DiscoveryBudget are the run's request count against
	// the server's politeness budget — every request, surface included.
	DiscoveryRequests int `json:"discovery_requests,omitempty"`
	DiscoveryBudget   int `json:"discovery_budget,omitempty"`
}

// Meta-gated sub-tiers of the ok tier.
const (
	MetaGatedExpanded   = "meta_gated_expanded"
	MetaGatedPartial    = "meta_gated_partial"
	MetaGatedUnexpanded = "meta_gated_unexpanded"
)

// DiscoverRecord is the stored outcome of one server/discover attempt. It
// mirrors discover.Result; the JSON shape is the seam, so the report module
// reads these fields without importing this package.
type DiscoverRecord struct {
	Outcome           string   `json:"outcome"`
	Detail            string   `json:"detail,omitempty"`
	HTTPStatus        int      `json:"httpStatus,omitempty"`
	SupportedVersions []string `json:"supportedVersions,omitempty"`
	HeaderVersion     string   `json:"headerVersion,omitempty"`
	ServerName        string   `json:"serverName,omitempty"`
	ServerVersion     string   `json:"serverVersion,omitempty"`
	Capabilities      []string `json:"capabilities,omitempty"`
	JSONRPCCode       int      `json:"jsonrpcCode,omitempty"`
}

// versionTransport records the Mcp-Protocol-Version RESPONSE header without
// touching the request. It wraps whatever transport it is given, so it sits
// outside authTransport and never sees a credential it did not already carry.
type versionTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	seen string
}

func (t *versionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if resp != nil {
		if v := resp.Header.Get(discover.Header); v != "" {
			t.mu.Lock()
			if t.seen == "" {
				t.seen = v
			}
			t.mu.Unlock()
		}
	}
	return resp, err
}

func (t *versionTransport) version() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.seen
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

// newBaseTransport builds every connection the daily fetch makes to a watched
// server. It refuses private, loopback and link-local addresses, so a watched
// hostname that is repointed at one (for instance the runner's metadata
// service) is never contacted. Tests swap in plainTransport to reach httptest.
var newBaseTransport = probe.PublicTransport

func plainTransport(tlsCfg *tls.Config) http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if tlsCfg != nil {
		t.TLSClientConfig = tlsCfg
	}
	return t
}

func fetchOne(root string, srv config.Server, date string) Status {
	st := Status{Server: srv.Name, URL: srv.URL}

	var tlsCfg *tls.Config
	if srv.CABundle != "" {
		pem, err := os.ReadFile(filepath.Join(root, srv.CABundle))
		if err != nil {
			return fail(st, config.TierUnreachable, "ca_bundle: "+err.Error())
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fail(st, config.TierUnreachable, "ca_bundle: no certificates parsed from "+srv.CABundle)
		}
		tlsCfg = &tls.Config{RootCAs: pool}
	}
	base := newBaseTransport(tlsCfg)

	// The version recorder wraps the raw transport, so the unauthenticated
	// discover client below can reuse `base` without inheriting a credential.
	versions := &versionTransport{base: base}
	httpClient := &http.Client{Timeout: perServerTimeout, Transport: versions}
	authValue, err := authorization(srv)
	if err != nil {
		// mint errors carry a status code only, never a body or secret
		return fail(st, config.TierAuthRequired, err.Error())
	}
	if authValue != "" {
		versions.base = &authTransport{value: authValue, base: base}
		st.Authed = true
	}

	// discoverFallback runs the unauthenticated server/discover probe and
	// folds its outcome into the status. It is called on every path where
	// tools/list did not produce a catalog — that is the whole point: a server
	// that refuses the tool surface may still identify itself.
	discoverFallback := func(st Status, tier, detail string) Status {
		st = fail(st, tier, detail)
		st.ProtocolVersionHeader = versions.version()

		dctx, dcancel := context.WithTimeout(context.Background(), perServerTimeout)
		defer dcancel()
		// Deliberately NOT httpClient: discover measures what an anonymous
		// caller can learn, so it must never carry this server's credential.
		anon := &http.Client{Timeout: perServerTimeout, Transport: base}
		d := discover.Probe(dctx, srv.URL, anon)

		st.Discover = &DiscoverRecord{
			Outcome: string(d.Outcome), Detail: d.Detail, HTTPStatus: d.HTTPStatus,
			SupportedVersions: d.SupportedVersions, HeaderVersion: d.HeaderVersion,
			ServerName: d.ServerName, ServerVersion: d.ServerVersion,
			Capabilities: d.Capabilities, JSONRPCCode: d.JSONRPCCode,
		}
		if st.ProtocolVersionHeader == "" {
			st.ProtocolVersionHeader = d.HeaderVersion
		}
		st.Tier = tierAfterDiscover(tier, d.Outcome)
		return st
	}

	// A meta-gated server's run is bounded by the politeness budget, which
	// counts EVERY request — the surface included — so the one Budget wraps
	// the whole client. Ordinary servers are not budgeted: their request
	// pattern is unchanged by this feature.
	var budget *expand.Budget
	if srv.Discovery != nil {
		budget = &expand.Budget{Base: httpClient.Transport, Limit: srv.Discovery.EffectiveBudget()}
		httpClient = &http.Client{Timeout: perServerTimeout, Transport: budget}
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
		tier, detail := classifyErr(err)
		return discoverFallback(st, tier, detail)
	}
	defer session.Close()

	var tools []*mcp.Tool
	var cursor string
	for page := 0; page < 50; page++ {
		res, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			tier, detail := classifyErr(err)
			return discoverFallback(st, tier, "tools/list: "+detail)
		}
		tools = append(tools, res.Tools...)
		cursor = res.NextCursor
		if cursor == "" {
			break
		}
	}

	snap := snapshot.New(srv.Name, srv.URL, date, session.InitializeResult(), tools)
	if srv.Discovery != nil {
		// Expansion dials on the same Budget. It never carries a credential:
		// expand.Run refuses to expand an authed connection before dialling.
		dial := func(ctx context.Context, endpoint string, headers map[string]string) (*mcp.ClientSession, error) {
			hc := &http.Client{Timeout: perServerTimeout, Transport: headerTransport{base: budget, headers: headers}}
			c := mcp.NewClient(&mcp.Implementation{Name: "mcp-drift-watch", Version: "0.1.0"}, nil)
			return c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, DisableStandaloneSSE: true}, nil)
		}
		res := expand.Run(ctx, srv, session, dial, budget, snapshot.PreviousExpandedNames(root, srv.Name), st.Authed)
		snap.Expanded = &res
		st.MetaGated, st.MetaReason = metaTier(res.Completeness), res.Reason
		st.DiscoveryRequests, st.DiscoveryBudget = res.Requests, res.Budget
	}
	if _, err := snap.Write(root); err != nil {
		// A write failure is ours, not the server's: it says nothing about
		// reachability, so it does not trigger a discover probe.
		return fail(st, config.TierUnreachable, "write failed: "+err.Error())
	}
	st.Status, st.Tier = "ok", config.TierOK
	st.ToolCount = len(tools)
	st.ProtocolVersionHeader = versions.version()
	return st
}

// fail stamps a non-ok tier and its legacy status spelling onto a Status.
// Keeping the mapping in one place is what stops the two vocabularies from
// drifting apart as tiers are added.
func fail(st Status, tier, detail string) Status {
	st.Tier, st.Detail = tier, detail
	st.Status = legacyStatus(tier)
	return st
}

// legacyStatus maps a tier onto the original three-value spelling still
// written to data/status/<date>.json. discover_only and unsupported are both
// "unreachable" in the old vocabulary — which is exactly the conflation the
// tiers exist to undo, so the tier is the field to read.
func legacyStatus(tier string) string {
	switch tier {
	case config.TierOK:
		return "ok"
	case config.TierAuthRequired:
		return "auth-required"
	}
	return "unreachable"
}

// tierAfterDiscover folds a discover outcome into the tier that tools/list
// produced. tools/list is the primary measurement; discover can only refine
// what it could not answer.
//
// The one upgrade is discover_only: tools/list gave us nothing, discover
// answered, so the server is alive and identifiable — including when
// tools/list was gated, because "gated but self-describing" is the more
// specific finding and the tier list is ordered by specificity. Otherwise an
// auth refusal on either call stays auth_required: the server is gated, and
// which call proved it does not change the finding.
func tierAfterDiscover(tier string, outcome discover.Outcome) string {
	if outcome == discover.OK {
		return config.TierDiscoverOnly
	}
	if tier == config.TierAuthRequired || outcome == discover.AuthRequired {
		return config.TierAuthRequired
	}
	if tier == config.TierUnsupported || outcome == discover.Unsupported {
		return config.TierUnsupported
	}
	return config.TierUnreachable
}

// classifyErr maps a connect/list error to a reachability tier. Error text
// from the SDK contains the HTTP status but never request headers, so no
// credential can leak into the detail.
func classifyErr(err error) (tier, detail string) {
	msg := err.Error()
	if len(msg) > 200 {
		msg = msg[:200]
	}
	lower := strings.ToLower(msg)
	if strings.Contains(msg, "401") || strings.Contains(msg, "403") ||
		strings.Contains(lower, "unauthorized") || strings.Contains(lower, "forbidden") {
		return config.TierAuthRequired, msg
	}
	// A live server that rejects the method or the revision: -32601 method not
	// found, or SEP-2575's -32022 unsupported protocol version.
	if strings.Contains(msg, "-32601") || strings.Contains(msg, "-32022") ||
		strings.Contains(lower, "method not found") ||
		strings.Contains(lower, "unsupported protocol version") {
		return config.TierUnsupported, msg
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return config.TierUnreachable, "timeout after " + perServerTimeout.String()
	}
	return config.TierUnreachable, msg
}

// Summarize renders the run for logs (no secrets: only names, URLs, tiers).
func Summarize(statuses []Status) string {
	var b strings.Builder
	counts := map[string]int{}
	discoverAttempted, discoverAnswered := 0, 0
	for _, s := range statuses {
		counts[s.Tier]++
		extra := ""
		if s.Tier == config.TierOK {
			extra = fmt.Sprintf(" (%d tools)", s.ToolCount)
		} else if s.Detail != "" {
			extra = " — " + s.Detail
		}
		if s.Authed {
			extra += " [bearer]"
		}
		if s.Discover != nil {
			discoverAttempted++
			if s.Discover.Outcome == string(discover.OK) {
				discoverAnswered++
			}
			extra += " {discover: " + s.Discover.Outcome + "}"
		}
		fmt.Fprintf(&b, "%-16s %-14s %s%s\n", s.Server, s.Tier, s.URL, extra)
	}
	fmt.Fprintf(&b, "total: %d ok, %d discover_only, %d auth_required, %d unsupported, %d unreachable\n",
		counts[config.TierOK], counts[config.TierDiscoverOnly], counts[config.TierAuthRequired],
		counts[config.TierUnsupported], counts[config.TierUnreachable])
	// The discover yield is stated even when it is zero: a zero yield is the
	// finding that justifies looking at credentialed fetch later.
	fmt.Fprintf(&b, "server/discover: attempted on %d non-ok servers, answered by %d\n",
		discoverAttempted, discoverAnswered)
	return b.String()
}

// metaTier maps an expansion's completeness onto the ok tier's sub-tier.
func metaTier(completeness string) string {
	switch completeness {
	case expand.Complete:
		return MetaGatedExpanded
	case expand.Partial:
		return MetaGatedPartial
	}
	return MetaGatedUnexpanded
}

// headerTransport adds fixed headers (a connection-time selector) to every
// request.
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 {
		r = r.Clone(r.Context())
		for k, v := range t.headers {
			r.Header.Set(k, v)
		}
	}
	return t.base.RoundTrip(r)
}

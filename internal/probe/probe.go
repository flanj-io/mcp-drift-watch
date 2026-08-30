// Package probe performs one-shot UNAUTHENTICATED discovery against candidate
// MCP endpoints, so a candidate list can be triaged before anything is
// promoted into servers.yaml.
//
// It answers one question per candidate: does `tools/list` work with no
// credentials at all? The three verdicts are reachable / auth_required / dead,
// and the split between them is deliberately precise: a 401, a 403 or an OAuth
// challenge means the endpoint is ALIVE and refusing us, which is a different
// fact from a timeout or a dead host, and REPORT.md's footer counts the two
// separately.
//
// This package never reads a secret and never attaches an Authorization
// header — measuring authenticated reachability is the daily fetcher's job
// (internal/fetch), not discovery's. It also never writes servers.yaml;
// promotion is a human review step over the JSON this emits.
package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

// Verdict is the probe's answer for one candidate.
type Verdict string

const (
	// Reachable: initialize + tools/list both answered with no credentials.
	Reachable Verdict = "reachable"
	// AuthRequired: the endpoint answered and refused (401/403/OAuth challenge).
	AuthRequired Verdict = "auth_required"
	// Dead: we never got an MCP answer (transport failure, timeout, wrong path).
	Dead Verdict = "dead"
)

// Reason is the stable sub-classification behind a Verdict.
type Reason string

const (
	ReasonOK Reason = "ok"

	// auth_required reasons — the endpoint is live and refusing.
	ReasonOAuthChallenge Reason = "oauth-challenge"  // WWW-Authenticate names OAuth protected-resource metadata
	ReasonWWWAuth        Reason = "www-authenticate" // WWW-Authenticate challenge without resource metadata
	ReasonHTTP401        Reason = "http-401"         // bare 401, no challenge header
	ReasonHTTP403        Reason = "http-403"

	// dead reasons — no MCP answer at all.
	ReasonTimeout     Reason = "timeout"
	ReasonDNS         Reason = "dns"
	ReasonTLS         Reason = "tls"
	ReasonConnRefused Reason = "connection-refused"
	ReasonHTTPStatus  Reason = "http-status" // answered HTTP, but not 2xx and not an auth refusal
	ReasonTransport   Reason = "transport"   // some other network-level failure
	ReasonProtocol    Reason = "protocol"    // spoke HTTP fine, but did not speak MCP
)

// Candidate is one endpoint to probe. Transport may be empty, in which case
// the probe tries streamable-http and then legacy SSE.
type Candidate struct {
	Name      string `yaml:"name" json:"name"`
	URL       string `yaml:"url" json:"url"`
	Transport string `yaml:"transport,omitempty" json:"transport,omitempty"`
	Source    string `yaml:"source,omitempty" json:"source,omitempty"`
	CABundle  string `yaml:"ca_bundle,omitempty" json:"ca_bundle,omitempty"`
	// InSeed marks a candidate that is already in servers.yaml, so a probe run
	// re-verifies the existing list on the same footing as new candidates.
	InSeed bool `yaml:"in_seed,omitempty" json:"in_seed"`
}

type CandidateFile struct {
	Candidates []Candidate `yaml:"candidates"`
}

// Result is one row of the machine-readable probe output.
type Result struct {
	Name      string  `json:"name"`
	URL       string  `json:"url"`
	Transport string  `json:"transport"`
	Verdict   Verdict `json:"verdict"`
	Reason    Reason  `json:"reason"`
	// HTTPStatus is the status that decided the verdict (0 when none applies).
	HTTPStatus int    `json:"http_status,omitempty"`
	Detail     string `json:"detail,omitempty"`
	// AuthChallenge is the raw WWW-Authenticate value, when the server sent one.
	AuthChallenge string `json:"auth_challenge,omitempty"`

	// Facts below are populated only for reachable candidates.
	ToolCount             int    `json:"tool_count"`
	ToolsWithOutputSchema int    `json:"tools_with_output_schema"`
	AnyOutputSchema       bool   `json:"any_output_schema"`
	ProtocolVersion       string `json:"protocol_version,omitempty"`
	ServerName            string `json:"server_name,omitempty"`
	ServerVersion         string `json:"server_version,omitempty"`
	ListChangedDeclared   bool   `json:"list_changed_declared"`

	Source string `json:"source,omitempty"`
	InSeed bool   `json:"in_seed"`
}

// Report is the whole probe run, written verbatim as the JSON artifact.
type Report struct {
	Date         string   `json:"date"`
	Candidates   int      `json:"candidates"`
	Reachable    int      `json:"reachable"`
	AuthRequired int      `json:"auth_required"`
	Dead         int      `json:"dead"`
	Rejected     int      `json:"rejected"`
	Results      []Result `json:"results"`
}

type Options struct {
	Timeout     time.Duration
	Concurrency int
	// Hardened enforces the front-door URL policy (see harden.go): https-only,
	// no credentials in the URL, public-unicast addresses only (checked on
	// every resolved address and pinned at dial time), redirects capped and
	// re-validated per hop. cmd/probe always sets it; only tests run without.
	Hardened bool
}

const (
	defaultTimeout     = 45 * time.Second
	defaultConcurrency = 8
	maxDetail          = 200
)

// LoadCandidates reads a candidates YAML file.
func LoadCandidates(path string) ([]Candidate, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f CandidateFile
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	seen := map[string]bool{}
	for i, c := range f.Candidates {
		if c.Name == "" || c.URL == "" {
			return nil, fmt.Errorf("%s: candidate %d missing name or url", path, i)
		}
		if seen[c.Name] {
			return nil, fmt.Errorf("%s: duplicate candidate name %q", path, c.Name)
		}
		seen[c.Name] = true
	}
	return f.Candidates, nil
}

// observation is what one probe attempt saw at the HTTP and SDK layers.
// verdictFor turns it into a verdict; keeping the two apart is what makes the
// classification testable without a network.
type observation struct {
	ok          bool         // initialize + tools/list both succeeded
	authStatus  int          // 401 or 403 seen on any response (0 if none)
	otherStatus int          // last non-2xx status that was neither 401 nor 403
	wwwAuth     string       // WWW-Authenticate header value, if any response carried one
	netErr      error        // transport-level error observed by the round tripper
	ctxErr      error        // context error, if the attempt's deadline fired
	sdkErr      error        // error returned by the MCP SDK
	policyErr   *PolicyError // hardened-path rejection, recorded at dial or redirect time
}

// verdictFor maps an observation to (verdict, reason, deciding HTTP status,
// detail).
//
// Precedence is deliberate: an auth refusal outranks everything else because
// it proves the endpoint is live and speaking, which is the distinction the
// report footer is built on. Only after that do transport failures get sorted
// into timeout / DNS / TLS / refused / other.
func verdictFor(o observation) (Verdict, Reason, int, string) {
	if o.ok {
		return Reachable, ReasonOK, 0, ""
	}

	// --- we refused by policy --------------------------------------------
	// A rejection outranks whatever the wire said: the probe stopped talking,
	// so nothing observed may upgrade the verdict.
	if o.policyErr != nil {
		return Rejected, o.policyErr.Reason, 0, truncate(o.policyErr.Detail)
	}

	// --- the endpoint answered and refused -------------------------------
	if o.wwwAuth != "" {
		reason := ReasonWWWAuth
		if strings.Contains(strings.ToLower(o.wwwAuth), "resource_metadata") {
			reason = ReasonOAuthChallenge
		}
		return AuthRequired, reason, o.authStatus, truncate(o.wwwAuth)
	}
	switch o.authStatus {
	case http.StatusUnauthorized:
		return AuthRequired, ReasonHTTP401, 401, errText(o)
	case http.StatusForbidden:
		return AuthRequired, ReasonHTTP403, 403, errText(o)
	}

	// --- we never got an answer ------------------------------------------
	errs := make([]error, 0, 3)
	for _, e := range []error{o.ctxErr, o.netErr, o.sdkErr} {
		if e != nil {
			errs = append(errs, e)
		}
	}
	anyIs := func(target error) bool {
		for _, e := range errs {
			if errors.Is(e, target) {
				return true
			}
		}
		return false
	}

	if anyIs(context.DeadlineExceeded) || anyTimeout(errs) {
		return Dead, ReasonTimeout, 0, errText(o)
	}
	var dnsErr *net.DNSError
	for _, e := range errs {
		if errors.As(e, &dnsErr) {
			return Dead, ReasonDNS, 0, errText(o)
		}
	}
	if anyTLS(errs) {
		return Dead, ReasonTLS, 0, errText(o)
	}
	if anyIs(syscall.ECONNREFUSED) {
		return Dead, ReasonConnRefused, 0, errText(o)
	}
	if o.otherStatus != 0 {
		return Dead, ReasonHTTPStatus, o.otherStatus, errText(o)
	}
	if o.netErr != nil {
		return Dead, ReasonTransport, 0, errText(o)
	}
	return Dead, ReasonProtocol, 0, errText(o)
}

func anyTimeout(errs []error) bool {
	for _, e := range errs {
		var ne net.Error
		if errors.As(e, &ne) && ne.Timeout() {
			return true
		}
	}
	return false
}

func anyTLS(errs []error) bool {
	for _, e := range errs {
		var (
			unknownAuthority x509.UnknownAuthorityError
			hostnameErr      x509.HostnameError
			invalidErr       x509.CertificateInvalidError
			recordErr        tls.RecordHeaderError
			alert            *tls.CertificateVerificationError
		)
		if errors.As(e, &unknownAuthority) || errors.As(e, &hostnameErr) ||
			errors.As(e, &invalidErr) || errors.As(e, &recordErr) || errors.As(e, &alert) {
			return true
		}
	}
	return false
}

func errText(o observation) string {
	for _, e := range []error{o.sdkErr, o.netErr, o.ctxErr} {
		if e != nil {
			return truncate(e.Error())
		}
	}
	return ""
}

func truncate(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > maxDetail {
		return s[:maxDetail]
	}
	return s
}

// watchTransport records the HTTP-level facts verdictFor needs. It only reads
// response metadata; it never adds a request header (see the package comment).
type watchTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	obs  observation
}

func (t *watchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.obs.netErr = err
		return resp, err
	}
	if v := resp.Header.Get("WWW-Authenticate"); v != "" && t.obs.wwwAuth == "" {
		t.obs.wwwAuth = v
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		t.obs.authStatus = resp.StatusCode
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		t.obs.otherStatus = resp.StatusCode
	}
	return resp, err
}

func (t *watchTransport) snapshot() observation {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.obs
}

// recordPolicy keeps the FIRST hardened-path rejection: it is the one that
// stopped the attempt, and later noise must not overwrite its reason.
func (t *watchTransport) recordPolicy(p *PolicyError) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.obs.policyErr == nil {
		t.obs.policyErr = p
	}
}

// Run probes every candidate concurrently and returns the full report.
func Run(root string, cands []Candidate, date string, opts Options) *Report {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = defaultConcurrency
	}

	results := make([]Result, len(cands))
	var wg sync.WaitGroup
	sem := make(chan struct{}, opts.Concurrency)
	for i, c := range cands {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = probeOne(root, c, opts)
		}()
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	rep := &Report{Date: date, Candidates: len(results), Results: results}
	for _, r := range results {
		switch r.Verdict {
		case Reachable:
			rep.Reachable++
		case AuthRequired:
			rep.AuthRequired++
		case Dead:
			rep.Dead++
		case Rejected:
			rep.Rejected++
		}
	}
	return rep
}

// rank orders verdicts best-first, so a transport fallback can keep the most
// informative of two attempts.
func rank(v Verdict) int {
	switch v {
	case Reachable:
		return 0
	case AuthRequired:
		return 1
	case Rejected:
		// A policy rejection beats Dead: "we refused" carries more information
		// than "nothing answered", and it is the security-relevant fact.
		return 2
	}
	return 3
}

// probeOne tries the candidate's declared transport, or — when it declares
// none — streamable-http and then legacy SSE, keeping the better verdict. Some
// vendors still only answer on the legacy path, and a candidate that answers
// either way is reachable.
func probeOne(root string, c Candidate, opts Options) Result {
	if opts.Hardened {
		// Static policy rejections short-circuit before any network I/O; the
		// resolved-address and per-hop checks live inside the hardened client.
		if perr := ValidateURL(c.URL); perr != nil {
			return Result{
				Name: c.Name, URL: c.URL, Transport: c.Transport,
				Source: c.Source, InSeed: c.InSeed,
				Verdict: Rejected, Reason: perr.Reason, Detail: truncate(perr.Detail),
			}
		}
	}
	transports := []string{c.Transport}
	if c.Transport == "" {
		transports = []string{"streamable-http", "sse"}
	}
	var best Result
	for i, tr := range transports {
		got := attempt(root, c, tr, opts)
		if i == 0 || rank(got.Verdict) < rank(best.Verdict) {
			best = got
		}
		if best.Verdict == Reachable {
			break
		}
	}
	return best
}

func attempt(root string, c Candidate, transportKind string, opts Options) Result {
	res := Result{
		Name: c.Name, URL: c.URL, Transport: transportKind,
		Source: c.Source, InSeed: c.InSeed,
	}
	if transportKind == "" {
		res.Transport = "streamable-http"
	}

	base := http.DefaultTransport.(*http.Transport).Clone()
	if c.CABundle != "" {
		pem, err := os.ReadFile(filepath.Join(root, c.CABundle))
		if err != nil {
			res.Verdict, res.Reason, res.Detail = Dead, ReasonTLS, truncate("ca_bundle: "+err.Error())
			return res
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			res.Verdict, res.Reason, res.Detail = Dead, ReasonTLS, "ca_bundle: no certificates parsed"
			return res
		}
		base.TLSClientConfig = &tls.Config{RootCAs: pool}
	}

	watch := &watchTransport{base: base}
	httpClient := &http.Client{Timeout: opts.Timeout, Transport: watch}
	if opts.Hardened {
		base.DialContext = safeDialContext(watch.recordPolicy)
		httpClient.CheckRedirect = hardenedCheckRedirect(watch.recordPolicy)
	}

	ctx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-drift-watch-probe", Version: "0.1.0"}, nil)
	var transport mcp.Transport = &mcp.StreamableClientTransport{
		Endpoint:             c.URL,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}
	if res.Transport == "sse" {
		transport = &mcp.SSEClientTransport{Endpoint: c.URL, HTTPClient: httpClient}
	}

	finish := func(sdkErr error) Result {
		obs := watch.snapshot()
		obs.sdkErr = sdkErr
		obs.ctxErr = ctx.Err()
		v, reason, status, detail := verdictFor(obs)
		res.Verdict, res.Reason, res.HTTPStatus, res.Detail = v, reason, status, detail
		res.AuthChallenge = truncate(obs.wwwAuth)
		return res
	}

	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return finish(err)
	}
	defer session.Close()

	var tools []*mcp.Tool
	var cursor string
	for page := 0; page < 50; page++ {
		out, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return finish(fmt.Errorf("tools/list: %w", err))
		}
		tools = append(tools, out.Tools...)
		cursor = out.NextCursor
		if cursor == "" {
			break
		}
	}

	obs := watch.snapshot()
	obs.ok = true
	v, reason, status, detail := verdictFor(obs)
	res.Verdict, res.Reason, res.HTTPStatus, res.Detail = v, reason, status, detail
	res.ToolCount = len(tools)
	for _, t := range tools {
		if t.OutputSchema != nil {
			res.ToolsWithOutputSchema++
		}
	}
	res.AnyOutputSchema = res.ToolsWithOutputSchema > 0
	if init := session.InitializeResult(); init != nil {
		res.ProtocolVersion = init.ProtocolVersion
		if init.ServerInfo != nil {
			res.ServerName, res.ServerVersion = init.ServerInfo.Name, init.ServerInfo.Version
		}
		if init.Capabilities != nil && init.Capabilities.Tools != nil {
			res.ListChangedDeclared = init.Capabilities.Tools.ListChanged
		}
	}
	return res
}

// WriteJSON stores the machine-readable report. It deliberately does NOT touch
// servers.yaml: promotion is a reviewed step, not a side effect of discovery.
func WriteJSON(path string, rep *Report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// Table renders the run for human review, reachable first (those are the
// promotion candidates), then the refusals, then the dead.
func Table(rep *Report) string {
	rows := append([]Result(nil), rep.Results...)
	sort.SliceStable(rows, func(i, j int) bool {
		if ri, rj := rank(rows[i].Verdict), rank(rows[j].Verdict); ri != rj {
			return ri < rj
		}
		return rows[i].Name < rows[j].Name
	})

	var b strings.Builder
	fmt.Fprintf(&b, "%-28s %-13s %-17s %6s %6s %-7s %s\n",
		"CANDIDATE", "VERDICT", "REASON", "TOOLS", "OUTSCH", "IN-SEED", "URL")
	for _, r := range rows {
		tools, outsch := "—", "—"
		if r.Verdict == Reachable {
			tools = fmt.Sprint(r.ToolCount)
			outsch = "no"
			if r.AnyOutputSchema {
				outsch = fmt.Sprintf("%d", r.ToolsWithOutputSchema)
			}
		}
		seed := ""
		if r.InSeed {
			seed = "yes"
		}
		reason := string(r.Reason)
		if r.HTTPStatus != 0 && r.Reason != ReasonHTTP401 && r.Reason != ReasonHTTP403 {
			reason = fmt.Sprintf("%s(%d)", r.Reason, r.HTTPStatus)
		}
		fmt.Fprintf(&b, "%-28s %-13s %-17s %6s %6s %-7s %s\n",
			trunc(r.Name, 28), r.Verdict, trunc(reason, 17), tools, outsch, seed, r.URL)
	}
	fmt.Fprintf(&b, "\n%d candidates: %d reachable · %d auth_required · %d dead · %d rejected\n",
		rep.Candidates, rep.Reachable, rep.AuthRequired, rep.Dead, rep.Rejected)

	byReason := map[Reason]int{}
	for _, r := range rep.Results {
		if r.Verdict != Reachable {
			byReason[r.Reason]++
		}
	}
	if len(byReason) > 0 {
		keys := make([]string, 0, len(byReason))
		for k := range byReason {
			keys = append(keys, string(k))
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, byReason[Reason(k)]))
		}
		fmt.Fprintf(&b, "non-reachable by reason: %s\n", strings.Join(parts, " · "))
	}
	return b.String()
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

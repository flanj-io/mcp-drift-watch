package probe

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The hardened path exists because the front door (the -url flag and the
// probe-on-issue-open workflow) accepts STRANGER-SUPPLIED URLs. Without it, an
// issue-triggered probe is an SSRF gadget pointed at our own Actions runners.
// These tests pin the policy: https-only, no credentials in the URL, every
// resolved address must be public unicast, redirects capped and re-validated
// per hop.

// TestValidateURL pins the static (pre-network) policy checks.
func TestValidateURL(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want Reason // "" means accepted
	}{
		{"plain http", "http://mcp.example.com/mcp", ReasonURLScheme},
		{"ftp", "ftp://mcp.example.com/mcp", ReasonURLScheme},
		{"no scheme", "mcp.example.com/mcp", ReasonURLScheme},
		{"credentials in URL", "https://user:secret@mcp.example.com/mcp", ReasonURLCredentials},
		{"username only", "https://user@mcp.example.com/mcp", ReasonURLCredentials},
		{"unparseable", "https://%zz/", ReasonURLInvalid},
		{"empty host", "https:///mcp", ReasonURLInvalid},

		// Literal-IP hosts are range-checked before any network I/O.
		{"ipv4 loopback", "https://127.0.0.1/mcp", ReasonPrivateAddress},
		{"ipv6 loopback", "https://[::1]/mcp", ReasonPrivateAddress},
		{"rfc1918 10/8", "https://10.1.2.3/mcp", ReasonPrivateAddress},
		{"rfc1918 172.16/12", "https://172.16.0.1/mcp", ReasonPrivateAddress},
		{"rfc1918 192.168/16", "https://192.168.1.1/mcp", ReasonPrivateAddress},
		{"link-local (cloud metadata)", "https://169.254.169.254/latest/meta-data", ReasonPrivateAddress},
		{"ipv6 link-local", "https://[fe80::1]/mcp", ReasonPrivateAddress},
		{"ipv6 unique-local fc00::/7", "https://[fc00::1]/mcp", ReasonPrivateAddress},
		{"ipv6 unique-local fd00::/8", "https://[fd12:3456::1]/mcp", ReasonPrivateAddress},
		{"unspecified v4", "https://0.0.0.0/mcp", ReasonPrivateAddress},
		{"broadcast", "https://255.255.255.255/mcp", ReasonPrivateAddress},
		{"v4-mapped private v6", "https://[::ffff:10.0.0.1]/mcp", ReasonPrivateAddress},

		{"good hostname", "https://mcp.example.com/mcp", ""},
		{"good public literal", "https://93.184.216.34/mcp", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			perr := ValidateURL(tc.url)
			if tc.want == "" {
				if perr != nil {
					t.Fatalf("ValidateURL(%q) = %v, want accepted", tc.url, perr)
				}
				return
			}
			if perr == nil {
				t.Fatalf("ValidateURL(%q) accepted, want %s", tc.url, tc.want)
			}
			if perr.Reason != tc.want {
				t.Fatalf("ValidateURL(%q) reason = %s, want %s", tc.url, perr.Reason, tc.want)
			}
		})
	}
}

// TestVerdictForPolicy: a policy rejection outranks everything the wire said —
// we refused to (keep) talk(ing), so no observation from the endpoint may
// upgrade or downgrade the verdict.
func TestVerdictForPolicy(t *testing.T) {
	obs := observation{
		policyErr:   &PolicyError{Reason: ReasonPrivateAddress, Detail: "10.0.0.1 is not public"},
		authStatus:  401,
		otherStatus: 307,
		ctxErr:      context.DeadlineExceeded,
	}
	v, r, status, _ := verdictFor(obs)
	if v != Rejected || r != ReasonPrivateAddress || status != 0 {
		t.Fatalf("got (%s, %s, %d), want (%s, %s, 0)", v, r, status, Rejected, ReasonPrivateAddress)
	}
}

// TestHardenedRejectsBeforeNetwork: static rejections must short-circuit
// without any I/O — the URL below points at a port that would answer with a
// refused connection, and the verdict must still be Rejected, not Dead.
func TestHardenedRejectsBeforeNetwork(t *testing.T) {
	cands := []Candidate{
		{Name: "plain-http", URL: "http://127.0.0.1:1/mcp"},
		{Name: "creds", URL: "https://u:p@example.invalid/mcp"},
		{Name: "loopback", URL: "https://127.0.0.1:1/mcp"},
	}
	rep := Run(".", cands, "2026-08-30", Options{Timeout: time.Second, Concurrency: 3, Hardened: true})
	want := map[string]Reason{
		"plain-http": ReasonURLScheme,
		"creds":      ReasonURLCredentials,
		"loopback":   ReasonPrivateAddress,
	}
	for _, r := range rep.Results {
		if r.Verdict != Rejected {
			t.Errorf("%s: verdict = %s (reason %s), want %s", r.Name, r.Verdict, r.Reason, Rejected)
		}
		if r.Reason != want[r.Name] {
			t.Errorf("%s: reason = %s, want %s", r.Name, r.Reason, want[r.Name])
		}
	}
	if rep.Rejected != 3 {
		t.Errorf("report.Rejected = %d, want 3", rep.Rejected)
	}
}

// TestHardenedRejectsPrivateDNS: a hostname that RESOLVES to a private address
// is rejected at dial time — and one private address among several public ones
// is enough, because an attacker controls resolution order.
func TestHardenedRejectsPrivateDNS(t *testing.T) {
	prev := lookupIP
	lookupIP = func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.1")}, nil
	}
	t.Cleanup(func() { lookupIP = prev })

	rep := Run(".", []Candidate{{Name: "rebind", URL: "https://internal.example/mcp"}},
		"2026-08-30", Options{Timeout: 2 * time.Second, Concurrency: 1, Hardened: true})
	r := rep.Results[0]
	if r.Verdict != Rejected || r.Reason != ReasonPrivateAddress {
		t.Fatalf("got (%s, %s) detail=%q, want (%s, %s)",
			r.Verdict, r.Reason, r.Detail, Rejected, ReasonPrivateAddress)
	}
}

// allowLoopback lets the end-to-end hardened tests run against httptest
// servers, which necessarily listen on 127.0.0.1. Everything else about the
// policy stays live.
func allowLoopback(t *testing.T) {
	t.Helper()
	prev := ipCheck
	ipCheck = func(ip net.IP) *PolicyError {
		if ip.IsLoopback() {
			return nil
		}
		return prev(ip)
	}
	t.Cleanup(func() { ipCheck = prev })
}

// mcpTLSServer is mcpTestServer over TLS: the hardened path is https-only, so
// its end-to-end fixtures must speak it.
func mcpTLSServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "fixture-tls", Version: "9.9.9"}, nil)
	noop := func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	}
	s.AddTool(&mcp.Tool{
		Name:        "plain_tool",
		Description: "no output schema",
		InputSchema: map[string]any{"type": "object"},
	}, noop)
	s.AddTool(&mcp.Tool{
		Name:         "typed_tool",
		Description:  "declares an output schema",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}, noop)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// caBundle writes the test server's certificate where a Candidate's ca_bundle
// can find it, returning the root dir and the relative path.
func caBundle(t *testing.T, srv *httptest.Server) (string, string) {
	t.Helper()
	dir := t.TempDir()
	b := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, "ca.pem"
}

// TestHardenedHappyPath: a well-behaved https MCP server is still reachable
// through the hardened client — the hardening must not break the thing the
// probe exists to measure — and the custom-CA path composes with it.
func TestHardenedHappyPath(t *testing.T) {
	allowLoopback(t)
	srv := mcpTLSServer(t)
	root, ca := caBundle(t, srv)

	rep := Run(root, []Candidate{{Name: "good", URL: srv.URL, CABundle: ca}},
		"2026-08-30", Options{Timeout: 5 * time.Second, Concurrency: 1, Hardened: true})
	r := rep.Results[0]
	if r.Verdict != Reachable || r.Reason != ReasonOK {
		t.Fatalf("got (%s, %s) detail=%q, want (%s, %s)", r.Verdict, r.Reason, r.Detail, Reachable, ReasonOK)
	}
	if r.ToolCount != 2 || r.ToolsWithOutputSchema != 1 {
		t.Errorf("tools=%d withOutput=%d, want 2/1", r.ToolCount, r.ToolsWithOutputSchema)
	}
}

// TestHardenedRedirects: every redirect hop is re-validated against the same
// policy, and the hop count is capped.
func TestHardenedRedirects(t *testing.T) {
	allowLoopback(t)

	// A hop to a plain-http URL must be refused at the hop, before any dial.
	toHTTP := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://mcp.example.invalid/mcp", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(toHTTP.Close)

	// A hop carrying credentials must be refused.
	toCreds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://u:p@mcp.example.invalid/mcp", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(toCreds.Close)

	// A loop must die on the redirect ceiling, not run forever.
	var loopURL string
	loop := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, loopURL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(loop.Close)
	loopURL = loop.URL

	run := func(name string, srv *httptest.Server) Result {
		t.Helper()
		root, ca := caBundle(t, srv)
		rep := Run(root, []Candidate{{Name: name, URL: srv.URL, CABundle: ca}},
			"2026-08-30", Options{Timeout: 5 * time.Second, Concurrency: 1, Hardened: true})
		return rep.Results[0]
	}

	if r := run("to-http", toHTTP); r.Verdict != Rejected || r.Reason != ReasonURLScheme {
		t.Errorf("to-http: got (%s, %s) detail=%q, want (%s, %s)",
			r.Verdict, r.Reason, r.Detail, Rejected, ReasonURLScheme)
	}
	if r := run("to-creds", toCreds); r.Verdict != Rejected || r.Reason != ReasonURLCredentials {
		t.Errorf("to-creds: got (%s, %s) detail=%q, want (%s, %s)",
			r.Verdict, r.Reason, r.Detail, Rejected, ReasonURLCredentials)
	}
	if r := run("loop", loop); r.Verdict != Rejected || r.Reason != ReasonRedirectCeiling {
		t.Errorf("loop: got (%s, %s) detail=%q, want (%s, %s)",
			r.Verdict, r.Reason, r.Detail, Rejected, ReasonRedirectCeiling)
	}
}

// TestUnhardenedUnchanged: the curated-list path with Hardened unset keeps its
// old behavior — an http loopback fixture still probes fine. This is the seam
// the pre-existing verdict tests rely on.
func TestUnhardenedUnchanged(t *testing.T) {
	srv := mcpTestServer(t)
	rep := Run(".", []Candidate{{Name: "good", URL: srv.URL}},
		"2026-08-30", Options{Timeout: 5 * time.Second, Concurrency: 1})
	if r := rep.Results[0]; r.Verdict != Reachable {
		t.Fatalf("got %s (%s), want %s", r.Verdict, r.Reason, Reachable)
	}
}

// With a proxy configured (HTTPS_PROXY on a runner, say) the transport dials
// the proxy, and the proxy connects to the target, so the dial-time address
// check never sees the real destination. Every hardened transport must ignore
// proxy settings.
func TestHardenedTransportsIgnoreProxies(t *testing.T) {
	pt, ok := PublicTransport(nil).(*http.Transport)
	if !ok {
		t.Fatal("PublicTransport is not an *http.Transport")
	}
	if pt.Proxy != nil {
		t.Error("PublicTransport keeps a proxy, which bypasses the address check")
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	harden(base, func(*PolicyError) {})
	if base.Proxy != nil || base.DialContext == nil {
		t.Error("harden must drop the proxy and install the checked dialer")
	}
}

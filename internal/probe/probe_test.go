package probe

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestVerdictFor pins the classification contract. The auth_required reasons
// are load-bearing: "the server answered and refused" must never collapse into
// the same bucket as "we never got an answer" (REPORT.md's footer counts them
// separately, and a refusal is a live endpoint while a timeout may be a dead
// one).
func TestVerdictFor(t *testing.T) {
	dnsErr := &net.DNSError{Err: "no such host", Name: "nope.example", IsNotFound: true}
	refused := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	tlsErr := &net.OpError{Op: "remote error", Err: x509.UnknownAuthorityError{}}

	cases := []struct {
		name        string
		obs         observation
		wantVerdict Verdict
		wantReason  Reason
		wantStatus  int
	}{
		{
			name:        "successful initialize + tools/list",
			obs:         observation{ok: true},
			wantVerdict: Reachable, wantReason: ReasonOK,
		},
		{
			name: "MCP OAuth challenge — 401 naming protected-resource metadata",
			obs: observation{
				authStatus: 401,
				wwwAuth:    `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource"`,
				sdkErr:     errors.New("Unauthorized"),
			},
			wantVerdict: AuthRequired, wantReason: ReasonOAuthChallenge, wantStatus: 401,
		},
		{
			name: "plain WWW-Authenticate challenge, no resource metadata",
			obs: observation{
				authStatus: 401,
				wwwAuth:    `Bearer realm="mcp"`,
				sdkErr:     errors.New("Unauthorized"),
			},
			wantVerdict: AuthRequired, wantReason: ReasonWWWAuth, wantStatus: 401,
		},
		{
			name:        "bare 401, no challenge header",
			obs:         observation{authStatus: 401, sdkErr: errors.New("Unauthorized")},
			wantVerdict: AuthRequired, wantReason: ReasonHTTP401, wantStatus: 401,
		},
		{
			name:        "403 forbidden",
			obs:         observation{authStatus: 403, sdkErr: errors.New("Forbidden")},
			wantVerdict: AuthRequired, wantReason: ReasonHTTP403, wantStatus: 403,
		},
		{
			// A refusal outranks a timeout: the server demonstrably answered.
			name:        "401 then the session times out",
			obs:         observation{authStatus: 401, ctxErr: context.DeadlineExceeded},
			wantVerdict: AuthRequired, wantReason: ReasonHTTP401, wantStatus: 401,
		},
		{
			name:        "context deadline exceeded",
			obs:         observation{ctxErr: context.DeadlineExceeded, sdkErr: context.DeadlineExceeded},
			wantVerdict: Dead, wantReason: ReasonTimeout,
		},
		{
			name:        "DNS does not resolve",
			obs:         observation{netErr: dnsErr, sdkErr: dnsErr},
			wantVerdict: Dead, wantReason: ReasonDNS,
		},
		{
			name:        "TLS chain not trusted",
			obs:         observation{netErr: tlsErr, sdkErr: tlsErr},
			wantVerdict: Dead, wantReason: ReasonTLS,
		},
		{
			name:        "connection refused",
			obs:         observation{netErr: refused, sdkErr: refused},
			wantVerdict: Dead, wantReason: ReasonConnRefused,
		},
		{
			name:        "endpoint is gone",
			obs:         observation{otherStatus: 404, sdkErr: errors.New("404 Not Found")},
			wantVerdict: Dead, wantReason: ReasonHTTPStatus, wantStatus: 404,
		},
		{
			name:        "server error",
			obs:         observation{otherStatus: 502, sdkErr: errors.New("502 Bad Gateway")},
			wantVerdict: Dead, wantReason: ReasonHTTPStatus, wantStatus: 502,
		},
		{
			name:        "HTTP 200 but not an MCP server",
			obs:         observation{sdkErr: errors.New("invalid character '<' looking for beginning of value")},
			wantVerdict: Dead, wantReason: ReasonProtocol,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, r, status, _ := verdictFor(tc.obs)
			if v != tc.wantVerdict || r != tc.wantReason || status != tc.wantStatus {
				t.Fatalf("got (%s, %s, %d), want (%s, %s, %d)",
					v, r, status, tc.wantVerdict, tc.wantReason, tc.wantStatus)
			}
		})
	}
}

// mcpTestServer serves a real MCP server over streamable HTTP, so the probe is
// exercised end to end against the actual SDK handshake rather than a mock.
func mcpTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "9.9.9"}, nil)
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
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func statusServer(t *testing.T, code int, hdr map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestProbeEndToEnd drives Probe against live handlers: a real MCP server and
// the refusal/failure shapes the discovery run has to tell apart.
func TestProbeEndToEnd(t *testing.T) {
	good := mcpTestServer(t)
	oauth := statusServer(t, 401, map[string]string{
		"WWW-Authenticate": `Bearer resource_metadata="https://x.example/.well-known/oauth-protected-resource"`,
	})
	bare401 := statusServer(t, 401, nil)
	forbidden := statusServer(t, 403, nil)
	gone := statusServer(t, 404, nil)

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	t.Cleanup(slow.Close)

	// A listener we close immediately, so the port answers with RST.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusedURL := "http://" + ln.Addr().String()
	ln.Close()

	cands := []Candidate{
		{Name: "good", URL: good.URL},
		{Name: "oauth", URL: oauth.URL},
		{Name: "bare401", URL: bare401.URL},
		{Name: "forbidden", URL: forbidden.URL},
		{Name: "gone", URL: gone.URL},
		{Name: "slow", URL: slow.URL},
		{Name: "refused", URL: refusedURL},
	}

	rep := Run(".", cands, "2026-08-27", Options{Timeout: 700 * time.Millisecond, Concurrency: 4})

	byName := map[string]Result{}
	for _, r := range rep.Results {
		byName[r.Name] = r
	}

	want := map[string]struct {
		v Verdict
		r Reason
	}{
		"good":      {Reachable, ReasonOK},
		"oauth":     {AuthRequired, ReasonOAuthChallenge},
		"bare401":   {AuthRequired, ReasonHTTP401},
		"forbidden": {AuthRequired, ReasonHTTP403},
		"gone":      {Dead, ReasonHTTPStatus},
		"slow":      {Dead, ReasonTimeout},
		"refused":   {Dead, ReasonConnRefused},
	}
	for name, w := range want {
		got, ok := byName[name]
		if !ok {
			t.Fatalf("%s missing from report", name)
		}
		if got.Verdict != w.v || got.Reason != w.r {
			t.Errorf("%s: got (%s, %s) detail=%q, want (%s, %s)",
				name, got.Verdict, got.Reason, got.Detail, w.v, w.r)
		}
	}

	g := byName["good"]
	if g.ToolCount != 2 || g.ToolsWithOutputSchema != 1 || !g.AnyOutputSchema {
		t.Errorf("good: tools=%d withOutput=%d any=%v, want 2/1/true",
			g.ToolCount, g.ToolsWithOutputSchema, g.AnyOutputSchema)
	}
	if g.ServerName != "fixture" || g.ServerVersion != "9.9.9" {
		t.Errorf("good: serverInfo = %s/%s, want fixture/9.9.9", g.ServerName, g.ServerVersion)
	}

	if rep.Reachable != 1 || rep.AuthRequired != 3 || rep.Dead != 3 || rep.Candidates != 7 {
		t.Errorf("rollup = %d reachable / %d auth_required / %d dead of %d, want 1/3/3 of 7",
			rep.Reachable, rep.AuthRequired, rep.Dead, rep.Candidates)
	}
}

// TestProbeNeverSendsCredentials: the probe measures UNAUTHENTICATED
// reachability, so it must not attach an Authorization header even when the
// environment is full of the daily job's secrets.
func TestProbeNeverSendsCredentials(t *testing.T) {
	t.Setenv("MCP_STRIPE_TOKEN", "rk_test_do_not_send")
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawAuth = true
		}
		w.WriteHeader(401)
	}))
	t.Cleanup(srv.Close)

	Run(".", []Candidate{{Name: "x", URL: srv.URL}}, "2026-08-27",
		Options{Timeout: time.Second, Concurrency: 1})
	if sawAuth {
		t.Fatal("probe sent an Authorization header; it must probe unauthenticated")
	}
}

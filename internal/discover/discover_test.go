package discover

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

// classify is where every verdict is decided, so the table covers each branch
// without a network.
func TestClassify(t *testing.T) {
	okBody := `{"jsonrpc":"2.0","id":1,"result":{
		"supportedVersions":["2026-07-28","2025-11-25"],
		"capabilities":{"tools":{"listChanged":true},"resources":{}},
		"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"acme","version":"1.2.3"}}}}`

	tests := []struct {
		name   string
		status int
		header http.Header
		body   string
		want   Outcome
		check  func(t *testing.T, r Result)
	}{
		{
			name:   "ok result carries versions, capabilities and serverInfo",
			status: 200, header: hdr("Content-Type", "application/json", Header, "2026-07-28"),
			body: okBody, want: OK,
			check: func(t *testing.T, r Result) {
				if got := strings.Join(r.SupportedVersions, ","); got != "2026-07-28,2025-11-25" {
					t.Errorf("SupportedVersions = %q", got)
				}
				if got := strings.Join(r.Capabilities, ","); got != "resources,tools" {
					t.Errorf("Capabilities = %q, want sorted names", got)
				}
				if r.ServerName != "acme" || r.ServerVersion != "1.2.3" {
					t.Errorf("serverInfo = %q/%q", r.ServerName, r.ServerVersion)
				}
				if r.HeaderVersion != "2026-07-28" {
					t.Errorf("HeaderVersion = %q", r.HeaderVersion)
				}
				if r.HTTPStatus != 0 {
					t.Errorf("HTTPStatus = %d, want 0 on success", r.HTTPStatus)
				}
			},
		},
		{
			// The expected answer from a pre-2026-07-28 server: it speaks MCP,
			// it just has no discover. That is a positive census finding.
			name:   "method not found is unsupported, not unreachable",
			status: 200, header: hdr("Content-Type", "application/json"),
			body: `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"method not found"}}`,
			want: Unsupported,
			check: func(t *testing.T, r Result) {
				if r.JSONRPCCode != -32601 {
					t.Errorf("JSONRPCCode = %d", r.JSONRPCCode)
				}
			},
		},
		{
			name:   "unsupported protocol version is unsupported",
			status: 200, header: hdr("Content-Type", "application/json"),
			body: `{"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"nope"}}`,
			want: Unsupported,
		},
		{
			name:   "header mismatch is unsupported",
			status: 400, header: hdr("Content-Type", "application/json"),
			body: `{"jsonrpc":"2.0","id":1,"error":{"code":-32020,"message":"header"}}`,
			want: Unsupported,
			check: func(t *testing.T, r Result) {
				if r.HTTPStatus != 400 {
					t.Errorf("HTTPStatus = %d, want the deciding 400", r.HTTPStatus)
				}
			},
		},
		{
			name:   "401 is auth_required and outranks the body",
			status: 401, header: hdr("WWW-Authenticate", `Bearer resource_metadata="https://x/.well-known"`),
			body: `{"jsonrpc":"2.0","id":1,"result":{"supportedVersions":["2026-07-28"]}}`,
			want: AuthRequired,
			check: func(t *testing.T, r Result) {
				if r.HTTPStatus != 401 {
					t.Errorf("HTTPStatus = %d", r.HTTPStatus)
				}
				if !strings.Contains(r.Detail, "resource_metadata") {
					t.Errorf("Detail = %q, want the challenge", r.Detail)
				}
				if len(r.SupportedVersions) != 0 {
					t.Error("a refused request must not report versions")
				}
			},
		},
		{
			name:   "403 is auth_required",
			status: 403, header: hdr(), body: ``, want: AuthRequired,
		},
		{
			name:   "an unrelated JSON-RPC error is unreachable",
			status: 200, header: hdr("Content-Type", "application/json"),
			body: `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"boom"}}`,
			want: Unreachable,
		},
		{
			name:   "HTML from a misrouted endpoint is unreachable",
			status: 200, header: hdr("Content-Type", "text/html"),
			body: `<!doctype html><html>hi</html>`, want: Unreachable,
		},
		{
			name:   "404 is unreachable and keeps the status",
			status: 404, header: hdr("Content-Type", "text/plain"), body: `nope`,
			want: Unreachable,
			check: func(t *testing.T, r Result) {
				if r.HTTPStatus != 404 {
					t.Errorf("HTTPStatus = %d", r.HTTPStatus)
				}
			},
		},
		{
			name:   "a result-less, error-less envelope is unreachable",
			status: 200, header: hdr("Content-Type", "application/json"),
			body: `{"jsonrpc":"2.0","id":1}`, want: Unreachable,
		},
		{
			name:   "SSE-framed result is decoded",
			status: 200, header: hdr("Content-Type", "text/event-stream"),
			body: "event: message\ndata: " + compact(okBody) + "\n\n",
			want: OK,
			check: func(t *testing.T, r Result) {
				if len(r.SupportedVersions) != 2 {
					t.Errorf("SupportedVersions = %v", r.SupportedVersions)
				}
			},
		},
		{
			name:   "SSE with no data event is unreachable",
			status: 200, header: hdr("Content-Type", "text/event-stream"),
			body: ": keep-alive\n\n", want: Unreachable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classify(tt.status, tt.header, []byte(tt.body))
			if got.Outcome != tt.want {
				t.Fatalf("Outcome = %q, want %q (detail %q)", got.Outcome, tt.want, got.Detail)
			}
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

// A 2026-07-28 server rejects the call unless the header and the _meta field
// are both present and equal, so the request builder must keep them in step.
func TestRequestCarriesMatchingProtocolVersion(t *testing.T) {
	req, err := newRequest(context.Background(), "https://example.test/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get(Header); got != ProtocolVersion {
		t.Errorf("%s header = %q, want %q", Header, got, ProtocolVersion)
	}
	if got := req.Header.Get("Accept"); !strings.Contains(got, "text/event-stream") ||
		!strings.Contains(got, "application/json") {
		t.Errorf("Accept = %q, want both JSON and SSE", got)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Method string `json:"method"`
		Params struct {
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Method != "server/discover" {
		t.Errorf("method = %q", sent.Method)
	}
	if got := sent.Params.Meta[metaKeyProtocolVersion]; got != ProtocolVersion {
		t.Errorf("_meta %s = %v, want %q (must equal the header)", metaKeyProtocolVersion, got, ProtocolVersion)
	}
}

// The probe must never authenticate — that is the measurement it makes.
func TestProbeSendsNoAuthorizationHeader(t *testing.T) {
	var gotAuth, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotVersion = r.Header.Get(Header)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(Header, ProtocolVersion)
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"supportedVersions":["2026-07-28"],"capabilities":{}}}`)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := Probe(ctx, srv.URL, srv.Client())

	if res.Outcome != OK {
		t.Fatalf("Outcome = %q, want ok (detail %q)", res.Outcome, res.Detail)
	}
	if gotAuth != "" {
		t.Errorf("Authorization header sent = %q, want none", gotAuth)
	}
	if gotVersion != ProtocolVersion {
		t.Errorf("server saw %s = %q", Header, gotVersion)
	}
	if res.HeaderVersion != ProtocolVersion {
		t.Errorf("HeaderVersion = %q, want the response header", res.HeaderVersion)
	}
}

func TestProbeTransportFailureIsUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing is listening now

	res := Probe(context.Background(), url, &http.Client{Timeout: 2 * time.Second})
	if res.Outcome != Unreachable {
		t.Fatalf("Outcome = %q, want unreachable", res.Outcome)
	}
	if res.Detail == "" {
		t.Error("want a detail explaining the transport failure")
	}
}

// compact re-marshals JSON onto one line, because an SSE `data:` field cannot
// carry the raw newlines of the pretty literal above.
func compact(s string) string {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		panic(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

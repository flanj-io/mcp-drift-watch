package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeYAML(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "servers.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestLoadValidatesStatus: `status` is the probe verdict and the report footer
// counts it, so a typo must fail the load rather than silently drop an entry
// out of the denominator.
func TestLoadValidatesStatus(t *testing.T) {
	cases := []struct {
		name, status, wantErr string
	}{
		{"reachable", "reachable", ""},
		{"auth required", "auth_required", ""},
		{"dead", "dead", ""},
		{"old vocabulary is rejected", "ok", `invalid status "ok"`},
		{"old auth spelling is rejected", "auth-required", `invalid status "auth-required"`},
		{"old dead spelling is rejected", "unreachable", `invalid status "unreachable"`},
		{"missing", "", "missing status"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := "servers:\n  - name: x\n    url: https://x.example/mcp\n    transport: streamable-http\n    auth: none\n    tier: vendor\n    operator: X\n    kind: api\n"
			if tc.status != "" {
				body += "    status: " + tc.status + "\n"
			}
			_, err := Load(writeYAML(t, body))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadReadsFirstSeen(t *testing.T) {
	p := writeYAML(t, `servers:
  - name: x
    url: https://x.example/mcp
    transport: streamable-http
    auth: none
    first_seen: "2026-08-27"
    tier: vendor
    operator: "X Corp"
    kind: docs
    status: reachable
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Servers[0].FirstSeen != "2026-08-27" {
		t.Fatalf("first_seen = %q", cfg.Servers[0].FirstSeen)
	}
	if cfg.Servers[0].Operator != "X Corp" || cfg.Servers[0].Kind != KindDocs {
		t.Fatalf("operator/kind = %q/%q", cfg.Servers[0].Operator, cfg.Servers[0].Kind)
	}
}

// TestLoadValidatesOperatorAndKind: the page shows both beside every server
// name, so an entry missing either would render a blank where a reader
// expects to learn what the server is — fail the load instead.
func TestLoadValidatesOperatorAndKind(t *testing.T) {
	base := "servers:\n  - name: x\n    url: https://x.example/mcp\n    transport: streamable-http\n    auth: none\n    tier: vendor\n    status: reachable\n"
	cases := []struct{ name, extra, wantErr string }{
		{"docs", "    operator: X\n    kind: docs\n", ""},
		{"api", "    operator: X\n    kind: api\n", ""},
		{"hub", "    operator: X\n    kind: hub\n", ""},
		{"data", "    operator: X\n    kind: data\n", ""},
		{"missing operator", "    kind: api\n", "missing operator"},
		{"missing kind", "    operator: X\n", "missing kind"},
		{"invalid kind", "    operator: X\n    kind: vendor\n", `invalid kind "vendor"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeYAML(t, base+tc.extra))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

// TestLoadRealSeedFile: the checked-in seed list must always parse and
// validate — it is what the daily job reads.
func TestLoadRealSeedFile(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "servers.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) == 0 {
		t.Fatal("seed list is empty")
	}
	byStatus, byTier := map[string]int{}, map[string]int{}
	for _, s := range cfg.Servers {
		byStatus[s.Status]++
		byTier[s.Tier]++
		if s.FirstSeen == "" {
			t.Errorf("%s: missing first_seen", s.Name)
		}
		// Every promoted (reachable) entry was verified without credentials, so
		// it must not carry an auth mechanism it never needed.
		if s.Status == StatusReachable && s.Auth != "none" {
			t.Errorf("%s: status reachable but auth is %q", s.Name, s.Auth)
		}
	}
	if byStatus[StatusReachable] == 0 {
		t.Fatal("no reachable servers in the seed list")
	}
	if byTier[TierVendor] == 0 {
		t.Error("no vendor-tier servers in the seed list")
	}
	t.Logf("seed list: %d servers %v %v", len(cfg.Servers), byStatus, byTier)
}

// TestDiscoveryValidation: the discovery block is config a human writes, so
// it is validated as strictly as the rest of the entry — including R-E's
// rule that toolset_enable runs only on public, unauthenticated servers.
func TestDiscoveryValidation(t *testing.T) {
	entry := func(auth, disc string) string {
		return "servers:\n  - name: s\n    url: https://s.example/mcp\n    auth: " + auth +
			"\n    tier: vendor\n    operator: S\n    kind: api\n    status: reachable\n    discovery: " + disc + "\n"
	}
	for _, tc := range []struct {
		name, auth, disc, wantErr string
	}{
		{"search ok", "none", "{strategy: search_enumerate, meta_tools: [search_tools], search_tool: search_tools}", ""},
		{"toolset_enable with a credential", "bearer:X", "{strategy: toolset_enable, meta_tools: [l, e], toolset_list_tool: l, toolset_enable_tool: e}", "public, unauthenticated"},
		{"none needs a reason", "none", "{strategy: none, meta_tools: [s]}", "needs a reason"},
		{"discovery tool must be a listed meta-tool", "none", "{strategy: search_enumerate, meta_tools: [other], search_tool: search_tools}", "not listed in meta_tools"},
		{"unknown strategy", "none", "{strategy: guess, meta_tools: [s]}", "invalid discovery strategy"},
		{"no meta tools", "none", "{strategy: none, reason: r}", "needs meta_tools"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "servers.yaml")
			if err := os.WriteFile(p, []byte(entry(tc.auth, tc.disc)), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Load(p)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
	// The dispatcher is never a callable discovery tool, even if misconfigured
	// as one.
	d := &Discovery{MetaTools: []string{"call_tool"}, SearchTool: "call_tool", Dispatcher: "call_tool"}
	if d.DiscoveryTools()["call_tool"] {
		t.Error("the dispatcher is callable")
	}
}

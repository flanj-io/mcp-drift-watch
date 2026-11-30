package fetch

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/expand/expandtest"
	"github.com/flanj-io/mcp-drift-watch/internal/probe"
)

// The other tests in this package serve MCP from httptest on loopback, which
// the production transport refuses, so they run on a plain transport. Only
// TestFetchRefusesAPrivateAddress exercises the production one.
func TestMain(m *testing.M) {
	newBaseTransport = plainTransport
	os.Exit(m.Run())
}

// A watched server's DNS can later point at a private or link-local address,
// such as the runner's metadata service. The daily fetch must refuse to
// connect there, just as the submission probe does, and must write no
// snapshot.
func TestFetchRefusesAPrivateAddress(t *testing.T) {
	newBaseTransport = probe.PublicTransport
	t.Cleanup(func() { newBaseTransport = plainTransport })

	m := expandtest.New(t).Start()
	root := t.TempDir()
	srv := config.Server{Name: "loopback", URL: m.Srv.URL + "/mcp", Transport: "streamable-http", Auth: "none"}
	st := fetchOne(root, srv, "2026-11-30")
	if st.Tier == config.TierOK {
		t.Fatalf("fetched a loopback address: %+v", st)
	}
	if len(m.Called()) != 0 {
		t.Errorf("the server was reached: %v", m.Called())
	}
	if _, err := os.Stat(filepath.Join(root, "snapshots", "loopback")); !os.IsNotExist(err) {
		t.Error("a snapshot was written for a refused address")
	}
}

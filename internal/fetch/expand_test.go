package fetch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/expand/expandtest"
)

// TestFetchExpandsAMetaGatedServer: end to end through fetchOne. The snapshot
// keeps the surface EXACTLY as served (meta-tools only) and carries the
// expanded 30-tool catalog beside it; the status records the sub-tier and the
// request count; the dispatcher is never called on the wire.
func TestFetchExpandsAMetaGatedServer(t *testing.T) {
	m := expandtest.New(t).Start()
	root := t.TempDir()
	srv := config.Server{Name: "mock", URL: m.Srv.URL + "/mcp", Transport: "streamable-http", Auth: "none",
		Discovery: &config.Discovery{Strategy: config.StrategySearchEnumerate, MetaTools: expandtest.MetaTools,
			Dispatcher: "call_tool", SearchTool: "search_tools"}}
	st := fetchOne(root, srv, "2026-09-18")
	if st.Tier != config.TierOK || st.MetaGated != MetaGatedExpanded {
		t.Fatalf("status = %+v, want ok / meta_gated_expanded", st)
	}
	if st.DiscoveryRequests == 0 || st.DiscoveryRequests > config.DefaultDiscoveryBudget || st.DiscoveryBudget != config.DefaultDiscoveryBudget {
		t.Errorf("requests %d of budget %d", st.DiscoveryRequests, st.DiscoveryBudget)
	}
	b, err := os.ReadFile(filepath.Join(root, "snapshots", "mock", "2026-09-18.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Expanded struct {
			Completeness string            `json:"completeness"`
			Tools        []json.RawMessage `json:"tools"`
			Via          map[string]string `json:"via"`
		} `json:"expanded"`
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	var surface []string
	for _, tl := range snap.Tools {
		surface = append(surface, tl.Name)
	}
	if !reflect.DeepEqual(surface, expandtest.MetaTools) {
		t.Errorf("surface = %v, want the meta-tools exactly as served", surface)
	}
	if snap.Expanded.Completeness != "complete" || len(snap.Expanded.Tools) != 30 || snap.Expanded.Via["tool_00"] != "search:" {
		t.Errorf("expanded = %s, %d tools, via %q", snap.Expanded.Completeness, len(snap.Expanded.Tools), snap.Expanded.Via["tool_00"])
	}
	for _, c := range m.Called() {
		if c != "search_tools" {
			t.Errorf("fetch called %q on the wire", c)
		}
	}
}

// TestFetchOrdinaryServerIsUnchanged: a server with no discovery block gets
// no expanded block and no meta-gated status fields — its snapshot is what it
// always was.
func TestFetchOrdinaryServerIsUnchanged(t *testing.T) {
	m := expandtest.New(t).Start()
	root := t.TempDir()
	st := fetchOne(root, config.Server{Name: "plain", URL: m.Srv.URL + "/full", Transport: "streamable-http", Auth: "none"}, "2026-09-18")
	if st.MetaGated != "" || st.DiscoveryBudget != 0 {
		t.Errorf("status = %+v, want no meta-gated fields", st)
	}
	b, _ := os.ReadFile(filepath.Join(root, "snapshots", "plain", "2026-09-18.json"))
	var snap map[string]any
	_ = json.Unmarshal(b, &snap)
	if _, ok := snap["expanded"]; ok {
		t.Error("an ordinary server's snapshot grew an expanded block")
	}
}

package snapshot

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func initResult() *mcp.InitializeResult {
	return &mcp.InitializeResult{
		ProtocolVersion: "2025-06-18",
		ServerInfo:      &mcp.Implementation{Name: "fixture", Version: "1.0.0"},
	}
}

// TestEmptyToolListSerializesAsArray: a server that lists no tools is a real
// answer and must still produce a parseable snapshot. A nil slice marshals to
// null, and a snapshot with "tools": null is not a tools/list payload — the
// classifier fails the whole run on it, which is exactly what happened to
// trendsapi-market-research on 2026-08-27.
func TestEmptyToolListSerializesAsArray(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tools []*mcp.Tool
	}{
		{"nil slice", nil},
		{"empty slice", []*mcp.Tool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			snap := New("empty-server", "https://empty.example/mcp", "2026-08-27", initResult(), tc.tools)
			if snap.Tools == nil {
				t.Fatal("Tools is nil; it must be an empty slice")
			}
			path, err := snap.Write(root)
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), `"tools": null`) {
				t.Fatalf("snapshot serialized tools as null:\n%s", b)
			}
			var back struct {
				ToolCount int               `json:"toolCount"`
				Tools     []json.RawMessage `json:"tools"`
			}
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatalf("snapshot does not round-trip: %v", err)
			}
			if back.ToolCount != 0 || back.Tools == nil || len(back.Tools) != 0 {
				t.Fatalf("round-tripped toolCount=%d tools=%v", back.ToolCount, back.Tools)
			}
		})
	}
}

func TestOutputSchemaCoverage(t *testing.T) {
	tools := []*mcp.Tool{
		{Name: "b", InputSchema: map[string]any{"type": "object"}},
		{Name: "a", InputSchema: map[string]any{"type": "object"}, OutputSchema: map[string]any{"type": "object"}},
	}
	snap := New("s", "https://s.example/mcp", "2026-08-27", initResult(), tools)
	if snap.OutputSchemaCoveragePct != 50 {
		t.Errorf("coverage = %v, want 50", snap.OutputSchemaCoveragePct)
	}
	// Deterministic ordering: tools are sorted by name regardless of arrival order.
	if snap.Tools[0].Name != "a" || snap.Tools[1].Name != "b" {
		t.Errorf("tools not sorted: %s, %s", snap.Tools[0].Name, snap.Tools[1].Name)
	}
}

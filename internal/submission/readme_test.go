package submission

import (
	"os"
	"strings"
	"testing"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
)

func TestSyncReadmeRewritesOnlyTheBlock(t *testing.T) {
	servers := []config.Server{
		{Tier: "vendor", Status: "reachable", Auth: "none"},
		{Tier: "long-tail", Status: "reachable", Auth: "none"},
		{Tier: "long-tail", Status: "auth_required", Auth: "none"},
		{Tier: "vendor", Status: "auth_required", Auth: "bearer:MCP_X"},
	}
	in := "before\n<!-- seed-counts -->\nCurrent seed: **1 entries.**\n<!-- /seed-counts -->\nafter\n"
	out, err := SyncReadme([]byte(in), servers)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, want := range []string{
		"before\n<!-- seed-counts -->\n",
		"**4 entries — 2 vendor, 2 long-tail.**",
		"2 answer\n`tools/list` anonymously and 2 need credentials",
		"credentials to 1 of those.",
		"<!-- /seed-counts -->\nafter\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestSyncReadmeRefusesMissingOrDuplicateMarkers(t *testing.T) {
	block := "<!-- seed-counts -->x<!-- /seed-counts -->"
	for _, in := range []string{"no markers here", block + "\n" + block} {
		if _, err := SyncReadme([]byte(in), nil); err == nil {
			t.Errorf("SyncReadme(%q) succeeded, want an error", in)
		}
	}
}

// The README's counts must match servers.yaml on every commit, so a hand
// edit to either file that forgets the other fails here.
func TestReadmeSeedCountsMatchServersYAML(t *testing.T) {
	seed, err := config.Load("../../servers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	want, err := SyncReadme(readme, seed.Servers)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(readme) {
		t.Fatal("README.md seed counts are stale; run go run ./cmd/seedcounts")
	}
}

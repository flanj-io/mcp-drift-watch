package submission

import (
	"fmt"
	"regexp"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
)

// The README's seed-count sentence lives between these markers so a
// submission can rewrite it from servers.yaml instead of a person editing it.
var seedCountsBlock = regexp.MustCompile(`(?s)<!-- seed-counts -->.*?<!-- /seed-counts -->`)

// SeedCounts is the README sentence describing servers.yaml. Every number is
// derived from the seed list alone; how many servers a given run reached
// depends on that day and lives in data/summary.json.
func SeedCounts(servers []config.Server) string {
	var vendor, longTail, reachable, authRequired, credentialed int
	for _, s := range servers {
		switch s.Tier {
		case "vendor":
			vendor++
		case "long-tail":
			longTail++
		}
		switch s.Status {
		case "reachable":
			reachable++
		case "auth_required":
			authRequired++
			if s.Auth != "none" {
				credentialed++
			}
		}
	}
	return fmt.Sprintf("<!-- seed-counts -->\nCurrent seed: **%d entries — %d vendor, %d long-tail.** %d answer\n"+
		"`tools/list` anonymously and %d need credentials; the Actions run attaches\n"+
		"credentials to %d of those.\n<!-- /seed-counts -->",
		len(servers), vendor, longTail, reachable, authRequired, credentialed)
}

// SyncReadme replaces the marked seed-count block in readme with the counts
// for servers. It fails when the markers are missing rather than silently
// leaving a stale sentence behind.
func SyncReadme(readme []byte, servers []config.Server) ([]byte, error) {
	if n := len(seedCountsBlock.FindAllIndex(readme, -1)); n != 1 {
		return nil, fmt.Errorf("README has %d seed-counts blocks, want exactly 1", n)
	}
	block := SeedCounts(servers)
	return seedCountsBlock.ReplaceAllLiteral(readme, []byte(block)), nil
}

// seedcounts rewrites the README's seed-count sentence from servers.yaml:
//
//	seedcounts [-seed servers.yaml] [-readme README.md] [-check]
//
// probe-submission.yml runs it after appending a submission, so the pull
// request carries the updated counts. With -check it changes nothing and
// exits 1 when the README is out of date.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/submission"
)

func main() {
	seedPath := flag.String("seed", "servers.yaml", "seed list to count")
	readmePath := flag.String("readme", "README.md", "README to rewrite")
	check := flag.Bool("check", false, "report a stale README instead of rewriting it")
	flag.Parse()

	seed, err := config.Load(*seedPath)
	fail(err)
	readme, err := os.ReadFile(*readmePath)
	fail(err)
	updated, err := submission.SyncReadme(readme, seed.Servers)
	fail(err)
	if bytes.Equal(readme, updated) {
		return
	}
	if *check {
		fail(fmt.Errorf("%s seed counts are stale; run go run ./cmd/seedcounts", *readmePath))
	}
	fail(os.WriteFile(*readmePath, updated, 0o644))
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "seedcounts:", err)
		os.Exit(1)
	}
}

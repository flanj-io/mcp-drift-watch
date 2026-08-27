// probe is the one-shot discovery command behind widening the seed list.
//
//	probe -candidates candidates.yaml [-out data/probe/<date>.json]
//	      [-timeout 45s] [-concurrency 8] [-root .]
//
// It reports, per candidate, whether `tools/list` answers with NO credentials
// (reachable / auth_required / dead), the tool count, and whether any tool
// declares an outputSchema — as a human table on stdout and a machine-readable
// JSON artifact on disk.
//
// It deliberately does NOT write servers.yaml. Promotion into the seed list is
// a reviewed step over this output, so a bad discovery run can never quietly
// enlarge the watched set. It also never reads a secret: the question it
// answers is specifically about UNAUTHENTICATED reachability.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/vinifera-io/mcp-drift-watch/internal/probe"
)

func main() {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	candidates := fs.String("candidates", "candidates.yaml", "candidate list to probe (YAML)")
	out := fs.String("out", "", "machine-readable output path (default data/probe/<date>.json)")
	root := fs.String("root", ".", "repo root, used to resolve ca_bundle paths")
	timeout := fs.Duration("timeout", 45*time.Second, "per-candidate timeout")
	concurrency := fs.Int("concurrency", 8, "how many candidates to probe at once")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "probe: unrecognized arguments: %v\n", fs.Args())
		os.Exit(2)
	}

	cands, err := probe.LoadCandidates(*candidates)
	if err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
	if len(cands) == 0 {
		fmt.Fprintln(os.Stderr, "probe: candidate list is empty")
		os.Exit(1)
	}

	date := time.Now().UTC().Format("2006-01-02")
	outPath := *out
	if outPath == "" {
		outPath = filepath.Join(*root, "data", "probe", date+".json")
	}

	fmt.Fprintf(os.Stderr, "probe: %d candidates, %s timeout, %d at a time (unauthenticated)\n",
		len(cands), *timeout, *concurrency)
	rep := probe.Run(*root, cands, date, probe.Options{Timeout: *timeout, Concurrency: *concurrency})

	fmt.Print(probe.Table(rep))
	if err := probe.WriteJSON(outPath, rep); err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "\nprobe: wrote %s (review it, then promote reachable entries into servers.yaml)\n", outPath)
}

// driftwatch snapshots the tool contracts of official MCP servers.
//
//	driftwatch fetch     — initialize + tools/list every server in servers.yaml,
//	                       write snapshots/<server>/<date>.json and data/status/<date>.json
//	driftwatch classify  — NOT IMPLEMENTED HERE, by design (see below)
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/vinifera-io/mcp-drift-watch/internal/config"
	"github.com/vinifera-io/mcp-drift-watch/internal/fetch"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: driftwatch <fetch|classify> [-root DIR]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "fetch":
		root := "."
		if len(os.Args) == 4 && os.Args[2] == "-root" {
			root = os.Args[3]
		}
		cfg, err := config.Load(root + "/servers.yaml")
		if err != nil {
			fmt.Fprintln(os.Stderr, "driftwatch:", err)
			os.Exit(1)
		}
		date := time.Now().UTC().Format("2006-01-02")
		statuses, err := fetch.Run(root, cfg, date)
		fmt.Print(fetch.Summarize(statuses))
		if err != nil {
			fmt.Fprintln(os.Stderr, "driftwatch:", err)
			os.Exit(1)
		}
	case "classify":
		// SEAM — deliberately unimplemented. Classification runs retroactively
		// over the stored snapshots using the collector's Contract + diff
		// packages once v0.5 Step A lands (v0.5-mcp-adapter-spec.md §4-A/F).
		// One implementation of the classifier, in the collector repo, imported
		// from here. Do NOT re-implement any part of it in this repo.
		fmt.Fprintln(os.Stderr, `driftwatch classify: not implemented in snapshot-only mode (by design).
The definition-diff classifier lives in the collector repo (v0.5 Step A) and will
be imported here to run retroactively over snapshots/. Do not re-implement it.`)
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "driftwatch: unknown command %q (want fetch or classify)\n", os.Args[1])
		os.Exit(2)
	}
}

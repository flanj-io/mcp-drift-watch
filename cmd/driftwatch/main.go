// driftwatch snapshots the tool contracts of official MCP servers.
//
//	driftwatch fetch     — initialize + tools/list every server in servers.yaml,
//	                       write snapshots/<server>/<date>.json and data/status/<date>.json
//	driftwatch classify  — classify each server's snapshots vs the previous day,
//	                       append data/changes.jsonl, regenerate REPORT.md +
//	                       data/summary.json (launches ./classify, see below)
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
		// Classification is implemented in ./classify — a NESTED module,
		// because it imports the collector's Contract + diff packages (the one
		// classifier implementation, v0.5 spec §4-A/F §5) and that module is
		// private: keeping the dependency out of THIS module means the daily
		// snapshot path builds even if collector-module auth breaks. This case
		// just launches it, so `driftwatch classify` stays the pipeline verb.
		// Do NOT re-implement any classification rule in this repo.
		fs := flag.NewFlagSet("driftwatch classify", flag.ExitOnError)
		root := fs.String("root", ".", "repo root holding snapshots/ and data/")
		if err := fs.Parse(os.Args[2:]); err != nil {
			os.Exit(2)
		}
		if fs.NArg() != 0 {
			fmt.Fprintf(os.Stderr, "driftwatch classify: unrecognized arguments: %v\n", fs.Args())
			os.Exit(2)
		}
		absRoot, err := filepath.Abs(*root)
		if err != nil {
			fmt.Fprintln(os.Stderr, "driftwatch:", err)
			os.Exit(1)
		}
		cmd := exec.Command("go", "run", "./cmd/driftclassify", "-root", absRoot)
		cmd.Dir = filepath.Join(absRoot, "classify")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				os.Exit(ee.ExitCode())
			}
			fmt.Fprintln(os.Stderr, "driftwatch classify:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "driftwatch: unknown command %q (want fetch or classify)\n", os.Args[1])
		os.Exit(2)
	}
}

// driftclassify classifies the stored snapshots and regenerates the report.
//
//	driftclassify [-root DIR]
//
// It is the implementation behind `driftwatch classify` (the root binary
// launches it) and lives in its own module because it links the private
// collector module — see ../../go.mod for why the snapshot path must not.
package main

import (
	"flag"
	"fmt"
	"os"

	classify "github.com/vinifera-io/mcp-drift-watch/classify"
)

func main() {
	fs := flag.NewFlagSet("driftclassify", flag.ExitOnError)
	root := fs.String("root", ".", "repo root holding snapshots/ and data/")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "driftclassify: unrecognized arguments: %v\n", fs.Args())
		os.Exit(2)
	}
	res, err := classify.Run(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "driftclassify:", err)
		os.Exit(1)
	}
	fmt.Printf("driftclassify: %d snapshot pairs classified, %d changes total, %d appended this run\n",
		res.Summary.Totals.ComparisonPairs, res.LinesTotal, res.LinesAdded)

}

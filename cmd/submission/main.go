// submission is the front door's curation step, run by probe-submission.yml
// after the probe:
//
//	submission -probe probe.json -seed servers.yaml -issue N -author LOGIN
//	           -operator TEXT -prior N -comment out.md -pr-body out.md
//
// It writes the curation comment to -comment and prints `promote=true|false`
// on stdout for $GITHUB_OUTPUT. On promote it appends the proposed entry to
// -seed (validated by config.Load before the file is replaced) and writes the
// pull request description to -pr-body. It never merges anything: the entry
// reaches the watch only when a maintainer merges the pull request.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/probe"
	"github.com/flanj-io/mcp-drift-watch/internal/submission"
)

func main() {
	fs := flag.NewFlagSet("submission", flag.ExitOnError)
	probePath := fs.String("probe", "", "probe -out JSON for the submitted endpoint")
	seedPath := fs.String("seed", "servers.yaml", "seed list to check against and append to")
	issue := fs.Int("issue", 0, "submission issue number")
	author := fs.String("author", "", "submitter's GitHub login")
	operator := fs.String("operator", "", "the form's \"Who operates it\" answer")
	prior := fs.Int("prior", 0, "earlier submissions from the same author")
	commentPath := fs.String("comment", "", "where to write the curation comment")
	prBodyPath := fs.String("pr-body", "", "where to write the pull request body on promote")
	if err := fs.Parse(os.Args[1:]); err != nil || *probePath == "" || *issue == 0 || *commentPath == "" || *prBodyPath == "" {
		fmt.Fprintln(os.Stderr, "submission: -probe, -issue, -comment and -pr-body are required")
		os.Exit(2)
	}

	var rep probe.Report
	b, err := os.ReadFile(*probePath)
	if err == nil {
		err = json.Unmarshal(b, &rep)
	}
	if err == nil && len(rep.Results) != 1 {
		err = fmt.Errorf("want exactly one probe result, got %d", len(rep.Results))
	}
	fail(err)
	seed, err := config.Load(*seedPath)
	fail(err)

	o := submission.Evaluate(submission.Input{
		Issue:            *issue,
		Author:           *author,
		Date:             time.Now().UTC().Format("2006-01-02"),
		Operator:         *operator,
		Probe:            rep.Results[0],
		Seed:             seed.Servers,
		PriorSubmissions: *prior,
	})
	fail(os.WriteFile(*commentPath, []byte(submission.Comment(o)), 0o644))
	if o.Promote {
		fail(submission.AppendEntry(*seedPath, *o.Entry))
		fail(os.WriteFile(*prBodyPath, []byte(submission.PRBody(o)), 0o644))
	}
	fmt.Printf("promote=%t\n", o.Promote)
	if o.Promote {
		fmt.Printf("name=%s\n", o.Entry.Name)
	}
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "submission:", err)
		os.Exit(1)
	}
}

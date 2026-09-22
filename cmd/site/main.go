// site renders the committed drift record as a single self-contained HTML page.
//
//	site [-root .] [-out site/index.html] [-standalone] [-exports=true] [-pages=true]
//
// It reads only data/summary.json + data/changes.jsonl — what `driftwatch
// classify` already committed — so it needs neither the network nor the private
// collector module. With -exports (the default) it also publishes the data
// behind the page beside it — the record verbatim, the rendered rows as JSON,
// the run records, and the two snapshots behind every rendered finding — so
// every row on the page is checkable without the repository. With -pages (the
// default) it emits a directory: one page per reported server under s/<server>/
// and the rules glossary under rules/, always as full documents. REPORT.md rolls findings up to counts per class; this page
// exists to show the findings themselves: the tool, the field path, and the
// before/after schema fragments.
//
// It always writes robots.txt and sitemap.xml beside the page, gated by
// -public exactly like the page's own <meta name="robots">: disallowed with
// no sitemap entries when not public, allowed with every written page listed
// when public.
//
// -standalone wraps the output in a document shell for hosting as a file.
// Without it the output is a fragment, which is what an Artifact publish wants.
//
// This command only writes a file. It publishes nothing: making this dataset
// public is a deliberate, separate act.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/flanj-io/mcp-drift-watch/internal/site"
)

func main() {
	fs := flag.NewFlagSet("site", flag.ExitOnError)
	root := fs.String("root", ".", "repo root holding data/summary.json and data/changes.jsonl")
	out := fs.String("out", "site/index.html", "output path")
	standalone := fs.Bool("standalone", false, "wrap the page in a full HTML document shell")
	public := fs.Bool("public", false, "the page is published for a general audience: index it and "+
		"carry the flanj.io cross-link. False emits noindex,nofollow and withholds the link, so the "+
		"site can be deployed and verified before launch")
	exports := fs.Bool("exports", true, "publish the data behind the page beside it: changes.jsonl and "+
		"summary.json verbatim, findings.json / servers.json / rules.json as rendered, the status/ run "+
		"records, and the two snapshots behind every rendered finding")
	pages := fs.Bool("pages", true, "emit the per-server pages (s/<server>/) and the rules glossary (rules/) "+
		"beside the index, as full documents")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "site: unrecognized arguments: %v\n", fs.Args())
		os.Exit(2)
	}

	p, err := site.WriteFile(*root, *out, *standalone, *public)
	if err != nil {
		fmt.Fprintln(os.Stderr, "site:", err)
		os.Exit(1)
	}
	dir := filepath.Dir(*out)
	if *exports {
		if err := site.WriteExports(*root, dir, p); err != nil {
			fmt.Fprintln(os.Stderr, "site: exports:", err)
			os.Exit(1)
		}
		fmt.Printf("site: published the record beside the page under %s/ (changes.jsonl, findings.json, summary.json, servers.json, rules.json, status/, snapshots/)\n", dir)
	}
	if *pages {
		n, err := site.WritePages(*root, dir, p)
		if err != nil {
			fmt.Fprintln(os.Stderr, "site: pages:", err)
			os.Exit(1)
		}
		fmt.Printf("site: wrote %d server pages under %s/s/ and the glossary at %s/rules/\n", n, dir, dir)
	}
	if err := site.WriteRobots(dir, p); err != nil {
		fmt.Fprintln(os.Stderr, "site: robots:", err)
		os.Exit(1)
	}
	if err := site.WriteSitemap(dir, p, *pages); err != nil {
		fmt.Fprintln(os.Stderr, "site: sitemap:", err)
		os.Exit(1)
	}
	visibility := "noindex"
	if *public {
		visibility = "public"
	}
	// The log states the same pair the page prints: WARNING-or-BREAKING
	// change events over comparison days, then the event breakdown.
	fmt.Printf("site: wrote %s — %d servers reporting, %d of %d comparison days carried a WARNING-or-BREAKING event (%s%%); %d events (%d BREAKING, %d WARNING, %d INFO), %d finding rows [%s]\n",
		*out, p.Reported.Servers, p.SignalEvents, p.Reported.ComparisonDays, p.RatePct,
		p.EventsTotal, p.EventsBreaking, p.EventsWarning, p.EventsInfo, p.FindingsTotal, visibility)
}

// Package submission turns a probed front-door submission into a proposed
// servers.yaml entry. It applies the curation rules that are mechanical,
// flags the ones that need a person, and never decides promotion itself:
// its output is a pull request a maintainer reviews and merges.
package submission

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"golang.org/x/net/publicsuffix"
	"gopkg.in/yaml.v3"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/probe"
)

// Rule ids, in the order the comment lists them.
const (
	RuleReachable  = "reachable-from-ci"
	RuleHasTools   = "has-tools"
	RuleOperator   = "named-operator"
	RuleNotWatched = "not-already-watched"
	RuleNotAFarm   = "not-a-content-farm"
	RuleDomain     = "domain-not-watched"
	RulePlainURL   = "plain-url"
	RuleName       = "name-not-in-use"
)

// FarmThreshold is how many earlier submissions from one account make the
// next one look like a content-farm series rather than a server.
const FarmThreshold = 3

// LargeSurface is the tool count above which an operator's identity matters
// enough to call out: a large anonymous surface would dominate the findings.
const LargeSurface = 30

// Input is everything the evaluation reads. Operator is the submitter's own
// free text; every other field comes from GitHub or the probe.
type Input struct {
	Issue            int
	Author           string
	Date             string
	Operator         string
	Probe            probe.Result
	Seed             []config.Server
	PriorSubmissions int
}

// Check is one rule's result. A failed blocking check stops promotion; a
// non-blocking one is a note for the reviewer.
type Check struct {
	Rule     string
	OK       bool
	Blocking bool
	Detail   string
}

type Outcome struct {
	In      Input
	Checks  []Check
	Promote bool
	Entry   *config.Server
}

func Evaluate(in Input) Outcome {
	operator := clean(in.Operator)
	host := hostOf(in.Probe.URL)

	var checks []Check
	add := func(rule string, ok, blocking bool, detail string) {
		checks = append(checks, Check{Rule: rule, OK: ok, Blocking: blocking, Detail: detail})
	}
	add(RuleReachable, in.Probe.Verdict == probe.Reachable, true,
		fmt.Sprintf("probe verdict from the Actions runner: %s", in.Probe.Verdict))
	add(RuleHasTools, in.Probe.ToolCount > 0, true,
		fmt.Sprintf("%d tools; a contract with no tools cannot drift", in.Probe.ToolCount))
	add(RuleOperator, operator != "", true, "the form's \"Who operates it\" answer")

	watched := ""
	for _, s := range in.Seed {
		if normalize(s.URL) == normalize(in.Probe.URL) {
			watched = s.Name
		}
	}
	add(RuleNotWatched, watched == "", true, orElse(watched, "already watched as "+watched, "URL not in servers.yaml"))
	add(RulePlainURL, plainURL(in.Probe.URL), true,
		"no query, fragment, port or credentials, so the URL cannot alias a watched one")
	add(RuleNotAFarm, in.PriorSubmissions < FarmThreshold, true,
		fmt.Sprintf("%d earlier submissions from @%s", in.PriorSubmissions, in.Author))

	sameDomain := ""
	if d := domainOf(host); d != "" {
		for _, s := range in.Seed {
			if domainOf(hostOf(s.URL)) == d {
				sameDomain = s.Name
				break
			}
		}
	}
	add(RuleDomain, sameDomain == "", false,
		orElse(sameDomain, "another server on this domain is watched: "+sameDomain, "no watched server on this domain"))

	name := slug(firstNonEmpty(in.Probe.ServerName, strings.Split(host, ".")[0]))
	nameClash := ""
	for _, s := range in.Seed {
		if s.Name == name {
			nameClash = fmt.Sprintf("`%s` is already watched at %s; check this is not a lookalike, and pick a name that tells them apart", name, s.URL)
		}
	}
	add(RuleName, nameClash == "", false, orElse(nameClash, nameClash, "no watched server has this name"))

	o := Outcome{In: in, Checks: checks, Promote: true}
	for _, c := range checks {
		if c.Blocking && !c.OK {
			o.Promote = false
		}
	}
	if !o.Promote {
		return o
	}
	transport := in.Probe.Transport
	if transport == "" {
		transport = "streamable-http"
	}
	o.Entry = &config.Server{
		Name:      uniqueName(name, in.Seed),
		URL:       in.Probe.URL,
		Transport: transport,
		Auth:      "none",
		SourceOfURL: fmt.Sprintf("[submission] issue #%d via the submission form, from @%s; "+
			"unauthenticated tools/list verified from the Actions runner %s (%d tools)",
			in.Issue, in.Author, in.Date, in.Probe.ToolCount),
		Status:    config.StatusReachable,
		FirstSeen: in.Date,
		Tier:      config.TierLongTail,
		Operator:  operator,
		Kind:      config.KindAPI,
	}
	return o
}

// AppendEntry adds s at the end of the servers list in path. The existing
// bytes are kept as they are, and the result must pass config.Load before
// it replaces the file.
func AppendEntry(path string, s config.Server) error {
	orig, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	item, err := yaml.Marshal([]config.Server{s})
	if err != nil {
		return err
	}
	var b strings.Builder
	b.Write(orig)
	if len(orig) > 0 && orig[len(orig)-1] != '\n' {
		b.WriteByte('\n')
	}
	for _, line := range strings.SplitAfter(strings.TrimRight(string(item), "\n"), "\n") {
		b.WriteString("  " + line)
	}
	b.WriteByte('\n')

	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	if _, err := config.Load(tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Comment is the curation result posted on the issue.
func Comment(o Outcome) string {
	var b strings.Builder
	if o.Promote {
		b.WriteString("**Curation checks: passed.** A pull request proposing this server is opened for a maintainer's review.\n\n")
	} else {
		b.WriteString("**Curation checks: not promoted.** A blocking rule failed, so no pull request is opened. A maintainer can still review this issue by hand.\n\n")
	}
	for _, c := range o.Checks {
		mark := "pass"
		switch {
		case !c.OK && c.Blocking:
			mark = "**fail**"
		case !c.OK:
			mark = "review"
		}
		fmt.Fprintf(&b, "- %s · `%s` · %s\n", mark, c.Rule, c.Detail)
	}
	return b.String()
}

// PRBody is the pull request description, ending in the checklist of the
// judgment calls the mechanical rules cannot make.
func PRBody(o Outcome) string {
	e := o.Entry
	var b strings.Builder
	fmt.Fprintf(&b, "## Why\n\nA front-door submission passed the probe and the mechanical curation checks. This adds it to `servers.yaml` for review.\n\nCloses #%d\n\n", o.In.Issue)
	b.WriteString("## Checks\n\n")
	for _, line := range strings.Split(strings.TrimSpace(Comment(o)), "\n")[1:] {
		if line != "" {
			b.WriteString(line + "\n")
		}
	}
	fmt.Fprintf(&b, "\n## Entry\n\n- name: `%s`\n- operator: `%s`\n- tools: %d\n\n", e.Name, e.Operator, o.In.Probe.ToolCount)
	b.WriteString("## Before merging\n\n")
	b.WriteString("Edit the entry on this branch if any of these needs a change.\n\n")
	b.WriteString("- [ ] The operator is a person or organisation a reader can check, and neither `name` nor `operator` implies a vendor that is not behind it.\n")
	b.WriteString("- [ ] `tier` is `long-tail` unless the operator is a name a reader recognises (then `vendor`).\n")
	b.WriteString("- [ ] `kind` is right: `docs`, `api` (the default), `hub` or `data`.\n")
	if o.In.Probe.ToolCount > LargeSurface {
		fmt.Fprintf(&b, "- [ ] %d tools is a large surface; the operator's identity holds up for a server that will weigh on the findings.\n", o.In.Probe.ToolCount)
	}
	b.WriteString("- [ ] If you change `tier`, rerun `go run ./cmd/seedcounts` on this branch so the README counts follow.\n\n")
	b.WriteString("After merge, the next daily run takes this server's first snapshot as its baseline and redeploys the site.\n")
	return b.String()
}

var (
	unsafeChars = regexp.MustCompile("[`<>@\\[\\]\\\\|*_#]")
	spaces      = regexp.MustCompile(`\s+`)
	mdLink      = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	nonSlug     = regexp.MustCompile(`[^a-z0-9]+`)
)

// clean makes stranger-supplied text safe for YAML, Markdown and a single
// line: no control characters, no Markdown or mention syntax (a link keeps its
// text), and at most 80 runes, cut at a word.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = mdLink.ReplaceAllString(s, "$1")
	s = unsafeChars.ReplaceAllString(s, "")
	s = strings.TrimSpace(spaces.ReplaceAllString(s, " "))
	if r := []rune(s); len(r) > 80 {
		s = string(r[:79]) // room for the ellipsis
		if i := strings.LastIndex(s, " "); i > 0 {
			s = s[:i]
		}
		s = strings.TrimRight(s, " ,;:") + "…"
	}
	return s
}

func slug(s string) string {
	s = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	if s == "" {
		s = "submission"
	}
	return s
}

func uniqueName(base string, seed []config.Server) string {
	taken := map[string]bool{}
	for _, s := range seed {
		taken[s.Name] = true
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// normalize reduces a URL to the endpoint the fetcher reaches: host without
// a default port, decoded path without a trailing slash.
func normalize(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	host := strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" && p != "443" {
		host += ":" + p
	}
	return host + strings.TrimRight(u.Path, "/")
}

func plainURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.RawQuery == "" && u.Fragment == "" && !strings.Contains(raw, "#") &&
		u.Port() == "" && u.User == nil
}

func domainOf(host string) string {
	if host == "" {
		return ""
	}
	d, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host
	}
	return d
}

func orElse(cond, yes, no string) string {
	if cond != "" {
		return yes
	}
	return no
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

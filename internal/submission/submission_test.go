package submission

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flanj-io/mcp-drift-watch/internal/config"
	"github.com/flanj-io/mcp-drift-watch/internal/probe"
)

func seed() []config.Server {
	return []config.Server{
		{Name: "vonage-docs", URL: "https://mcp.vonage.com/docs/mcp"},
		{Name: "firmenwatch", URL: "https://firmenwatch.ch/api/mcp"},
	}
}

func reachable() Input {
	return Input{
		Issue:    21,
		Author:   "defcron",
		Date:     "2026-11-30",
		Operator: "Jeremy Carter (GitHub: defcron)",
		Probe: probe.Result{
			URL:        "https://archivedotorg-mcp-unofficial.defcronyke.workers.dev/mcp",
			Transport:  "streamable-http",
			Verdict:    probe.Reachable,
			ToolCount:  17,
			ServerName: "archivedotorg-mcp-unofficial",
		},
		Seed: seed(),
	}
}

func failed(o Outcome) []string {
	var out []string
	for _, c := range o.Checks {
		if c.Blocking && !c.OK {
			out = append(out, c.Rule)
		}
	}
	return out
}

func TestAReachableNamedServerIsPromoted(t *testing.T) {
	o := Evaluate(reachable())
	if !o.Promote {
		t.Fatalf("want promote, blocked by %v", failed(o))
	}
	e := o.Entry
	if e.Name != "archivedotorg-mcp-unofficial" || e.Auth != "none" || e.Status != config.StatusReachable ||
		e.Tier != config.TierLongTail || e.FirstSeen != "2026-11-30" || e.Transport != "streamable-http" {
		t.Errorf("unexpected entry %+v", *e)
	}
	if !strings.Contains(e.SourceOfURL, "issue #21") || !strings.Contains(e.SourceOfURL, "17 tools") {
		t.Errorf("source_of_url must carry its provenance: %q", e.SourceOfURL)
	}
}

func TestEachBlockingRuleStopsPromotion(t *testing.T) {
	cases := map[string]func(*Input){
		RuleReachable:  func(in *Input) { in.Probe.Verdict = probe.AuthRequired },
		RuleHasTools:   func(in *Input) { in.Probe.ToolCount = 0 },
		RuleOperator:   func(in *Input) { in.Operator = "  " },
		RuleNotWatched: func(in *Input) { in.Probe.URL = "https://FIRMENWATCH.ch/api/mcp/" },
		RuleNotAFarm:   func(in *Input) { in.PriorSubmissions = 3 },
		RulePlainURL:   func(in *Input) { in.Probe.URL += "?v=2" },
	}
	for rule, mutate := range cases {
		t.Run(rule, func(t *testing.T) {
			in := reachable()
			mutate(&in)
			o := Evaluate(in)
			if o.Promote || o.Entry != nil {
				t.Fatalf("%s must block promotion", rule)
			}
			if got := failed(o); len(got) != 1 || got[0] != rule {
				t.Errorf("want only %s to fail, got %v", rule, got)
			}
		})
	}
}

func TestSameDomainIsFlaggedNotBlocked(t *testing.T) {
	in := reachable()
	in.Probe.URL = "https://mcp.vonage.com/api/mcp"
	o := Evaluate(in)
	if !o.Promote {
		t.Fatalf("a second server on a watched domain is a review item, blocked by %v", failed(o))
	}
	if !strings.Contains(Comment(o), "vonage-docs") {
		t.Error("the comment must name the entry already on that domain")
	}
}

func TestSharedHostingSuffixIsNotOneDomain(t *testing.T) {
	in := reachable()
	in.Seed = append(in.Seed, config.Server{Name: "someone-else", URL: "https://someone-else.workers.dev/mcp"})
	if strings.Contains(Comment(Evaluate(in)), "someone-else") {
		t.Error("workers.dev is a public suffix; two tenants are two domains")
	}
}

func TestNameIsUniqueAndSlugged(t *testing.T) {
	in := reachable()
	in.Probe.ServerName = "Vonage Docs!"
	o := Evaluate(in)
	if o.Entry.Name != "vonage-docs-2" {
		t.Errorf("want vonage-docs-2, got %q", o.Entry.Name)
	}
	in.Probe.ServerName = ""
	if got := Evaluate(in).Entry.Name; got != "archivedotorg-mcp-unofficial" {
		t.Errorf("an unnamed server falls back to the host's first label, got %q", got)
	}
}

// The operator field is free text from a stranger. It reaches servers.yaml,
// an issue comment and a PR body, so it must not be able to break out of any.
// A taken name gets a numeric suffix, which a reviewer can miss: the clash may
// be a lookalike of the watched server, so it must be called out.
func TestTakenNameIsFlaggedNotBlocked(t *testing.T) {
	in := reachable()
	if c := Comment(Evaluate(in)); !strings.Contains(c, "pass · `name-not-in-use`") {
		t.Errorf("a free name must pass:\n%s", c)
	}
	in.Probe.ServerName = "Vonage Docs"
	o := Evaluate(in)
	if !o.Promote {
		t.Fatalf("a taken name is a review flag, not a block: %v", failed(o))
	}
	want := "review · `name-not-in-use` · `vonage-docs` is already watched at https://mcp.vonage.com/docs/mcp"
	if b := PRBody(o); !strings.Contains(b, want) {
		t.Errorf("the pull request must say %q:\n%s", want, b)
	}
}

func TestOperatorTextCannotInject(t *testing.T) {
	in := reachable()
	in.Operator = "Evil`\n  - name: pwned\n    url: https://x\n@everyone <b>"
	o := Evaluate(in)
	if strings.ContainsAny(o.Entry.Operator, "`\n\r<>@") {
		t.Errorf("operator not cleaned: %q", o.Entry.Operator)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "servers.yaml")
	base := "servers:\n" + entryYAML("vonage-docs", "https://mcp.vonage.com/docs/mcp") + "  # trailing comment\n"
	if err := os.WriteFile(path, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AppendEntry(path, *o.Entry); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Servers) != 2 || c.Servers[1].Name != o.Entry.Name {
		t.Fatalf("want exactly the appended entry after the original, got %+v", c.Servers)
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), base) {
		t.Error("appending must leave the existing file byte-identical above the new entry")
	}
}

func TestAppendRefusesAnEntryTheLoaderRejects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "servers.yaml")
	base := "servers:\n" + entryYAML("x", "https://x.example/mcp")
	if err := os.WriteFile(path, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AppendEntry(path, config.Server{Name: "x", URL: "https://y.example/mcp"}); err == nil {
		t.Fatal("a duplicate name must fail")
	}
	b, _ := os.ReadFile(path)
	if string(b) != base {
		t.Error("a refused append must leave the file untouched")
	}
}

func TestPRBodyCarriesTheReviewChecklist(t *testing.T) {
	body := PRBody(Evaluate(reachable()))
	for _, want := range []string{"Closes #21", "- [ ] ", "tier", "kind", "daily run"} {
		if !strings.Contains(body, want) {
			t.Errorf("PR body missing %q", want)
		}
	}
}

func entryYAML(name, url string) string {
	return "  - name: " + name + "\n    url: " + url + "\n    transport: streamable-http\n    auth: none\n" +
		"    source_of_url: test\n    status: reachable\n    tier: vendor\n    operator: X\n    kind: api\n"
}

// A watched URL with a query, fragment, port or an encoded path is the same
// endpoint to the fetcher, so none of them may slip past the duplicate check.
func TestURLVariantsCannotDodgeTheDuplicateCheck(t *testing.T) {
	for _, u := range []string{
		"https://firmenwatch.ch/api/mcp?x=1",
		"https://firmenwatch.ch/api/mcp#frag",
		"https://firmenwatch.ch:443/api/mcp",
		"https://user@firmenwatch.ch/api/mcp",
		"https://firmenwatch.ch/api/%6Dcp",
	} {
		in := reachable()
		in.Probe.URL = u
		if o := Evaluate(in); o.Promote {
			t.Errorf("%s was promoted as a new server", u)
		}
	}
}

// A long form answer with Markdown links must not be cut mid-URL: links keep
// their text, and the 80-rune cap falls on a word boundary.
func TestOperatorKeepsLinkTextAndCutsAtAWord(t *testing.T) {
	in := reachable()
	in.Operator = "Mint (https://mint.gg), publisher of the [production MCP reference](https://mcp.mint.gg) and [connection guide](https://docs.mint.gg/integrations/mcp). The official registry ID is `gg.mint.mcp/mcp`."
	got := Evaluate(in).Entry.Operator
	want := "Mint (https://mint.gg), publisher of the production MCP reference and…"
	if got != want {
		t.Errorf("operator = %q, want %q", got, want)
	}
	if n := len([]rune(got)); n > 80 {
		t.Errorf("operator is %d runes, want at most 80", n)
	}
}

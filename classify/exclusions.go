package classify

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Field-path exclusions (ruling 2, Idan 2026-09-17).
//
// A server may declare, in servers.yaml, schema subtrees whose changes are NOT
// classified. This is EXPLICIT — per server, per path, with a written reason —
// and it is never a heuristic: nothing here looks at how noisy a subtree is,
// or how many rows it contributes, or whether its name sounds inferred. A
// subtree is excluded because a human wrote down why, and the why is published
// in the site's methodology note.
//
// Why the mechanism exists. apify's two actor tools declare an output subtree
// whose own `description` says it is "Inferred from this Actor's historical
// successful runs" and that "the rows themselves are NOT returned inline in
// this response". So the subtree is a schema sampled from whatever web pages
// the actor last crawled, describing data that is not in the response at all:
// nothing a consumer of that response reads can break on it. It was 64.9% of
// every classified row, and under R-D's event counting it would have supplied
// 63% of all BREAKING events — a headline concentration number that was
// really a statement about third-party HTML. That is a false RED, and the
// dataset's "verifiable or silent" posture applies to reds exactly as it does
// to greens.
//
// Why it is config and not code: the alternative was a heuristic that
// recognised "inferred" schemas, and the history says why that is dangerous.
// latlong-map genuinely deleted five tools on 2026-09-04 and replaced them
// with a natural-language front door plus a `get_capabilities` descriptor. A
// heuristic reading `get_capabilities` as a meta-surface would have folded
// five real breaking removals into one harmless event. Heuristics may nominate
// a candidate for a human to look at; only config decides.

// exclusion is one declared subtree.
type exclusion struct {
	Path   string `yaml:"path"`
	Reason string `yaml:"reason"`
	// What the exclusion removed in this run, so the published note can state
	// its size from the record instead of from memory: every classified change
	// under the subtree, and how many of those would have been reported
	// findings (the rest were additive).
	changes, findings int
}

// exclusions is the loaded set, keyed by server name.
type exclusions map[string][]*exclusion

// loadExclusions reads every server's `exclude_field_paths` from servers.yaml.
// A missing file is not an error (the classifier runs over snapshots/ alone in
// tests); a malformed one is, because silently classifying an excluded subtree
// would change published numbers with no trace.
func loadExclusions(root string) (exclusions, error) {
	b, err := os.ReadFile(filepath.Join(root, "servers.yaml"))
	if os.IsNotExist(err) {
		return exclusions{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f struct {
		Servers []struct {
			Name    string       `yaml:"name"`
			Exclude []*exclusion `yaml:"exclude_field_paths"`
		} `yaml:"servers"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("servers.yaml: %w", err)
	}
	out := exclusions{}
	for _, s := range f.Servers {
		for _, e := range s.Exclude {
			if s.Name == "" || e.Path == "" {
				return nil, fmt.Errorf("servers.yaml: exclude_field_paths entry with no server name or no path")
			}
			// A reason is MANDATORY. An exclusion with no stated reason is
			// indistinguishable from hiding an inconvenient number, and the
			// reason is what the methodology note publishes.
			if strings.TrimSpace(e.Reason) == "" {
				return nil, fmt.Errorf("servers.yaml: %s excludes %q with no reason; every exclusion must say why, it is published", s.Name, e.Path)
			}
			out[s.Name] = append(out[s.Name], e)
		}
	}
	return out, nil
}

// excluded reports whether a change at fieldPath on this server is excluded.
// A declared path matches itself and everything beneath it, on a SEGMENT
// boundary: "output.a" excludes "output.a" and "output.a.b" but never
// "output.ab".
func (x exclusions) excluded(server, fieldPath string) bool {
	return x.match(server, fieldPath) != nil
}

func (x exclusions) match(server, fieldPath string) *exclusion {
	if fieldPath == "" {
		return nil // an operation-level change has no path to exclude
	}
	for _, e := range x[server] {
		if fieldPath == e.Path || strings.HasPrefix(fieldPath, e.Path+".") {
			return e
		}
	}
	return nil
}

// drop reports whether a classified change is excluded, and counts it.
func (x exclusions) drop(server, fieldPath string, reported bool) bool {
	e := x.match(server, fieldPath)
	if e == nil {
		return false
	}
	e.changes++
	if reported {
		e.findings++
	}
	return true
}

// Declared returns every exclusion, server-sorted then path-sorted, for the
// report and the site's methodology note. Publishing the list is half the
// mechanism: an exclusion nobody can see is indistinguishable from a silent
// filter.
func (x exclusions) Declared() []DeclaredExclusion {
	var out []DeclaredExclusion
	for server, es := range x {
		for _, e := range es {
			out = append(out, DeclaredExclusion{Server: server, Path: e.Path, Reason: e.Reason,
				ChangesExcluded: e.changes, FindingsExcluded: e.findings})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// DeclaredExclusion is one published exclusion row (data/summary.json →
// the site's methodology note).
type DeclaredExclusion struct {
	Server string `json:"server"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
	// ChangesExcluded counts every classified change under the subtree over
	// the whole history, additive included; FindingsExcluded counts those
	// that would otherwise have been reported findings. Stated beside the
	// headline so the size of what is left out is never smaller in the
	// reader's head than in the record.
	ChangesExcluded  int `json:"changes_excluded"`
	FindingsExcluded int `json:"findings_excluded"`
}

package classify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// The schema census answers the dataset's headline question: what fraction of
// public MCP tools publish an output schema at all.
//
// It is descriptive, never judgmental — it counts what a tool declares and
// never decides whether a change to it is breaking. Classification stays the
// collector's job, in exactly one implementation (see classify.go); nothing
// here approximates a diff rule.
//
// It reads the raw `tools` array out of a stored snapshot rather than a parsed
// Contract, because the question is about the schema AS PUBLISHED — including
// the keywords a normalizing loader would fold away. Reading stored files also
// means the census covers the whole history the moment it ships, with no
// re-fetch, and recomputes identically on every run.

// composition keywords make a schema more than a flat object. The 2026-07-28
// revision lifted the flat-object restriction on outputSchema, so a schema
// that composes is newly legal — and materially harder for a caller to
// validate against than a flat one.
var compositionKeywords = []string{
	"oneOf", "anyOf", "allOf", "not", // combinators
	"if", "then", "else", // conditionals
	"$ref", "$dynamicRef", // references
}

// SchemaCensus counts declared schema shapes over a set of tools. Every field
// is a count of TOOLS, so each one shares the Tools denominator.
type SchemaCensus struct {
	// Tools is the denominator for every other field here.
	Tools int `json:"tools"`
	// WithOutputSchema is the headline numerator: tools declaring any
	// outputSchema at all.
	WithOutputSchema int `json:"with_output_schema"`
	// WithNonTrivialInputSchema counts tools whose inputSchema actually
	// constrains something — it has properties, or a non-empty required. A
	// tool taking `{}` declares an input schema that says nothing.
	WithNonTrivialInputSchema int `json:"with_non_trivial_input_schema"`
	// OutputSchemaComposed counts tools whose outputSchema uses a composition
	// keyword anywhere within it (see compositionKeywords).
	OutputSchemaComposed int `json:"output_schema_composed"`
	// OutputSchemaNonObjectRoot counts tools whose outputSchema declares a
	// root type that is not "object" — newly legal, and a case any validator
	// has to handle. A schema that declares NO root type is not counted:
	// absence is ambiguous, and counting ambiguity would inflate the figure.
	OutputSchemaNonObjectRoot int `json:"output_schema_non_object_root"`
	// CoverageDisagreements counts SERVERS (not tools) whose recomputed
	// coverage differs from the percentage stored in their snapshot — see
	// coverageDisagreement. It is a self-check on the headline number and is
	// meaningful only on the corpus total, where it is expected to be 0.
	CoverageDisagreements int `json:"coverage_disagreements"`
}

func (c *SchemaCensus) add(o SchemaCensus) {
	c.Tools += o.Tools
	c.WithOutputSchema += o.WithOutputSchema
	c.WithNonTrivialInputSchema += o.WithNonTrivialInputSchema
	c.OutputSchemaComposed += o.OutputSchemaComposed
	c.OutputSchemaNonObjectRoot += o.OutputSchemaNonObjectRoot
}

// CoveragePct is the headline percentage, or nil when there is no denominator.
// It returns a pointer so a caller can never render "0%" for "no data".
func (c SchemaCensus) CoveragePct() *float64 {
	if c.Tools == 0 {
		return nil
	}
	p := round2(100 * float64(c.WithOutputSchema) / float64(c.Tools))
	return &p
}

// rawTool is one tool as published. The schemas stay json.RawMessage: the
// census inspects the declared keywords, so nothing may normalize them first.
type rawTool struct {
	Name         string          `json:"name"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
}

// censusOfTools counts one server's published tool surface.
func censusOfTools(tools []rawTool) SchemaCensus {
	c := SchemaCensus{Tools: len(tools)}
	for _, t := range tools {
		if isNonTrivialInputSchema(t.InputSchema) {
			c.WithNonTrivialInputSchema++
		}
		if !hasSchema(t.OutputSchema) {
			continue
		}
		c.WithOutputSchema++
		if usesComposition(t.OutputSchema) {
			c.OutputSchemaComposed++
		}
		if hasNonObjectRoot(t.OutputSchema) {
			c.OutputSchemaNonObjectRoot++
		}
	}
	return c
}

// hasSchema reports whether a schema field was actually published. A missing
// field, a literal null and `{}` all mean "nothing declared" — `{}` is a valid
// JSON Schema that constrains nothing, so counting it as coverage would be the
// most flattering possible reading of the headline number.
func hasSchema(raw json.RawMessage) bool {
	obj, ok := decodeObject(raw)
	return ok && len(obj) > 0
}

// isNonTrivialInputSchema reports whether an inputSchema constrains anything:
// it has at least one property, or a non-empty required list.
func isNonTrivialInputSchema(raw json.RawMessage) bool {
	obj, ok := decodeObject(raw)
	if !ok {
		return false
	}
	if props, ok := obj["properties"].(map[string]any); ok && len(props) > 0 {
		return true
	}
	if req, ok := obj["required"].([]any); ok && len(req) > 0 {
		return true
	}
	return false
}

// hasNonObjectRoot reports whether the root declares a type that is not
// "object". `type` may be a string or, since draft 2019-09, an array of them;
// an array counts as non-object only when "object" is not among the options.
func hasNonObjectRoot(raw json.RawMessage) bool {
	obj, ok := decodeObject(raw)
	if !ok {
		return false
	}
	switch t := obj["type"].(type) {
	case string:
		return t != "object"
	case []any:
		if len(t) == 0 {
			return false
		}
		for _, v := range t {
			if s, ok := v.(string); ok && s == "object" {
				return false
			}
		}
		return true
	}
	return false // no declared root type: ambiguous, not counted
}

// usesComposition reports whether a composition keyword appears ANYWHERE in
// the schema. Nesting counts: a flat-looking root whose property is a oneOf
// still forces a caller to handle the branch.
func usesComposition(raw json.RawMessage) bool {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	return walkForComposition(v)
}

func walkForComposition(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range compositionKeywords {
			if _, ok := t[k]; ok {
				return true
			}
		}
		for _, child := range t {
			if walkForComposition(child) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if walkForComposition(child) {
				return true
			}
		}
	}
	return false
}

func decodeObject(raw json.RawMessage) (map[string]any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

// Catalog sources for the census (brief §2.5): which layer a server's
// coverage was counted over.
const (
	CatalogSurface  = "surface"
	CatalogExpanded = "expanded"
)

// censusTools is the tool set a server's census is counted over: the
// EXPANDED domain catalog when the snapshot has one with tools, else the
// surface as served. Counting a meta-gated server's surface would measure
// its three wrappers, not its product.
func censusTools(root, server, key string) ([]rawTool, string, error) {
	rel := filepath.Join("snapshots", server, key+".json")
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return nil, "", err
	}
	var f struct {
		Tools    []rawTool `json:"tools"`
		Expanded *struct {
			Tools []rawTool `json:"tools"`
		} `json:"expanded"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, "", fmt.Errorf("%s: %w", rel, err)
	}
	if f.Expanded != nil && len(f.Expanded.Tools) > 0 {
		return f.Expanded.Tools, CatalogExpanded, nil
	}
	return f.Tools, CatalogSurface, nil
}

// newestVersion picks the highest version from a declared supportedVersions
// list. MCP revisions are ISO dates, so lexicographic order IS chronological
// order; nothing here needs to parse a date.
func newestVersion(versions []string) string {
	best := ""
	for _, v := range versions {
		if v > best {
			best = v
		}
	}
	return best
}

// coverageDisagreement reports servers whose recomputed outputSchema coverage
// disagrees with the percentage the snapshot writer stored alongside it.
//
// The two are computed by different code in different modules — internal/
// snapshot at capture time, censusOfTools at report time — which is precisely
// the shape that has silently diverged before. Neither is trusted to check
// itself: the report states the disagreement instead of quietly picking one.
//
// The comparison deliberately re-applies the WRITER's truncating formula
// rather than comparing rounded percentages: the two round differently (the
// writer truncates 2/3 to 66.66, round2 gives 66.67), and a rounding style is
// not a divergence. Comparing through one formula makes this ask the only
// question worth asking — do the two count the same tools? A false alarm on
// the headline number is worse than none, because it teaches a reader to
// ignore the warning that matters.
//
// A real disagreement is possible and meaningful: censusOfTools does not count
// an empty `{}` outputSchema, which the writer does.
func coverageDisagreement(recomputed *SchemaCensus, stored *float64) bool {
	if recomputed == nil || stored == nil {
		return false
	}
	return storedStylePct(recomputed.WithOutputSchema, recomputed.Tools) != *stored
}

// storedStylePct mirrors internal/snapshot.New's percentage exactly, including
// its truncation. It exists only for coverageDisagreement; every percentage
// this package RENDERS goes through round2.
func storedStylePct(n, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(int(10000*float64(n)/float64(total))) / 100
}

// VersionCensus is the protocol-version distribution over the corpus: how many
// servers evidenced each revision, and by what evidence.
type VersionCensus struct {
	// ByVersion maps a protocol version to the number of servers evidencing
	// it. Ordered output comes from Versions().
	ByVersion map[string]int `json:"by_version"`
	// Servers is the denominator: servers contributing any version evidence.
	Servers int `json:"servers"`
	// Unknown counts servers in the roster for which no evidence exists at all.
	Unknown int `json:"unknown"`
	// BySource records which evidence decided each server's version, so a
	// reader can tell a negotiated version from a declared one.
	BySource map[string]int `json:"by_source"`
	// Declared counts servers that advertised a supportedVersions list via
	// server/discover — the only DECLARED (rather than negotiated) evidence.
	Declared int `json:"declared"`
}

// Version evidence sources, strongest first. A negotiated version is what the
// SDK and the server settled on; a declared list is what the server says it
// supports, which is strictly more informative.
const (
	VersionSourceDiscover   = "server/discover supportedVersions"
	VersionSourceNegotiated = "initialize/discover negotiated (snapshot)"
	VersionSourceHeader     = "Mcp-Protocol-Version response header"
)

// Versions returns the distribution newest-version-first, for rendering.
func (v VersionCensus) Versions() []struct {
	Version string
	Servers int
} {
	out := make([]struct {
		Version string
		Servers int
	}, 0, len(v.ByVersion))
	for ver, n := range v.ByVersion {
		out = append(out, struct {
			Version string
			Servers int
		}{ver, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Servers != out[j].Servers {
			return out[i].Servers > out[j].Servers
		}
		return out[i].Version > out[j].Version
	})
	return out
}

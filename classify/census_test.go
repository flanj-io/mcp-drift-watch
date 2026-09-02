package classify

import (
	"encoding/json"
	"testing"
)

func censusTool(input, output string) rawTool {
	t := rawTool{Name: "t"}
	if input != "" {
		t.InputSchema = json.RawMessage(input)
	}
	if output != "" {
		t.OutputSchema = json.RawMessage(output)
	}
	return t
}

func TestCensusOfTools(t *testing.T) {
	tests := []struct {
		name  string
		tools []rawTool
		want  SchemaCensus
	}{
		{
			name:  "no tools yields an empty census",
			tools: nil,
			want:  SchemaCensus{},
		},
		{
			name:  "a tool with no output schema is not coverage",
			tools: []rawTool{censusTool(`{"type":"object","properties":{"a":{"type":"string"}}}`, "")},
			want:  SchemaCensus{Tools: 1, WithNonTrivialInputSchema: 1},
		},
		{
			// The most flattering possible reading of the headline number
			// would be to count `{}` — it is a valid schema that constrains
			// nothing, so it is not coverage.
			name:  "an empty output schema is not coverage",
			tools: []rawTool{censusTool(`{}`, `{}`)},
			want:  SchemaCensus{Tools: 1},
		},
		{
			name:  "a null output schema is not coverage",
			tools: []rawTool{censusTool(`{}`, `null`)},
			want:  SchemaCensus{Tools: 1},
		},
		{
			name:  "a flat object output schema is plain coverage",
			tools: []rawTool{censusTool(`{"required":["x"]}`, `{"type":"object","properties":{"a":{"type":"string"}}}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, WithNonTrivialInputSchema: 1},
		},
		{
			name:  "an input schema with only empty properties is trivial",
			tools: []rawTool{censusTool(`{"type":"object","properties":{}}`, "")},
			want:  SchemaCensus{Tools: 1},
		},
		{
			name:  "an input schema with an empty required list is trivial",
			tools: []rawTool{censusTool(`{"type":"object","required":[]}`, "")},
			want:  SchemaCensus{Tools: 1},
		},
		{
			name:  "oneOf at the root composes",
			tools: []rawTool{censusTool("", `{"oneOf":[{"type":"object"},{"type":"null"}]}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, OutputSchemaComposed: 1},
		},
		{
			// A flat-looking root whose property branches still forces the
			// caller to handle the branch.
			name:  "a nested anyOf composes",
			tools: []rawTool{censusTool("", `{"type":"object","properties":{"a":{"anyOf":[{"type":"string"}]}}}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, OutputSchemaComposed: 1},
		},
		{
			name:  "a $ref composes",
			tools: []rawTool{censusTool("", `{"type":"object","properties":{"a":{"$ref":"#/$defs/x"}}}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, OutputSchemaComposed: 1},
		},
		{
			name:  "an if/then conditional composes",
			tools: []rawTool{censusTool("", `{"type":"object","if":{"x":1},"then":{"y":2}}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, OutputSchemaComposed: 1},
		},
		{
			name:  "an array root is a non-object root",
			tools: []rawTool{censusTool("", `{"type":"array","items":{"type":"string"}}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, OutputSchemaNonObjectRoot: 1},
		},
		{
			name:  "a string root is a non-object root",
			tools: []rawTool{censusTool("", `{"type":"string"}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, OutputSchemaNonObjectRoot: 1},
		},
		{
			// Absence is ambiguous, and counting ambiguity would inflate the
			// figure.
			name:  "an absent root type is not counted as non-object",
			tools: []rawTool{censusTool("", `{"properties":{"a":{"type":"string"}}}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1},
		},
		{
			name:  "a type union containing object is not a non-object root",
			tools: []rawTool{censusTool("", `{"type":["object","null"]}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1},
		},
		{
			name:  "a type union without object is a non-object root",
			tools: []rawTool{censusTool("", `{"type":["string","null"]}`)},
			want:  SchemaCensus{Tools: 1, WithOutputSchema: 1, OutputSchemaNonObjectRoot: 1},
		},
		{
			name: "counts accumulate across tools",
			tools: []rawTool{
				censusTool(`{"properties":{"a":{}}}`, `{"type":"object"}`),
				censusTool(`{"properties":{"b":{}}}`, `{"type":"array","oneOf":[{}]}`),
				censusTool("", ""),
			},
			want: SchemaCensus{
				Tools: 3, WithOutputSchema: 2, WithNonTrivialInputSchema: 2,
				OutputSchemaComposed: 1, OutputSchemaNonObjectRoot: 1,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := censusOfTools(tt.tools)
			if got != tt.want {
				t.Errorf("censusOfTools() =\n  %+v\nwant\n  %+v", got, tt.want)
			}
		})
	}
}

// A malformed schema must never take the whole run down, and must never be
// silently counted as coverage.
func TestCensusToleratesMalformedSchemas(t *testing.T) {
	got := censusOfTools([]rawTool{censusTool(`not json`, `also not json`)})
	want := SchemaCensus{Tools: 1}
	if got != want {
		t.Errorf("censusOfTools() = %+v, want %+v", got, want)
	}
}

func TestCoveragePctNilWithoutDenominator(t *testing.T) {
	if got := (SchemaCensus{}).CoveragePct(); got != nil {
		t.Errorf("CoveragePct() = %v, want nil so a caller cannot render 0%% for no data", *got)
	}
	c := SchemaCensus{Tools: 4, WithOutputSchema: 1}
	if got := c.CoveragePct(); got == nil || *got != 25 {
		t.Errorf("CoveragePct() = %v, want 25", got)
	}
}

// The guard exists to catch the two implementations counting different tools —
// not to flag the fact that they round differently.
func TestCoverageDisagreementIgnoresRoundingStyle(t *testing.T) {
	// 2 of 3: the writer truncates to 66.66, round2 would give 66.67.
	c := &SchemaCensus{Tools: 3, WithOutputSchema: 2}
	stored := 66.66
	if coverageDisagreement(c, &stored) {
		t.Error("rounding style must not read as a divergence")
	}
	// A genuinely different tool count must still be caught.
	other := 33.33
	if !coverageDisagreement(c, &other) {
		t.Error("a real disagreement in counted tools must be reported")
	}
}

func TestCoverageDisagreementNeedsBothSides(t *testing.T) {
	stored := 50.0
	if coverageDisagreement(nil, &stored) {
		t.Error("no census means nothing to compare")
	}
	if coverageDisagreement(&SchemaCensus{Tools: 1}, nil) {
		t.Error("no stored value means nothing to compare")
	}
}

// MCP revisions are ISO dates, so lexicographic order is chronological order.
func TestNewestVersion(t *testing.T) {
	got := newestVersion([]string{"2025-06-18", "2026-07-28", "2025-11-25"})
	if got != "2026-07-28" {
		t.Errorf("newestVersion() = %q, want 2026-07-28", got)
	}
	if got := newestVersion(nil); got != "" {
		t.Errorf("newestVersion(nil) = %q, want empty", got)
	}
}

func TestVersionCensusOrdersByServerCount(t *testing.T) {
	v := VersionCensus{ByVersion: map[string]int{
		"2025-06-18": 3, "2026-07-28": 10, "2025-11-25": 3,
	}}
	rows := v.Versions()
	if rows[0].Version != "2026-07-28" || rows[0].Servers != 10 {
		t.Fatalf("first row = %+v, want the most common revision", rows[0])
	}
	// Ties break newest-first, so the order is stable across runs.
	if rows[1].Version != "2025-11-25" || rows[2].Version != "2025-06-18" {
		t.Errorf("tie order = %q, %q; want newest first", rows[1].Version, rows[2].Version)
	}
}

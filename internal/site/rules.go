package site

// Rule describes one classifier rule id as the page explains it. The ids, and
// the kind and severity each carries, belong to the collector's contract/diff
// package — the one classifier, ever (its table is contract/diff/severity.go,
// ruling R-A/R-B of 2026-09-17) — and are copied here as data so the page can
// name a consequence beside every rule. Nothing here classifies: a rule id the
// record carries that this table does not know is rendered with its id and
// the kind and severity the RECORD states, never re-interpreted.
type Rule struct {
	ID string `json:"rule"`
	// Kind is WHAT moved (wording | input | output | catalog) and Severity
	// HOW MUCH it matters (breaking | warning | info) — two separate fields
	// (R-A); the single `class` label they replace mixed the two.
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	// Reported is false for R-B's additive cells: the classifier returns the
	// change, but it is not a finding and never reaches the record.
	Reported bool `json:"reported"`
	// Trigger is what the classifier saw between the two contracts.
	Trigger string `json:"trigger"`
	// Consequence is the one sentence a caller needs: what breaks, or does not.
	Consequence string `json:"consequence"`
}

// r builds a reported rule; a builds an additive (unreported) one.
func r(id, kind, sev, trigger, consequence string) Rule {
	return Rule{ID: id, Kind: kind, Severity: sev, Reported: true, Trigger: trigger, Consequence: consequence}
}
func a(id, kind, trigger, consequence string) Rule {
	return Rule{ID: id, Kind: kind, Trigger: trigger, Consequence: consequence}
}

// rules is the classifier's vocabulary as of the collector pin in
// classify/go.mod, in the order the classifier declares it: catalog, inputs,
// outputs, wording. TestRulesMatchClassifier keeps it in step with the record.
var rules = []Rule{
	r("operation-removed", "catalog", SeverityBreaking,
		"A tool present in the earlier contract is absent from the later one.",
		"Every call to that tool now fails; an agent that learned it yesterday has nothing to call today."),
	r("operation-renamed", "catalog", SeverityBreaking,
		"A tool disappeared and one with an identical input schema appeared under another name.",
		"Callers using the old name fail until they are updated; the capability itself is still there."),
	r("catalog-moved-behind-meta-tools", "catalog", SeverityInfo,
		"A server's tools moved behind discovery meta-tools: tools/list now lists a search or toolset tool in their place.",
		"The tools still exist, reached a different way. Recorded as ONE event, never as one removal per tool no longer listed."),
	a("operation-added", "catalog",
		"A tool is present in the later contract and was not in the earlier one.",
		"Nothing that worked before is affected; the surface grew. Not reported."),

	r("input-required-property-added", "input", SeverityWarning,
		"A property joined a tool's input schema and is listed as required.",
		"A caller that does not send the new field is rejected, with no change on its own side."),
	a("input-optional-property-added", "input",
		"A property joined a tool's input schema and is not required.",
		"Existing calls keep working; the new field is accepted if sent. Not reported."),
	r("input-property-renamed", "input", SeverityInfo,
		"A property left a tool's input schema and a same-typed one arrived under a name that normalises to the same key (branchId, branch_id and branch-id are one name).",
		"Callers still sending the old name must switch to the new one; the parameter itself is unchanged."),
	r("input-required-property-removed", "input", SeverityInfo,
		"A property callers were required to send left a tool's input schema.",
		"Callers can stop sending it; a server that rejects unknown fields rejects callers that do not."),
	r("input-optional-property-removed", "input", SeverityInfo,
		"A property callers could send left a tool's input schema.",
		"Depending on whether the new schema forbids unknown fields, a caller still sending it is ignored or rejected; the row says which."),
	a("input-type-widened", "input",
		"The declared type of an input property now accepts more than it did.",
		"Every argument sent before still validates. Not reported."),
	r("input-type-narrowed", "input", SeverityInfo,
		"The declared type of an input property now accepts less than it did (number to integer, a union that lost a member).",
		"A caller sending the dropped type is rejected."),
	r("input-type-changed", "input", SeverityInfo,
		"The declared type of an input property was replaced outright.",
		"Values that validated yesterday do not today; the caller's code has to change to keep calling."),
	r("input-enum-value-removed", "input", SeverityInfo,
		"A value left an input property's enum.",
		"A caller still sending that value is rejected."),
	a("input-enum-value-added", "input",
		"A value joined an input property's enum.",
		"Existing calls keep working; one more value is accepted. Not reported."),
	r("input-enum-value-replaced", "input", SeverityInfo,
		"Values left and arrived in an input property's enum in one revision.",
		"A caller still sending a departed value is rejected."),

	r("output-required-property-removed", "output", SeverityBreaking,
		"A property the output schema listed as required is gone.",
		"A field the consumer could rely on being present can now be absent; code that reads it unconditionally breaks."),
	r("output-optional-property-renamed", "output", SeverityWarning,
		"An output property the schema declared without requiring it left, and a same-typed one arrived under a name that normalises to the same key.",
		"A consumer reading the old name finds nothing there; the row says what it is called now."),
	r("output-optional-property-removed", "output", SeverityWarning,
		"A property the output schema declared, without requiring it, is gone.",
		"A field the consumer may have been reading is no longer declared."),
	r("output-property-renamed", "output", SeverityBreaking,
		"A required output property left and a same-typed one arrived under a name that normalises to the same key.",
		"Consumer code reading the old name finds nothing there."),
	a("output-optional-property-added", "output",
		"A property joined a tool's output schema.",
		"A consumer that ignores unknown fields is unaffected. Not reported."),
	r("output-property-type-widened", "output", SeverityBreaking,
		"The declared type of an output property now admits more than it did.",
		"The consumer may receive a type it never handled."),
	r("output-property-type-narrowed", "output", SeverityBreaking,
		"The declared type of an output property now admits less than it did.",
		"A branch the consumer wrote for the dropped type is dead, or the field's data is gone."),
	r("output-property-type-changed", "output", SeverityBreaking,
		"The declared type of an output property was replaced outright.",
		"Consumer code that parsed the old type breaks on the new one, silently if it does not validate."),
	r("output-enum-value-removed", "output", SeverityBreaking,
		"A value left an output property's enum.",
		"A value the consumer's code may branch on has disappeared from the declared set."),
	r("output-enum-value-added", "output", SeverityWarning,
		"A value joined an output property's enum.",
		"Responses may carry a value the consumer has no branch for; nothing it already handles stopped being valid."),
	r("output-enum-value-replaced", "output", SeverityBreaking,
		"Values left and arrived in an output property's enum in one revision.",
		"A value the consumer branches on is gone, and one it has never seen can arrive."),
	r("output-schema-removed", "output", SeverityBreaking,
		"A tool that declared an outputSchema no longer does.",
		"A consumer validating responses against the declared shape has nothing to validate against."),
	a("output-schema-declared", "output",
		"A tool that declared no outputSchema now does.",
		"The response shape is now stated where it was not. Not reported."),

	r("description-changed", "wording", SeverityWarning,
		"A tool's description text differs between the two contracts — beyond whitespace, case and punctuation, and at most once per tool per day.",
		"The wording an agent reads to choose and call the tool changed; its behaviour may or may not have."),
}

// ruleByID looks a rule up; ok is false for an id this table does not know.
func ruleByID(id string) (Rule, bool) {
	for _, r := range rules {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
}

// AllRules returns the vocabulary in declaration order, for the export and
// the glossary.
func AllRules() []Rule {
	out := make([]Rule, len(rules))
	copy(out, rules)
	return out
}

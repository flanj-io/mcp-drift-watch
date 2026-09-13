package site

// Rule describes one classifier rule id as the page explains it. The ids and
// the class each emits belong to the collector's contract/diff package — the
// one classifier, ever — and are copied here as data so the page can name a
// consequence beside every rule. Nothing here classifies: a rule id the record
// carries that this table does not know is rendered with its id and class and
// no sentence, never re-interpreted.
type Rule struct {
	ID    string `json:"rule"`
	Class string `json:"class"`
	// Severity is the store's tier for the class (severityFor).
	Severity string `json:"severity"`
	// Reported says whether findings under this rule reach the page at all.
	Reported bool `json:"reported"`
	// Trigger is what the classifier saw between the two contracts.
	Trigger string `json:"trigger"`
	// Consequence is the one sentence a caller needs: what breaks, or does not.
	Consequence string `json:"consequence"`
}

// rules is the classifier's vocabulary as of collector
// v0.0.0-20260829134804-535cad808f3c (contract/diff/diff.go), in the order the
// classifier declares it: operations, inputs, outputs, wording.
var rules = []Rule{
	{ID: "operation-removed", Class: "BREAKING",
		Trigger:     "A tool present in the earlier contract is absent from the later one.",
		Consequence: "Every call to that tool now fails; an agent that learned it yesterday has nothing to call today."},
	{ID: "operation-renamed", Class: "BREAKING",
		Trigger:     "A tool disappeared and one with the same shape appeared under another name.",
		Consequence: "Callers using the old name fail until they are updated; the capability itself is still there."},
	{ID: "operation-added", Class: "NON_BREAKING",
		Trigger:     "A tool is present in the later contract and was not in the earlier one.",
		Consequence: "Nothing that worked before is affected; the surface grew."},
	{ID: "input-required-property-added", Class: "BREAKING",
		Trigger:     "A property joined a tool's input schema and is listed as required.",
		Consequence: "A caller that does not send the new field is rejected, with no change on its own side."},
	{ID: "input-optional-property-added", Class: "NON_BREAKING",
		Trigger:     "A property joined a tool's input schema and is not required.",
		Consequence: "Existing calls keep working; the new field is accepted if sent."},
	{ID: "input-property-removed", Class: "BREAKING",
		Trigger:     "A property left a tool's input schema, required or not.",
		Consequence: "A caller still sending the field is, depending on the server, ignored or rejected — and a required one has no replacement."},
	{ID: "input-type-changed", Class: "BREAKING",
		Trigger:     "The declared type of an input property is not the type it was.",
		Consequence: "Values that validated yesterday do not today; the caller's code has to change to keep calling."},
	{ID: "input-enum-value-removed", Class: "BREAKING",
		Trigger:     "A value left an input property's enum.",
		Consequence: "A caller still sending that value is rejected."},
	{ID: "input-enum-value-added", Class: "NON_BREAKING",
		Trigger:     "A value joined an input property's enum.",
		Consequence: "Existing calls keep working; one more value is accepted."},
	{ID: "output-required-property-removed", Class: "BREAKING",
		Trigger:     "A property the output schema listed as required is gone.",
		Consequence: "A field the consumer could rely on being present can now be absent; code that reads it unconditionally breaks."},
	{ID: "output-optional-property-added", Class: "NON_BREAKING",
		Trigger:     "A property joined a tool's output schema.",
		Consequence: "Responses may carry a field the consumer has not seen; a consumer that ignores unknown fields is unaffected."},
	{ID: "output-property-type-changed", Class: "BREAKING",
		Trigger:     "The declared type of an output property is not the type it was.",
		Consequence: "Consumer code that parsed the old type breaks on the new one, silently if it does not validate."},
	{ID: "output-enum-value-removed", Class: "BREAKING",
		Trigger:     "A value left an output property's enum.",
		Consequence: "A value the consumer's code may branch on has disappeared from the declared set."},
	{ID: "output-enum-value-added", Class: "NON_BREAKING",
		Trigger:     "A value joined an output property's enum.",
		Consequence: "Responses may carry a value the consumer has not handled; existing values are unchanged."},
	{ID: "output-schema-removed", Class: "BREAKING",
		Trigger:     "A tool that declared an outputSchema no longer does.",
		Consequence: "A consumer validating responses against the declared shape has nothing to validate against."},
	{ID: "output-schema-declared", Class: "NON_BREAKING",
		Trigger:     "A tool that declared no outputSchema now does.",
		Consequence: "Nothing changes for existing consumers; the response shape is now stated where it was not."},
	{ID: "description-changed", Class: "DESCRIPTION",
		Trigger:     "A tool's description text differs between the two contracts.",
		Consequence: "The wording an agent reads to choose and call the tool changed; its behaviour may or may not have."},
}

func init() {
	for i := range rules {
		rules[i].Severity = severityFor(rules[i].Class)
		rules[i].Reported = reportable(rules[i].Class)
	}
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

package site

import (
	"strings"
	"testing"
)

func render(spans []Span) string {
	var b strings.Builder
	for _, s := range spans {
		switch s.Op {
		case OpEqual:
			b.WriteString(s.Text)
		case OpDelete:
			b.WriteString("[-" + s.Text + "-]")
		case OpInsert:
			b.WriteString("[+" + s.Text + "+]")
		case OpGap:
			b.WriteString("…")
		}
	}
	return b.String()
}

// TestDiffWordsPinpointsTheEdit: a vendor rewording one word in a 40-word tool
// description is the whole point of the DESCRIPTION class. The diff has to show
// which word, not two walls of text.
func TestDiffWordsPinpointsTheEdit(t *testing.T) {
	before := "Create or update a Linear document. If id is provided, updates the existing document; otherwise creates a new one."
	after := "Create or update a Linear document. If id is provided, edits the existing document; otherwise creates a new one."

	got := render(DiffWords(before, after))
	if !strings.Contains(got, "[-updates-]") || !strings.Contains(got, "[+edits+]") {
		t.Fatalf("edit not isolated:\n%s", got)
	}
	// Everything else must survive as equal text, not be re-reported as a change.
	if strings.Count(got, "[-") != 1 || strings.Count(got, "[+") != 1 {
		t.Errorf("expected exactly one deletion and one insertion:\n%s", got)
	}
}

func TestDiffWordsPureAppendAndRemoval(t *testing.T) {
	got := render(DiffWords("alpha beta", "alpha beta gamma"))
	if !strings.Contains(got, "[+gamma+]") || strings.Contains(got, "[-") {
		t.Errorf("append rendered as %s", got)
	}
	got = render(DiffWords("alpha beta gamma", "alpha gamma"))
	if !strings.Contains(got, "[-beta-]") || strings.Contains(got, "[+") {
		t.Errorf("removal rendered as %s", got)
	}
}

func TestDiffWordsIdenticalAndEmpty(t *testing.T) {
	if spans := DiffWords("same text", "same text"); len(spans) != 1 || spans[0].Op != OpEqual {
		t.Errorf("identical input produced %v", spans)
	}
	if got := render(DiffWords("", "now has text")); !strings.Contains(got, "[+now has text+]") {
		t.Errorf("insert-from-empty rendered as %s", got)
	}
	if got := render(DiffWords("had text", "")); !strings.Contains(got, "[-had text-]") {
		t.Errorf("delete-to-empty rendered as %s", got)
	}
}

// TestDiffWordsCollapsesUntouchedText: tool descriptions run to thousands of
// words. Unchanged stretches must collapse to a gap or the page is unreadable.
func TestDiffWordsCollapsesUntouchedText(t *testing.T) {
	filler := strings.Repeat("lorem ", 200)
	before := filler + "before " + filler
	after := filler + "after " + filler

	spans := DiffWords(before, after)
	got := render(spans)
	if !strings.Contains(got, "…") {
		t.Fatalf("long unchanged runs were not collapsed:\n%.300s", got)
	}
	if !strings.Contains(got, "[-before-]") || !strings.Contains(got, "[+after+]") {
		t.Errorf("the actual edit was lost in collapsing:\n%.300s", got)
	}
	// Context is preserved on both sides of the edit.
	var eqNearEdit int
	for i, s := range spans {
		if s.Op == OpDelete && i > 0 && spans[i-1].Op == OpEqual {
			eqNearEdit++
		}
	}
	if eqNearEdit == 0 {
		t.Error("no leading context kept around the edit")
	}
	// The rendered result must be far shorter than the input.
	if len(got) > len(before)/2 {
		t.Errorf("collapsed output is %d chars against %d of input", len(got), len(before))
	}
}

// A rewrite too large to align word-by-word must still render, as a whole-block
// replacement rather than a hang.
func TestDiffWordsHugeRewriteFallsBack(t *testing.T) {
	before := strings.Repeat("alpha ", 3000)
	after := strings.Repeat("omega ", 3000)
	spans := DiffWords(before, after)
	if len(spans) == 0 {
		t.Fatal("no spans for a full rewrite")
	}
	var sawDel, sawIns bool
	for _, s := range spans {
		if s.Op == OpDelete {
			sawDel = true
		}
		if s.Op == OpInsert {
			sawIns = true
		}
	}
	if !sawDel || !sawIns {
		t.Errorf("full rewrite did not produce both sides: %d spans", len(spans))
	}
}

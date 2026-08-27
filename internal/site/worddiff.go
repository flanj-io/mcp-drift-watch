package site

import "strings"

// Op is what happened to a span of words between two descriptions.
type Op string

const (
	OpEqual  Op = "eq"
	OpDelete Op = "del"
	OpInsert Op = "ins"
	// OpGap stands in for a long unchanged stretch that was collapsed away.
	OpGap Op = "gap"
)

// Span is one run of words sharing an Op.
type Span struct {
	Op   Op
	Text string
}

const (
	// contextWords kept either side of an edit when collapsing.
	contextWords = 10
	// alignLimit caps the quadratic alignment. Tool descriptions can run to
	// thousands of words; past this the diff degrades to a whole-block
	// replacement rather than burning time on an alignment nobody can read.
	alignLimit = 600
)

// DiffWords produces a word-level diff of two tool descriptions, with long
// unchanged stretches collapsed to a gap.
//
// The DESCRIPTION class exists because vendors reword tool descriptions that
// agents are steering on, and a wording change is invisible unless the exact
// edit is shown. Common prefix and suffix are trimmed first, which makes the
// usual case — one word rewritten inside an otherwise identical description —
// linear, and keeps the alignment below to the part that actually differs.
func DiffWords(before, after string) []Span {
	bw, aw := strings.Fields(before), strings.Fields(after)

	// Trim the common head and tail.
	head := 0
	for head < len(bw) && head < len(aw) && bw[head] == aw[head] {
		head++
	}
	tail := 0
	for tail < len(bw)-head && tail < len(aw)-head &&
		bw[len(bw)-1-tail] == aw[len(aw)-1-tail] {
		tail++
	}

	prefix := bw[:head]
	suffix := bw[len(bw)-tail:]
	midB, midA := bw[head:len(bw)-tail], aw[head:len(aw)-tail]

	var spans []Span
	add := func(op Op, words []string) {
		if len(words) == 0 {
			return
		}
		spans = append(spans, Span{Op: op, Text: strings.Join(words, " ")})
	}

	add(OpEqual, prefix)
	switch {
	case len(midB) == 0 && len(midA) == 0:
		// identical
	case len(midB) > alignLimit || len(midA) > alignLimit:
		add(OpDelete, midB)
		add(OpInsert, midA)
	default:
		spans = append(spans, alignWords(midB, midA)...)
	}
	add(OpEqual, suffix)

	if len(spans) == 0 {
		return []Span{{Op: OpEqual, Text: ""}}
	}
	return collapse(spans)
}

// alignWords is a longest-common-subsequence alignment over the differing
// middle, emitting deletions before insertions at each divergence.
func alignWords(b, a []string) []Span {
	n, m := len(b), len(a)
	if n == 0 {
		return []Span{{Op: OpInsert, Text: strings.Join(a, " ")}}
	}
	if m == 0 {
		return []Span{{Op: OpDelete, Text: strings.Join(b, " ")}}
	}

	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if b[i] == a[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}

	var out []Span
	push := func(op Op, w string) {
		if k := len(out) - 1; k >= 0 && out[k].Op == op {
			out[k].Text += " " + w
			return
		}
		out = append(out, Span{Op: op, Text: w})
	}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case b[i] == a[j]:
			push(OpEqual, b[i])
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			push(OpDelete, b[i])
			i++
		default:
			push(OpInsert, a[j])
			j++
		}
	}
	for ; i < n; i++ {
		push(OpDelete, b[i])
	}
	for ; j < m; j++ {
		push(OpInsert, a[j])
	}
	return out
}

// collapse shortens long unchanged runs to contextWords either side of the
// edits, replacing the middle with a gap.
func collapse(spans []Span) []Span {
	// A single unchanged span means there is no edit to give context to, so
	// there is nothing to collapse around.
	if len(spans) == 1 && spans[0].Op == OpEqual {
		return spans
	}
	var out []Span
	for idx, s := range spans {
		if s.Op != OpEqual {
			out = append(out, s)
			continue
		}
		words := strings.Fields(s.Text)
		first, last := idx == 0, idx == len(spans)-1
		keepHead, keepTail := contextWords, contextWords
		if first {
			keepHead = 0 // nothing before it to give context to
		}
		if last {
			keepTail = 0
		}
		if len(words) <= keepHead+keepTail+1 {
			if len(words) > 0 {
				out = append(out, s)
			}
			continue
		}
		if keepHead > 0 {
			out = append(out, Span{Op: OpEqual, Text: strings.Join(words[:keepHead], " ")})
		}
		out = append(out, Span{Op: OpGap})
		if keepTail > 0 {
			out = append(out, Span{Op: OpEqual, Text: strings.Join(words[len(words)-keepTail:], " ")})
		}
	}
	return out
}

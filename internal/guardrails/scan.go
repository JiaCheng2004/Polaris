package guardrails

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// A finder reports every match in text that starts at or after from. The text
// before from is context: it was inspected already.
//
// open means that more text may follow. A match that further text could still
// make longer, or turn into a match, is then reported as reaching the end of the
// text. A finder may assume that at least minHoldBack characters follow every
// match that matters, so only matches that can be longer need this rule.
type finder func(text string, from int, open bool, found *collector)

// rule says who reports a match: a policy, one of its detectors and the type of
// data that was found.
type rule struct {
	policy        *policy
	detector, typ string
}

// hit is one match in the text with the given index.
type hit struct {
	rule       *rule
	text       int
	start, end int
}

// collector gathers the matches in one text. A finder sets rule before it adds a
// match.
type collector struct {
	rule *rule
	hits []hit
}

// add doubles the space when it is used up, because a hostile text can consist of nothing
// but matches.
func (c *collector) add(start, end int) {
	if len(c.hits) == cap(c.hits) {
		c.hits = slices.Grow(c.hits, max(len(c.hits), 8))
	}
	c.hits = append(c.hits, hit{rule: c.rule, start: start, end: end})
}

// scan runs the local detectors of policies over text and returns the matches in
// the order in which they are redacted.
func scan(policies []*policy, text string, from int, open bool) []hit {
	var found collector
	for _, p := range policies {
		for _, find := range p.local {
			find(text, from, open, &found)
		}
	}
	sortHits(found.hits)
	return found.hits
}

func sortHits(hits []hit) {
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(
			cmp.Compare(a.text, b.text),
			cmp.Compare(a.start, b.start),
			cmp.Compare(b.end, a.end),
			cmp.Compare(a.rule.detector, b.rule.detector),
			cmp.Compare(a.rule.typ, b.rule.typ),
			cmp.Compare(a.rule.policy.name, b.rule.policy.name),
		)
	})
}

// redact returns text[from:] with every hit replaced by a marker. The hits must
// be sorted. Overlapping hits become one marker, named after the first.
func redact(text string, from int, hits []hit) string {
	var out strings.Builder
	out.Grow(len(text) - from)
	for i := 0; i < len(hits); {
		first, end := hits[i], hits[i].end
		for i++; i < len(hits) && hits[i].start < end; i++ {
			end = max(end, hits[i].end)
		}
		out.WriteString(text[from:first.start])
		out.WriteString("[REDACTED:" + first.rule.detector + "." + first.rule.typ + "]")
		from = end
	}
	out.WriteString(text[from:])
	return out.String()
}

// localType is one kind of data that the pii or secrets detector looks for.
type localType struct {
	name  string
	find  finder
	optIn bool // looked for only when the policy names it
}

// newTypedFinder combines the requested types, or the defaults if none are given.
func newTypedFinder(available []localType, requested []string, newRule func(typ string) *rule) (finder, error) {
	type activeType struct {
		rule *rule
		find finder
	}
	var active []activeType
	for _, t := range available {
		if slices.Contains(requested, t.name) || len(requested) == 0 && !t.optIn {
			active = append(active, activeType{newRule(t.name), t.find})
		}
	}
	for _, name := range requested {
		if !slices.ContainsFunc(available, func(t localType) bool { return t.name == name }) {
			return nil, fmt.Errorf("unknown type %q", name)
		}
	}
	return func(text string, from int, open bool, found *collector) {
		for _, t := range active {
			found.rule = t.rule
			t.find(text, from, open, found)
		}
	}, nil
}

const (
	digits  = "0123456789"
	upper   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	letters = upper + "abcdefghijklmnopqrstuvwxyz"
)

// charSet is a set of ASCII characters.
type charSet [256]bool

func charsOf(chars string) *charSet {
	var set charSet
	for i := range len(chars) {
		set[chars[i]] = true
	}
	return &set
}

// run returns the end of the run of characters of the set that starts at i.
func (s *charSet) run(text string, i int) int {
	for i < len(text) && s[text[i]] {
		i++
	}
	return i
}

// runBack returns the start of the run of characters of the set that ends at i,
// looking no further back than limit.
func (s *charSet) runBack(text string, i, limit int) int {
	for i > limit && s[text[i-1]] {
		i--
	}
	return i
}

var (
	digitChars     = charsOf(digits)
	letterChars    = charsOf(letters)
	wordChars      = charsOf(letters + digits + "_")
	alnumChars     = charsOf(letters + digits)
	base64Chars    = charsOf(letters + digits + "+/=")
	base64URLChars = charsOf(letters + digits + "-_")

	// tokenChars are the characters of which keys, tokens and addresses consist.
	// A stream does not split a run of them, so every finder for such data must
	// stay within this set.
	tokenChars = charsOf(letters + digits + "_-+/=.%@:")
)

// startsWord reports whether a word can start at i: nothing, or something other
// than a word character, comes before it.
func startsWord(text string, i int) bool {
	return i == 0 || !wordChars[text[i-1]] || followsEscape(text, i)
}

// endsWord reports whether a word can end at i.
func endsWord(text string, i int) bool {
	return i == len(text) || !wordChars[text[i]]
}

// followsEscape reports whether a line break or tab that is written as an escape
// sequence, as in JSON or source code, ends at i. Its letter belongs to the
// sequence and not to the word that follows.
func followsEscape(text string, i int) bool {
	return i >= 2 && text[i-2] == '\\' && strings.IndexByte("nrt", text[i-1]) >= 0
}

// skipEscape returns the start of the word whose run of characters starts at i,
// without the letter of an escape sequence before it.
func skipEscape(text string, i int) int {
	if followsEscape(text, i+1) {
		return i + 1
	}
	return i
}

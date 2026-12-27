package guardrails

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// termFinder finds the words and phrases that an operator listed, in whichever way a
// text writes them. It compares character by character on the original text, because
// another spelling of a character can take more or fewer bytes.
type termFinder struct {
	rule  *rule
	terms map[rune][][]rune // by their first character
	first charSet           // first bytes of all spellings of those characters
}

// newTermFinder also returns the length of the longest match in characters.
func newTermFinder(terms []string, rule *rule) (find finder, longest int) {
	f := termFinder{rule: rule, terms: map[rune][][]rune{}}
	for b := utf8.RuneSelf; b < len(f.first); b++ {
		f.first[b] = utf8.RuneStart(byte(b))
	}
	for _, term := range terms {
		letters := slices.Collect((&spelling{text: strings.TrimSpace(term)}).letters)
		if len(letters) == 0 {
			continue
		}
		longest = max(longest, 2*len(letters)) // with a hidden character in every place
		f.terms[letters[0]] = append(f.terms[letters[0]], letters)
		for r := unicode.SimpleFold(letters[0]); ; r = unicode.SimpleFold(r) {
			f.first[utf8.AppendRune(nil, r)[0]] = true
			if r == letters[0] {
				break
			}
		}
	}
	return f.find, longest
}

func (f *termFinder) find(text string, from int, _ bool, found *collector) {
	found.rule = f.rule
	start, end := 0, 0 // the last match; overlapping matches are one finding
	for i := from; i < len(text); i++ {
		if !f.first[text[i]] {
			continue
		}
		stop := f.match(text, i)
		if stop == 0 {
			continue
		}
		if i >= end {
			if end > 0 {
				found.add(start, end)
			}
			start = i
		}
		end = max(end, stop)
	}
	if end > 0 {
		found.add(start, end)
	}
}

// match returns the end of the longest term that starts at i, or 0.
func (f *termFinder) match(text string, i int) int {
	// A match starts with the character after the hidden ones. Whoever reads on from each
	// of them needs minutes for a long run.
	if r, _ := utf8.DecodeRuneInString(text[i:]); isHidden(r) {
		return 0
	}
	first, _ := (&spelling{text: text, end: i}).next()
	terms := f.terms[first]
	if len(terms) == 0 {
		return 0
	}
	longest := 0
terms:
	for _, term := range terms {
		read := spelling{text: text, end: i}
		for _, want := range term {
			if letter, ok := read.next(); !ok || letter != want {
				continue terms
			}
		}
		longest = max(longest, read.end)
	}
	return longest
}

// spelling reads a text in the form in which terms are compared: without regard to
// case, without hidden characters, and with all others taken apart into what they
// consist of, so that a letter with an accent is a letter and an accent, and a letter
// of double width is an ordinary one.
type spelling struct {
	text  string
	end   int    // of the characters that were read
	parts []byte // of the last one, which are still to be returned
}

func (s *spelling) next() (rune, bool) {
	for len(s.parts) == 0 {
		if s.end == len(s.text) {
			return 0, false
		}
		if b := s.text[s.end]; b < utf8.RuneSelf {
			s.end++
			return foldRune(rune(b)), true
		}
		r, size := utf8.DecodeRuneInString(s.text[s.end:])
		s.end += size
		if isHidden(r) {
			continue
		}
		if s.parts = norm.NFKD.PropertiesString(s.text[s.end-size : s.end]).Decomposition(); len(s.parts) == 0 {
			return foldRune(r), true
		}
	}
	r, size := utf8.DecodeRune(s.parts)
	s.parts = s.parts[size:]
	return foldRune(r), true
}

func (s *spelling) letters(yield func(rune) bool) {
	for {
		if letter, ok := s.next(); !ok || !yield(letter) {
			return
		}
	}
}

// isHidden reports whether a reader does not see a character, such as a soft hyphen or
// a space without width.
func isHidden(r rune) bool { return r >= utf8.RuneSelf && isInvisible(r) }

// foldRune maps all characters that differ only in case to the same character, and all
// hyphens to the usual one.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}
	if r == '\u2010' {
		return '-'
	}
	lowest := r
	for other := unicode.SimpleFold(r); other != r; other = unicode.SimpleFold(other) {
		lowest = min(lowest, other)
	}
	if lowest < utf8.RuneSelf {
		return foldRune(lowest)
	}
	return lowest
}

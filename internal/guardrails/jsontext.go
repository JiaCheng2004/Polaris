package guardrails

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// inspected is a content in the two forms that the detectors need.
type inspected struct {
	// text is what is redacted and what remote detectors see: the content itself,
	// or compact JSON.
	text string
	json bool
	// view is what local detectors see: text without the escape sequences of JSON
	// strings, so that nothing can hide behind them.
	view string
	// breaks maps offsets in view to offsets in text.
	breaks []offsetBreak
}

// offsetBreak says that from offset view on, view and text run in parallel again,
// with text at offset text.
type offsetBreak struct{ view, text int }

// prepare returns the forms of a content in which it is inspected. A JSON content
// that is not valid JSON is inspected as it is.
func prepare(content Content) inspected {
	if content.JSON {
		if text, ok := compactJSON(content.Text); ok {
			view, breaks := decodeEscapes(text, unescape)
			return inspected{text: text, json: true, view: view, breaks: breaks}
		}
	}
	// Results of tools often are JSON in which such sequences stand for all letters
	// outside ASCII.
	view, breaks := decodeEscapes(content.Text, unescapeUnicode)
	return inspected{text: content.Text, json: content.JSON, view: view, breaks: breaks}
}

// scan runs the local detectors of policies over the content from offset from on. The
// offsets are those in text.
func (t inspected) scan(policies []*policy, from int, open bool) []hit {
	start := from
	if i := sort.Search(len(t.breaks), func(i int) bool { return t.breaks[i].text > from }); i > 0 {
		start = t.breaks[i-1].view + from - t.breaks[i-1].text
	}
	hits := scan(policies, t.view, start, open)
	for i := range hits {
		hits[i].start, hits[i].end = t.offset(hits[i].start), t.offset(hits[i].end)
	}
	return hits
}

// offset returns the offset in text for one in view.
func (t inspected) offset(view int) int {
	i := sort.Search(len(t.breaks), func(i int) bool { return t.breaks[i].view > view })
	if i == 0 {
		return view
	}
	return t.breaks[i-1].text + view - t.breaks[i-1].view
}

// compactJSON removes white space and all escape sequences that are not needed, so
// that text cannot hide behind them. It keeps the order of members, repeated
// members and the spelling of numbers: the content is passed on unchanged if
// nothing is found, so everything in it must be inspected.
func compactJSON(raw string) (string, bool) {
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(raw)) != nil {
		return "", false
	}
	if bytes.IndexByte(compact.Bytes(), '\\') < 0 {
		return compact.String(), true
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	for rest := compact.Bytes(); len(rest) > 0; {
		start := bytes.IndexByte(rest, '"')
		if start < 0 {
			out.Write(rest)
			break
		}
		out.Write(rest[:start])
		literal := rest[start : start+stringEnd(rest[start:])]
		rest = rest[start+len(literal):]
		if bytes.IndexByte(literal, '\\') < 0 {
			out.Write(literal)
			continue
		}
		var value string
		if json.Unmarshal(literal, &value) != nil || encoder.Encode(value) != nil {
			return "", false
		}
		out.Truncate(out.Len() - 1) // Encode ends with a line break
	}
	return out.String(), true
}

// stringEnd returns the length of the string literal at the start of valid JSON.
func stringEnd(literal []byte) int {
	for i := 1; i < len(literal); i++ {
		switch literal[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(literal)
}

// decodeEscapes replaces the escape sequences in a text. Function decode does that for
// the one at the start of a text, and returns its size.
func decodeEscapes(text string, decode func(string) (char string, size int)) (string, []offsetBreak) {
	var view strings.Builder
	var breaks []offsetBreak
	copied := 0
	for i := 0; ; {
		n := strings.IndexByte(text[i:], '\\')
		if n < 0 {
			break
		}
		i += n
		char, size := decode(text[i:])
		if size == 0 {
			i++
			continue
		}
		view.WriteString(text[copied:i])
		view.WriteString(char)
		i += size
		copied = i
		breaks = append(breaks, offsetBreak{view: view.Len(), text: i})
	}
	if copied == 0 {
		return text, nil
	}
	view.WriteString(text[copied:])
	return view.String(), breaks
}

// unescape decodes a sequence in valid JSON.
func unescape(text string) (char string, size int) {
	switch text[1] {
	case 'n':
		return "\n", 2
	case 'r':
		return "\r", 2
	case 't':
		return "\t", 2
	case 'b', 'f':
		return " ", 2
	case 'u':
		return unescapeUnicode(text)
	default: // a quote or a backslash
		return text[1:2], 2
	}
}

const escapeLength = len(`\u0000`)

// unescapeUnicode decodes a sequence such as \u00fc, or two of them that belong
// together. The size is 0 if there is none.
func unescapeUnicode(text string) (char string, size int) {
	unit := func(text string) rune {
		if len(text) < escapeLength || text[1] != 'u' {
			return -1
		}
		code, err := strconv.ParseUint(text[2:escapeLength], 16, 16)
		if err != nil {
			return -1
		}
		return rune(code)
	}
	r := unit(text)
	if r < 0 {
		return "", 0
	}
	if pair := utf16.DecodeRune(r, unit(text[escapeLength:])); pair != utf8.RuneError {
		return string(pair), 2 * escapeLength
	}
	return string(r), escapeLength
}

// lastChar returns the last character of a text as unescapeUnicode decodes it, and its
// size in the text.
func lastChar(text []byte) (char rune, size int) {
	for _, size := range []int{2 * escapeLength, escapeLength} {
		start := len(text) - size
		if start < 0 || text[start] != '\\' {
			continue
		}
		if decoded, length := unescapeUnicode(string(text[start:])); length == size {
			char, _ := utf8.DecodeRuneInString(decoded)
			return char, size
		}
	}
	return utf8.DecodeLastRune(text)
}

// unfinishedEscape returns the size of the beginning of a sequence at the end of text.
func unfinishedEscape(text string) int {
	text = text[max(0, len(text)-escapeLength+1):]
	start := strings.LastIndexByte(text, '\\')
	if start < 0 {
		return 0
	}
	text = text[start:]
	if _, size := unescapeUnicode(text + `\u0000`[len(text):]); size == 0 {
		return 0
	}
	return len(text)
}

// isObject reports whether text is one JSON object.
func isObject(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "{") && json.Valid([]byte(text))
}

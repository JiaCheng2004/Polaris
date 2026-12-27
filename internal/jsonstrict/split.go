package jsonstrict

import (
	"bytes"
	"encoding/json"
	"iter"
	"unicode/utf8"
)

// Members returns the members of a JSON object in their order. The text must be
// valid JSON, which Check ensures; a value that is not an object has no members.
//
// Unlike json.Unmarshal into a map, it neither copies the values nor checks them
// again, so a document can be read level by level at little cost.
func Members(object []byte) iter.Seq2[string, json.RawMessage] {
	return func(yield func(string, json.RawMessage) bool) {
		i := skipSpace(object, 0)
		if i == len(object) || object[i] != '{' {
			return
		}
		for i = skipSpace(object, i+1); object[i] != '}'; i = skipSeparator(object, i) {
			end := stringEnd(object, i)
			name := memberName(object[i : end+1])
			i = skipSpace(object, skipSpace(object, end+1)+1) // behind the colon
			start := i
			i = valueEnd(object, i)
			if !yield(string(name), object[start:i:i]) {
				return
			}
		}
	}
}

// Elements returns the elements of a JSON array in their order. What Members says
// about the text applies here too.
func Elements(array []byte) iter.Seq[json.RawMessage] {
	return func(yield func(json.RawMessage) bool) {
		i := skipSpace(array, 0)
		if i == len(array) || array[i] != '[' {
			return
		}
		for i = skipSpace(array, i+1); array[i] != ']'; i = skipSeparator(array, i) {
			start := i
			i = valueEnd(array, i)
			if !yield(array[start:i:i]) {
				return
			}
		}
	}
}

func skipSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\n' || data[i] == '\t' || data[i] == '\r') {
		i++
	}
	return i
}

// skipSeparator returns the start of the next member or element, or the position
// of the bracket that ends the container.
func skipSeparator(data []byte, i int) int {
	i = skipSpace(data, i)
	if data[i] == ',' {
		i = skipSpace(data, i+1)
	}
	return i
}

// valueEnd returns the position behind the value that starts at start.
func valueEnd(data []byte, start int) int {
	depth := 0
	for i := start; i < len(data); i++ {
		switch data[i] {
		case '"':
			i = stringEnd(data, i)
		case '{', '[':
			depth++
			continue
		case '}', ']':
			if depth == 0 {
				return i // of a number or literal without space behind it
			}
			depth--
		case ',', ' ', '\n', '\t', '\r':
			if depth == 0 {
				return i
			}
			continue
		default:
			continue
		}
		if depth == 0 {
			return i + 1
		}
	}
	return len(data)
}

// stringEnd returns the index of the closing quote of the string opening at start.
func stringEnd(data []byte, start int) int {
	for i := start + 1; ; i++ {
		i += bytes.IndexByte(data[i:], '"')
		escapes := i
		for data[escapes-1] == '\\' {
			escapes--
		}
		if (i-escapes)%2 == 0 {
			return i
		}
	}
}

// memberName decodes a quoted name the way encoding/json would, so names that
// differ only in escaping or in invalid UTF-8 compare equal.
func memberName(quoted []byte) []byte {
	name := quoted[1 : len(quoted)-1]
	if bytes.IndexByte(name, '\\') < 0 && utf8.Valid(name) {
		return name
	}
	var decoded string
	_ = json.Unmarshal(quoted, &decoded)
	return []byte(decoded)
}

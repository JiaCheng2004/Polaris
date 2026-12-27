// Package jsonstrict decodes JSON whose meaning must not depend on the decoder:
// requests, provider responses, credentials and stored state.
package jsonstrict

import (
	"bytes"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Problem is a kind of defect in a JSON document.
type Problem int

// The problems that an Error reports.
const (
	Malformed Problem = iota // the document is not exactly one JSON value
	Repeated                 // an object has two members with this name
	Unknown                  // an object has a member that nobody has defined
	Missing                  // a required member is absent or null
	Mismatch                 // a value is not what its place demands
	Excessive                // the document has more than maxContainers objects and arrays
)

// Error says what is wrong with a JSON document, and where.
type Error struct {
	Problem Problem
	Path    string // such as messages[0].content; empty for the document as a whole
	Want    string // what a mismatched value must be, such as "a string"
	Err     error
}

func (e *Error) Error() string {
	switch {
	case e.Problem == Malformed:
		return e.Err.Error()
	case e.Path == "":
		return "the document " + e.Predicate()
	default:
		return fmt.Sprintf("field %q %s", e.Path, e.Predicate())
	}
}

func (e *Error) Unwrap() error { return e.Err }

// Predicate completes a sentence about the field at the path of the error.
func (e *Error) Predicate() string {
	switch e.Problem {
	case Repeated:
		return "occurs more than once"
	case Unknown:
		return "is not supported"
	case Missing:
		return "is required"
	case Mismatch:
		return "must be " + e.Want
	case Excessive:
		return fmt.Sprintf("must not have more than %d objects and arrays", maxContainers)
	default:
		return "is not valid JSON"
	}
}

// decoding holds what all strict decoders have in common. Repeated names are refused
// by default. Broken Unicode, which clients produce by cutting text in the middle of
// a character, becomes the replacement character instead of an error.
var decoding = jsontext.AllowInvalidUTF8(true)

// maxContainers bounds the objects and arrays of a document. Three bytes are enough for
// one of them, but it can take hundreds to hold it once it is decoded, so a document of a
// few megabytes could exhaust the memory. No sensible request comes near this number.
const maxContainers = 100_000

// checkContainers counts the objects and arrays without looking at anything else.
func checkContainers(data []byte) error {
	if len(data) <= maxContainers {
		return nil
	}
	count, text := 0, false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case text && c == '\\':
			i++
		case c == '"':
			text = !text
		case !text && (c == '{' || c == '['):
			if count++; count > maxContainers {
				return &Error{Problem: Excessive}
			}
		}
	}
	return nil
}

// Check checks that data is exactly one JSON value in which no object has two members
// of the same name. Other decoders pick one of them, and not all pick the same one.
func Check(data []byte) error {
	if err := checkContainers(data); err != nil {
		return err
	}
	decoder := jsontext.NewDecoder(bytes.NewBuffer(data), decoding)
	if _, err := decoder.ReadValue(); err != nil {
		return explain(err)
	}
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) {
		return &Error{Err: errors.New("the document is followed by something else")}
	}
	return nil
}

// Unmarshal decodes exactly one JSON value. It refuses repeated members, members that
// dst has no field for, and names that are not spelled like those of dst.
func Unmarshal(data []byte, dst any) error {
	if err := checkContainers(data); err != nil {
		return err
	}
	// Line breaks within Base64 are common, and harmless.
	return explain(json.Unmarshal(data, dst, decoding, json.RejectUnknownMembers(true), jsonv1.ParseBytesWithLooseRFC4648(true)))
}

// UnmarshalKnown is encoding/json.Unmarshal, except that it refuses repeated members.
func UnmarshalKnown(data []byte, dst any) error {
	return json.Unmarshal(data, dst, jsonv1.DefaultOptionsV1(), jsontext.AllowDuplicateNames(false))
}

// missing is the error of a type that decodes itself and lacks a member.
type missing struct{ member jsontext.Pointer }

func (m *missing) Error() string { return "required member is missing at " + string(m.member) }

// IsMissing returns the error for a member that is absent or null, although the object
// that decoder has just read must have it.
func IsMissing(decoder *jsontext.Decoder, member string) error {
	return &missing{decoder.StackPointer().AppendToken(member)}
}

func explain(err error) error {
	var absent *missing
	var syntax *jsontext.SyntacticError
	var semantic *json.SemanticError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &absent):
		return &Error{Problem: Missing, Path: memberPath(absent.member), Err: err}
	case errors.As(err, &syntax) && errors.Is(err, jsontext.ErrDuplicateName):
		return &Error{Problem: Repeated, Path: memberPath(syntax.JSONPointer), Err: err}
	case errors.As(err, &semantic) && errors.Is(err, json.ErrUnknownName):
		return &Error{Problem: Unknown, Path: memberPath(semantic.JSONPointer), Err: err}
	case errors.As(err, &semantic):
		return &Error{Problem: Mismatch, Path: path(semantic.JSONPointer), Want: describe(semantic.GoType), Err: err}
	default:
		return &Error{Err: err}
	}
}

// path writes a pointer like code does. A name that looks like a number is taken for
// an index, because a pointer does not tell them apart.
func path(pointer jsontext.Pointer) string {
	var text strings.Builder
	for token := range pointer.Tokens() {
		if _, err := strconv.ParseUint(token, 10, 64); err == nil {
			text.WriteString("[" + token + "]")
			continue
		}
		if text.Len() > 0 {
			text.WriteByte('.')
		}
		text.WriteString(token)
	}
	return clip(text.String())
}

// memberPath is path for a pointer that ends with a name.
func memberPath(pointer jsontext.Pointer) string {
	parent, name := path(pointer.Parent()), pointer.LastToken()
	if parent == "" {
		return clip(name)
	}
	return clip(parent + "." + name)
}

// maxPath bounds a path, because the names in it come from the sender.
const maxPath = 256

func clip(path string) string {
	if len(path) <= maxPath {
		return path
	}
	return strings.ToValidUTF8(path[:maxPath-3], "") + "..."
}

// describe says what a value for a Go type looks like in JSON.
func describe(goType reflect.Type) string {
	switch goType {
	case nil:
		return "valid"
	case reflect.TypeFor[time.Time]():
		return "a time in the format of RFC 3339, such as 2026-07-11T12:00:00Z"
	case reflect.TypeFor[[]byte]():
		return "a string in Base64"
	}
	switch goType.Kind() {
	case reflect.Pointer:
		return describe(goType.Elem())
	case reflect.Bool:
		return "a boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "an integer"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.String:
		return "a string"
	case reflect.Slice, reflect.Array:
		return "an array"
	default:
		return "an object"
	}
}

package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// In the latest revision, headers repeat what a server between client and server wants to
// know without reading the body.
const (
	versionHeader  = "Mcp-Protocol-Version" // also in the older revisions
	methodHeader   = "Mcp-Method"
	nameHeader     = "Mcp-Name"
	argumentHeader = "Mcp-Param-"
)

// protocolHeaders is how all headers of the protocol begin.
const protocolHeaders = "Mcp-"

// CopyHeaders copies the headers of the protocol. A server between client and server has to
// pass them on, also those it does not know.
func CopyHeaders(to, from http.Header) {
	for name, values := range from {
		if strings.HasPrefix(name, protocolHeaders) {
			to[name] = values
		}
	}
}

// A header can contain only some characters. All other texts are sent between these marks
// in Base64.
const (
	encodedPrefix = "=?base64?"
	encodedSuffix = "?="
)

func encodeHeader(text string) string {
	special := func(r rune) bool { return r > '~' || r < ' ' && r != '\t' }
	marked := strings.HasPrefix(text, encodedPrefix) && strings.HasSuffix(text, encodedSuffix)
	if !marked && !strings.ContainsFunc(text, special) && strings.Trim(text, " \t") == text {
		return text
	}
	return encodedPrefix + base64.StdEncoding.EncodeToString([]byte(text)) + encodedSuffix
}

func decodeHeader(value string) (string, bool) {
	encoded, marked := strings.CutPrefix(value, encodedPrefix)
	encoded, closed := strings.CutSuffix(encoded, encodedSuffix)
	if !marked || !closed {
		return value, true
	}
	text, err := base64.StdEncoding.DecodeString(encoded)
	return string(text), err == nil
}

// mirrored is an argument of a tool that the server wants to see in a header as well.
type mirrored struct {
	path   []string // the names of the members that lead to it
	header string   // without argumentHeader
}

// mirroredArguments finds these arguments in the input schema of a tool, where the member
// x-mcp-header names their headers. With an error, a client must not use the tool.
func mirroredArguments(schema json.RawMessage) ([]mirrored, error) {
	var root any
	if err := json.Unmarshal(schema, &root); err != nil {
		return nil, err
	}
	return findMirrored(nil, root, nil, true)
}

// findMirrored adds the arguments in a part of a schema to those already found. An argument
// can be reached if only members called "properties" lead to it, and not, for example, the
// schema for the items of a list.
func findMirrored(found []mirrored, part any, path []string, reached bool) ([]mirrored, error) {
	var err error
	switch part := part.(type) {
	case []any:
		for _, item := range part {
			if found, err = findMirrored(found, item, nil, false); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		if found, err = addMirrored(found, part, path, reached); err != nil {
			return nil, err
		}
		for name, member := range part {
			properties, ok := member.(map[string]any)
			if !ok || name != "properties" || !reached {
				if found, err = findMirrored(found, member, nil, false); err != nil {
					return nil, err
				}
				continue
			}
			for property, schema := range properties {
				if found, err = findMirrored(found, schema, append(slices.Clone(path), property), true); err != nil {
					return nil, err
				}
			}
		}
	}
	return found, nil
}

// addMirrored adds the argument with this schema if the server wants to see it.
func addMirrored(found []mirrored, schema map[string]any, path []string, reached bool) ([]mirrored, error) {
	member, wanted := schema["x-mcp-header"]
	header, isText := member.(string)
	if !wanted || !reached && !isText { // The second can be a property with this name.
		return found, nil
	}
	taken := func(other mirrored) bool { return strings.EqualFold(other.header, header) }
	switch kind := schema["type"]; {
	case len(path) == 0:
		return nil, errors.New("x-mcp-header stands where no argument is")
	case !httpguts.ValidHeaderFieldName(header) || slices.ContainsFunc(found, taken):
		return nil, fmt.Errorf("x-mcp-header of %q is not a name of its own for a header", strings.Join(path, "."))
	case kind != "string" && kind != "integer" && kind != "boolean":
		return nil, fmt.Errorf("x-mcp-header of %q needs the type string, integer or boolean", strings.Join(path, "."))
	}
	return append(found, mirrored{path, header}), nil
}

// mirror adds a header for each of these arguments that has a value.
func mirror(header http.Header, wanted []mirrored, arguments json.RawMessage) {
	var root any
	_ = json.Unmarshal(arguments, &root) // The server says what is wrong with them.
	for _, argument := range wanted {
		value := root
		for _, name := range argument.path {
			members, _ := value.(map[string]any)
			value = members[name]
		}
		var text string
		switch value := value.(type) {
		case string:
			text = encodeHeader(value)
		case bool:
			text = strconv.FormatBool(value)
		case float64:
			// The protocol has no headers for fractions and for integers that JavaScript
			// cannot represent.
			if value != math.Trunc(value) || math.Abs(value) >= 1<<53 {
				continue
			}
			text = strconv.FormatInt(int64(value), 10)
		default:
			continue
		}
		header.Set(argumentHeader+argument.header, text)
	}
}

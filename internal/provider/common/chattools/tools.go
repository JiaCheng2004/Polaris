// Package chattools translates functions and calls of functions for the adapters.
package chattools

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
)

// NewCallID returns an identifier for a tool call whose provider supplied none.
// Clients echo these IDs back in later turns, so they must be unique across a
// conversation rather than merely within one response.
func NewCallID() string {
	var random [12]byte
	_, _ = rand.Read(random[:]) // crypto/rand.Read never returns an error.
	return "call_" + hex.EncodeToString(random[:])
}

var portableCallID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// PortableCallID translates the ID of a tool call that another provider made earlier in
// the conversation, for providers that accept only short IDs of letters, digits,
// hyphens, and underscores. The same ID always gets the same translation, so that a
// result still finds its call.
func PortableCallID(id string) string {
	if id == "" || portableCallID.MatchString(id) {
		return id
	}
	digest := sha256.Sum256([]byte(id))
	return "call_" + hex.EncodeToString(digest[:12])
}

// ArgumentsObject returns call arguments as the JSON object that block-structured
// providers require. The text is forwarded verbatim so large numbers keep their
// precision; text that is not an object is wrapped rather than dropped.
func ArgumentsObject(arguments string) json.RawMessage {
	trimmed := bytes.TrimSpace([]byte(arguments))
	switch {
	case len(trimmed) == 0:
		return json.RawMessage(`{}`)
	case trimmed[0] == '{' && json.Valid(trimmed):
		return trimmed
	}
	wrapped, _ := json.Marshal(map[string]string{"_raw_arguments": arguments})
	return wrapped
}

// ArgumentsText returns a provider's structured call input as argument text. A
// call without input still carries the empty object, never an empty string.
func ArgumentsText(input json.RawMessage) string {
	var compact bytes.Buffer
	if err := json.Compact(&compact, input); err != nil || compact.Len() == 0 || compact.String() == "null" {
		return "{}"
	}
	return compact.String()
}

// Parameters returns a function's JSON Schema with the top-level object type that
// block-structured providers insist on. OpenAI lets clients omit the type, and the
// schema altogether for a function without arguments.
func Parameters(schema json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(schema)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(trimmed, &members) != nil {
		return schema
	}
	if _, typed := members["type"]; typed {
		return schema
	}
	members["type"] = json.RawMessage(`"object"`)
	typed, err := json.Marshal(members)
	if err != nil {
		return schema
	}
	return typed
}

// Package nativejson edits provider-native JSON documents that the gateway
// forwards without translating. Values that are not edited keep their original
// bytes, so numbers and unknown members survive.
package nativejson

import (
	"encoding/json"
	"fmt"
)

// SetModel returns document with its top-level model set to model, and with those
// of defaults that it has no value for.
func SetModel(document json.RawMessage, model string, defaults map[string]json.RawMessage) (json.RawMessage, error) {
	members, err := decode(document)
	if err != nil {
		return nil, err
	}
	for name, value := range defaults {
		if _, present := members[name]; !present {
			members[name] = value
		}
	}
	members["model"] = quote(model)
	return json.Marshal(members)
}

// ReplaceModel returns document with every model it already reports, at the top
// level or inside the named envelope member, replaced by model. A document that
// reports none, such as a content delta, is returned unchanged.
func ReplaceModel(document json.RawMessage, envelope string, model string) (json.RawMessage, error) {
	members, err := decode(document)
	if err != nil {
		return nil, err
	}
	changed := false
	if _, present := members["model"]; present {
		members["model"] = quote(model)
		changed = true
	}
	if nested, err := decode(members[envelope]); err == nil {
		if _, present := nested["model"]; present {
			nested["model"] = quote(model)
			if members[envelope], err = json.Marshal(nested); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if !changed {
		return document, nil
	}
	return json.Marshal(members)
}

func decode(document json.RawMessage) (map[string]json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(document, &members); err != nil {
		return nil, err
	}
	if members == nil {
		return nil, fmt.Errorf("native JSON document is not an object")
	}
	return members, nil
}

func quote(value string) json.RawMessage {
	encoded, _ := json.Marshal(value) // A string always marshals.
	return encoded
}

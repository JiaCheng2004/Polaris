package nativejson

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReplaceModelTouchesOnlyReportedModels(t *testing.T) {
	const canonical = "anthropic/claude"
	tests := []struct {
		name, document, want string
	}{
		{"top level", `{"id":"m","model":"claude"}`, `{"id":"m","model":"anthropic/claude"}`},
		{"envelope", `{"message":{"model":"claude"},"type":"message_start"}`, `{"message":{"model":"anthropic/claude"},"type":"message_start"}`},
		{"absent", `{"type":"content_block_delta","index":0}`, `{"type":"content_block_delta","index":0}`},
		{"envelope is not an object", `{"message":"text"}`, `{"message":"text"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ReplaceModel(json.RawMessage(test.document), "message", canonical)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != test.want {
				t.Fatalf("ReplaceModel() = %s, want %s", got, test.want)
			}
		})
	}
}

func TestModelRewritesPreserveNumberPrecision(t *testing.T) {
	const document = `{"model":"claude","content":[{"input":{"id":12345678901234567890,"ratio":1.10}}]}`
	for name, rewrite := range map[string]func() (json.RawMessage, error){
		"set":     func() (json.RawMessage, error) { return SetModel(json.RawMessage(document), "x", nil) },
		"replace": func() (json.RawMessage, error) { return ReplaceModel(json.RawMessage(document), "message", "x") },
	} {
		got, err := rewrite()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(string(got), `{"id":12345678901234567890,"ratio":1.10}`) {
			t.Errorf("%s changed the payload: %s", name, got)
		}
	}
}

func TestSetModelRejectsNonObjects(t *testing.T) {
	for _, document := range []string{`null`, `[]`, `"text"`, `{`} {
		if _, err := SetModel(json.RawMessage(document), "x", nil); err == nil {
			t.Errorf("SetModel(%s) succeeded", document)
		}
	}
}

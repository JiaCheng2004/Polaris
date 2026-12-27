package chattools

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func codeOf(err error) string {
	if apiErr, ok := errors.AsType[*apierror.APIError](err); ok {
		return apiErr.Code
	}
	return ""
}

func TestParseChoice(t *testing.T) {
	for raw, want := range map[string]Choice{
		``:            {},
		` null `:      {},
		`"auto"`:      {Mode: ChoiceAuto},
		`"none"`:      {Mode: ChoiceNone},
		` "required"`: {Mode: ChoiceRequired},
		`{"type":"function","function":{"name":"lookup"}}`: {Mode: ChoiceNamed, Name: "lookup"},
	} {
		got, err := ParseChoice(json.RawMessage(raw))
		if err != nil || got != want {
			t.Errorf("ParseChoice(%s) = %+v, %v, want %+v", raw, got, err, want)
		}
		if forced := want.Mode == ChoiceRequired || want.Mode == ChoiceNamed; got.Forced() != forced {
			t.Errorf("%s: Forced() = %t", raw, got.Forced())
		}
	}
	for _, raw := range []string{`"any"`, `""`, `true`, `[]`, `{}`, `{"type":"function"}`, `{"type":"function","function":{"name":" "}}`, `{"type":"tool","function":{"name":"x"}}`} {
		if _, err := ParseChoice(json.RawMessage(raw)); codeOf(err) != "invalid_tool_choice" {
			t.Errorf("ParseChoice(%s) error = %v", raw, err)
		}
	}
}

func TestArguments(t *testing.T) {
	for text, want := range map[string]string{
		``:                              `{}`,
		"\n ":                           `{}`,
		` {"id":12345678901234567890} `: `{"id":12345678901234567890}`,
		`{"city":`:                      `{"_raw_arguments":"{\"city\":"}`,
		`[1]`:                           `{"_raw_arguments":"[1]"}`,
		`null`:                          `{"_raw_arguments":"null"}`,
	} {
		if got := string(ArgumentsObject(text)); got != want {
			t.Errorf("ArgumentsObject(%q) = %s, want %s", text, got, want)
		}
	}
	for input, want := range map[string]string{
		``: `{}`, `null`: `{}`, `{`: `{}`, `{ "id" : 12345678901234567890 }`: `{"id":12345678901234567890}`,
	} {
		if got := ArgumentsText(json.RawMessage(input)); got != want {
			t.Errorf("ArgumentsText(%q) = %s, want %s", input, got, want)
		}
	}
}

func TestParameters(t *testing.T) {
	const empty = `{"type":"object","properties":{}}`
	for schema, want := range map[string]string{
		``:                           empty,
		`null`:                       empty,
		`{"type":["object","null"]}`: `{"type":["object","null"]}`,
		`{"properties":{"a":{}}}`:    `{"properties":{"a":{}},"type":"object"}`,
		`true`:                       `true`, // for the provider to judge
	} {
		if got := string(Parameters(json.RawMessage(schema))); got != want {
			t.Errorf("Parameters(%s) = %s, want %s", schema, got, want)
		}
	}
}

func TestPlainText(t *testing.T) {
	text := func(value string) modality.ContentPart { return modality.ContentPart{Type: "text", Text: value} }
	for want, content := range map[string]modality.MessageContent{
		"one":      modality.NewTextContent("one"),
		"one\ntwo": modality.NewPartContent(text("one"), text("two")),
		"":         {},
	} {
		if got, err := PlainText(content); got != want || err != nil {
			t.Errorf("PlainText() = %q, %v, want %q", got, err, want)
		}
	}
	if _, err := PlainText(modality.NewPartContent(text("one"), modality.ContentPart{Type: "image_url"})); codeOf(err) != "invalid_system_content" {
		t.Errorf("an image: error = %v", err)
	}
}

func TestRefuseStrict(t *testing.T) {
	tools := []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "a"}}}
	if err := RefuseStrict("Acme", tools); err != nil {
		t.Errorf("without strict functions: %v", err)
	}
	tools = append(tools, modality.ToolDefinition{Type: "function", Function: modality.FunctionDefinition{Name: "b", Strict: true}})
	if err := RefuseStrict("Acme", tools); codeOf(err) != "strict_tools_not_supported" {
		t.Errorf("error = %v", err)
	}
}

func TestUnsupportedHostedToolNamesTheTool(t *testing.T) {
	err := UnsupportedHostedTool("Acme", modality.ToolDefinition{Hosted: &modality.HostedToolSpec{Name: "web_search"}})
	if codeOf(err) != "hosted_tool_not_supported" || !strings.Contains(err.Error(), "web_search") {
		t.Errorf("error = %v", err)
	}
	if err := UnsupportedHostedTool("Acme", modality.ToolDefinition{}); codeOf(err) != "hosted_tool_not_supported" {
		t.Errorf("error = %v", err)
	}
}

// Kimi names calls like "functions.now:0", which Claude refuses.
func TestPortableCallID(t *testing.T) {
	for _, own := range []string{"", "toolu_01A-b", strings.Repeat("a", 64)} {
		if got := PortableCallID(own); got != own {
			t.Errorf("%q became %q", own, got)
		}
	}
	seen := map[string]bool{}
	for _, foreign := range []string{"functions.now:0", "functions.now:1", "a b", "é", strings.Repeat("a", 65)} {
		got := PortableCallID(foreign)
		if !portableCallID.MatchString(got) || seen[got] || got != PortableCallID(foreign) {
			t.Errorf("%q became %q", foreign, got)
		}
		seen[got] = true
	}
}

func TestCallIDsAreUnique(t *testing.T) {
	if first, second := NewCallID(), NewCallID(); first == second || !strings.HasPrefix(first, "call_") {
		t.Errorf("call IDs = %q, %q", first, second)
	}
}

package conversation

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestValidate(t *testing.T) {
	const hi = `"messages":[{"role":"user","content":"hi"}]`
	call := func(call string) string {
		return `"messages":[{"role":"assistant","content":null,"tool_calls":[` + call + `]}]`
	}
	part := func(part string) string { return `"messages":[{"role":"user","content":[` + part + `]}]` }
	const good = `{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}`
	for name, test := range map[string]struct{ members, code, param string }{
		"minimal":                  {hi, "", ""},
		"limits":                   {hi + `,"temperature":0,"top_p":0,"stop":["a","b","c","d"]`, "", ""},
		"no messages":              {`"messages":[]`, "missing_messages", "messages"},
		"empty message":            {`"messages":[{"role":"user","content":"hi"},{"role":"user","content":[]}]`, "empty_content", "messages.content"},
		"negative temperature":     {hi + `,"temperature":-0.1`, "invalid_temperature", "temperature"},
		"temperature":              {hi + `,"temperature":2.1`, "invalid_temperature", "temperature"},
		"top_p":                    {hi + `,"top_p":1.1`, "invalid_top_p", "top_p"},
		"negative limit":           {hi + `,"max_tokens":-1`, "invalid_max_tokens", "max_tokens"},
		"five stop sequences":      {hi + `,"stop":["a","b","c","d","e"]`, "too_many_stop_sequences", "stop"},
		"empty stop sequence":      {hi + `,"stop":[""]`, "empty_stop_sequence", "stop"},
		"same stop sequence twice": {hi + `,"stop":["a","a"]`, "duplicate_stop_sequence", "stop"},
		"unknown role":             {`"messages":[{"role":"robot","content":"hi"}]`, "invalid_role", "messages.role"},
		"result without a call":    {`"messages":[{"role":"tool","content":"hi"}]`, "missing_tool_call_id", "messages.tool_call_id"},
		"user with a call ID":      {`"messages":[{"role":"user","content":"hi","tool_call_id":"a"}]`, "unexpected_tool_call_id", "messages.tool_call_id"},
		"user with calls":          {`"messages":[{"role":"user","content":"hi","tool_calls":[` + good + `]}]`, "unexpected_tool_calls", "messages.tool_calls"},
		"call":                     {call(good), "", ""},
		"call without an ID":       {call(`{"type":"function","function":{"name":"f","arguments":"{}"}}`), "invalid_tool_call", "messages.tool_calls"},
		"call of another type":     {call(`{"id":"a","type":"custom","function":{"name":"f","arguments":"{}"}}`), "invalid_tool_call", "messages.tool_calls"},
		"call without a name":      {call(`{"id":"a","type":"function","function":{"arguments":"{}"}}`), "invalid_tool_call", "messages.tool_calls"},
		"call without arguments":   {call(`{"id":"a","type":"function","function":{"name":"f"}}`), "invalid_tool_call", "messages.tool_calls"},
		"same call twice":          {call(good + `,` + good), "duplicate_tool_call_id", "messages.tool_calls.id"},
		"user without content":     {`"messages":[{"role":"user"}]`, "empty_content", "messages.content"},
		"assistant without any":    {`"messages":[{"role":"assistant"}]`, "empty_assistant_message", "messages.content"},
		"image without a URL":      {part(`{"type":"image_url","image_url":{"url":" "}}`), "invalid_image", "messages.content.image_url"},
		"audio without a format":   {part(`{"type":"input_audio","input_audio":{"data":"AAAA"}}`), "invalid_audio", "messages.content.input_audio"},
		"file from nowhere":        {part(`{"type":"file","file":{"filename":"a"}}`), "invalid_file", "messages.content.file"},
		"file from two places":     {part(`{"type":"file","file":{"file_id":"pl_file_a","url":"https://example.test/a"}}`), "invalid_file", "messages.content.file"},
		"document from nowhere":    {part(`{"type":"document"}`), "invalid_document", "messages.content.document"},
		"file of a provider":       {part(`{"type":"file","file":{"file_id":"file-1"}}`), "invalid_file_id", "messages.content.file.file_id"},
		"document of a provider":   {part(`{"type":"document","document":{"file_id":"file-1"}}`), "invalid_file_id", "messages.content.document.file_id"},
		"tool":                     {hi + `,"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":"required"`, "", ""},
		"tool of another type":     {hi + `,"tools":[{"type":"custom","function":{"name":"f"}}]`, "invalid_tool", "tools"},
		"tool without a name":      {hi + `,"tools":[{"type":"function","function":{}}]`, "invalid_tool", "tools"},
		"tool with a bad schema":   {hi + `,"tools":[{"type":"function","function":{"name":"f","parameters":[]}}]`, "invalid_tool_schema", "tools.function.parameters"},
		"same tool twice":          {hi + `,"tools":[{"type":"function","function":{"name":"f"}},{"type":"function","function":{"name":"f"}}]`, "duplicate_tool", "tools"},
		"function that is hosted":  {hi + `,"tools":[{"type":"function","function":{"name":"f"},"hosted":{"name":"g"}}]`, "ambiguous_tool", "tools"},
		"hosted and a function":    {hi + `,"tools":[{"type":"hosted","function":{"name":"f"},"hosted":{"name":"g"}}]`, "ambiguous_tool", "tools"},
		"hosted without a name":    {hi + `,"tools":[{"type":"hosted","hosted":{}}]`, "invalid_hosted_tool", "tools"},
		"choice without tools":     {hi + `,"tool_choice":"required"`, "tool_choice_without_tools", "tool_choice"},
		"unknown choice":           {hi + `,"tool_choice":"some"`, "invalid_tool_choice", "tool_choice"},
		"number as a choice":       {hi + `,"tool_choice":5`, "invalid_tool_choice", "tool_choice"},
		"choice with more":         {hi + `,"tool_choice":{"type":"function","function":{"name":"f"},"x":1}`, "invalid_tool_choice", "tool_choice"},
		"choice of no tool":        {hi + `,"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":{"type":"function","function":{"name":"g"}}`, "unknown_tool_choice", "tool_choice.function.name"},
		"every effort":             {hi + `,"reasoning":{"effort":"max","budget_tokens":0}`, "", ""},
		"no reasoning":             {hi + `,"reasoning":{"effort":"none"}`, "", ""},
		"no reasoning but effort":  {hi + `,"reasoning":{"disabled":true,"effort":"high"}`, "", ""},
		"unknown effort":           {hi + `,"reasoning":{"effort":"some"}`, "invalid_reasoning_effort", "reasoning.effort"},
		"unknown, not reasoning":   {hi + `,"reasoning":{"disabled":true,"effort":"some"}`, "invalid_reasoning_effort", "reasoning.effort"},
		"budget for no reasoning":  {hi + `,"reasoning":{"effort":"none","budget_tokens":5}`, "invalid_reasoning_budget", "reasoning.budget_tokens"},
		"budget when disabled":     {hi + `,"reasoning":{"disabled":true,"budget_tokens":5}`, "invalid_reasoning_budget", "reasoning.budget_tokens"},
		"negative budget":          {hi + `,"reasoning":{"budget_tokens":-1}`, "invalid_reasoning_budget", "reasoning.budget_tokens"},
		"unknown format":           {hi + `,"response_format":{"type":"xml"}`, "invalid_response_format", "response_format"},
		"object with a schema":     {hi + `,"response_format":{"type":"json_object","json_schema":{"name":"n"}}`, "unexpected_json_schema", "response_format.json_schema"},
		"schema without one":       {hi + `,"response_format":{"type":"json_schema"}`, "missing_json_schema", "response_format"},
		"strict and citations": {part(`{"type":"file","file":{"file_id":"pl_file_a","citations":true}}`) + `,"response_format":{"type":"json_schema","json_schema":{"name":"n","strict":true}}`,
			"citations_incompatible_with_strict_json", "response_format"},
	} {
		t.Run(name, func(t *testing.T) {
			var request modality.ChatRequest
			if err := json.Unmarshal([]byte(`{"model":"m",`+test.members+`}`), &request); err != nil {
				t.Fatal(err)
			}
			err := validate(&request)
			if test.code == "" {
				if err != nil {
					t.Errorf("validate() = %v", err)
				}
				return
			}
			assertError(t, err, 400, test.code, test.param)
		})
	}
	assertError(t, validate(&modality.ChatRequest{Model: " "}), 400, "missing_model", "model")
}

func TestRequiredCapabilities(t *testing.T) {
	file := func(mediaType, id string) string {
		return `"messages":[{"role":"user","content":[{"type":"file","file":{"mime_type":"` + mediaType + `","file_id":"` + id + `"}}]}]`
	}
	for members, want := range map[string][]modality.Capability{
		`"messages":[{"role":"user","content":"hi"}]`: nil,
		`"reasoning":{"effort":"none"}`:               nil,
		`"stream":true,"reasoning":{},"response_format":{"type":"json_object"},"tool_choice":"none"`: {
			modality.CapabilityStreaming, modality.CapabilityFunctionCalling, modality.CapabilityReasoning, modality.CapabilityJSONMode,
		},
		`"tools":[{"type":"function","function":{"name":"f"}},{"type":"hosted","hosted":{"name":"web_search"}},{"type":"hosted","hosted":{"name":"other"}}]`: {
			modality.CapabilityFunctionCalling, modality.CapabilityHostedToolWebSearch,
		},
		`"messages":[{"role":"user","content":[{"type":"image_url"},{"type":"input_audio"},{"type":"image_url"}]}]`: {modality.CapabilityVision, modality.CapabilityAudioInput},
		file("image/png", ""):              {modality.CapabilityVision},
		file("audio/mpeg", ""):             {modality.CapabilityAudioInput},
		file("Application/PDF", "pl_file"): {modality.CapabilityPDFInput},
		file("", "pl_file"):                {modality.CapabilityFileReference},
		file("text/plain", "pl_file"):      {modality.CapabilityDocumentInput},
		file("", ""):                       {modality.CapabilityDocumentInput},
	} {
		var request modality.ChatRequest
		if err := json.Unmarshal([]byte(`{`+members+`}`), &request); err != nil {
			t.Fatal(err)
		}
		if got := requiredCapabilities(&request); !slices.Equal(got, want) {
			t.Errorf("%s needs %q, want %q", members, got, want)
		}
	}
}

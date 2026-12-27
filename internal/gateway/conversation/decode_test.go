package conversation

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

func readChat(body string) (*parsed, error) {
	in, _, err := decodeChat([]byte(body))
	return in, err
}

func readResponses(body string) (*parsed, error) {
	in, _, err := decodeResponses([]byte(body))
	return in, err
}

func readMessages(body string) (*parsed, error) { return decodeMessages([]byte(body), nil) }

// features returns the paths and codes that a refusal lists.
func features(t *testing.T, err error) []string {
	t.Helper()
	refusal := apierror.From(err)
	if refusal.Status != 422 || refusal.Code != "compatibility_projection_not_supported" {
		t.Fatalf("error = %d %s: %s", refusal.Status, refusal.Code, refusal.Message)
	}
	plan, ok := refusal.Details.(map[string]any)["translation_plan"].(protocolv1.TranslationPlan)
	if !ok || plan.Target != "polaris.interactions.v1" {
		t.Fatalf("details = %+v", refusal.Details)
	}
	var list []string
	for _, rejected := range plan.Rejected {
		list = append(list, rejected.Path+" "+rejected.Code)
	}
	if want := strings.TrimPrefix(strings.Fields(list[0])[0], "request."); refusal.Param != want {
		t.Errorf("param = %q, want %q", refusal.Param, want)
	}
	return list
}

func compact(t *testing.T, document string) string {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(document), &value); err != nil {
		t.Fatalf("%v in %s", err, document)
	}
	canonical, _ := json.Marshal(value)
	return string(canonical)
}

// assertRequest compares the normalized request as JSON.
func assertRequest(t *testing.T, in *parsed, err error, want string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%v: %+v", err, apierror.From(err).Details)
	}
	encoded, err := json.Marshal(in.request)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := compact(t, string(encoded)), compact(t, want); got != want {
		t.Errorf("request =\n%s\nwant\n%s", got, want)
	}
}

func TestDecodeRefusesMalformedBodies(t *testing.T) {
	readers := map[string]func(string) (*parsed, error){"chat": readChat, "responses": readResponses, "messages": readMessages}
	for name, test := range map[string]struct{ body, code, param string }{
		"nothing":          {``, "invalid_json", ""},
		"broken":           {`{"model":`, "invalid_json", ""},
		"two documents":    {`{} {}`, "invalid_json", ""},
		"a list":           {`[]`, "invalid_json", ""},
		"null":             {`null`, "invalid_json", ""},
		"repeated":         {`{"model":"a","model":"b"}`, "duplicate_json_key", "model"},
		"repeated below":   {`{"metadata":{"a":"1","a":"2"}}`, "duplicate_json_key", "metadata.a"},
		"wrong type":       {`{"model":1}`, "invalid_json", "model"},
		"wrong type below": {`{"routing":{"providers":"openai"}}`, "invalid_json", "routing.providers"},
		"wrong container":  {`{"tools":{}}`, "invalid_json", "tools"},
	} {
		for format, read := range readers {
			t.Run(format+"/"+name, func(t *testing.T) {
				_, err := read(test.body)
				assertError(t, err, 400, test.code, test.param)
			})
		}
	}
}

// What Polaris cannot do is refused as a whole, with the exact place of each.
func TestDecodeNamesEverythingItCannotDo(t *testing.T) {
	for name, test := range map[string]struct {
		read func(string) (*parsed, error)
		body string
		want []string
	}{
		"chat": {readChat, `{"model":"m","seed":7,"n":2,"store":true,"logprobs":true,"future":{"a":null},"modalities":["text","audio"],"parallel_tool_calls":false,
			"messages":[{"role":"user","content":[{"type":"text","text":"hi","image_url":{"url":"https://example.test/a.png"}}],"cache":1}],
			"reasoning":{"display_mode":"hidden","include_summary":"auto"},"stream_options":{"other":1},"response_format":{"type":"json_object","x":1}}`,
			[]string{
				"request.seed unsupported_field", "request.n unsupported_value", "request.store unsupported_value", "request.logprobs unsupported_value",
				"request.future unsupported_field", "request.modalities unsupported_value", "request.parallel_tool_calls unsupported_value",
				"request.messages[0].content[0].image_url unsupported_field", "request.messages[0].cache unsupported_field",
				"request.reasoning.display_mode unsupported_field", "request.reasoning.include_summary unsupported_value",
				"request.stream_options.other unsupported_field", "request.response_format.x unsupported_field",
			}},
		"responses": {readResponses, `{"model":"m","previous_response_id":"resp_1","conversation":"c","store":true,"background":true,"include":["file_search_call.results"],
			"input":[{"type":"web_search_call"},{"type":"message","role":"user","content":[{"type":"input_text","text":"a","x":1}]}],
			"tools":[{"type":"web_search"},{"type":"function","name":"f","defer":1}],"tool_choice":{"type":"allowed_tools"}}`,
			[]string{
				"request.previous_response_id unsupported_field", "request.conversation unsupported_field", "request.store unsupported_value",
				"request.background unsupported_value", "request.include[0] unsupported_value", "request.input[0] input_item_not_representable",
				"request.input[1].content[0].x unsupported_field", "request.tools[0] tool_type_not_representable", "request.tools[1].defer unsupported_field",
				"request.tool_choice tool_choice_not_representable",
			}},
		"responses with a chat message": {readResponses, `{"model":"m","input":{"role":"user","content":"hi","provider_state":"opaque"}}`,
			[]string{"request.input.provider_state unsupported_field"}},
		"messages": {readMessages, `{"model":"m","max_tokens":9,"container":"c","mcp_servers":[],"messages":[{"role":"user","content":[{"type":"text","text":"hi","x":1}]}],
			"tools":[{"type":"web_search_20250305","name":"web_search"}]}`,
			[]string{
				"request.container unsupported_field", "request.mcp_servers unsupported_field", "request.messages[0].content[0].x unsupported_field",
				"request.tools[0] tool_type_not_representable",
			}},
		"messages with a compaction": {readMessages, `{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"hi","clear_at":"never"}],
			"tools":[{"name":"f","input_schema":{},"allowed_callers":["code_execution_20260120"]}],
			"context_management":{"edits":[{"type":"compact_20260112"},{"type":"clear_tool_uses_20250919"}],"other":1}}`,
			[]string{
				"request.messages[0].clear_at unsupported_field", "request.tools[0].allowed_callers unsupported_value", "request.context_management.edits[0] unsupported_value", "request.context_management.other unsupported_field",
			}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := test.read(test.body)
			if got := features(t, err); !slices.Equal(got, test.want) {
				t.Errorf("features =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(test.want, "\n"))
			}
		})
	}
}

// Nobody reads a million problems, and nobody should pay for finding them.
func TestDecodeEndsAfterManyProblems(t *testing.T) {
	many := func(item string) string { return strings.Repeat(item+",", 10_000) + item }
	var members strings.Builder
	for i := range 10_000 {
		fmt.Fprintf(&members, `,"unknown_%d":1`, i)
	}
	for name, test := range map[string]struct {
		read func(string) (*parsed, error)
		body string
	}{
		"members": {readChat, `{"model":"m"` + members.String() + `}`},
		"items":   {readResponses, `{"model":"m","input":[` + many(`{"type":"unknown"}`) + `]}`},
		"tools":   {readMessages, `{"model":"m","max_tokens":1,"tools":[` + many(`{"type":"unknown"}`) + `]}`},
	} {
		if _, err := test.read(test.body); len(features(t, err)) != protocolv1.MaxIssues {
			t.Errorf("%s: %d problems", name, len(features(t, err)))
		}
	}

	in, err := readMessages(`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[` + many(`{"type":"text","text":"x","cache_control":{"type":"ephemeral"}}`) + `]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if listed := features(t, in.nativeOnly); len(listed) != protocolv1.MaxIssues || len(in.request.Messages[0].Content.Parts) != 10_001 {
		t.Errorf("%d problems", len(listed))
	}
}

func TestDecodeChatTakesEveryShapeOfTheFormat(t *testing.T) {
	body := `{"model":"m","messages":[
			{"role":"developer","content":"Be brief."},
			{"role":"user","name":"ann","content":[
				{"type":"text","text":"What is this?"},
				{"type":"image_url","image_url":{"url":"https://example.test/a.png","detail":"low"}},
				{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}},
				{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,JVBERg=="}},
				{"type":"document","document":{"file_id":"pl_file_1","mime_type":"application/pdf","citations":false}}]},
			{"role":"assistant","content":null,"refusal":null,"annotations":[],"tool_calls":[
				{"id":"a","type":"function","function":{"name":"look","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}}]},
			{"role":"tool","tool_call_id":"a","content":"done"},
			{"role":"assistant","content":null,"refusal":"I will not."},
			{"role":"assistant","content":"Well.","refusal":"No."},
			{"role":"assistant","content":[{"type":"text","text":"Hm."},{"type":"refusal","refusal":"No."}]},
			{"role":"assistant","content":[{"type":"text","text":"Well."}],"refusal":"Never."}],
		"temperature":0.5,"top_p":1,"max_completion_tokens":100,"max_tokens":100,"stop":"END","stream":true,"stream_options":{"include_usage":false,"include_obfuscation":false},
		"tools":[{"type":"function","function":{"name":"look","description":"d","parameters":{"type":"object"},"strict":true}},{"type":"hosted","hosted":{"name":"web_search","provider":"openai","config":{"a":1}}}],
		"tool_choice":"auto","response_format":{"type":"json_schema","json_schema":{"name":"n","description":"d","schema":{"type":"object"},"strict":true}},
		"reasoning_effort":"low","metadata":{"trace":"1"},"user":"u1","safety_identifier":"u1",
		"n":1,"store":false,"logprobs":false,"top_logprobs":0,"frequency_penalty":0,"presence_penalty":0.0,"logit_bias":{},"modalities":["text"],"verbosity":"medium",
		"service_tier":"auto","parallel_tool_calls":true,"seed":null}`
	in, format, err := decodeChat([]byte(body))
	assertRequest(t, in, err, `{"model":"m","messages":[
			{"role":"system","content":"Be brief."},
			{"role":"user","name":"ann","content":[
				{"type":"text","text":"What is this?"},
				{"type":"image_url","image_url":{"url":"https://example.test/a.png","detail":"low"}},
				{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}},
				{"type":"file","file":{"filename":"a.pdf","data":"JVBERg==","mime_type":"application/pdf"}},
				{"type":"document","document":{"file_id":"pl_file_1","mime_type":"application/pdf","citations":false}}]},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"a","type":"function","function":{"name":"look","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}}]},
			{"role":"tool","tool_call_id":"a","content":"done"},
			{"role":"assistant","content":"I will not."},
			{"role":"assistant","content":[{"type":"text","text":"Well."},{"type":"text","text":"No."}]},
			{"role":"assistant","content":[{"type":"text","text":"Hm."},{"type":"text","text":"No."}]},
			{"role":"assistant","content":[{"type":"text","text":"Well."},{"type":"text","text":"Never."}]}],
		"temperature":0.5,"top_p":1,"max_tokens":100,"stop":["END"],"stream":true,
		"tools":[{"type":"function","function":{"name":"look","description":"d","parameters":{"type":"object"},"strict":true}},{"type":"hosted","function":{"name":""},"hosted":{"name":"web_search","provider":"openai","config":{"a":1}}}],
		"tool_choice":"auto","response_format":{"type":"json_schema","json_schema":{"name":"n","description":"d","schema":{"type":"object"},"strict":true}},
		"reasoning":{"effort":"low"},"metadata":{"trace":"1","user_id":"u1"}}`)
	if !format.hideUsage || in.native != nil || in.nativeOnly != nil {
		t.Errorf("format = %+v, native = %s, native only = %v", format, in.native, in.nativeOnly)
	}
	if err := validate(in.request); err != nil {
		t.Errorf("validate() = %v", err)
	}

	const routing = `{"providers":["openai"],"exclude_providers":["xai"],"capabilities":["vision"],"statuses":["ga"],"verification_classes":["strict"],
		"prefer":["m"],"cost_tier":"low","latency_tier":"fast"}`
	in, format, err = decodeChat([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"routing":` + routing + `,"stop":["a","b"],"response_format":{"type":"text"},
		"reasoning":{"effort":"high","budget_tokens":5,"include_summary":"none"},"stream_options":{"include_usage":true}}`))
	assertRequest(t, in, err, `{"model":"m","messages":[{"role":"user","content":"hi"}],"routing":`+routing+`,"stop":["a","b"],"reasoning":{"effort":"high","budget_tokens":5}}`)
	if format.hideUsage {
		t.Error("the usage that the caller asked for is hidden")
	}
}

func TestDecodeChatRefusals(t *testing.T) {
	with := func(members string) string {
		return `{"model":"m","messages":[{"role":"user","content":"hi"}],` + members + `}`
	}
	content := func(part string) string {
		return `{"model":"m","messages":[{"role":"user","content":[` + part + `]}]}`
	}
	for name, test := range map[string]struct{ body, code, param string }{
		"limit of zero":          {with(`"max_tokens":0`), "invalid_max_tokens", "max_tokens"},
		"negative limit":         {with(`"max_completion_tokens":-1`), "invalid_max_completion_tokens", "max_completion_tokens"},
		"two limits":             {with(`"max_tokens":1,"max_completion_tokens":2`), "invalid_max_tokens", "max_completion_tokens"},
		"two efforts":            {with(`"reasoning_effort":"low","reasoning":{"effort":"low"}`), "invalid_reasoning_effort", "reasoning_effort"},
		"two users":              {with(`"user":"a","safety_identifier":"b"`), "invalid_user", "user"},
		"user and metadata":      {with(`"user":"a","metadata":{"user_id":"b"}`), "invalid_user", "user"},
		"stop of another type":   {with(`"stop":5`), "invalid_json", "stop"},
		"text that is a number":  {content(`{"type":"text","text":5}`), "invalid_json", "messages[0].content[0].text"},
		"unknown part":           {content(`{"type":"video"}`), "invalid_content_part", "messages[0].content[0].type"},
		"part that is a string":  {content(`"hi"`), "invalid_json", "messages[0].content[0]"},
		"file that is no URI":    {content(`{"type":"file","file":{"file_data":"JVBERg=="}}`), "invalid_file", "messages[0].content[0].file.file_data"},
		"file that is no Base64": {content(`{"type":"document","document":{"data":"a text"}}`), "invalid_file", "messages[0].content[0].document.data"},
		"sound of a wrong kind":  {content(`{"type":"input_audio","input_audio":{"data":5}}`), "invalid_json", "messages[0].content[0].input_audio.data"},
		"content that is a map":  {`{"model":"m","messages":[{"role":"user","content":{}}]}`, "invalid_json", "messages[0].content"},
		"extra content as text":  {`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":"x"}]}]}`, "invalid_json", "messages[0].tool_calls[0].extra_content"},
		"arguments as an object": {`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":{}}}]}]}`, "invalid_json", "messages[0].tool_calls[0].function.arguments"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readChat(test.body)
			assertError(t, err, 400, test.code, test.param)
		})
	}
}

func TestDecodeResponses(t *testing.T) {
	const wire = `{"model":"m","instructions":"Be brief.","input":[
			{"role":"developer","content":"Rules."},
			{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[
				{"type":"output_text","text":"Hello.","annotations":[],"logprobs":[]},{"type":"refusal","refusal":"No."}]},
			{"type":"message","role":"user","content":[
				{"type":"input_text","text":"What is this?"},{"type":"input_image","image_url":"https://example.test/a.png","detail":"high"},
				{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,JVBERg=="},{"type":"input_file","file_url":"https://example.test/a.pdf"}]},
			{"type":"function_call","id":"fc_1","call_id":"a","name":"look","arguments":"{}","status":"completed"},
			{"type":"function_call","call_id":"b","name":"look","arguments":"{}"},
			{"type":"function_call_output","call_id":"a","output":"one"},
			{"type":"function_call_output","call_id":"b","output":[{"type":"input_text","text":"two"}]}],
		"tools":[{"type":"function","name":"look","description":"d","parameters":{"type":"object"},"strict":true}],
		"tool_choice":{"type":"function","name":"look"},"max_output_tokens":50,"temperature":1,"top_p":0.5,"stream":true,"stream_options":{"include_obfuscation":false},
		"text":{"format":{"type":"json_schema","name":"n","schema":{"type":"object"},"strict":true},"verbosity":"medium"},"reasoning":{"effort":"xhigh"},
		"metadata":{"trace":"1"},"user":"u1","truncation":"disabled","parallel_tool_calls":true,"background":false,"store":false,"service_tier":"default","top_logprobs":0,"include":[]}`
	in, format, err := decodeResponses([]byte(wire))
	const normalized = `{"model":"m","messages":[
			{"role":"system","content":"Be brief."},{"role":"system","content":"Rules."},
			{"role":"assistant","content":[{"type":"text","text":"Hello."},{"type":"text","text":"No."}]},
			{"role":"user","content":[{"type":"text","text":"What is this?"},{"type":"image_url","image_url":{"url":"https://example.test/a.png","detail":"high"}},
				{"type":"file","file":{"filename":"a.pdf","data":"JVBERg==","mime_type":"application/pdf"}},{"type":"file","file":{"url":"https://example.test/a.pdf"}}]},
			{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"look","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"look","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"a","content":"one"},{"role":"tool","tool_call_id":"b","content":"two"}],
		"tools":[{"type":"function","function":{"name":"look","description":"d","parameters":{"type":"object"},"strict":true}}],
		"tool_choice":{"type":"function","function":{"name":"look"}},"max_tokens":50,"temperature":1,"top_p":0.5,"stream":true,
		"response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{"type":"object"},"strict":true}},"reasoning":{"effort":"xhigh"},"metadata":{"trace":"1","user_id":"u1"}}`
	assertRequest(t, in, err, normalized)
	settings, _ := json.Marshal(format.settings)
	if want := compact(t, `{"instructions":"Be brief.","metadata":{"trace":"1"},"temperature":1,"tool_choice":{"type":"function","name":"look"},
		"tools":[{"type":"function","name":"look","description":"d","parameters":{"type":"object"},"strict":true}],"top_p":0.5}`); compact(t, string(settings)) != want {
		t.Errorf("the answer would repeat %s, want %s", settings, want)
	}
	if compact(t, string(in.native)) != compact(t, wire) || in.nativeOnly != nil {
		t.Errorf("native = %s, native only = %v", in.native, in.nativeOnly)
	}
	if err := validate(in.request); err != nil {
		t.Errorf("validate() = %v", err)
	}
}

func TestDecodeResponsesDecidesWhoCanAnswer(t *testing.T) {
	const input = `"input":"hi"`
	for name, test := range map[string]struct {
		members string
		native  bool     // a provider with the same format can have it as it is
		only    []string // what another provider cannot honor
	}{
		"text":                    {input, true, nil},
		"list":                    {`"input":[{"role":"user","content":"hi"}]`, true, nil},
		"routing":                 {input + `,"routing":{"cost_tier":"low"},"user":null`, true, nil},
		"chat message":            {`"input":{"role":"user","content":"hi"}`, false, nil},
		"chat message in a list":  {`"input":[{"role":"assistant","content":"a","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]}]`, false, nil},
		"chat content":            {`"input":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`, false, nil},
		"chat tool":               {input + `,"tools":[{"type":"function","function":{"name":"f"}}]`, false, nil},
		"hosted tool":             {input + `,"tools":[{"type":"hosted","hosted":{"name":"web_search"}}]`, false, nil},
		"chat tool choice":        {input + `,"tools":[{"type":"function","name":"f"}],"tool_choice":{"type":"function","function":{"name":"f"}}`, false, nil},
		"chat response format":    {input + `,"text":{"format":{"type":"json_schema","json_schema":{"name":"n"}}}`, false, nil},
		"uploaded file":           {`"input":[{"role":"user","content":[{"type":"input_file","file_id":"pl_file_1"},{"type":"input_image","file_id":"pl_file_2"}]}]`, false, nil},
		"json mode":               {input + `,"text":{"format":{"type":"json_object"}}`, true, nil},
		"earlier reasoning":       {`"input":[{"role":"user","content":"hi"},{"type":"reasoning","id":"rs_1","encrypted_content":"x"}]`, true, []string{"request.input[1] reasoning_not_representable"}},
		"no reasoning":            {input + `,"reasoning":{"effort":"none"}`, true, nil},
		"summary":                 {input + `,"reasoning":{"summary":"auto"},"include":["reasoning.encrypted_content"]`, true, []string{"request.reasoning.summary native_provider_required", "request.include[0] native_provider_required"}},
		"settings of the API":     {input + `,"truncation":"auto","parallel_tool_calls":false,"prompt_cache_key":"k","text":{"verbosity":"low"},"stream_options":{"include_obfuscation":true}`, true, []string{"request.truncation native_provider_required", "request.parallel_tool_calls native_provider_required", "request.prompt_cache_key native_provider_required", "request.text.verbosity native_provider_required", "request.stream_options.include_obfuscation native_provider_required"}},
		"phase":                   {`"input":[{"role":"assistant","phase":"commentary","content":"a"}]`, true, []string{"request.input[0].phase native_provider_required"}},
		"result with an image":    {`"input":[{"type":"function_call_output","call_id":"a","output":[{"type":"input_text","text":"a"},{"type":"input_image","image_url":"https://example.test/a.png"}]}]`, true, []string{"request.input[0].output[1] function_output_not_representable"}},
		"result that is an image": {`"input":[{"type":"function_call_output","call_id":"a","output":[{"type":"input_image","image_url":"https://example.test/a.png"}]}]`, true, []string{"request.input[0].output[0] function_output_not_representable"}},
	} {
		t.Run(name, func(t *testing.T) {
			in, err := readResponses(`{"model":"m",` + test.members + `}`)
			if err != nil {
				t.Fatalf("%v: %+v", err, apierror.From(err).Details)
			}
			assertWhoCanAnswer(t, in, test.native, test.only)
		})
	}
}

func assertWhoCanAnswer(t *testing.T, in *parsed, native bool, only []string) {
	t.Helper()
	if (in.native != nil) != native {
		t.Errorf("native = %s, want it: %t", in.native, native)
	}
	for _, name := range []string{"routing", "null"} {
		if strings.Contains(string(in.native), name) {
			t.Errorf("the provider would get %s", in.native)
		}
	}
	if in.nativeOnly == nil {
		if len(only) != 0 {
			t.Errorf("every provider can answer, want only native ones for %q", only)
		}
		return
	}
	if got := features(t, in.nativeOnly); !slices.Equal(got, only) {
		t.Errorf("only for native providers: %q, want %q", got, only)
	}
}

func TestDecodeResponsesRefusals(t *testing.T) {
	for name, test := range map[string]struct{ members, code, param string }{
		"no input":           {`"stream":true`, "missing_input", "input"},
		"empty input":        {`"input":[]`, "missing_input", "input"},
		"number as input":    {`"input":5`, "invalid_input", "input"},
		"string as an item":  {`"input":["hi"]`, "invalid_json", "input[0]"},
		"string as a part":   {`"input":[{"role":"user","content":["hi"]}]`, "invalid_json", "input[0].content[0]"},
		"number as content":  {`"input":[{"role":"user","content":5}]`, "invalid_json", "input[0].content"},
		"limit of zero":      {`"input":"hi","max_output_tokens":0`, "invalid_max_output_tokens", "max_output_tokens"},
		"unnamed choice":     {`"input":"hi","tool_choice":{"type":"function"}`, "invalid_tool_choice", "tool_choice.name"},
		"tool as a string":   {`"input":"hi","tools":["f"]`, "invalid_json", "tools[0]"},
		"image given twice":  {`"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.test/a.png","file_id":"pl_file_1"}]}]`, "invalid_image", "input[0].content[0]"},
		"two users":          {`"input":"hi","user":"a","safety_identifier":"b"`, "invalid_user", "user"},
		"file that is bytes": {`"input":[{"role":"user","content":[{"type":"input_file","file_data":"AAAA"}]}]`, "invalid_file", "input[0].content[0].file_data"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readResponses(`{"model":"m",` + test.members + `}`)
			assertError(t, err, 400, test.code, test.param)
		})
	}
}

func TestDecodeMessages(t *testing.T) {
	const wire = `{"model":"m","max_tokens":50,"system":[{"type":"text","text":"Be brief."},{"type":"text","text":"Be kind."}],"messages":[
			{"role":"user","content":"Hi"},
			{"role":"user","content":[
				{"type":"text","text":"What is this?"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBO"}},{"type":"image","source":{"type":"url","url":"https://example.test/a.png"}},
				{"type":"document","title":"A","source":{"type":"base64","media_type":"application/pdf","data":"JVBERg=="},"citations":{"enabled":false}},
				{"type":"document","source":{"type":"url","url":"https://example.test/a.pdf"}},
				{"type":"document","source":{"type":"text","media_type":"text/plain","data":"abc"}}]},
			{"role":"assistant","content":[{"type":"text","text":"Looking."},{"type":"tool_use","id":"a","name":"look","input":{"q":1}},{"type":"tool_use","id":"b","name":"now"}]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"one"}]},{"type":"tool_result","tool_use_id":"b","is_error":false},
				{"type":"text","text":"Go on."}]}],
		"temperature":1,"top_p":0.5,"stop_sequences":["END"],"stream":true,"tools":[{"type":"custom","name":"look","description":"d","input_schema":{"type":"object"},"strict":true}],
		"tool_choice":{"type":"tool","name":"look"},"thinking":{"type":"enabled","budget_tokens":2048},
		"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object"}}},"service_tier":"auto","metadata":{"user_id":"u1"}}`
	in, err := decodeMessages([]byte(wire), nil)
	assertRequest(t, in, err, `{"model":"m","max_tokens":50,"messages":[
			{"role":"system","content":[{"type":"text","text":"Be brief."},{"type":"text","text":"Be kind."}]},
			{"role":"user","content":"Hi"},
			{"role":"user","content":[{"type":"text","text":"What is this?"},
				{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBO"}},{"type":"image_url","image_url":{"url":"https://example.test/a.png"}},
				{"type":"file","file":{"filename":"A","mime_type":"application/pdf","data":"JVBERg=="}},{"type":"file","file":{"url":"https://example.test/a.pdf","mime_type":"application/pdf"}},
				{"type":"file","file":{"mime_type":"text/plain","data":"YWJj"}}]},
			{"role":"assistant","content":[{"type":"text","text":"Looking."}],"tool_calls":[
				{"id":"a","type":"function","function":{"name":"look","arguments":"{\"q\":1}"}},{"id":"b","type":"function","function":{"name":"now","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"a","content":"one"},{"role":"tool","tool_call_id":"b","content":""},
			{"role":"user","content":[{"type":"text","text":"Go on."}]}],
		"temperature":1,"top_p":0.5,"stop":["END"],"stream":true,"tools":[{"type":"function","function":{"name":"look","description":"d","parameters":{"type":"object"},"strict":true}}],
		"tool_choice":{"type":"function","function":{"name":"look"}},"reasoning":{"budget_tokens":2048,"effort":"high"},
		"response_format":{"type":"json_schema","json_schema":{"name":"output","schema":{"type":"object"},"strict":true}},"metadata":{"user_id":"u1"}}`)
	if compact(t, string(in.native)) != compact(t, wire) || in.nativeOnly != nil {
		t.Errorf("native = %s, native only = %v", in.native, in.nativeOnly)
	}
	if err := validate(in.request); err != nil {
		t.Errorf("validate() = %v", err)
	}

	// So do instructions between two turns.
	in, err = readMessages(`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"a"},{"role":"system","content":"One.","clear_at":"never"},{"role":"assistant","content":"b"},
		{"role":"user","content":"c"},{"role":"system","content":[{"type":"text","text":"Two."}]}]}`)
	assertRequest(t, in, err, `{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"a"},{"role":"system","content":"One."},{"role":"assistant","content":"b"},
		{"role":"user","content":"c"},{"role":"system","content":[{"type":"text","text":"Two."}]}]}`)
	if in.native == nil || in.nativeOnly != nil {
		t.Errorf("instructions: native = %s, native only = %v", in.native, in.nativeOnly)
	}

	// The results of tools keep their place among the texts.
	in, err = readMessages(`{"model":"m","max_tokens":9,"system":"","messages":[{"role":"user","content":[
		{"type":"text","text":"before"},{"type":"tool_result","tool_use_id":"a","content":"result"},{"type":"text","text":"after"}]}],"tool_choice":{"type":"any"},"thinking":{"type":"adaptive"}}`)
	assertRequest(t, in, err, `{"model":"m","max_tokens":9,"messages":[{"role":"user","content":[{"type":"text","text":"before"}]},
		{"role":"tool","tool_call_id":"a","content":"result"},{"role":"user","content":[{"type":"text","text":"after"}]}],"tool_choice":"required","reasoning":{}}`)
}

// Clients use several variants of Base64, and providers get the standard one.
func TestDecodeNormalizesBase64(t *testing.T) {
	const written, want = "-_-_aQ", "+/+/aQ=="
	for name, read := range map[string]func() (*parsed, error){
		"image in Messages": func() (*parsed, error) {
			return readMessages(`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + written + `"}}]}]}`)
		},
		"document in Messages": func() (*parsed, error) {
			return readMessages(`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"` + written + `"}}]}]}`)
		},
		"file in Responses": func() (*parsed, error) {
			return readResponses(`{"model":"m","input":[{"role":"user","content":[{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,` + written + `"}]}]}`)
		},
		"file in Chat": func() (*parsed, error) {
			return readChat(`{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:application/pdf;base64,` + written + `"}}]}]}`)
		},
		"recording in Chat": func() (*parsed, error) {
			return readChat(`{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"format":"wav","data":"` + written + `"}}]}]}`)
		},
	} {
		in, err := read()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if encoded, _ := json.Marshal(in.request); !strings.Contains(string(encoded), want) || strings.Contains(string(encoded), written) {
			t.Errorf("%s: request = %s", name, encoded)
		}
	}
}

func TestDecodeMessagesDecidesWhoCanAnswer(t *testing.T) {
	user := func(blocks string) string { return `"messages":[{"role":"user","content":[` + blocks + `]}]` }
	assistant := func(blocks string) string { return `"messages":[{"role":"assistant","content":[` + blocks + `]}]` }
	hi := user(`{"type":"text","text":"hi"}`)
	for name, test := range map[string]struct {
		members string
		native  bool
		only    []string
	}{
		"text":           {hi, true, nil},
		"routing":        {hi + `,"routing":{"cost_tier":"low"},"top_k":null`, true, nil},
		"tracing":        {hi + `,"metadata":{"trace":"1"}`, false, nil},
		"audio":          {user(`{"type":"audio","source":{"type":"base64","media_type":"audio/ogg; codecs=opus","data":"AAAA"}}`), false, nil},
		"uploaded image": {user(`{"type":"image","source":{"type":"file","file_id":"pl_file_1"}}`), false, nil},
		"cache": {`"cache_control":{"type":"ephemeral"},"system":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}],` + user(`{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}`) +
			`,"tools":[{"name":"f","input_schema":{},"cache_control":{"type":"ephemeral"}}]`, true, []string{
			"request.cache_control native_provider_required", "request.system[0].cache_control native_provider_required",
			"request.messages[0].content[0].cache_control native_provider_required", "request.tools[0].cache_control native_provider_required",
		}},
		"settings of the API": {hi + `,"top_k":5,"service_tier":"standard_only","thinking":{"type":"adaptive","display":"omitted"}`, true, []string{
			"request.top_k native_provider_required", "request.service_tier native_provider_required", "request.thinking.display native_provider_required",
		}},
		"citations":         {user(`{"type":"document","context":"c","citations":{"enabled":true},"source":{"type":"url","url":"https://example.test/a.pdf"}}`), true, []string{"request.messages[0].content[0].context native_provider_required", "request.messages[0].content[0].citations.enabled native_provider_required"}},
		"document parts":    {user(`{"type":"document","source":{"type":"content","content":[]}}`), true, []string{"request.messages[0].content[0].source document_content_not_representable"}},
		"thinking":          {assistant(`{"type":"thinking","thinking":"a","signature":"s"},{"type":"redacted_thinking","data":"x"},{"type":"text","text":"a"}`), true, []string{"request.messages[0].content[0] thinking_not_representable", "request.messages[0].content[1] thinking_not_representable"}},
		"text after a call": {assistant(`{"type":"tool_use","id":"a","name":"f","input":{}},{"type":"text","text":"a"}`), true, nil},
		"failed tool":       {user(`{"type":"tool_result","tool_use_id":"a","is_error":true}`), true, []string{"request.messages[0].content[0].is_error tool_result_error_not_representable"}},
		"tool with an image": {user(`{"type":"tool_result","tool_use_id":"a","content":[{"type":"image","source":{"type":"url","url":"https://example.test/a.png"}}]}`), true, []string{
			"request.messages[0].content[0].content[0] tool_result_content_not_representable",
		}},
		"tool that found something": {user(`{"type":"tool_result","tool_use_id":"a","content":[{"type":"search_result","source":"s","title":"t","content":[{"type":"text","text":"a"}],"citations":{"enabled":true}}]}`), true, []string{
			"request.messages[0].content[0].content[0] tool_result_content_not_representable", "request.messages[0].content[0].content[0].citations native_provider_required",
		}},
		"tool that found a tool": {`"tools":[{"name":"f","input_schema":{},"defer_loading":true,"input_examples":[{"a":1}],"eager_input_streaming":true,"allowed_callers":["direct"]},
			{"name":"g","input_schema":{},"defer_loading":false,"eager_input_streaming":false}],` + user(`{"type":"tool_result","tool_use_id":"a","content":[{"type":"tool_reference","tool_name":"f"}]}`), true, []string{
			"request.tools[0].defer_loading native_provider_required", "request.tools[0].input_examples native_provider_required", "request.tools[0].eager_input_streaming native_provider_required",
			"request.messages[0].content[0].content[0] tool_result_content_not_representable",
		}},
		"tool with a Polaris file": {user(`{"type":"tool_result","tool_use_id":"a","content":[{"type":"image","source":{"type":"file","file_id":"pl_file_1"}}]}`), false, []string{
			"request.messages[0].content[0].content[0] tool_result_content_not_representable",
		}},
		"tool used directly": {assistant(`{"type":"tool_use","id":"a","name":"f","input":{},"caller":{"type":"direct"}}`), true, nil},
		"tool used by code": {assistant(`{"type":"tool_use","id":"a","name":"f","input":{},"caller":{"type":"code_execution_20250825","tool_id":"t"}}`), true, []string{
			"request.messages[0].content[0].caller native_provider_required",
		}},
		"tool with two texts": {user(`{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`), true, []string{
			"request.messages[0].content[0].content tool_result_block_boundaries_not_representable",
		}},
		"effort of a turn": {`"messages":[{"role":"user","content":"hi"},{"role":"system","content":[],"output_config":{"effort":"low"}}]`, true, []string{
			"request.messages[1].output_config native_provider_required",
		}},
		"instruction for a turn": {`"messages":[{"role":"user","content":"hi"},{"role":"system","content":"a","clear_at":"next_user_message"}]`, true, []string{
			"request.messages[1].clear_at native_provider_required",
		}},
		"cleared context": {hi + `,"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`, true, []string{
			"request.context_management native_provider_required",
		}},
		"one call at a time": {hi + `,"tool_choice":{"type":"auto","disable_parallel_tool_use":true}`, true, []string{
			"request.tool_choice.disable_parallel_tool_use parallel_tool_control_not_representable",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			in, err := readMessages(`{"model":"m","max_tokens":9,` + test.members + `}`)
			if err != nil {
				t.Fatalf("%v: %+v", err, apierror.From(err).Details)
			}
			assertWhoCanAnswer(t, in, test.native, test.only)
		})
	}
}

// The SDKs of Anthropic ask for a thread by themselves and go on without one only if
// they are refused in exactly this way, whatever else is wrong with the request.
func TestDecodeMessagesRefusesThreads(t *testing.T) {
	for _, thread := range []string{`{"type":"create"}`, `{"type":"continue","previous_message_id":"msg_1"}`, `7`} {
		_, err := readMessages(`{"container":"c","model":"m","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"thread":` + thread + `,"mcp_servers":[]}`)
		const code = "thread_unsupported_request"
		assertError(t, err, 400, code, "thread")
		if details, _ := apierror.From(err).Details.(map[string]any); details["error_code"] != code {
			t.Errorf("%s: details = %v", thread, details)
		}
	}
	if _, err := readMessages(`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"thread":null}`); err != nil {
		t.Errorf("no thread: %v", err)
	}
}

// Nothing disappears silently: an empty message is refused, not left out.
func TestDecodeMessagesKeepsEmptyMessages(t *testing.T) {
	in, err := readMessages(`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":[]},{"role":"user","content":"hi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	assertError(t, validate(in.request), 400, "empty_content", "messages.content")
}

func TestDecodeMessagesRefusals(t *testing.T) {
	blocks := func(role, blocks string) string {
		return `"max_tokens":9,"messages":[{"role":"` + role + `","content":[` + blocks + `]}]`
	}
	with := func(members string) string { return blocks("user", `{"type":"text","text":"hi"}`) + "," + members }
	const block = "messages[0].content[0]"
	for name, test := range map[string]struct{ members, code, param string }{
		"no limit":               {`"messages":[{"role":"user","content":"hi"}]`, "missing_max_tokens", "max_tokens"},
		"limit of zero":          {`"max_tokens":0`, "invalid_max_tokens", "max_tokens"},
		"unknown role":           {`"max_tokens":9,"messages":[{"role":"tool","content":"hi"}]`, "invalid_role", "messages[0].role"},
		"no role":                {`"max_tokens":9,"messages":[{"content":"hi"}]`, "invalid_role", "messages[0].role"},
		"image as instruction":   {blocks("system", `{"type":"image"}`), "invalid_content_part", block + ".type"},
		"number as instruction":  {`"max_tokens":9,"messages":[{"role":"system","content":5}]`, "invalid_json", "messages[0].content"},
		"number as content":      {`"max_tokens":9,"messages":[{"role":"user","content":5}]`, "invalid_content", "messages[0].content"},
		"image as system prompt": {with(`"system":[{"type":"image"}]`), "invalid_content_part", "system[0].type"},
		"string as a block":      {blocks("user", `"hi"`), "invalid_json", block},
		"unknown block":          {blocks("user", `{"type":"video"}`), "invalid_content_part", block + ".type"},
		"call of a user":         {blocks("user", `{"type":"tool_use","id":"a","name":"f"}`), "invalid_content_part_role", block + ".type"},
		"result of an assistant": {blocks("assistant", `{"type":"tool_result","tool_use_id":"a"}`), "invalid_content_part_role", block + ".type"},
		"call without an ID":     {blocks("assistant", `{"type":"tool_use","name":"f"}`), "invalid_tool_use", block},
		"call without a name":    {blocks("assistant", `{"type":"tool_use","id":"a","name":" "}`), "invalid_tool_use", block},
		"call with a list":       {blocks("assistant", `{"type":"tool_use","id":"a","name":"f","input":[]}`), "invalid_tool_use", block + ".input"},
		"result without an ID":   {blocks("user", `{"type":"tool_result"}`), "missing_tool_use_id", block + ".tool_use_id"},
		"number as a result":     {blocks("user", `{"type":"tool_result","tool_use_id":"a","content":5}`), "invalid_tool_result", block + ".content"},
		"string in a result":     {blocks("user", `{"type":"tool_result","tool_use_id":"a","content":["a"]}`), "invalid_json", block + ".content[0]"},
		"nested image":           {blocks("user", `{"type":"tool_result","tool_use_id":"a","content":[{"type":"image"}]}`), "invalid_image", block + ".content[0].source"},
		"tool use in a result":   {blocks("user", `{"type":"tool_result","tool_use_id":"a","content":[{"type":"tool_use","id":"b","name":"f"}]}`), "invalid_content_part", block + ".content[0].type"},
		"image without a source": {blocks("user", `{"type":"image"}`), "invalid_image", block + ".source"},
		"image of another kind":  {blocks("user", `{"type":"image","source":{"type":"text","data":"a"}}`), "invalid_image", block + ".source.type"},
		"image without data":     {blocks("user", `{"type":"image","source":{"type":"base64","media_type":"image/png"}}`), "invalid_image", block + ".source"},
		"image without a type":   {blocks("user", `{"type":"image","source":{"type":"base64","data":"AAAA"}}`), "invalid_image", block + ".source"},
		"image not in Base64":    {blocks("user", `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"?"}}`), "invalid_image", block + ".source.data"},
		"audio of another kind":  {blocks("user", `{"type":"audio","source":{"type":"base64","media_type":"audio/midi","data":"AAAA"}}`), "invalid_audio", block + ".source.media_type"},
		"audio by address":       {blocks("user", `{"type":"audio","source":{"type":"url","url":"https://example.test/a.wav"}}`), "invalid_audio", block + ".source.type"},
		"tool without a schema":  {with(`"tools":[{"name":"f"}]`), "invalid_tool_schema", "tools.input_schema"},
		"unnamed choice":         {with(`"tool_choice":{"type":"tool"}`), "invalid_tool_choice", "tool_choice.name"},
		"choice with a name":     {with(`"tool_choice":{"type":"auto","name":"f"}`), "invalid_tool_choice", "tool_choice.name"},
		"unknown choice":         {with(`"tool_choice":{"type":"some"}`), "invalid_tool_choice", "tool_choice.type"},
		"thinking for nothing":   {with(`"thinking":{"type":"enabled"}`), "invalid_reasoning_budget", "thinking.budget_tokens"},
		"unknown thinking":       {with(`"thinking":{"type":"some"}`), "invalid_thinking", "thinking.type"},
		"unknown format":         {with(`"output_config":{"format":{"type":"text"}}`), "invalid_response_format", "output_config.format.type"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readMessages(`{"model":"m",` + test.members + `}`)
			assertError(t, err, 400, test.code, test.param)
		})
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"max_tokens":5}`)
	f.Add(`{"model":"m","input":[{"type":"function_call_output","call_id":"a","output":[{"type":"input_text"}]}]}`)
	f.Add(`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[{}]}]}]}`)
	f.Add(`{"messages":[{"content":[{"type":"image","source":null}]}],"thinking":[],"tool_choice":1}`)
	f.Fuzz(func(t *testing.T, body string) {
		for _, read := range []func(string) (*parsed, error){readChat, readResponses, readMessages, func(body string) (*parsed, error) {
			count, err := decodeTokenCount([]byte(body))
			if err != nil {
				return nil, err
			}
			return &parsed{request: count.request}, nil
		}} {
			in, err := read(body)
			if err != nil {
				if refusal := apierror.From(err); refusal.Status >= 500 {
					t.Fatalf("a request was answered with %d %s: %v", refusal.Status, refusal.Code, err)
				}
				continue
			}
			if err := validate(in.request); err != nil {
				if refusal := apierror.From(err); refusal.Status >= 500 {
					t.Fatalf("a request was answered with %d %s: %v", refusal.Status, refusal.Code, err)
				}
				continue
			}
			_ = requiredCapabilities(in.request)
			_ = estimateTokens(in.request)
			if in.native != nil && !json.Valid(in.native) {
				t.Fatalf("native = %s", in.native)
			}
		}
	})
}

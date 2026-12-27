package conversation

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

func readInteraction(t *testing.T, members string) *protocolv1.InteractionRequest {
	t.Helper()
	var request protocolv1.InteractionRequest
	if err := json.Unmarshal([]byte(`{"protocol_version":"v1","model":"m",`+members+`}`), &request); err != nil {
		t.Fatal(err)
	}
	if err := request.Validate(); err != nil {
		t.Fatal(err)
	}
	return &request
}

const (
	textOutput = `"output":{"modalities":["text"]}`
	askedHi    = `"input":[{"id":"i1","type":"message","message":{"role":"user","content":[{"type":"input_text","text":"hi"}]}}],` + textOutput
)

func TestProjectInteraction(t *testing.T) {
	request := readInteraction(t, `"instructions":[{"type":"input_text","text":"Be brief."},{"type":"input_text","text":"Be kind."}],"input":[
			{"id":"i1","type":"message","message":{"role":"user","content":[
				{"type":"input_text","text":"What is this?"},
				{"type":"input_image","blob":{"source":"inline","data":"iV\nBO","media_type":"image/png"}},{"type":"input_image","blob":{"source":"url","url":"https://example.test/a.png"}},
				{"type":"input_image","blob":{"source":"file","file_id":"pl_file_1"}},
				{"type":"input_audio","blob":{"source":"inline","data":"AAAA\n","media_type":"audio/ogg; codecs=opus"}},
				{"type":"input_file","blob":{"source":"inline","data":"JVBE\r\nRg==","media_type":"application/pdf","filename":"a.pdf"}},{"type":"input_file","blob":{"source":"url","url":"https://example.test/a.pdf"}}]}},
			{"id":"i2","type":"message","status":"completed","message":{"role":"assistant","content":[{"type":"output_text","text":"A cat."},{"type":"refusal","text":"No more."}]}},
			{"id":"i3","type":"message","message":{"role":"assistant","content":[{"type":"output_text","text":""}]}},
			{"id":"i4","type":"function_call","function_call":{"call_id":"a","index":0,"name":"look","arguments":{"q":1},"provider_state":{"google":{"thought_signature":"c2ln"}}}},
			{"id":"i5","type":"function_call","function_call":{"call_id":"b","index":1,"name":"now","arguments":{}}},
			{"id":"i6","type":"function_result","function_result":{"call_id":"a","content":[{"type":"input_text","text":"one"}],"is_error":false}},
			{"id":"i7","type":"function_result","function_result":{"call_id":"b","content":[{"type":"input_text","text":"two"}],"is_error":false}},
			{"id":"i8","type":"message","message":{"role":"system","content":[{"type":"input_text","text":"Finish."}]}}],
		"tools":[{"type":"function","function":{"name":"look","description":"d","input_schema":{"type":"object"},"strict":true}}],
		"tool_choice":{"mode":"named","type":"function","name":"look"},
		"output":{"modalities":["text"],"text":{"format":"json_schema","name":"answer","schema":{"type":"object"},"strict":true}},
		"generation":{"temperature":0.5,"top_p":1,"max_output_tokens":128,"stop":["END"]},"reasoning":{"mode":"enabled","effort":"high","budget_tokens":2048},
		"metadata":{"trace":"1"}`)
	chat, losses, err := project(request)
	if err != nil || losses != nil {
		t.Fatalf("losses = %+v, error = %v", losses, err)
	}
	assertRequest(t, &parsed{request: chat}, nil, `{"model":"m","messages":[
			{"role":"system","content":[{"type":"text","text":"Be brief."},{"type":"text","text":"Be kind."}]},
			{"role":"user","content":[{"type":"text","text":"What is this?"},
				{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBO"}},{"type":"image_url","image_url":{"url":"https://example.test/a.png"}},
				{"type":"file","file":{"file_id":"pl_file_1"}},{"type":"input_audio","input_audio":{"data":"AAAA","format":"ogg"}},
				{"type":"file","file":{"data":"JVBERg==","filename":"a.pdf","mime_type":"application/pdf"}},{"type":"file","file":{"url":"https://example.test/a.pdf"}}]},
			{"role":"assistant","content":[{"type":"text","text":"A cat."},{"type":"text","text":"No more."}],"tool_calls":[
				{"id":"a","type":"function","function":{"name":"look","arguments":"{\"q\":1}"},"extra_content":{"google":{"thought_signature":"c2ln"}}},{"id":"b","type":"function","function":{"name":"now","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"a","content":[{"type":"text","text":"one"}]},{"role":"tool","tool_call_id":"b","content":[{"type":"text","text":"two"}]},
			{"role":"system","content":[{"type":"text","text":"Finish."}]}],
		"tools":[{"type":"function","function":{"name":"look","description":"d","parameters":{"type":"object"},"strict":true}}],"tool_choice":{"type":"function","function":{"name":"look"}},
		"response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object"},"strict":true}},
		"temperature":0.5,"top_p":1,"max_tokens":128,"stop":["END"],"reasoning":{"effort":"high","budget_tokens":2048},"metadata":{"trace":"1"}}`)
	if err := validate(chat); err != nil {
		t.Errorf("validate() = %v", err)
	}

	for members, want := range map[string]string{
		`"tool_choice":{"mode":"none"}`:                                                       `"tool_choice":"none"`,
		`"output":{"modalities":["text"],"text":{"format":"json_object"}}`:                    `"response_format":{"type":"json_object"}`,
		`"output":{"modalities":["text"],"text":{"format":"text"}}`:                           ``,
		`"reasoning":{"mode":"disabled"},` + textOutput:                                       `"reasoning":{"disabled":true}`,
		`"reasoning":{"mode":"enabled","summary":"none"},` + textOutput:                       `"reasoning":{}`,
		`"execution":{"loss":{"mode":"allow_listed","accepted_codes":["any"]}},` + textOutput: ``,
	} {
		if !strings.Contains(members, "output") {
			members += "," + textOutput
		}
		chat, losses, err := project(readInteraction(t, strings.Replace(askedHi, textOutput, members, 1)))
		if want != "" {
			want = "," + want
		}
		if losses != nil {
			t.Errorf("%s: losses = %+v", members, losses)
		}
		assertRequest(t, &parsed{request: chat}, err, `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`+want+`}`)
	}
}

func TestProjectInteractionRefusals(t *testing.T) {
	message := func(role, content string) string {
		return `"input":[{"id":"i1","type":"message","message":{"role":"` + role + `","content":[` + content + `]}}],` + textOutput
	}
	blob := func(kind, blob string) string { return message("user", `{"type":"`+kind+`","blob":{`+blob+`}}`) }
	for name, test := range map[string]struct {
		members string
		want    []string // path and code of each rejected feature
	}{
		"execution": {askedHi + `,"execution":{"allow_experimental":true,"allow_emulation":true}`, []string{
			"request.execution.allow_experimental experimental_admission_unavailable", "request.execution.allow_emulation emulation_admission_unavailable",
		}},
		"continuation": {askedHi + `,"continuation":{"token":"t","provider":"openai","resolved_model":"openai/m"}`, []string{"request.continuation continuation_unavailable"}},
		"extensions":   {askedHi + `,"extensions":{"acme.option":{"a":1}}`, []string{"request.extensions request_extensions_unavailable"}},
		"spoken answer": {strings.Replace(askedHi, `["text"]`, `["text","audio"],"audio":{"media_type":"audio/mpeg"}`, 1), []string{
			"request.output.modalities output_modality_unavailable",
		}},
		"sampling": {askedHi + `,"generation":{"stop":["a","b","c","d","e"],"seed":1,"presence_penalty":1,"frequency_penalty":1}`, []string{
			"request.generation.stop target_stop_limit", "request.generation.seed seed_unavailable",
			"request.generation.presence_penalty presence_penalty_unavailable", "request.generation.frequency_penalty frequency_penalty_unavailable",
		}},
		"reasoning by itself":   {askedHi + `,"reasoning":{"mode":"auto","effort":"auto"}`, []string{"request.reasoning.mode reasoning_auto_unavailable", "request.reasoning.effort reasoning_effort_unavailable"}},
		"developer":             {message("developer", `{"type":"input_text","text":"a"}`), []string{"request.input[0].message.role developer_role_unavailable"}},
		"video":                 {blob("input_video", `"source":"url","url":"https://example.test/a.mp4","media_type":"video/mp4"`), []string{"request.input[0].message.content[0] video_input_unavailable"}},
		"file at a provider":    {blob("input_file", `"source":"provider_file","provider":"openai","provider_file_id":"file-1"`), []string{"request.input[0].message.content[0].blob provider_file_scope_unverified"}},
		"audio of another kind": {blob("input_audio", `"source":"inline","data":"AAAA","media_type":"audio/midi"`), []string{"request.input[0].message.content[0].blob.media_type audio_format_unavailable"}},
		"tool of a provider": {askedHi + `,"tools":[{"type":"provider","provider":{"provider":"openai","name":"web_search"}}],"tool_choice":{"mode":"named","type":"provider","name":"web_search"}`, []string{
			"request.tools[0] tool_type_unavailable", "request.tool_choice tool_choice_type_unavailable",
		}},
		"other item": {strings.Replace(askedHi, `"input":[`, `"input":[{"id":"i0","type":"mcp_approval_response","mcp_approval_response":{"approval_id":"r","approved":true}},`, 1), []string{
			"request.input[0] input_item_unavailable",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := project(readInteraction(t, test.members))
			refusal := apierror.From(err)
			if refusal.Status != 422 || refusal.Code != "interaction_projection_not_supported" {
				t.Fatalf("error = %+v", refusal)
			}
			details := refusal.Details.(map[string]any)
			plan := details["translation_plan"].(protocolv1.TranslationPlan)
			var got []string
			for _, rejected := range plan.Rejected {
				got = append(got, rejected.Path+" "+rejected.Code)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("rejected %q, want %q", got, test.want)
			}
			if want := strings.TrimPrefix(strings.Fields(test.want[0])[0], "request."); refusal.Param != want {
				t.Errorf("param = %q, want %q", refusal.Param, want)
			}
			if plan.Source != "polaris.interactions.v1" || plan.Target != "polaris.chat.normalized.v1" {
				t.Errorf("plan = %+v", plan)
			}
		})
	}
}

func TestProjectEndsAfterManyProblems(t *testing.T) {
	const count = 10_000
	text := "x"
	video := protocolv1.ContentPart{Type: protocolv1.ContentTypeInputVideo, Blob: &protocolv1.BlobRef{Source: protocolv1.BlobSourceURL, URL: "https://example.test/a"}}
	citation := protocolv1.ContentPart{Type: protocolv1.ContentTypeCitation, Citation: &protocolv1.Citation{URI: "https://example.test"}}
	request := readInteraction(t, askedHi)
	content := &request.Input[0].Message.Content

	*content = slices.Repeat([]protocolv1.ContentPart{video}, count)
	_, _, err := project(request)
	if plan := apierror.From(err).Details.(map[string]any)["translation_plan"].(protocolv1.TranslationPlan); len(plan.Rejected) != protocolv1.MaxIssues {
		t.Errorf("%d problems", len(plan.Rejected))
	}
	*content = append(slices.Repeat([]protocolv1.ContentPart{citation}, count), protocolv1.ContentPart{Type: protocolv1.ContentTypeOutputText, Text: &text})
	_, _, err = project(request)
	if plan := apierror.From(err).Details.(map[string]any)["translation_plan"].(protocolv1.TranslationPlan); len(plan.Losses) != protocolv1.MaxIssues {
		t.Errorf("%d losses", len(plan.Losses))
	}
	// Whoever accepts the losses learns about all of them.
	request.Execution.Loss = protocolv1.LossPolicy{Mode: protocolv1.LossPolicyAllowListed, AcceptedCodes: []string{"citation_history_unavailable"}}
	if _, losses, err := project(request); err != nil || len(losses) != count {
		t.Errorf("%d losses, %v", len(losses), err)
	}
}

// A caller can agree to do without something. It is then told again in the answer.
func TestProjectInteractionLosses(t *testing.T) {
	const history = `"input":[
			{"id":"i1","type":"message","message":{"role":"assistant","content":[{"type":"output_text","text":"Known."},{"type":"citation","citation":{"uri":"https://example.test"}}]}},
			{"id":"i2","type":"function_call","function_call":{"call_id":"a","index":0,"name":"f","arguments":{}}},
			{"id":"i3","type":"function_result","function_result":{"call_id":"a","content":[{"type":"input_text","text":"failed"}],"is_error":true}}],` +
		textOutput + `,"reasoning":{"mode":"enabled","summary":"auto"}`
	losses := []string{"reasoning_summary_unavailable", "citation_history_unavailable", "function_result_error_flag"}

	_, _, err := project(readInteraction(t, history))
	refusal := assertError(t, err, 422, "interaction_projection_not_supported", "reasoning.summary")
	if plan := refusal.Details.(map[string]any)["translation_plan"].(protocolv1.TranslationPlan); len(plan.Losses) != 3 || len(plan.Rejected) != 0 {
		t.Errorf("plan = %+v", plan)
	}
	accept := func(codes ...string) string {
		list, _ := json.Marshal(codes)
		return history + `,"execution":{"loss":{"mode":"allow_listed","accepted_codes":` + string(list) + `}}`
	}
	if _, _, err := project(readInteraction(t, accept(losses[:2]...))); err == nil {
		t.Error("a loss was accepted that the caller did not name")
	}
	chat, accepted, err := project(readInteraction(t, accept(losses...)))
	assertRequest(t, &parsed{request: chat}, err, `{"model":"m","messages":[
		{"role":"assistant","content":[{"type":"text","text":"Known."}],"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"a","content":[{"type":"text","text":"failed"}]}],"reasoning":{}}`)

	format := interactionsSurface{model: "assistant", losses: accepted}
	answer := said{text: "ok", reason: "stop"}
	document := unary(t, format, answer.whole())
	var codes []string
	for _, warning := range document["warnings"].([]any) {
		codes = append(codes, warning.(map[string]any)["code"].(string))
	}
	if !slices.Equal(codes, losses) {
		t.Errorf("warnings = %q", codes)
	}
	events, err := streamed(t, format, answer.pieces(rand.New(rand.NewPCG(1, 1))))
	if err != nil {
		t.Fatal(err)
	}
	if folded := foldInteraction(t, events); pretty(folded["warnings"]) != pretty(document["warnings"]) {
		t.Errorf("streamed warnings = %s", pretty(folded["warnings"]))
	}
}

func TestInvalidInteraction(t *testing.T) {
	var request protocolv1.InteractionRequest
	if err := json.Unmarshal([]byte(`{"protocol_version":"v1","model":"m","input":[{"id":"i1","type":"message","message":{"role":"user","content":[]}}]}`), &request); err != nil {
		t.Fatal(err)
	}
	refusal := assertError(t, invalidInteraction(request.Validate()), 400, "invalid_interaction", "input[0].message.content")
	if issues := refusal.Details.(map[string]any)["issues"].([]protocolv1.ValidationIssue); len(issues) == 0 || issues[0].Path != "request.input[0].message.content" {
		t.Errorf("issues = %+v", issues)
	}
}

func TestAcceptsEvents(t *testing.T) {
	for accept, want := range map[string]bool{
		"": false, "*/*": false, "application/json": false, "text/event-streams": false, "text/html;q=1, ;": false,
		"text/event-stream": true, "Text/Event-Stream": true, "application/json, text/event-stream;q=0.9": true,
	} {
		if got := acceptsEvents(accept); got != want {
			t.Errorf("acceptsEvents(%q) = %t", accept, got)
		}
	}
}

func TestInteractionStatesWhatHappened(t *testing.T) {
	counted := &modality.Usage{PromptTokens: 100, CompletionTokens: 20, CachedInputTokens: 40, CacheWrite5mTokens: 10, CacheWrite1hTokens: 5, ReasoningTokens: 8}
	document := unary(t, interactionsSurface{model: "assistant"}, said{
		text:   "Looking.",
		calls:  []modality.ToolCall{thoughtful(call("a", "look", `{"q":1}`)), call("b", "look", `{"q":`)},
		reason: "length", usage: counted,
		citations: []modality.Citation{
			{URL: "https://example.com/a", SourceID: "known-by-address", Title: "A"},
			{SourceID: "file-1", Title: "B", Locator: &modality.CitationLocator{StartChar: 3, EndChar: 9}},
			{Title: "nowhere"},
		},
	}.whole())
	delete(document, "created_at")
	want := `{"protocol_version":"v1","id":"int_req","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},
		"requested_model":"assistant","resolved_provider":"acme","resolved_model":"acme/large","output":[
			{"id":"item_req_0","type":"message","status":"completed","message":{"role":"assistant","content":[
				{"type":"output_text","text":"Looking."},{"type":"citation","citation":{"uri":"https://example.com/a","title":"A"}},
				{"type":"citation","citation":{"title":"B","file_id":"file-1","start_index":3,"end_index":9}}]}},
			{"id":"item_req_1","type":"function_call","status":"completed","function_call":{"call_id":"a","index":0,"name":"look","arguments":{"q":1},"provider_state":{"google":{"thought_signature":"c2ln"}}}},
			{"id":"item_req_2","type":"function_call","status":"incomplete","function_call":{"call_id":"b","index":1,"name":"look","arguments":null}}],
		"usage":{"completeness":"complete","records":[
			{"dimension":"tokens.input.text","quantity":"45","unit":"token","billable":true,"source":"provider_reported","provider":"acme","model":"acme/large"},
			{"dimension":"tokens.output.text","quantity":"12","unit":"token","billable":true,"source":"provider_reported","provider":"acme","model":"acme/large"},
			{"dimension":"tokens.cache.read","quantity":"40","unit":"token","billable":true,"source":"provider_reported","provider":"acme","model":"acme/large"},
			{"dimension":"tokens.cache.write","scope":"5m","quantity":"10","unit":"token","billable":true,"source":"provider_reported","provider":"acme","model":"acme/large"},
			{"dimension":"tokens.cache.write","scope":"1h","quantity":"5","unit":"token","billable":true,"source":"provider_reported","provider":"acme","model":"acme/large"},
			{"dimension":"tokens.reasoning","quantity":"8","unit":"token","billable":true,"source":"provider_reported","provider":"acme","model":"acme/large"}]},
		"warnings":[{"code":"citation_unrepresentable","message":"A provider citation lacked a canonical URI or file identifier.","path":"response.output"}]}`
	encoded, _ := json.Marshal(document)
	if got := string(encoded); got != compact(t, want) {
		t.Errorf("interaction =\n%s\nwant\n%s", got, compact(t, want))
	}
}

func TestUsageReport(t *testing.T) {
	estimated := usageReport(modality.Usage{PromptTokens: 5, Source: modality.TokenCountSourceEstimated}, testModel, true)
	if estimated.Records[0].Source != protocolv1.UsageSourceEstimated || estimated.Validate() != nil {
		t.Errorf("report = %+v", estimated)
	}
	broken := usageReport(modality.Usage{PromptTokens: 5}, testModel, false)
	if broken.Completeness != protocolv1.UsageCompletenessPartial || len(broken.Records) != 2 || broken.Validate() != nil {
		t.Errorf("report = %+v", broken)
	}
	contradictory := usageReport(modality.Usage{PromptTokens: 5, CachedInputTokens: 9, CompletionTokens: 1, ReasoningTokens: 2}, testModel, true)
	if err := contradictory.Validate(); err != nil {
		t.Errorf("a provider that contradicts itself leads to %v", err)
	}
	for _, final := range []bool{true, false} {
		unknown := usageReport(modality.Usage{}, testModel, final)
		if unknown.Completeness != protocolv1.UsageCompletenessUnknown || len(unknown.Missing) != 2 || unknown.Validate() != nil {
			t.Errorf("report = %+v", unknown)
		}
	}
}

// The caller has paid for a call with arguments that are no JSON object.
func TestInteractionWithBrokenArguments(t *testing.T) {
	for _, arguments := range []string{`{"q":`, `[1]`, `"text"`} {
		broken := said{calls: []modality.ToolCall{call("a", "look", "{}"), call("b", "look", arguments)}, reason: "tool_calls"}
		whole := unary(t, interactionsSurface{model: "assistant"}, broken.whole())
		events, err := streamed(t, interactionsSurface{model: "assistant"}, broken.pieces(rand.New(rand.NewPCG(1, 1))))
		if err != nil {
			t.Fatal(err)
		}
		for _, document := range []map[string]any{whole, foldInteraction(t, events)} {
			good, bad := at(document, "output", 0).(map[string]any), at(document, "output", 1).(map[string]any)
			if document["status"] != "incomplete" || at(document, "incomplete_details", "reason") != "invalid_function_call" ||
				good["status"] != "completed" || at(good, "function_call", "arguments") == nil ||
				bad["status"] != "incomplete" || at(bad, "function_call", "arguments") != nil {
				t.Errorf("interaction = %s", pretty(document))
			}
		}
	}
}

// A caller has to know whether it is worth trying again.
func TestFailedInteractionSaysWhetherToRetry(t *testing.T) {
	upstream := func(status int) *apierror.APIError {
		return apierror.ProviderAPIError("Acme", status, apierror.ProviderErrorDetails{})
	}
	for name, test := range map[string]struct {
		failure             *apierror.APIError
		provider, retryable any
	}{
		"overload":        {upstream(503), "acme", true},
		"rate limit":      {upstream(429), "acme", true},
		"no credit":       {upstream(402), "acme", nil},
		"refused content": {apierror.InvalidRequest("content_filter", "", "No."), nil, nil},
	} {
		events, err := streamed(t, interactionsSurface{model: "assistant"}, []modality.ChatChunk{says("po"), {Err: test.failure}})
		if !errors.Is(err, test.failure) {
			t.Fatalf("%s: error = %v", name, err)
		}
		document := foldInteraction(t, events)
		if at(document, "status") != "failed" || at(document, "error", "code") != test.failure.Code ||
			at(document, "error", "provider") != test.provider || at(document, "error", "retryable") != test.retryable {
			t.Errorf("%s: interaction = %s", name, pretty(document))
		}
	}
}

func TestInteractionRefusesWhatTheProtocolCannotExpress(t *testing.T) {
	unknown := said{calls: []modality.ToolCall{call("a", "look around", "{}")}, reason: "tool_calls"}
	a := testAnswer()
	a.response = unknown.whole()
	_, err := interactionsSurface{model: "assistant"}.render(a)
	assertError(t, err, 502, "provider_contract_invalid", "")

	events, err := streamed(t, interactionsSurface{model: "assistant"}, unknown.pieces(rand.New(rand.NewPCG(1, 1))))
	assertError(t, err, 502, "provider_contract_invalid", "")
	document := foldInteraction(t, events)
	if failure := document["error"].(map[string]any); document["status"] != "failed" || failure["code"] != "provider_contract_invalid" || failure["retryable"] != true || failure["provider"] != "acme" {
		t.Errorf("interaction = %s", pretty(document))
	}
}

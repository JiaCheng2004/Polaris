package conversation

import (
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

func limited(id string, limit int) target {
	return target{model: provider.Model{ID: id, MaxOutputTokens: limit}}
}

func names(targets []target) []string {
	var ids []string
	for _, t := range targets {
		ids = append(ids, t.model.ID)
	}
	return ids
}

func TestOutputLimit(t *testing.T) {
	small, large, unknown := limited("small", 2048), limited("large", 8192), limited("unknown", 0)
	for name, test := range map[string]struct {
		targets []target
		tokens  int
		exact   bool
		want    []string
	}{
		"no wish":               {[]target{small, large}, 0, true, []string{"small", "large"}},
		"exactly the limit":     {[]target{small, large}, 2048, true, []string{"small", "large"}},
		"named model too small": {[]target{small, large}, 4096, true, nil},
		"fallback too small":    {[]target{large, small}, 4096, true, []string{"large"}},
		"alias of a small one":  {[]target{small, large}, 4096, false, []string{"large"}},
		"none is able":          {[]target{small, small}, 4096, false, nil},
		"nobody knows":          {[]target{unknown}, 1 << 30, true, []string{"unknown"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := withinOutputLimit(test.targets, test.tokens, test.exact)
			if test.want == nil {
				refusal := assertError(t, err, 400, "max_tokens_exceeds_model_limit", "max_tokens")
				if !strings.Contains(refusal.Message, `"small"`) || !strings.Contains(refusal.Message, "2048") {
					t.Errorf("message = %q", refusal.Message)
				}
				return
			}
			if err != nil || !slices.Equal(names(got), test.want) {
				t.Errorf("targets = %q, %v, want %q", names(got), err, test.want)
			}
		})
	}
}

func TestRoutePolicy(t *testing.T) {
	policies := []config.RoutePolicy{
		{Match: config.RouteMatch{Modality: "embed"}, Strategy: "a"},
		{Match: config.RouteMatch{Model: "openai/*", Modality: "chat"}, Strategy: "b"},
		{Match: config.RouteMatch{Model: "openai/gpt"}, Strategy: "c"},
		{Strategy: "d"},
	}
	for model, want := range map[string]string{"openai/gpt": "b", "xai/grok": "d"} {
		if got := routePolicy(policies, model).Strategy; got != want {
			t.Errorf("policy for %s = %q, want %q", model, got, want)
		}
	}
	if got := routePolicy(policies[:2], "xai/grok"); got.Strategy != "" {
		t.Errorf("policy = %+v", got)
	}
}

// The reservation has to cover the most expensive way in which the request can end.
func TestConversationBudget(t *testing.T) {
	request := &modality.ChatRequest{
		MaxTokens: 100,
		Messages: []modality.ChatMessage{
			{Role: "user", Name: "ann", Content: modality.NewTextContent("héllo")},
			{Role: "assistant", ToolCalls: []modality.ToolCall{thoughtful(call("id", "fn", `{"a":1}`))}},
			{Role: "tool", ToolCallID: "id", Content: modality.NewPartContent(modality.ContentPart{Type: "text", Text: "ok"})},
		},
		Tools:          []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "fn", Description: "d", Parameters: []byte(`{}`)}}},
		ResponseFormat: &modality.ResponseFormat{Type: "json_schema", JSONSchema: &modality.JSONSchemaWrapper{Name: "n", Schema: []byte(`{}`)}},
	}
	marks := 3*32 + 8 + 32 + 64 // of the messages, the part, the call, and the tool
	size := marks + len("user"+"ann"+"héllo") + len("assistant"+"id"+"fn"+`{"a":1}{"google":{"thought_signature":"c2ln"}}`) + len("tool"+"id"+"ok") + len("fn"+"d"+"{}") + len("n"+"{}")
	if got := promptBytes(request); got != size {
		t.Errorf("promptBytes() = %d, want %d", got, size)
	}

	withoutSchema := *request
	withoutSchema.ResponseFormat = &modality.ResponseFormat{Type: "json_object"}
	if got, want := promptBytes(&withoutSchema), size-len("n"+"{}"); got != want {
		t.Errorf("without a schema, promptBytes() = %d, want %d", got, want)
	}

	in := &parsed{request: request}
	budget := conversationBudget(in, []target{limited("a", 50), limited("b", 0)})
	if !budget.Complete || len(budget.Estimates) != 8 {
		t.Fatalf("budget = %+v", budget)
	}
	groups := map[string]int{}
	for i, estimate := range budget.Estimates {
		groups[estimate.AdmissionGroup]++
		if estimate.InputTokens != size+1024 || estimate.OutputTokens != 100 || estimate.ReasoningTokens != 100 {
			t.Errorf("estimate %d = %+v", i, estimate)
		}
		cached := []int{estimate.CachedInputTokens, estimate.CacheWrite5mTokens, estimate.CacheWrite1hTokens}
		want := []int{0, 0, 0}
		if kind := i % 4; kind > 0 {
			want[kind-1] = estimate.InputTokens
		}
		if !slices.Equal(cached, want) {
			t.Errorf("estimate %d counts %v cached tokens, want %v", i, cached, want)
		}
	}
	if len(groups) != 2 || groups["conversation-target-0"] != 4 {
		t.Errorf("groups = %v", groups)
	}

	request.MaxTokens = 0
	if budget := conversationBudget(in, []target{limited("a", 50)}); !budget.Complete || budget.Estimates[0].OutputTokens != 50 {
		t.Errorf("budget = %+v", budget)
	}
	if budget := conversationBudget(in, []target{limited("a", 50), limited("b", 0)}); budget.Complete {
		t.Error("an answer without a limit has a complete estimate")
	}
	request.MaxTokens = 100
	request.Tools[0] = modality.ToolDefinition{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "web_search"}}
	if conversationBudget(in, []target{limited("a", 50)}).Complete {
		t.Error("the price of a hosted tool is unknown")
	}
	request.Tools = nil
	request.Messages[0].Content = modality.NewPartContent(modality.ContentPart{Type: "image_url"})
	if conversationBudget(in, []target{limited("a", 50)}).Complete {
		t.Error("the tokens of an image are unknown")
	}
}

// The reservation also covers what only the format of the provider can say.
func TestConversationBudgetOfNativeContent(t *testing.T) {
	const long = 100_000
	text := strings.Repeat("x", long)
	messages := func(blocks string) (*parsed, error) {
		return readMessages(`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":[` + blocks + `]}]}`)
	}
	result := func(blocks string) (*parsed, error) {
		return messages(`{"type":"tool_result","tool_use_id":"a","content":[` + blocks + `]}`)
	}
	output := func(parts string) (*parsed, error) {
		return readResponses(`{"model":"m","input":[{"type":"function_call_output","call_id":"a","output":[` + parts + `]}]}`)
	}
	const (
		messagesImage = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBO"}}`
		messagesFile  = `{"type":"document","source":{"type":"url","url":"https://example.test/a.pdf"}}`
	)
	for name, test := range map[string]struct {
		read     func(string) (*parsed, error)
		content  string
		complete bool
	}{
		"result in two texts":    {result, `{"type":"text","text":"a"},{"type":"text","text":"` + text + `"}`, true},
		"search result":          {result, `{"type":"search_result","source":"s","title":"t","content":[{"type":"text","text":"` + text + `"}],"citations":{"enabled":true}}`, true},
		"document in blocks":     {messages, `{"type":"document","source":{"type":"content","content":[{"type":"text","text":"` + text + `"}]}}`, true},
		"document as a text":     {messages, `{"type":"document","source":{"type":"content","content":"` + text + `"}}`, true},
		"thinking":               {messages, `{"type":"thinking","thinking":"","signature":"` + text + `"}`, true},
		"output in two texts":    {output, `{"type":"input_text","text":"a"},{"type":"input_text","text":"` + text + `"}`, true},
		"context of a document":  {messages, `{"type":"document","context":"` + text + `","source":{"type":"content","content":"a"}}`, true},
		"image in a result":      {result, messagesImage, false},
		"document in a result":   {result, `{"type":"text","text":"a"},` + messagesFile, false},
		"image in a document":    {messages, `{"type":"document","source":{"type":"content","content":[` + messagesImage + `]}}`, false},
		"image in an output":     {output, `{"type":"input_text","text":"a"},{"type":"input_image","image_url":"https://example.test/a.png"}`, false},
		"document in an output":  {output, `{"type":"input_file","file_url":"https://example.test/a.pdf"}`, false},
		"nested provider format": {output, `{"type":"input_file","file_data":"data:application/pdf;base64,JVBERg==","filename":"a.pdf"}`, false},
	} {
		in, err := test.read(test.content)
		if err != nil {
			t.Errorf("%s: %v: %+v", name, err, apierror.From(err).Details)
			continue
		}
		budget := conversationBudget(in, []target{limited("a", 50)})
		if in.nativeOnly == nil || budget.Complete != test.complete {
			t.Errorf("%s: native only: %t, complete: %t", name, in.nativeOnly != nil, budget.Complete)
		}
		if reserved := budget.Estimates[0].InputTokens; test.complete && (reserved < long || reserved > long+2000) {
			t.Errorf("%s: %d tokens reserved", name, reserved)
		}
	}
}

func TestCountsCover(t *testing.T) {
	file := func(kind, mimeType string) modality.ContentPart {
		attachment := &modality.FilePart{MimeType: mimeType}
		if kind == "document" {
			return modality.ContentPart{Type: kind, Document: attachment}
		}
		return modality.ContentPart{Type: kind, File: attachment}
	}
	for name, test := range map[string]struct {
		part modality.ContentPart
		want bool
	}{
		"text":            {modality.ContentPart{Type: "text", Text: "a"}, true},
		"image":           {modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "https://example.com/a.png"}}, true},
		"stored image":    {file("file", "Image/PNG"), true},
		"PDF":             {file("file", "application/pdf"), true},
		"PDF as document": {file("document", "application/pdf"), true},
		"text file":       {file("document", "text/csv"), true},
		"JSON file":       {file("file", "application/json"), true},
		"audio":           {modality.ContentPart{Type: "input_audio", InputAudio: &modality.InputAudioPart{}}, false},
		"audio file":      {file("file", "audio/wav"), false},
		"video file":      {file("file", "video/mp4"), false},
		"other file":      {file("file", "application/octet-stream"), false},
		"unknown file":    {file("file", ""), false},
		"missing file":    {modality.ContentPart{Type: "file"}, false},
	} {
		request := &modality.ChatRequest{Messages: []modality.ChatMessage{
			{Role: "user", Content: modality.NewTextContent("before")},
			{Role: "user", Content: modality.NewPartContent(modality.ContentPart{Type: "text", Text: "a"}, test.part)},
		}}
		if got := countsCover(request); got != test.want {
			t.Errorf("%s: countsCover() = %t", name, got)
		}
		request.Tools = []modality.ToolDefinition{{Type: "function"}, {Hosted: &modality.HostedToolSpec{Name: "web_search"}}}
		if countsCover(request) {
			t.Errorf("%s: the calls of a hosted tool have no count", name)
		}
	}
}

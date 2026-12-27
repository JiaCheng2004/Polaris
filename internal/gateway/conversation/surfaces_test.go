package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

var testModel = provider.Model{ID: "acme/large", Provider: "acme"}

// said is what a model answers, however it is delivered.
type said struct {
	text, refusal string
	calls         []modality.ToolCall
	reason        string // may be empty, because some providers give none
	citations     []modality.Citation
	usage         *modality.Usage
}

func call(id, name, arguments string) modality.ToolCall {
	return modality.ToolCall{ID: id, Type: "function", Function: modality.ToolCallFunction{Name: name, Arguments: arguments}}
}

// thoughtful returns a call to which its provider has attached state.
func thoughtful(call modality.ToolCall) modality.ToolCall {
	call.ExtraContent = json.RawMessage(`{"google":{"thought_signature":"c2ln"}}`)
	return call
}

// whole returns the answer in one piece.
func (s said) whole() *modality.ChatResponse {
	response := &modality.ChatResponse{Created: 1, Choices: []modality.ChatChoice{{
		Message:      modality.ChatMessage{Content: modality.NewTextContent(s.text), Refusal: s.refusal, ToolCalls: slices.Clone(s.calls)},
		FinishReason: s.reason,
		Citations:    s.citations,
	}}}
	if s.usage != nil {
		response.Usage = *s.usage
	}
	return response
}

// pieces returns the answer cut up at random. The calls of an answer grow side by
// side, as those of a model do.
func (s said) pieces(random *rand.Rand) []modality.ChatChunk {
	var chunks []modality.ChatChunk
	add := func(delta modality.ChatDelta) {
		chunks = append(chunks, modality.ChatChunk{Created: 1, Choices: []modality.ChatChunkChoice{{Delta: delta}}})
	}
	if random.IntN(2) == 0 {
		add(modality.ChatDelta{Role: "assistant"})
	}
	for _, piece := range cut(random, s.text) {
		add(modality.ChatDelta{Content: piece})
	}
	for _, piece := range cut(random, s.refusal) {
		add(modality.ChatDelta{Refusal: piece})
	}
	var waiting [][]string
	for len(waiting) < len(s.calls) || slices.ContainsFunc(waiting, func(pieces []string) bool { return len(pieces) > 0 }) {
		i := random.IntN(len(waiting) + 1)
		if i == len(waiting) {
			if i == len(s.calls) {
				continue
			}
			first := modality.ToolCallDelta{
				Index: i, ID: s.calls[i].ID, Type: "function", ExtraContent: s.calls[i].ExtraContent,
				Function: modality.ToolCallFunctionDelta{Name: s.calls[i].Function.Name},
			}
			waiting = append(waiting, cut(random, s.calls[i].Function.Arguments))
			add(modality.ChatDelta{ToolCalls: []modality.ToolCallDelta{first}})
			continue
		}
		if len(waiting[i]) > 0 {
			add(modality.ChatDelta{ToolCalls: []modality.ToolCallDelta{{Index: i, Function: modality.ToolCallFunctionDelta{Arguments: waiting[i][0]}}}})
			waiting[i] = waiting[i][1:]
		}
	}
	if s.reason != "" {
		if len(chunks) == 0 || random.IntN(2) == 0 {
			add(modality.ChatDelta{})
		}
		last := &chunks[len(chunks)-1].Choices[0]
		last.FinishReason, last.Citations = &s.reason, s.citations
	}
	if s.usage != nil {
		if len(chunks) > 0 && random.IntN(2) == 0 {
			chunks[len(chunks)-1].Usage = s.usage
		} else {
			chunks = append(chunks, modality.ChatChunk{Created: 1, Usage: s.usage})
		}
	}
	return chunks
}

func cut(random *rand.Rand, text string) []string {
	runes := []rune(text)
	var pieces []string
	for len(runes) > 0 {
		n := 1 + random.IntN(len(runes))
		pieces = append(pieces, string(runes[:n]))
		runes = runes[n:]
	}
	return pieces
}

func testAnswer() *answer {
	return &answer{model: testModel, id: "req"}
}

// unary renders a complete answer.
func unary(t *testing.T, format surface, response *modality.ChatResponse) map[string]any {
	t.Helper()
	normal := normalizer{provider: testModel.Provider, model: testModel.ID, id: "chatcmpl-req"}
	if err := normal.response(response); err != nil {
		t.Fatal(err)
	}
	a := testAnswer()
	a.response, a.usage = response, response.Usage
	document, err := format.render(a)
	if err != nil {
		t.Fatal(err)
	}
	return decoded(t, document)
}

// streamed relays chunks and returns the events that the caller gets.
func streamed(t *testing.T, format surface, chunks []modality.ChatChunk) ([]wireEvent, error) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	out := openSink(c)
	normal := normalizer{provider: testModel.Provider, model: testModel.ID, id: "chatcmpl-req"}
	a := testAnswer()
	events := make(chan modality.ChatChunk, len(chunks))
	for _, chunk := range chunks {
		chunk.Choices = slices.Clone(chunk.Choices)
		for i := range chunk.Choices {
			chunk.Choices[i].Delta.ToolCalls = slices.Clone(chunk.Choices[i].Delta.ToolCalls)
		}
		events <- chunk
	}
	close(events)
	a.chunks = &source[modality.ChatChunk]{provider: testModel.Provider, events: events, inspect: normal.chunk, last: normal.end}
	if err := a.chunks.open(context.Background()); err != nil {
		return nil, err
	}
	writer := format.stream(a, out)
	err := a.relayChunks(context.Background(), nil, writer, out)
	if err != nil {
		if failure := writer.fail(apierror.From(err)); failure != nil {
			t.Fatal(failure)
		}
	}
	return parseEvents(t, recorder.Body.String()), err
}

type wireEvent struct {
	name string
	raw  string
	data map[string]any
}

func parseEvents(t *testing.T, body string) []wireEvent {
	t.Helper()
	var events []wireEvent
	for frame := range strings.SplitSeq(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		var event wireEvent
		for line := range strings.SplitSeq(frame, "\n") {
			field, content, _ := strings.Cut(line, ": ")
			switch field {
			case "event":
				event.name = content
			case "data":
				event.raw += content
			case "":
			default:
				t.Fatalf("unexpected line %q", line)
			}
		}
		if event.raw == "" {
			continue // a heartbeat
		}
		if event.raw != "[DONE]" {
			if err := json.Unmarshal([]byte(event.raw), &event.data); err != nil {
				t.Fatalf("event %q: %v", event.raw, err)
			}
		}
		events = append(events, event)
	}
	return events
}

func decoded(t *testing.T, document any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func pretty(value any) string {
	text, _ := json.MarshalIndent(value, "", "  ")
	return string(text)
}

// foldChat adds up the chunks of a chat completion.
func foldChat(t *testing.T, events []wireEvent) map[string]any {
	t.Helper()
	if last := events[len(events)-1]; last.raw != "[DONE]" {
		t.Errorf("the last event is %q", last.raw)
	}
	response := &modality.ChatResponse{Object: "chat.completion", Choices: []modality.ChatChoice{{Message: modality.ChatMessage{Role: "assistant"}}}}
	choice := &response.Choices[0]
	content, usage := "", any(decoded(t, newChatUsage(modality.Usage{}.Normalized()))) // no chunk has it if the provider gave none
	for _, event := range events[:len(events)-1] {
		if event.name != "" {
			t.Errorf("a chat chunk is named %q", event.name)
		}
		if choices, ok := event.data["choices"].([]any); !ok {
			t.Errorf("choices is not a list in %s", event.raw)
		} else if len(choices) == 0 && event.data["usage"] == nil {
			t.Errorf("an empty chunk: %s", event.raw)
		}
		var chunk modality.ChatChunk
		if err := json.Unmarshal([]byte(event.raw), &chunk); err != nil {
			t.Fatal(err)
		}
		response.ID, response.Created, response.Model = chunk.ID, chunk.Created, chunk.Model
		if chunk.Object != "chat.completion.chunk" {
			t.Errorf("object = %q", chunk.Object)
		}
		if event.data["usage"] != nil {
			usage = event.data["usage"]
		}
		for _, piece := range chunk.Choices {
			content += piece.Delta.Content
			choice.Message.Refusal += piece.Delta.Refusal
			for _, fragment := range piece.Delta.ToolCalls {
				if fragment.Index == len(choice.Message.ToolCalls) {
					first := call(fragment.ID, fragment.Function.Name, "")
					first.ExtraContent = fragment.ExtraContent
					choice.Message.ToolCalls = append(choice.Message.ToolCalls, first)
				} else if fragment.ID != "" || fragment.Function.Name != "" || fragment.ExtraContent != nil {
					t.Errorf("a later fragment repeats what the first one has said: %s", event.raw)
				}
				choice.Message.ToolCalls[fragment.Index].Function.Arguments += fragment.Function.Arguments
			}
			if piece.FinishReason != nil {
				if choice.FinishReason != "" {
					t.Error("two finish reasons")
				}
				if delta := piece.Delta; delta.Content != "" || delta.Refusal != "" || delta.ToolCalls != nil {
					t.Errorf("the end of the choice does not stand alone: %s", event.raw)
				}
				choice.FinishReason, choice.Citations = *piece.FinishReason, piece.Citations
			}
		}
	}
	if content != "" || choice.Message.Refusal == "" && len(choice.Message.ToolCalls) == 0 {
		choice.Message.Content = modality.NewTextContent(content)
	}
	folded := decoded(t, response)
	folded["usage"] = usage
	return folded
}

// foldMessages adds up the events of a message and checks that its blocks come one
// after the other.
func foldMessages(t *testing.T, events []wireEvent) map[string]any {
	t.Helper()
	var message map[string]any
	blocks, open := []any{}, -1
	var block map[string]any
	input := ""
	for position, event := range events {
		if event.name != event.data["type"] {
			t.Errorf("event %q has the type %v", event.name, event.data["type"])
		}
		switch event.name {
		case "message_start":
			if position != 0 {
				t.Errorf("message_start at position %d", position)
			}
			message = event.data["message"].(map[string]any)
			if content := message["content"].([]any); len(content) != 0 || message["stop_reason"] != nil {
				t.Errorf("the message starts as %s", event.raw)
			}
		case "content_block_start":
			if index := event.data["index"]; open != -1 || index != float64(len(blocks)) {
				t.Errorf("block %v starts while %d is open and %d are complete", index, open, len(blocks))
			}
			open, input = len(blocks), ""
			block = event.data["content_block"].(map[string]any)
		case "content_block_delta":
			if event.data["index"] != float64(open) {
				t.Errorf("a delta for block %v while %d is open", event.data["index"], open)
			}
			delta := event.data["delta"].(map[string]any)
			switch delta["type"] {
			case "text_delta":
				block["text"] = block["text"].(string) + delta["text"].(string)
			case "input_json_delta":
				input += delta["partial_json"].(string)
			default:
				t.Errorf("delta %s", event.raw)
			}
		case "content_block_stop":
			if event.data["index"] != float64(open) {
				t.Errorf("block %v stops while %d is open", event.data["index"], open)
			}
			if block["type"] == "tool_use" {
				var arguments any
				_ = json.Unmarshal(chattools.ArgumentsObject(input), &arguments)
				block["input"] = arguments
			}
			blocks, open = append(blocks, block), -1
		case "message_delta":
			delta := event.data["delta"].(map[string]any)
			message["stop_reason"], message["stop_sequence"] = delta["stop_reason"], delta["stop_sequence"]
			message["usage"] = event.data["usage"]
		case "message_stop":
			if position != len(events)-1 || open != -1 {
				t.Errorf("message_stop at position %d of %d while block %d is open", position, len(events), open)
			}
		default:
			t.Errorf("unexpected event %s", event.raw)
		}
	}
	message["content"] = blocks
	return message
}

// foldResponses adds up the events of a response, checks that they agree with the
// final one, and returns that.
func foldResponses(t *testing.T, events []wireEvent) map[string]any {
	t.Helper()
	items := []map[string]any{}
	item := func(event wireEvent) map[string]any {
		index, ok := event.data["output_index"].(float64)
		if !ok || int(index) >= len(items) {
			t.Fatalf("no such item: %s", event.raw)
		}
		if id := event.data["item_id"]; id != nil && id != items[int(index)]["id"] {
			t.Errorf("item %v has the ID %v in %s", index, items[int(index)]["id"], event.raw)
		}
		return items[int(index)]
	}
	content := func(event wireEvent) map[string]any {
		if event.data["content_index"] != 0.0 {
			t.Fatalf("content index: %s", event.raw)
		}
		return item(event)["content"].([]any)[0].(map[string]any)
	}
	for position, event := range events {
		if event.name != event.data["type"] || event.data["sequence_number"] != float64(position) {
			t.Errorf("event %d is named %q: %s", position, event.name, event.raw)
		}
		switch event.name {
		case "response.created", "response.in_progress":
			response := event.data["response"].(map[string]any)
			if position > 1 || response["status"] != "in_progress" || len(response["output"].([]any)) != 0 {
				t.Errorf("event %d: %s", position, event.raw)
			}
		case "response.output_item.added":
			if event.data["output_index"] != float64(len(items)) {
				t.Errorf("item %v is added when there are %d", event.data["output_index"], len(items))
			}
			added := event.data["item"].(map[string]any)
			if added["status"] != "in_progress" {
				t.Errorf("a new item is %v", added["status"])
			}
			items = append(items, added)
		case "response.content_part.added":
			added := item(event)
			added["content"] = append(added["content"].([]any), event.data["part"])
		case "response.output_text.delta":
			part := content(event)
			part["text"] = part["text"].(string) + event.data["delta"].(string)
		case "response.refusal.delta":
			part := content(event)
			part["refusal"] = part["refusal"].(string) + event.data["delta"].(string)
		case "response.function_call_arguments.delta":
			grown := item(event)
			grown["arguments"] = grown["arguments"].(string) + event.data["delta"].(string)
		case "response.output_text.done":
			if content(event)["text"] != event.data["text"] {
				t.Errorf("text %q ends as %s", content(event)["text"], event.raw)
			}
		case "response.refusal.done":
			if content(event)["refusal"] != event.data["refusal"] {
				t.Errorf("refusal %q ends as %s", content(event)["refusal"], event.raw)
			}
		case "response.function_call_arguments.done":
			if grown := item(event); grown["arguments"] != event.data["arguments"] || grown["name"] != event.data["name"] {
				t.Errorf("call %v ends as %s", grown, event.raw)
			}
		case "response.content_part.done":
			part := content(event)
			part["annotations"] = event.data["part"].(map[string]any)["annotations"]
			if part["annotations"] == nil {
				delete(part, "annotations")
			}
			if !reflect.DeepEqual(any(part), event.data["part"]) {
				t.Errorf("part %v ends as %s", part, event.raw)
			}
		case "response.output_item.done":
			done := event.data["item"].(map[string]any)
			grown := item(event)
			grown["status"] = done["status"]
			if done["status"] == "in_progress" || !reflect.DeepEqual(grown, done) {
				t.Errorf("item %v ends as %s", grown, event.raw)
			}
		case "response.completed", "response.incomplete":
			response := event.data["response"].(map[string]any)
			if position != len(events)-1 || "response."+response["status"].(string) != event.name {
				t.Errorf("event %d of %d is %s", position, len(events), event.raw)
			}
			// The sources of a text are known only when the answer has ended.
			final := decoded(t, response)
			for i, last := range final["output"].([]any) {
				if parts, ok := last.(map[string]any)["content"].([]any); ok && i < len(items) {
					part := parts[0].(map[string]any)
					if part["annotations"] != nil {
						part["annotations"] = items[i]["content"].([]any)[0].(map[string]any)["annotations"]
					}
				}
			}
			if !reflect.DeepEqual(final["output"], decodedList(t, items)) {
				t.Errorf("the items\n%s\nend as\n%s", pretty(items), pretty(final["output"]))
			}
			delete(response, "created_at")
			return response
		default:
			t.Errorf("unexpected event %s", event.raw)
		}
	}
	t.Fatal("the response does not end")
	return nil
}

func decodedList(t *testing.T, list any) any {
	t.Helper()
	return decoded(t, map[string]any{"list": list})["list"]
}

func foldInteraction(t *testing.T, events []wireEvent) map[string]any {
	t.Helper()
	reducer := protocolv1.NewReducer()
	for _, event := range events {
		var canonical protocolv1.Event
		if err := json.Unmarshal([]byte(event.raw), &canonical); err != nil {
			t.Fatal(err)
		}
		if event.name != string(canonical.Type) {
			t.Errorf("event %q has the type %q", event.name, canonical.Type)
		}
		if err := reducer.Apply(canonical); err != nil {
			t.Fatalf("%v in %s", err, event.raw)
		}
	}
	if n := len(events); n < 2 || events[n-2].name != string(protocolv1.EventUsageFinal) {
		t.Errorf("the usage does not stand right before the last event: %+v", events[max(0, n-3):])
	}
	response, err := reducer.Result()
	if err != nil {
		t.Fatal(err)
	}
	return decoded(t, response)
}

// formats lists the surfaces with a function that adds up their streams, and the
// members of a document that only one of the two deliveries has.
var formats = []struct {
	surface surface
	fold    func(*testing.T, []wireEvent) map[string]any
	differs []string
}{
	{chatSurface{}, foldChat, nil},
	{messagesSurface{}, foldMessages, nil},
	{responsesSurface{settingsOf(&modality.ChatRequest{}, "Be brief.")}, foldResponses, []string{"created_at"}},
	{interactionsSurface{model: "assistant"}, foldInteraction, []string{"created_at", "provider_request_id"}},
}

// checkDelivery compares the document for a complete answer with what the events of
// the same answer add up to.
func checkDelivery(t *testing.T, answer said, random *rand.Rand) {
	t.Helper()
	chunks := answer.pieces(random)
	for _, format := range formats {
		want := unary(t, format.surface, answer.whole())
		events, err := streamed(t, format.surface, chunks)
		if err != nil {
			t.Fatalf("%s: %v", format.surface.name(), err)
		}
		got := format.fold(t, events)
		for _, name := range format.differs {
			delete(want, name)
			delete(got, name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %+v\nstreamed as %s\nadds up to %s\nwant %s", format.surface.name(), answer, pretty(chunks), pretty(got), pretty(want))
		}
	}
}

func TestStreamsAddUpToTheUnaryAnswer(t *testing.T) {
	usage := modality.Usage{
		PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedInputTokens: 40, CacheWrite5mTokens: 10, CacheWrite1hTokens: 5,
		ReasoningTokens: 8, Source: modality.TokenCountSourceProviderReported,
	}
	source := modality.Citation{Kind: "url_citation", URL: "https://example.com/a", Title: "A", CitedText: "quoted"}
	page := modality.Citation{Kind: "page_location", SourceID: "file-1", Title: "B", Locator: &modality.CitationLocator{StartChar: 3, EndChar: 9}}
	unknown := modality.Citation{Kind: "search_result", Title: "neither address nor ID"}
	answers := map[string]said{
		"text":                       {text: "Grüße, 世界! 👋", reason: "stop", usage: &usage},
		"text without a reason":      {text: "Hi", usage: &usage},
		"text without usage":         {text: "Hi", reason: "stop"},
		"refusal":                    {refusal: "I cannot help with that.", reason: "stop", usage: &usage},
		"text and refusal":           {text: "Hm.", refusal: "No.", reason: "content_filter", usage: &usage},
		"nothing":                    {reason: "stop", usage: &usage},
		"nothing but thoughts":       {reason: "length", usage: &usage},
		"filtered":                   {reason: "content_filter"},
		"paused":                     {text: "Let me", reason: "pause_turn", usage: &usage},
		"text up to the limit":       {text: "Once upon a", reason: "length", usage: &usage},
		"call":                       {calls: []modality.ToolCall{call("a", "look", `{"q":"x"}`)}, reason: "tool_calls", usage: &usage},
		"call without arguments":     {calls: []modality.ToolCall{call("a", "now", "")}, reason: "tool_calls", usage: &usage},
		"call with an ordinary stop": {calls: []modality.ToolCall{call("a", "now", "{}")}, reason: "stop", usage: &usage},
		"call without a reason":      {calls: []modality.ToolCall{call("a", "now", "{}")}},
		"text and parallel calls": {text: "Looking.", calls: []modality.ToolCall{
			thoughtful(call("a", "look", `{"city":"SF","depth":[1,2,{"a":null}]}`)), call("b", "look", `{"city":"LA"}`), call("c", "now", ""),
		}, reason: "tool_calls", usage: &usage},
		"call cut off":               {text: "Looking.", calls: []modality.ToolCall{call("a", "look", `{"q":1}`), call("b", "look", `{"q":"x`)}, reason: "length", usage: &usage},
		"call cut off before it had": {calls: []modality.ToolCall{call("a", "look", "")}, reason: "length", usage: &usage},
		"citations":                  {text: "Known.", reason: "stop", citations: []modality.Citation{source, page, unknown}, usage: &usage},
		"citations before a call":    {text: "Known.", calls: []modality.ToolCall{call("a", "now", "{}")}, reason: "tool_calls", citations: []modality.Citation{source}, usage: &usage},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			for seed := range uint64(25) {
				checkDelivery(t, answer, rand.New(rand.NewPCG(seed, 1)))
				if t.Failed() {
					t.Fatalf("seed %d", seed)
				}
			}
		})
	}
}

func TestRandomAnswersAddUp(t *testing.T) {
	words := []string{"a", " ", "\n", "\n\n", "data: x", `"`, "\\", "é", "世界", "👋", "<b>", "{", "}", "[DONE]"}
	for seed := range uint64(500) {
		random := rand.New(rand.NewPCG(seed, 2))
		text := func() string {
			var text strings.Builder
			for range random.IntN(6) {
				text.WriteString(words[random.IntN(len(words))])
			}
			return text.String()
		}
		answer := said{text: text(), refusal: text(), reason: []string{"", "stop", "length", "content_filter", "tool_calls"}[random.IntN(5)]}
		for i := range random.IntN(4) {
			arguments, _ := json.Marshal(map[string]string{text(): text()})
			answer.calls = append(answer.calls, call(fmt.Sprintf("call_%d", i), "f", string(arguments)))
		}
		if cutOff(answer.reason) && len(answer.calls) > 0 {
			last := &answer.calls[len(answer.calls)-1].Function
			last.Arguments = last.Arguments[:random.IntN(2)]
		}
		if random.IntN(3) > 0 {
			answer.usage = &modality.Usage{PromptTokens: random.IntN(50), CompletionTokens: random.IntN(50)}
		}
		checkDelivery(t, answer, random)
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

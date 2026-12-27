package conversation

import (
	"errors"
	"reflect"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func delta(content modality.ChatDelta) modality.ChatChunk {
	return modality.ChatChunk{Choices: []modality.ChatChunkChoice{{Delta: content}}}
}

func says(text string) modality.ChatChunk { return delta(modality.ChatDelta{Content: text}) }

func calls(fragments ...modality.ToolCallDelta) modality.ChatChunk {
	return delta(modality.ChatDelta{ToolCalls: fragments})
}

func fragment(index int, id, name, arguments string) modality.ToolCallDelta {
	return modality.ToolCallDelta{Index: index, ID: id, Function: modality.ToolCallFunctionDelta{Name: name, Arguments: arguments}}
}

func ends(reason string) modality.ChatChunk {
	return modality.ChatChunk{Choices: []modality.ChatChunkChoice{{FinishReason: &reason}}}
}

func assertError(t *testing.T, err error, status int, code, param string) apierror.APIError {
	t.Helper()
	var refused *apierror.APIError
	if !errors.As(err, &refused) {
		t.Fatalf("error = %T %v, want %s", err, err, code)
	}
	if refused.Status != status || refused.Code != code || refused.Param != param {
		t.Fatalf("error = %d %s (param %q): %s, want %d %s (param %q)", refused.Status, refused.Code, refused.Param, refused.Message, status, code, param)
	}
	return *refused
}

func TestNormalizerRefusesBrokenStreams(t *testing.T) {
	refusal := errors.New("overloaded")
	for name, test := range map[string]struct {
		chunks []modality.ChatChunk
		code   string
	}{
		"empty chunk":                      {[]modality.ChatChunk{{}}, "provider_stream_error"},
		"negative choice":                  {[]modality.ChatChunk{{Choices: []modality.ChatChunkChoice{{Index: -1}}}}, "provider_contract_invalid"},
		"text after the end":               {[]modality.ChatChunk{ends("stop"), says("more")}, "provider_contract_invalid"},
		"call after the end":               {[]modality.ChatChunk{ends("stop"), calls(fragment(0, "a", "f", ""))}, "provider_contract_invalid"},
		"second call without a first":      {[]modality.ChatChunk{calls(fragment(1, "a", "f", ""))}, "provider_contract_invalid"},
		"negative call":                    {[]modality.ChatChunk{calls(fragment(-1, "a", "f", ""))}, "provider_contract_invalid"},
		"call without an ID":               {[]modality.ChatChunk{calls(fragment(0, "", "f", ""))}, "provider_contract_invalid"},
		"call without a name":              {[]modality.ChatChunk{calls(fragment(0, "a", "", ""))}, "provider_contract_invalid"},
		"call that changes its ID":         {[]modality.ChatChunk{calls(fragment(0, "a", "f", "")), calls(fragment(0, "b", "", ""))}, "provider_contract_invalid"},
		"call that changes its name":       {[]modality.ChatChunk{calls(fragment(0, "a", "f", "")), calls(fragment(0, "a", "g", ""))}, "provider_contract_invalid"},
		"stream that has only told a cost": {[]modality.ChatChunk{{Usage: &modality.Usage{PromptTokens: 1}}}, "provider_incomplete_stream"},
	} {
		t.Run(name, func(t *testing.T) {
			normal := normalizer{provider: "acme", model: "acme/large"}
			for i, chunk := range test.chunks {
				if _, err := normal.chunk(&chunk); err != nil {
					if i != len(test.chunks)-1 {
						t.Fatalf("chunk %d: %v", i, err)
					}
					assertError(t, err, 502, test.code, "")
					return
				}
			}
			_, err := normal.end()
			assertError(t, err, 502, test.code, "")
		})
	}

	normal := normalizer{provider: "acme"}
	if _, err := normal.chunk(&modality.ChatChunk{Err: refusal}); !errors.Is(err, refusal) {
		t.Errorf("error = %v, want that of the provider", err)
	}
}

func TestNormalizerGivesChunksOneForm(t *testing.T) {
	normal := normalizer{provider: "acme", model: "acme/large", id: "chatcmpl-req"}
	pass := func(chunk modality.ChatChunk, want weight) modality.ChatChunk {
		t.Helper()
		got, err := normal.chunk(&chunk)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("weight = %d, want %d", got, want)
		}
		if chunk.ID != "one" || chunk.Object != "chat.completion.chunk" || chunk.Created != 7 || chunk.Model != "acme/large" {
			t.Errorf("chunk = %+v", chunk)
		}
		if chunk.Choices == nil {
			t.Error("choices would be written as null")
		}
		return chunk
	}
	first := says("")
	first.ID, first.Created, first.Model, first.Object = "one", 7, "large-2026", "chunk"
	for number, want := range []string{"assistant", ""} {
		if role := pass(first, weightStartup).Choices[0].Delta.Role; role != want {
			t.Errorf("chunk %d has the role %q, want %q", number, role, want)
		}
		first = delta(modality.ChatDelta{Role: "assistant"}) // some providers repeat it
	}

	opening := fragment(0, "a", "f", " ")
	opening.ExtraContent = []byte(`{"signature":1}`)
	chunk := calls(opening, fragment(1, "b", "g", ""))
	chunk.ID, chunk.Created = "two", 9 // some providers give every chunk another ID
	got := pass(chunk, weightOutput)
	if call := got.Choices[0].Delta.ToolCalls[0]; call.Type != "function" || string(call.ExtraContent) != `{"signature":1}` {
		t.Errorf("first fragment = %+v", call)
	}

	repeated := fragment(0, "a", "f", "")
	repeated.Type, repeated.ExtraContent = "function", []byte(`{"signature":1}`)
	got = pass(calls(repeated), weightOutput)
	if call := got.Choices[0].Delta.ToolCalls[0]; !reflect.DeepEqual(call, modality.ToolCallDelta{}) {
		t.Errorf("a later fragment repeats what is known: %+v", call)
	}

	empty := ""
	unfinished := modality.ChatChunk{Choices: []modality.ChatChunkChoice{{FinishReason: &empty}}}
	if got := pass(unfinished, weightStartup); got.Choices[0].FinishReason != nil {
		t.Error("an empty finish reason ended the choice")
	}

	got = pass(ends("tool_calls"), weightOutput)
	want := []modality.ToolCallDelta{fragment(0, "", "", "{}"), fragment(1, "", "", "{}")}
	if completed := got.Choices[0].Delta.ToolCalls; !reflect.DeepEqual(completed, want) {
		t.Errorf("calls without arguments end as %+v, want %+v", completed, want)
	}

	again := ends("tool_calls")
	again.Usage = &modality.Usage{PromptTokens: 2, CompletionTokens: 3}
	got = pass(again, weightStartup)
	if len(got.Choices) != 0 || got.Usage.TotalTokens != 5 || got.Usage.Source != modality.TokenCountSourceProviderReported {
		t.Errorf("chunk with the usage = %+v", got)
	}
	again.Usage = nil
	pass(again, weightNone)

	if last, err := normal.end(); last != nil || err != nil {
		t.Errorf("end() = %+v, %v after all choices have ended", last, err)
	}
}

func TestNormalizerEndsWhatTheProviderLeftOpen(t *testing.T) {
	second := says("b")
	second.Choices[0].Index = 1
	normal := normalizer{provider: "acme", model: "acme/large", id: "chatcmpl-req"}
	for _, chunk := range []modality.ChatChunk{says("a"), second, calls(fragment(0, "a", "f", ""))} {
		if _, err := normal.chunk(&chunk); err != nil {
			t.Fatal(err)
		}
	}
	last, err := normal.end()
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Choices) != 2 || last.ID != "chatcmpl-req" || last.Model != "acme/large" {
		t.Fatalf("last chunk = %+v", last)
	}
	if first := last.Choices[0]; *first.FinishReason != "tool_calls" || first.Delta.ToolCalls[0].Function.Arguments != "{}" {
		t.Errorf("choice 0 = %+v", first)
	}
	if other := last.Choices[1]; other.Index != 1 || *other.FinishReason != "stop" || len(other.Delta.ToolCalls) != 0 {
		t.Errorf("choice 1 = %+v", other)
	}
}

func TestNormalizerResponse(t *testing.T) {
	normal := normalizer{provider: "acme", model: "acme/large", id: "chatcmpl-req"}
	for name, broken := range map[string]*modality.ChatResponse{
		"nothing":            nil,
		"no choice":          {},
		"call without an ID": said{calls: []modality.ToolCall{call("", "f", "{}")}}.whole(),
		"call without name":  said{calls: []modality.ToolCall{call("a", "", "{}")}}.whole(),
	} {
		t.Run(name, func(t *testing.T) {
			assertError(t, normal.response(broken), 502, "provider_invalid_response", "")
		})
	}

	response := said{calls: []modality.ToolCall{{ID: "a", Function: modality.ToolCallFunction{Name: "f", Arguments: " "}}}}.whole()
	response.Created, response.Model = 0, "large-2026"
	if err := normal.response(response); err != nil {
		t.Fatal(err)
	}
	choice := response.Choices[0]
	if response.ID != "chatcmpl-req" || response.Object != "chat.completion" || response.Created == 0 || response.Model != "acme/large" ||
		response.Usage.Source != modality.TokenCountSourceUnavailable || choice.Message.Role != "assistant" || choice.FinishReason != "tool_calls" ||
		choice.Message.ToolCalls[0].Type != "function" || choice.Message.ToolCalls[0].Function.Arguments != "{}" {
		t.Errorf("response = %s", pretty(response))
	}

	cutShort := said{calls: []modality.ToolCall{call("a", "f", "")}, reason: "length"}.whole()
	if err := normal.response(cutShort); err != nil || cutShort.Choices[0].Message.ToolCalls[0].Function.Arguments != "" {
		t.Errorf("a call that was cut off looks complete: %s (%v)", pretty(cutShort), err)
	}
}

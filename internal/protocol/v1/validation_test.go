package v1

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

// decodeStrict reads a value like the gateway reads requests.
func decodeStrict(data []byte, dst interface{ Validate() error }) error {
	if err := jsonstrict.Unmarshal(data, dst); err != nil {
		return err
	}
	return dst.Validate()
}

func TestDecodeStrict(t *testing.T) {
	t.Parallel()

	data, err := json.Marshal(validRequest())
	if err != nil {
		t.Fatal(err)
	}
	var decoded InteractionRequest
	if err := decodeStrict(data, &decoded); err != nil {
		t.Fatalf("a valid request: %v", err)
	}
	unknown := strings.Replace(string(data), `"model":`, `"unknown":true,"model":`, 1)
	if err := decodeStrict([]byte(unknown), &decoded); err == nil || !strings.Contains(err.Error(), `"unknown" is not supported`) {
		t.Fatalf("an unknown member: %v", err)
	}
}

// Nobody reads a million problems, and nobody should pay for finding them.
func TestValidationEndsAfterManyIssues(t *testing.T) {
	t.Parallel()

	content := ContentPart{Type: "unknown"}
	for name, edit := range map[string]func(*InteractionRequest){
		"items":        func(request *InteractionRequest) { request.Input = make([]Item, 10_000) },
		"instructions": func(request *InteractionRequest) { request.Instructions = make([]ContentPart, 10_000) },
		"tools":        func(request *InteractionRequest) { request.Tools = make([]Tool, 10_000) },
		"parts": func(request *InteractionRequest) {
			request.Input[0].Message.Content = slices.Repeat([]ContentPart{content}, 10_000)
		},
		"results": func(request *InteractionRequest) {
			request.Input[0] = Item{ID: "a", Type: ItemTypeFunctionResult, FunctionResult: &FunctionResult{CallID: "a", Content: slices.Repeat([]ContentPart{content}, 10_000)}}
		},
		"modalities": func(request *InteractionRequest) { request.Output.Modalities = make([]OutputModality, 10_000) },
		"stop":       func(request *InteractionRequest) { request.Generation.Stop = make([]string, 10_000) },
		"metadata": func(request *InteractionRequest) {
			request.Metadata = map[string]string{}
			for index := range 10_000 {
				request.Metadata[fmt.Sprintf("Bad %d", index)] = ""
			}
		},
	} {
		request := validRequest()
		edit(&request)
		invalidity := new(ValidationError)
		if err := request.Validate(); !errors.As(err, &invalidity) || len(invalidity.Issues) != MaxIssues {
			t.Errorf("%s: %d issues", name, len(invalidity.Issues))
		}
	}
}

func validRequest() InteractionRequest {
	text := "hello"
	return InteractionRequest{
		ProtocolVersion: Version,
		Model:           "openai/gpt-test",
		Input: []Item{{
			ID: "input_1", Type: ItemTypeMessage, Status: ItemStatusCompleted,
			Message: &Message{Role: RoleUser, Content: []ContentPart{{Type: ContentTypeInputText, Text: &text}}},
		}},
		Tools: []Tool{{
			Type:     ToolTypeFunction,
			Function: &FunctionTool{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`), Strict: true},
		}},
		ToolChoice: &ToolChoice{Mode: ToolChoiceNamed, Type: ToolTypeFunction, Name: "lookup"},
		Output:     OutputSpec{Modalities: []OutputModality{OutputModalityText}, Text: &TextOutputSpec{Format: TextFormatText}},
		Reasoning:  &ReasoningOptions{Mode: ReasoningModeEnabled, Effort: ReasoningEffortHigh, Summary: ReasoningSummaryConcise},
		Execution:  ExecutionPolicy{AllowEmulation: true, Loss: LossPolicy{Mode: LossPolicyError}},
		Metadata:   map[string]string{"request": "test"},
	}
}

func hasValidationCode(err error, code string) bool {
	if err == nil {
		return false
	}
	var validation *ValidationError
	if !errors.As(err, &validation) {
		return false
	}
	for _, issue := range validation.Issues {
		if issue.Code == code {
			return true
		}
	}
	return false
}

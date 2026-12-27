package openai

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

// responsesInput is the part of a Responses request that contributes input tokens.
type responsesInput struct {
	Model      string           `json:"model"`
	Input      []map[string]any `json:"input"`
	Tools      []map[string]any `json:"tools,omitempty"`
	ToolChoice any              `json:"tool_choice,omitempty"`
	Text       map[string]any   `json:"text,omitempty"`
}

// responsesRequest is a chat request in the terms of the Responses API.
type responsesRequest struct {
	responsesInput
	Reasoning       *responsesReasoning `json:"reasoning,omitempty"`
	Temperature     *float64            `json:"temperature,omitempty"`
	TopP            *float64            `json:"top_p,omitempty"`
	MaxOutputTokens int                 `json:"max_output_tokens,omitempty"`
	User            string              `json:"user,omitempty"`
	Stream          bool                `json:"stream,omitempty"`
	// Store is always sent, because OpenAI keeps every response unless told otherwise.
	Store bool `json:"store"`
}

type responsesReasoning struct {
	Effort string `json:"effort"`
}

// needsResponses reports whether Chat Completions cannot serve req. OpenAI's models
// call functions there only without reasoning, which the newer ones never turn off,
// and it takes neither audio, nor files other than PDF, nor the highest effort.
func needsResponses(req *modality.ChatRequest, model string) bool {
	if strings.HasPrefix(model, "gpt-audio") {
		return false // the one family that is not in the Responses API
	}
	// A refusal comes later, on either way.
	effort, _ := efforts.Translate("OpenAI", model, modality.ReasoningEffort(req.Reasoning))
	if len(req.Tools) > 0 || effort == "max" {
		return true
	}
	return slices.ContainsFunc(req.Messages, func(message modality.ChatMessage) bool {
		return message.Role == "tool" || len(message.ToolCalls) > 0 || slices.ContainsFunc(message.Content.Parts, func(part modality.ContentPart) bool {
			return part.InputAudio != nil || part.Attachment() != nil && !isPDF(part.Attachment())
		})
	})
}

func isPDF(file *modality.FilePart) bool { return file.MimeType == "application/pdf" }

func newResponsesRequest(req *modality.ChatRequest, model string, stream bool) (*responsesRequest, error) {
	if len(req.Stop) > 0 {
		return nil, apierror.InvalidRequest("stop_not_supported", "stop", "OpenAI supports no stop sequences in requests with tools, audio, files other than PDF, or the reasoning effort max.")
	}
	input, chat, err := newResponsesInput(req, model)
	if err != nil {
		return nil, err
	}
	request := &responsesRequest{
		responsesInput:  *input,
		Temperature:     chat.Temperature,
		TopP:            chat.TopP,
		MaxOutputTokens: chat.MaxTokens,
		User:            chat.User,
		Stream:          stream,
	}
	effort, err := efforts.Translate("OpenAI", model, chat.ReasoningEffort)
	if effort != "" {
		request.Reasoning = &responsesReasoning{Effort: effort}
	}
	return request, err
}

// newResponsesInput also returns the chat request from which it was made.
func newResponsesInput(req *modality.ChatRequest, model string) (*responsesInput, *openaicompat.ChatRequest, error) {
	chat, err := openaicompat.NewChatRequest("OpenAI", req, model, false)
	if err != nil {
		return nil, nil, err
	}
	input := &responsesInput{Model: model, Text: textFormat(chat.ResponseFormat)}
	for index, message := range chat.Messages {
		// The shared translation leaves out the state of the calls.
		message.ToolCalls = req.Messages[index].ToolCalls
		items, err := inputItems(message)
		if err != nil {
			return nil, nil, err
		}
		input.Input = append(input.Input, items...)
	}
	for _, tool := range chat.Tools {
		input.Tools = append(input.Tools, map[string]any{
			"type":        "function",
			"name":        tool.Function.Name,
			"description": tool.Function.Description,
			"parameters":  tool.Function.Parameters,
			"strict":      tool.Function.Strict,
		})
	}
	input.ToolChoice, err = responsesToolChoice(chat.ToolChoice)
	return input, chat, err
}

// inputItems translates one chat message. The Responses API lists tool calls and
// their results as items of their own.
func inputItems(message openaicompat.Message) ([]map[string]any, error) {
	switch message.Role {
	case "assistant":
		for _, part := range message.Content.Parts {
			if part.Text == nil {
				return nil, unsupportedContent(part)
			}
		}
		return assistantItems(message), nil
	case "tool":
		output, err := inputContent(message.Content)
		return []map[string]any{{"type": "function_call_output", "call_id": chattools.PortableCallID(message.ToolCallID), "output": output}}, err
	}
	content, err := inputContent(message.Content)
	return []map[string]any{{"role": message.Role, "content": content}}, err
}

// assistantItems restores the order in which OpenAI had sent the items. A model
// loses its reasoning if the items in front of it have changed.
func assistantItems(message openaicompat.Message) []map[string]any {
	var items []map[string]any
	say := func(phase string) {
		if text := joinText(message.Content); text != "" {
			items = append(items, map[string]any{"role": "assistant", "content": text, "phase": phase})
		}
	}
	if len(message.ToolCalls) == 0 {
		say(phaseFinalAnswer)
	}
	for index, call := range message.ToolCalls {
		for _, thought := range thoughtsOf(call) {
			items = append(items, map[string]any{
				"type":              "reasoning",
				"id":                thought.ID,
				"encrypted_content": thought.EncryptedContent,
				"summary":           []any{},
			})
		}
		if index == 0 {
			say(phaseCommentary)
		}
		items = append(items, map[string]any{
			"type":      "function_call",
			"call_id":   chattools.PortableCallID(call.ID),
			"name":      call.Function.Name,
			"arguments": call.Function.Arguments,
		})
	}
	return items
}

// inputContent returns text as it is, and anything else as a list of parts.
func inputContent(content openaicompat.Content) (any, error) {
	if content.Text != nil {
		return *content.Text, nil
	}
	parts := make([]map[string]any, len(content.Parts))
	for index, part := range content.Parts {
		var err error
		if parts[index], err = inputPart(part); err != nil {
			return nil, err
		}
	}
	return parts, nil
}

func inputPart(part openaicompat.ContentPart) (map[string]any, error) {
	switch {
	case part.Text != nil:
		return map[string]any{"type": "input_text", "text": *part.Text}, nil
	case part.ImageURL != nil:
		return map[string]any{
			"type":      "input_image",
			"image_url": part.ImageURL.URL,
			"detail":    core.FirstNonEmpty(part.ImageURL.Detail, "auto"),
		}, nil
	case part.InputAudio != nil:
		return audioPart(part.InputAudio)
	case part.File != nil && part.File.FileID != "":
		return map[string]any{"type": "input_file", "file_id": part.File.FileID}, nil
	case part.File != nil:
		return map[string]any{"type": "input_file", "filename": part.File.Filename, "file_data": part.File.FileData}, nil
	}
	return nil, unsupportedContent(part)
}

func unsupportedContent(part openaicompat.ContentPart) error {
	return apierror.InvalidRequest("unsupported_content", "messages.content", "OpenAI does not accept "+part.Type+" content here.")
}

func audioPart(audio *modality.InputAudioPart) (map[string]any, error) {
	mediaType := map[string]string{
		"wav":  "audio/wav",
		"mp3":  "audio/mpeg",
		"m4a":  "audio/mp4",
		"mp4":  "audio/mp4",
		"webm": "audio/webm",
		"ogg":  "audio/ogg",
	}[strings.ToLower(audio.Format)]
	if mediaType == "" {
		return nil, apierror.InvalidRequest("unsupported_audio_format", "messages.content.input_audio.format", "OpenAI accepts audio as wav, mp3, m4a, mp4, webm, or ogg.")
	}
	return map[string]any{"type": "input_audio", "audio_url": "data:" + mediaType + ";base64," + audio.Data}, nil
}

func joinText(content openaicompat.Content) string {
	if content.Text != nil {
		return *content.Text
	}
	var parts []string
	for _, part := range content.Parts {
		if part.Text != nil {
			parts = append(parts, *part.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func responsesToolChoice(raw json.RawMessage) (any, error) {
	choice, err := chattools.ParseChoice(raw)
	switch {
	case err != nil:
		return nil, err
	case choice.Mode == chattools.ChoiceDefault:
		return nil, nil
	case choice.Mode == chattools.ChoiceNamed:
		return map[string]any{"type": "function", "name": choice.Name}, nil
	}
	return raw, nil
}

// textFormat flattens a chat response format, whose schema the chat API nests in
// an object of its own.
func textFormat(format *modality.ResponseFormat) map[string]any {
	if format == nil {
		return nil
	}
	flat := map[string]any{"type": format.Type}
	if schema := format.JSONSchema; schema != nil {
		flat["name"], flat["schema"], flat["strict"] = schema.Name, schema.Schema, schema.Strict
		if schema.Description != "" {
			flat["description"] = schema.Description
		}
	}
	return map[string]any{"format": flat}
}

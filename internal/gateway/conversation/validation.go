package conversation

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

var invalid = apierror.InvalidRequest

// validate checks what every provider would refuse, and what a provider must not see.
func validate(request *modality.ChatRequest) error {
	if strings.TrimSpace(request.Model) == "" {
		return invalid("missing_model", "model", "Field 'model' is required.")
	}
	if len(request.Messages) == 0 {
		return invalid("missing_messages", "messages", "Field 'messages' must contain at least one message.")
	}
	for _, check := range []func(*modality.ChatRequest) error{
		validateSampling, validateMessages, validateTools, validateReasoning, validateResponseFormat,
	} {
		if err := check(request); err != nil {
			return err
		}
	}
	return nil
}

func validateSampling(request *modality.ChatRequest) error {
	if t := request.Temperature; t != nil && !(*t >= 0 && *t <= 2) {
		return invalid("invalid_temperature", "temperature", "Field 'temperature' must be between 0 and 2.")
	}
	if p := request.TopP; p != nil && !(*p >= 0 && *p <= 1) {
		return invalid("invalid_top_p", "top_p", "Field 'top_p' must be between 0 and 1.")
	}
	if request.MaxTokens < 0 {
		return invalid("invalid_max_tokens", "max_tokens", "Field 'max_tokens' must not be negative.")
	}
	if len(request.Stop) > 4 {
		return invalid("too_many_stop_sequences", "stop", "Field 'stop' may contain at most 4 sequences.")
	}
	for i, stop := range request.Stop {
		if stop == "" {
			return invalid("empty_stop_sequence", "stop", "Stop sequences must not be empty.")
		}
		if slices.Contains(request.Stop[:i], stop) {
			return invalid("duplicate_stop_sequence", "stop", "Stop sequences must be unique.")
		}
	}
	return nil
}

func validateMessages(request *modality.ChatRequest) error {
	callIDs := map[string]bool{}
	for _, message := range request.Messages {
		if !slices.Contains([]string{"system", "user", "assistant", "tool"}, message.Role) {
			return invalid("invalid_role", "messages.role", "Messages must use the roles system, user, assistant, or tool.")
		}
		answersCall := strings.TrimSpace(message.ToolCallID) != ""
		if message.Role == "tool" && !answersCall {
			return invalid("missing_tool_call_id", "messages.tool_call_id", "Tool messages must include tool_call_id.")
		}
		if message.Role != "tool" && answersCall {
			return invalid("unexpected_tool_call_id", "messages.tool_call_id", "Only tool messages may include tool_call_id.")
		}
		if message.Role != "assistant" && len(message.ToolCalls) > 0 {
			return invalid("unexpected_tool_calls", "messages.tool_calls", "Only assistant messages may include tool_calls.")
		}
		for _, call := range message.ToolCalls {
			if strings.TrimSpace(call.ID) == "" || call.Type != "function" || strings.TrimSpace(call.Function.Name) == "" || call.Function.Arguments == "" {
				return invalid("invalid_tool_call", "messages.tool_calls", "Assistant tool calls require an id, type function, a function name, and arguments.")
			}
			if callIDs[call.ID] {
				return invalid("duplicate_tool_call_id", "messages.tool_calls.id", "Tool call ids must be unique within a request.")
			}
			callIDs[call.ID] = true
		}
		if message.Content.Text == nil && len(message.Content.Parts) == 0 {
			if message.Role != "assistant" {
				return invalid("empty_content", "messages.content", "Message content cannot be empty.")
			}
			if len(message.ToolCalls) == 0 {
				return invalid("empty_assistant_message", "messages.content", "Assistant messages must include content or tool_calls.")
			}
		}
		for _, part := range message.Content.Parts {
			if err := validatePart(part); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePart(part modality.ContentPart) error {
	switch part.Type {
	case "text":
		return nil
	case "image_url":
		if part.ImageURL == nil || strings.TrimSpace(part.ImageURL.URL) == "" {
			return invalid("invalid_image", "messages.content.image_url", "Image content must include image_url.url.")
		}
		return endpoint.CheckReference("messages.content.image_url", part.ImageURL.URL)
	case "input_audio":
		if part.InputAudio == nil || part.InputAudio.Data == "" || part.InputAudio.Format == "" {
			return invalid("invalid_audio", "messages.content.input_audio", "Audio content must include input_audio.data and input_audio.format.")
		}
		return nil
	case "file":
		return validateFile(part.File, "invalid_file", "messages.content.file", "File")
	case "document":
		return validateFile(part.Document, "invalid_document", "messages.content.document", "Document")
	default:
		return invalid("invalid_content_part", "messages.content.type", "Unsupported content part type.")
	}
}

func validateFile(file *modality.FilePart, code, param, kind string) error {
	sources := 0
	if file != nil {
		for _, source := range []string{file.FileID, file.URL, file.Data} {
			if strings.TrimSpace(source) != "" {
				sources++
			}
		}
	}
	if sources != 1 {
		return invalid(code, param, kind+" content must include exactly one of file_id, url, or data.")
	}
	// Projects share the accounts at the providers, so an ID that a provider issued
	// could belong to a file of another project.
	if file.FileID != "" && !strings.HasPrefix(strings.TrimSpace(file.FileID), files.IDPrefix) {
		return invalid("invalid_file_id", param+".file_id", "Field 'file_id' must name a file that was uploaded to Polaris.")
	}
	return endpoint.CheckReference(param+".url", file.URL)
}

func validateTools(request *modality.ChatRequest) error {
	names := map[string]bool{}
	for _, tool := range request.Tools {
		name := tool.Function.Name
		switch tool.Type {
		case "function":
			if tool.Hosted != nil {
				return invalid("ambiguous_tool", "tools", "Function tools cannot also include a hosted definition.")
			}
			if strings.TrimSpace(name) == "" {
				return invalid("invalid_tool", "tools", "Function tools must include function.name.")
			}
			if len(tool.Function.Parameters) > 0 && !isObject(tool.Function.Parameters) {
				return invalid("invalid_tool_schema", "tools.function.parameters", "Function parameters must contain valid JSON Schema.")
			}
		case "hosted":
			if strings.TrimSpace(name) != "" || strings.TrimSpace(tool.Function.Description) != "" || len(tool.Function.Parameters) > 0 {
				return invalid("ambiguous_tool", "tools", "Hosted tools cannot also include a function definition.")
			}
			if tool.Hosted == nil || strings.TrimSpace(tool.Hosted.Name) == "" {
				return invalid("invalid_hosted_tool", "tools", "Hosted tools must include hosted.name.")
			}
			name = tool.Hosted.Name
		default:
			return invalid("invalid_tool", "tools", "Tools must be function or hosted definitions.")
		}
		if names[name] {
			return invalid("duplicate_tool", "tools", "Tool names must be unique within a request.")
		}
		names[name] = true
	}
	return validateToolChoice(request.ToolChoice, request.Tools)
}

func validateToolChoice(raw json.RawMessage, tools []modality.ToolDefinition) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	hasFunction := func(name string) bool {
		return slices.ContainsFunc(tools, func(tool modality.ToolDefinition) bool {
			return tool.Type == "function" && (name == "" || tool.Function.Name == name)
		})
	}
	var mode string
	if json.Unmarshal(raw, &mode) == nil {
		switch mode {
		case "auto", "none":
			return nil
		case "required":
			if !hasFunction("") {
				return invalid("tool_choice_without_tools", "tool_choice", "required tool_choice requires at least one function tool.")
			}
			return nil
		}
		return invalid("invalid_tool_choice", "tool_choice", "tool_choice must be auto, none, required, or a named function selector.")
	}
	var named struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if jsonstrict.Unmarshal(raw, &named) != nil || named.Type != "function" || strings.TrimSpace(named.Function.Name) == "" {
		return invalid("invalid_tool_choice", "tool_choice", "Named tool_choice must select a function by name.")
	}
	if !hasFunction(named.Function.Name) {
		return invalid("unknown_tool_choice", "tool_choice.function.name", "Named tool_choice must select a function present in tools.")
	}
	return nil
}

func validateReasoning(request *modality.ChatRequest) error {
	options := request.Reasoning
	if options == nil {
		return nil
	}
	level := modality.ReasoningEffort(&modality.ReasoningOptions{Effort: options.Effort})
	switch {
	case strings.TrimSpace(options.Effort) != "" && level == "":
		return invalid("invalid_reasoning_effort", "reasoning.effort", "Reasoning effort must be none, minimal, low, medium, high, xhigh, or max.")
	case options.BudgetTokens < 0:
		return invalid("invalid_reasoning_budget", "reasoning.budget_tokens", "Reasoning budget_tokens must not be negative.")
	case options.BudgetTokens > 0 && (options.Disabled || level == modality.NoReasoning):
		return invalid("invalid_reasoning_budget", "reasoning.budget_tokens", "Reasoning that is switched off has no budget_tokens.")
	}
	return nil
}

func validateResponseFormat(request *modality.ChatRequest) error {
	format := request.ResponseFormat
	if format == nil {
		return nil
	}
	switch format.Type {
	case "json_object":
		if format.JSONSchema != nil {
			return invalid("unexpected_json_schema", "response_format.json_schema", "json_schema is only valid when response_format.type is json_schema.")
		}
	case "json_schema":
		if format.JSONSchema == nil {
			return invalid("missing_json_schema", "response_format", "json_schema response formats must include json_schema.")
		}
		if format.JSONSchema.Strict && wantsCitations(request) {
			return invalid("citations_incompatible_with_strict_json", "response_format", "Citations are not compatible with strict JSON schema output.")
		}
	default:
		return invalid("invalid_response_format", "response_format", "Unsupported response_format type.")
	}
	return nil
}

func wantsCitations(request *modality.ChatRequest) bool {
	for _, message := range request.Messages {
		for _, part := range message.Content.Parts {
			if file := part.Attachment(); file != nil && file.Citations != nil && *file.Citations {
				return true
			}
		}
	}
	return false
}

// isObject reports whether the text is a JSON object.
func isObject(text []byte) bool {
	trimmed := bytes.TrimSpace(text)
	return len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed)
}

// requiredCapabilities returns what a model must be able to do for a request.
func requiredCapabilities(request *modality.ChatRequest) []modality.Capability {
	var required []modality.Capability
	need := func(capability modality.Capability) {
		if !slices.Contains(required, capability) {
			required = append(required, capability)
		}
	}
	if request.Stream {
		need(modality.CapabilityStreaming)
	}
	for _, tool := range request.Tools {
		if tool.Hosted == nil {
			need(modality.CapabilityFunctionCalling)
		} else if capability, ok := hostedToolCapabilities[strings.TrimSpace(tool.Hosted.Name)]; ok {
			need(capability)
		}
	}
	if len(request.ToolChoice) > 0 {
		need(modality.CapabilityFunctionCalling)
	}
	if request.Reasoning != nil && modality.ReasoningEffort(request.Reasoning) != modality.NoReasoning {
		need(modality.CapabilityReasoning)
	}
	if request.ResponseFormat != nil {
		need(modality.CapabilityJSONMode)
	}
	for _, message := range request.Messages {
		for _, part := range message.Content.Parts {
			switch part.Type {
			case "image_url":
				need(modality.CapabilityVision)
			case "input_audio":
				need(modality.CapabilityAudioInput)
			case "file", "document":
				need(fileCapability(part.Attachment()))
			}
		}
	}
	return required
}

var hostedToolCapabilities = map[string]modality.Capability{
	"web_search":       modality.CapabilityHostedToolWebSearch,
	"code_interpreter": modality.CapabilityHostedToolCodeInterpreter,
	"computer_use":     modality.CapabilityHostedToolComputerUse,
	"url_context":      modality.CapabilityHostedToolURLContext,
}

func fileCapability(file *modality.FilePart) modality.Capability {
	mediaType := strings.ToLower(strings.TrimSpace(file.MimeType))
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		return modality.CapabilityVision
	case strings.HasPrefix(mediaType, "audio/"):
		return modality.CapabilityAudioInput
	case mediaType == "application/pdf":
		return modality.CapabilityPDFInput
	case mediaType == "" && file.FileID != "":
		return modality.CapabilityFileReference
	default:
		return modality.CapabilityDocumentInput
	}
}

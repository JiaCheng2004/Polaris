package conversation

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/gin-gonic/gin"
)

// Interactions serves the canonical format. The Accept header says whether the answer
// is streamed.
func (h *Handler) Interactions(c *gin.Context) error {
	var request protocolv1.InteractionRequest
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return invalidInteraction(err)
	}
	chat, losses, err := project(&request)
	if err != nil {
		return err
	}
	chat.Stream = acceptsEvents(c.GetHeader("Accept"))
	return h.converse(c, interactionsSurface{model: request.Model, losses: losses}, &parsed{request: chat})
}

func invalidInteraction(err error) error {
	refusal := invalid("invalid_interaction", "", "Request body must be a valid canonical interaction.")
	if invalidity, ok := errors.AsType[*protocolv1.ValidationError](err); ok {
		refusal.Param = strings.TrimPrefix(invalidity.Issues[0].Path, "request.")
		refusal = refusal.WithDetails(map[string]any{"issues": invalidity.Issues})
	}
	return refusal
}

func acceptsEvents(accept string) bool {
	for value := range strings.SplitSeq(accept, ",") {
		if mediaType, _, err := mime.ParseMediaType(value); err == nil && mediaType == "text/event-stream" {
			return true
		}
	}
	return false
}

// projection translates an interaction into the request that all providers get. What it
// cannot translate goes into the plan. The caller can accept some of these losses, but
// none happens silently.
type projection struct {
	plan protocolv1.TranslationPlan
	chat *modality.ChatRequest
}

// project returns the request and the losses that its sender has accepted.
func project(request *protocolv1.InteractionRequest) (*modality.ChatRequest, []protocolv1.ProjectionLoss, error) {
	p := &projection{
		plan: protocolv1.TranslationPlan{Source: "polaris.interactions.v1", Target: "polaris.chat.normalized.v1"},
		chat: &modality.ChatRequest{Model: request.Model, Metadata: request.Metadata},
	}
	if request.Execution.AllowExperimental {
		p.reject("execution.allow_experimental", "experimental_admission_unavailable", "experimental provider admission is not implemented on this execution path")
	}
	if request.Execution.AllowEmulation {
		p.reject("execution.allow_emulation", "emulation_admission_unavailable", "provider emulation admission is not implemented on this execution path")
	}
	if request.Continuation != nil {
		p.reject("continuation", "continuation_unavailable", "the normalized chat kernel cannot restore canonical continuation state")
	}
	if len(request.Extensions) > 0 {
		p.reject("extensions", "request_extensions_unavailable", "canonical request extensions cannot be forwarded by the normalized chat kernel")
	}
	p.output(request.Output)
	p.generation(request.Generation)
	p.reasoning(request.Reasoning)
	p.instructions(request.Instructions)
	for i, item := range request.Input {
		p.item(fmt.Sprintf("input[%d]", i), item)
	}
	p.tools(request.Tools, request.ToolChoice)

	if !p.plan.Accepted(request.Execution.Loss) {
		return nil, nil, p.refusal(request.Execution.Loss)
	}
	return p.chat, p.plan.Losses, nil
}

func (p *projection) refusal(policy protocolv1.LossPolicy) error {
	plan := p.plan
	plan.Losses = plan.Losses[:min(len(plan.Losses), protocolv1.MaxIssues)]
	var path string
	if len(plan.Rejected) > 0 {
		path = plan.Rejected[0].Path
	} else {
		path = plan.Losses[0].Path
	}
	return apierror.NewError(http.StatusUnprocessableEntity, "invalid_request_error", "interaction_projection_not_supported",
		strings.TrimPrefix(path, "request."),
		"The interaction contains semantics that cannot be preserved by the selected execution surface.",
	).WithDetails(map[string]any{"translation_plan": plan, "loss_policy": policy})
}

// reject notes something that Polaris cannot do. The caller cannot accept that.
func (p *projection) reject(path, code, message string) {
	if len(p.plan.Rejected) < protocolv1.MaxIssues {
		p.plan.Rejected = append(p.plan.Rejected, protocolv1.UnsupportedFeature{Path: "request." + path, Code: code, Message: message})
	}
}

// lose notes something that providers will not learn about, although the caller could
// do without it.
func (p *projection) lose(path, code, message string) {
	p.plan.Losses = append(p.plan.Losses, protocolv1.ProjectionLoss{Path: "request." + path, Code: code, Message: message, Recoverable: true})
}

func (p *projection) output(output protocolv1.OutputSpec) {
	if len(output.Modalities) != 1 || output.Modalities[0] != protocolv1.OutputModalityText {
		p.reject("output.modalities", "output_modality_unavailable", "this release projects canonical interactions to text output only; use the dedicated media APIs for media generation")
		return
	}
	switch text := output.Text; {
	case text == nil:
	case text.Format == protocolv1.TextFormatJSONObject:
		p.chat.ResponseFormat = &modality.ResponseFormat{Type: "json_object"}
	case text.Format == protocolv1.TextFormatJSONSchema:
		p.chat.ResponseFormat = &modality.ResponseFormat{
			Type:       "json_schema",
			JSONSchema: &modality.JSONSchemaWrapper{Name: text.Name, Schema: text.Schema, Strict: text.Strict},
		}
	}
}

func (p *projection) generation(options protocolv1.GenerationOptions) {
	p.chat.Temperature, p.chat.TopP, p.chat.Stop = options.Temperature, options.TopP, options.Stop
	if options.MaxOutputTokens != nil {
		p.chat.MaxTokens = *options.MaxOutputTokens
	}
	if len(options.Stop) > 4 {
		p.reject("generation.stop", "target_stop_limit", "the normalized chat surface accepts at most four stop sequences")
	}
	if options.Seed != nil {
		p.reject("generation.seed", "seed_unavailable", "the normalized chat kernel has no seed field")
	}
	if options.PresencePenalty != nil {
		p.reject("generation.presence_penalty", "presence_penalty_unavailable", "the normalized chat kernel has no presence-penalty field")
	}
	if options.FrequencyPenalty != nil {
		p.reject("generation.frequency_penalty", "frequency_penalty_unavailable", "the normalized chat kernel has no frequency-penalty field")
	}
}

func (p *projection) reasoning(options *protocolv1.ReasoningOptions) {
	if options == nil {
		return
	}
	if options.Mode == protocolv1.ReasoningModeAuto {
		p.reject("reasoning.mode", "reasoning_auto_unavailable", "the normalized chat kernel cannot preserve automatic reasoning activation")
	}
	if options.Effort == protocolv1.ReasoningEffortAuto {
		p.reject("reasoning.effort", "reasoning_effort_unavailable", "the normalized chat kernel cannot leave the reasoning effort to the provider")
	}
	if options.Summary != "" && options.Summary != protocolv1.ReasoningSummaryNone {
		p.lose("reasoning.summary", "reasoning_summary_unavailable", "the answer will not contain a summary of the reasoning")
	}
	p.chat.Reasoning = &modality.ReasoningOptions{
		Effort:   string(options.Effort),
		Disabled: options.Mode == protocolv1.ReasoningModeDisabled,
	}
	if options.BudgetTokens != nil {
		p.chat.Reasoning.BudgetTokens = *options.BudgetTokens
	}
}

func (p *projection) instructions(instructions []protocolv1.ContentPart) {
	if len(instructions) == 0 {
		return
	}
	parts := make([]modality.ContentPart, len(instructions))
	for i, part := range instructions {
		parts[i] = modality.ContentPart{Type: "text", Text: *part.Text}
	}
	p.chat.Messages = append(p.chat.Messages, modality.ChatMessage{Role: "system", Content: modality.NewPartContent(parts...)})
}

func (p *projection) item(path string, item protocolv1.Item) {
	switch item.Type {
	case protocolv1.ItemTypeMessage:
		if item.Message.Role == protocolv1.RoleDeveloper {
			p.reject(path+".message.role", "developer_role_unavailable", "mapping developer to system would change instruction precedence")
			return
		}
		// A message in which the assistant said nothing tells a model nothing.
		if parts := p.content(path+".message.content", item.Message.Content); len(parts) > 0 {
			addMessage(&p.chat.Messages, modality.ChatMessage{Role: string(item.Message.Role), Content: modality.NewPartContent(parts...)})
		}
	case protocolv1.ItemTypeFunctionCall:
		call := item.FunctionCall
		addCall(&p.chat.Messages, modality.ToolCall{
			ID:           call.CallID,
			Type:         "function",
			Function:     modality.ToolCallFunction{Name: call.Name, Arguments: string(call.Arguments)},
			ExtraContent: call.ProviderState,
		})
	case protocolv1.ItemTypeFunctionResult:
		result := item.FunctionResult
		if result.IsError {
			p.lose(path+".function_result.is_error", "function_result_error_flag", "the target carries tool output but has no machine-readable is_error flag")
		}
		p.chat.Messages = append(p.chat.Messages, modality.ChatMessage{
			Role:       "tool",
			ToolCallID: result.CallID,
			Content:    modality.NewPartContent(p.content(path+".function_result.content", result.Content)...),
		})
	default:
		p.reject(path, "input_item_unavailable", "this canonical input item type is not representable by the normalized chat kernel")
	}
}

func (p *projection) content(path string, content []protocolv1.ContentPart) []modality.ContentPart {
	var parts []modality.ContentPart
	for i, part := range content {
		path := fmt.Sprintf("%s[%d]", path, i)
		switch part.Type {
		case protocolv1.ContentTypeInputText, protocolv1.ContentTypeOutputText, protocolv1.ContentTypeRefusal:
			if *part.Text != "" {
				parts = append(parts, modality.ContentPart{Type: "text", Text: *part.Text})
			}
		case protocolv1.ContentTypeInputImage, protocolv1.ContentTypeInputAudio, protocolv1.ContentTypeInputFile:
			if translated, ok := p.blob(path+".blob", part.Type, part.Blob); ok {
				parts = append(parts, translated)
			}
		case protocolv1.ContentTypeInputVideo:
			p.reject(path, "video_input_unavailable", "the normalized chat kernel cannot distinguish video input from generic documents")
		case protocolv1.ContentTypeCitation:
			p.lose(path, "citation_history_unavailable", "the model will not learn which sources an earlier answer has cited")
		default:
			p.reject(path, "content_part_unavailable", "this canonical content part cannot be represented in an input chat message")
		}
	}
	return parts
}

// unwrap removes the line breaks that some encoders put into Base64. Go ignores them, but
// not every provider does.
var unwrap = strings.NewReplacer("\r", "", "\n", "")

func (p *projection) blob(path string, kind protocolv1.ContentType, blob *protocolv1.BlobRef) (modality.ContentPart, bool) {
	inline, data := blob.Source == protocolv1.BlobSourceInline, unwrap.Replace(blob.Data)
	switch {
	case blob.Source == protocolv1.BlobSourceProviderFile:
		p.reject(path, "provider_file_scope_unverified", "provider-file references require target-aware provider identity verification")
		return modality.ContentPart{}, false
	case kind == protocolv1.ContentTypeInputImage && inline:
		return modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:" + blob.MediaType + ";base64," + data}}, true
	case kind == protocolv1.ContentTypeInputImage && blob.Source == protocolv1.BlobSourceURL:
		return modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: blob.URL}}, true
	case kind == protocolv1.ContentTypeInputAudio && inline:
		format := audioFormat(blob.MediaType)
		if format == "" {
			p.reject(path+".media_type", "audio_format_unavailable", "inline audio must use wav, mp3, mp4, m4a, webm, ogg, flac, aac, or aiff")
			return modality.ContentPart{}, false
		}
		return modality.ContentPart{Type: "input_audio", InputAudio: &modality.InputAudioPart{Data: data, Format: format}}, true
	}
	// Exactly one of the three sources is set.
	file := &modality.FilePart{FileID: blob.FileID, URL: blob.URL, Data: data, Filename: blob.Filename, MimeType: blob.MediaType}
	return modality.ContentPart{Type: "file", File: file}, true
}

// audioFormat returns the short name of an audio format that chat requests use, or ""
// for a media type that no provider takes.
func audioFormat(mediaType string) string {
	name, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return ""
	}
	return map[string]string{
		"audio/wav": "wav", "audio/x-wav": "wav", "audio/wave": "wav", "audio/vnd.wave": "wav",
		"audio/mpeg": "mp3", "audio/mp3": "mp3",
		"audio/mp4": "mp4", "audio/m4a": "m4a", "audio/x-m4a": "m4a",
		"audio/webm": "webm",
		"audio/ogg":  "ogg",
		"audio/flac": "flac", "audio/x-flac": "flac",
		"audio/aac":  "aac",
		"audio/aiff": "aiff", "audio/x-aiff": "aiff",
	}[name]
}

func (p *projection) tools(tools []protocolv1.Tool, choice *protocolv1.ToolChoice) {
	for i, tool := range tools {
		if tool.Type != protocolv1.ToolTypeFunction {
			p.reject(fmt.Sprintf("tools[%d]", i), "tool_type_unavailable", "MCP and provider-hosted tools require a dedicated canonical executor")
			continue
		}
		p.chat.Tools = append(p.chat.Tools, modality.ToolDefinition{
			Type: "function",
			Function: modality.FunctionDefinition{
				Name:        tool.Function.Name,
				Description: tool.Function.Description,
				Parameters:  tool.Function.InputSchema,
				Strict:      tool.Function.Strict,
			},
		})
	}
	switch {
	case choice == nil:
	case choice.Mode != protocolv1.ToolChoiceNamed:
		p.chat.ToolChoice, _ = json.Marshal(choice.Mode)
	case choice.Type != protocolv1.ToolTypeFunction:
		p.reject("tool_choice", "tool_choice_type_unavailable", "only named function-tool choices are representable")
	default:
		p.chat.ToolChoice, _ = namedToolChoice(choice.Name)
	}
}

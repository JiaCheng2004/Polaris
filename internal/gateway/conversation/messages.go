package conversation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/gin-gonic/gin"
)

// Messages serves the Messages format of Anthropic.
func (h *Handler) Messages(c *gin.Context) error {
	body, err := endpoint.ReadBody(c)
	if err != nil {
		return err
	}
	betas := c.Request.Header.Values(betaHeader)
	in, err := decodeMessages(body, betas)
	if err != nil {
		return err
	}
	return h.converse(c, messagesSurface{betas}, in)
}

// betaHeader names features of Anthropic that the format does not have yet.
const betaHeader = "anthropic-beta"

// messagesSurface answers in the Messages format.
type messagesSurface struct {
	betas []string
}

func (messagesSurface) name() string { return "messages" }

func (s messagesSurface) native(adapter modality.ChatAdapter) *nativeMethods {
	speaker, ok := adapter.(modality.NativeMessagesAdapter)
	if !ok {
		return nil
	}
	return &nativeMethods{
		complete: func(ctx context.Context, payload json.RawMessage, model string) (*modality.NativeJSONResponse, error) {
			return speaker.CreateMessage(ctx, payload, model, s.betas)
		},
		stream: func(ctx context.Context, payload json.RawMessage, model string) (<-chan modality.NativeJSONStreamEvent, error) {
			return speaker.StreamMessage(ctx, payload, model, s.betas)
		},
	}
}

func (messagesSurface) render(a *answer) (any, error) {
	t := transcribe(a.response)
	message := newMessage(a)
	for _, p := range t.parts {
		message.Content = append(message.Content, contentBlock(p))
	}
	message.stopped(t)
	message.Usage = messageUsageOf(a.usage)
	return message, nil
}

func (messagesSurface) stream(a *answer, out *sink) streamWriter {
	w := &messageWriter{out: out, message: newMessage(a)}
	w.answer.listener = w
	return w
}

// anthropicMessage is an answer in the Messages format.
type anthropicMessage struct {
	ID           string         `json:"id"`
	Type         string         `json:"type"`
	Role         string         `json:"role"`
	Model        string         `json:"model"`
	Content      []messageBlock `json:"content"`
	StopReason   *string        `json:"stop_reason"`
	StopSequence *string        `json:"stop_sequence"`
	Usage        messageUsage   `json:"usage"`
}

type messageBlock struct {
	Type  string          `json:"type"`
	Text  *string         `json:"text,omitempty"`
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

// messageUsage counts tokens as Anthropic does: those that went through a cache are
// not part of the input tokens.
type messageUsage struct {
	InputTokens              int                       `json:"input_tokens"`
	CacheReadInputTokens     int                       `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int                       `json:"cache_creation_input_tokens"`
	OutputTokens             int                       `json:"output_tokens"`
	Source                   modality.TokenCountSource `json:"source"`
}

func newMessage(a *answer) anthropicMessage {
	return anthropicMessage{
		ID:      "msg_" + a.id,
		Type:    "message",
		Role:    "assistant",
		Model:   a.model.ID,
		Content: []messageBlock{},
		Usage:   messageUsageOf(modality.Usage{}),
	}
}

func messageUsageOf(usage modality.Usage) messageUsage {
	usage = usage.Normalized()
	written := usage.CacheWrite5mTokens + usage.CacheWrite1hTokens
	return messageUsage{
		InputTokens:              max(0, usage.PromptTokens-usage.CachedInputTokens-written),
		CacheReadInputTokens:     usage.CachedInputTokens,
		CacheCreationInputTokens: written,
		OutputTokens:             usage.CompletionTokens,
		Source:                   usage.Source,
	}
}

// stopped sets why the message ended.
func (m *anthropicMessage) stopped(t *transcript) {
	reason := t.finishReason()
	switch {
	case reason == "length":
		reason = "max_tokens"
	case reason == "tool_calls":
		reason = "tool_use"
	case reason == "content_filter", reason == "stop" && t.refuses():
		reason = "refusal"
	case reason == "stop":
		reason = "end_turn"
	}
	m.StopReason = &reason
}

// contentBlock returns a part as a block of its message. The format has none for a
// refusal, which is text with a stop reason of its own there.
func contentBlock(p *part) messageBlock {
	if p.kind == callPart {
		return messageBlock{Type: "tool_use", ID: p.id, Name: p.name, Input: chattools.ArgumentsObject(p.text.String())}
	}
	text := p.text.String()
	return messageBlock{Type: "text", Text: &text}
}

// messagesReader reads a request in the Messages format.
type messagesReader struct {
	decoder
	foreign bool // the request uses a notation that Anthropic does not know
}

func decodeMessages(body []byte, betas []string) (*parsed, error) {
	r := &messagesReader{source: "anthropic.messages"}
	request := new(modality.ChatRequest)
	var system modality.MessageContent
	err := r.decode(body, fields{
		"model":          into(&request.Model),
		"routing":        r.routing(&request.Routing),
		"max_tokens":     tokenLimit(&request.MaxTokens),
		"system":         r.system(&system),
		"messages":       r.list(func(v value) error { return r.message(v, &request.Messages) }),
		"temperature":    into(&request.Temperature),
		"top_p":          into(&request.TopP),
		"top_k":          r.native,
		"stop_sequences": into(&request.Stop),
		"stream":         into(&request.Stream),
		"tools":          r.list(func(v value) error { return r.tool(v, &request.Tools) }),
		"tool_choice":    r.toolChoice(&request.ToolChoice),
		"thinking":       r.thinking(request),
		"output_config":  r.outputConfig(request),
		"cache_control":  r.native,
		"service_tier":   r.unless(`"auto"`),
		"thread":         refuseThread,

		"context_management": r.contextManagement,
		"metadata": func(v value) error {
			err := into(&request.Metadata)(v)
			for name := range request.Metadata {
				r.foreign = r.foreign || name != userID
			}
			return err
		},
	})
	if err != nil {
		return nil, err
	}
	if request.MaxTokens == 0 {
		return nil, invalid("missing_max_tokens", "max_tokens", "Field 'max_tokens' is required.")
	}
	if system.Text != nil && *system.Text != "" || len(system.Parts) > 0 {
		request.Messages = slices.Insert(request.Messages, 0, modality.ChatMessage{Role: "system", Content: system})
	}
	if len(betas) > 0 {
		_ = r.native(value{path: betaHeader})
	}
	in := &parsed{request: request, nativeOnly: r.lossless()}
	if !r.foreign {
		in.native = withoutRouting(body)
	}
	return in, nil
}

// refuseThread refuses a conversation that Anthropic keeps between two requests: it
// would belong to the account of the gateway, which all projects share. The words are
// those of Anthropic, on which its SDKs go on without a thread. The tool runner of the
// SDKs asks for one in every first request.
func refuseThread(v value) error {
	const code = "thread_unsupported_request"
	return invalid(code, v.path, "Message threads are not supported. Send the whole conversation without 'thread'.").
		WithDetails(map[string]any{"error_code": code})
}

// contextManagement passes on the edits that clear something. A compaction is refused:
// it is another call of the model, whose tokens the totals of the answer leave out.
func (r *messagesReader) contextManagement(v value) error {
	_ = r.native(v)
	return r.object(v, fields{"edits": r.list(func(v value) error {
		if !strings.HasPrefix(v.text("type"), "clear_") {
			r.reject(v, "unsupported_value", "only edits that clear something are supported")
		}
		return nil
	})})
}

// system reads a system prompt, or an instruction to the model between two turns.
func (r *messagesReader) system(dst *modality.MessageContent) func(value) error {
	return func(v value) error {
		if v.kind() == '"' {
			dst.Text = new(string)
			return into(dst.Text)(v)
		}
		return r.list(func(v value) error {
			if v.text("type") != "text" {
				return invalid("invalid_content_part", v.path+".type", "Instructions of the system can have text blocks only.")
			}
			return r.textBlock(v, &dst.Parts)
		})(v)
	}
}

func (r *messagesReader) textBlock(v value, dst *[]modality.ContentPart) error {
	part := modality.ContentPart{Type: "text"}
	err := r.object(v, fields{"type": skip, "text": into(&part.Text), "cache_control": r.native, "citations": r.native})
	*dst = append(*dst, part)
	return err
}

func (r *messagesReader) message(v value, dst *[]modality.ChatMessage) error {
	if v.text("role") == "system" {
		return r.instruction(v, dst)
	}
	role := ""
	var content value
	err := r.object(v, fields{"role": into(&role), "content": func(v value) error {
		content = v
		return nil
	}})
	if err != nil {
		return err
	}
	if role != "user" && role != "assistant" {
		return invalid("invalid_role", v.path+".role", "Messages must use the roles user, assistant, or system.")
	}
	message := modality.ChatMessage{Role: role}
	switch content.kind() {
	case 0: // validation reports that it is missing
	case '"':
		message.Content.Text = new(string)
		err = into(message.Content.Text)(content)
	case '[':
		return r.blocks(content, role, dst)
	default:
		return invalid("invalid_content", content.path, "Message content must be a string or block array.")
	}
	*dst = append(*dst, message)
	return err
}

// instruction reads what the system says between two turns. A message without content
// only sets the effort of the answers after it, which a provider has to understand.
func (r *messagesReader) instruction(v value, dst *[]modality.ChatMessage) error {
	message := modality.ChatMessage{Role: "system"}
	setsEffort := false
	err := r.object(v, fields{
		"role":     skip,
		"content":  r.system(&message.Content),
		"clear_at": r.unless(`"never"`),
		"output_config": func(v value) error {
			setsEffort = true
			return r.native(v)
		},
	})
	if text := message.Content.Text; text != nil && *text != "" || len(message.Content.Parts) > 0 || !setsEffort {
		*dst = append(*dst, message)
	}
	return err
}

// blocks translates the content blocks of a message. In the normalized form, the
// result of a tool is a message of its own, and the calls of an assistant stand beside
// its text, whichever came first.
func (r *messagesReader) blocks(v value, role string, dst *[]modality.ChatMessage) error {
	message := modality.ChatMessage{Role: role}
	translated := false
	flush := func() {
		if len(message.Content.Parts) > 0 || len(message.ToolCalls) > 0 {
			*dst = append(*dst, message)
			translated = true
		}
		message = modality.ChatMessage{Role: role}
	}
	err := r.list(func(v value) error {
		if v.kind() != '{' {
			return v.mustBe("an object")
		}
		kind := v.text("type")
		switch {
		case kind == "tool_use" && role != "assistant":
			return invalid("invalid_content_part_role", v.path+".type", "tool_use blocks are only valid in assistant messages.")
		case kind == "tool_result" && role != "user":
			return invalid("invalid_content_part_role", v.path+".type", "tool_result blocks are only valid in user messages.")
		case kind == "tool_use":
			return r.toolUse(v, &message.ToolCalls)
		case kind == "tool_result":
			flush()
			result, err := r.toolResult(v)
			*dst = append(*dst, result)
			translated = true
			return err
		}
		return r.block(v, kind, &message.Content.Parts)
	})(v)
	if flush(); !translated {
		*dst = append(*dst, message) // empty, which validation reports
	}
	return err
}

// block translates a block that says something. One that has no counterpart leaves
// its parts, by which the request is checked and its price is estimated.
func (r *messagesReader) block(v value, kind string, dst *[]modality.ContentPart) error {
	switch kind {
	case "text":
		return r.textBlock(v, dst)
	case "thinking", "redacted_thinking":
		// Only the model that thought it can read this again.
		r.onlyNatively(v, "thinking_not_representable", "only a provider that speaks this format can continue from earlier thinking")
		*dst = append(*dst, modality.ContentPart{Type: "text", Text: string(v.raw)})
		return nil
	case "image", "audio", "document":
		var source value
		file := new(modality.FilePart)
		known := fields{"type": skip, "cache_control": r.native, "source": func(v value) error {
			source = v
			return nil
		}}
		if kind == "document" {
			known["title"] = into(&file.Filename)
			known["context"] = r.native
			known["citations"] = func(v value) error {
				return r.object(v, fields{"enabled": r.unless("false")})
			}
		}
		if err := r.object(v, known); err != nil {
			return err
		}
		if source.kind() != '{' {
			return invalid("invalid_"+kind, v.path+".source", "This content must include a source object.")
		}
		if kind == "document" && source.text("type") == "content" {
			r.onlyNatively(source, "document_content_not_representable", "the normalized request cannot preserve a document that is given as content blocks")
			return r.object(source, fields{"type": skip, "content": r.nestedContent(dst)})
		}
		part, err := r.media(source, kind, file)
		*dst = append(*dst, part)
		return err
	default:
		return invalid("invalid_content_part", v.path+".type", "Unsupported message content block.")
	}
}

// nestedContent reads the text or the blocks of a document.
func (r *messagesReader) nestedContent(dst *[]modality.ContentPart) func(value) error {
	return func(v value) error {
		if v.kind() == '"' {
			part := modality.ContentPart{Type: "text"}
			err := into(&part.Text)(v)
			*dst = append(*dst, part)
			return err
		}
		return r.list(func(v value) error { return r.block(v, v.text("type"), dst) })(v)
	}
}

// media translates the source of an image, an audio clip or a document.
func (r *messagesReader) media(source value, kind string, file *modality.FilePart) (modality.ContentPart, error) {
	var part modality.ContentPart
	var mediaType, data, address, fileID string
	known := fields{"type": skip}
	origin := source.text("type")
	switch {
	case origin == "base64":
		known["media_type"], known["data"] = into(&mediaType), base64Data(&data, "invalid_"+kind)
	case origin == "text" && kind == "document":
		known["media_type"], known["data"] = into(&mediaType), into(&data)
	case origin == "url" && kind != "audio":
		known["url"] = into(&address)
	case origin == "file" && kind != "audio":
		r.foreign = true // the file is at Polaris
		known["file_id"] = into(&fileID)
	default:
		return part, invalid("invalid_"+kind, source.path+".type", "The type of this source is not supported.")
	}
	if err := r.object(source, known); err != nil {
		return part, err
	}
	if strings.TrimSpace(data+address+fileID) == "" || data != "" && mediaType == "" {
		return part, invalid("invalid_"+kind, source.path, "The source must have either media_type and data, or a url, or a file_id.")
	}
	switch {
	case kind == "audio":
		r.foreign = true
		format := audioFormat(mediaType)
		if format == "" {
			return part, invalid("invalid_audio", source.path+".media_type", "Audio media_type is not supported.")
		}
		return modality.ContentPart{Type: "input_audio", InputAudio: &modality.InputAudioPart{Data: data, Format: format}}, nil
	case kind == "image" && fileID == "":
		if data != "" {
			address = "data:" + mediaType + ";base64," + data
		}
		return modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: address}}, nil
	case origin == "text":
		data = base64.StdEncoding.EncodeToString([]byte(data))
	case kind == "document" && address != "":
		mediaType = "application/pdf" // the only one that Anthropic fetches
	}
	file.FileID, file.URL, file.Data, file.MimeType = fileID, address, data, mediaType
	return modality.ContentPart{Type: "file", File: file}, nil
}

func (r *messagesReader) toolUse(v value, dst *[]modality.ToolCall) error {
	call := modality.ToolCall{Type: "function", Function: modality.ToolCallFunction{Arguments: "{}"}}
	err := r.object(v, fields{
		"type": skip,
		"id":   into(&call.ID),
		"name": into(&call.Function.Name),
		"input": func(v value) error {
			if v.kind() != '{' {
				return invalid("invalid_tool_use", v.path, "tool_use input must be a JSON object.")
			}
			call.Function.Arguments = string(v.raw)
			return nil
		},
		"caller": func(v value) error {
			if v.text("type") != "direct" { // rather than from code that a provider ran
				return r.native(v)
			}
			return nil
		},
		"cache_control": r.native,
	})
	if err == nil && (strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Function.Name) == "") {
		err = invalid("invalid_tool_use", v.path, "tool_use blocks require id and name.")
	}
	*dst = append(*dst, call)
	return err
}

func (r *messagesReader) toolResult(v value) (modality.ChatMessage, error) {
	result := modality.ChatMessage{Role: "tool", Content: modality.NewTextContent("")}
	err := r.object(v, fields{
		"type":        skip,
		"tool_use_id": into(&result.ToolCallID),
		"content":     r.toolResultContent(&result.Content),
		"is_error": func(v value) error {
			if string(v.raw) != "false" {
				r.onlyNatively(v, "tool_result_error_not_representable", "the normalized tool result cannot say that the tool failed")
			}
			return nil
		},
		"cache_control": r.native,
	})
	if err == nil && strings.TrimSpace(result.ToolCallID) == "" {
		err = invalid("missing_tool_use_id", v.path+".tool_use_id", "tool_result blocks require tool_use_id.")
	}
	return result, err
}

func (r *messagesReader) toolResultContent(dst *modality.MessageContent) func(value) error {
	return func(v value) error {
		if v.kind() == '"' {
			return into(dst.Text)(v)
		}
		if v.kind() != '[' {
			return invalid("invalid_tool_result", v.path, "tool_result content must be text or block array.")
		}
		var parts []modality.ContentPart
		err := r.list(func(block value) error {
			kind := block.text("type")
			switch {
			case block.kind() != '{':
				return block.mustBe("an object")
			case kind != "text":
				r.onlyNatively(block, "tool_result_content_not_representable", "the normalized tool-result projection supports text blocks only")
			case len(parts) == 1:
				r.onlyNatively(v, "tool_result_block_boundaries_not_representable", "the normalized tool-result projection cannot preserve multiple content-block boundaries")
			}
			switch kind {
			case "search_result":
				return r.object(block, fields{
					"type": skip, "source": into(new(string)), "title": into(new(string)),
					"content": r.nestedContent(&parts), "citations": r.native, "cache_control": r.native,
				})
			case "tool_reference": // a tool whose loading was deferred until a search found it
				return r.object(block, fields{"type": skip, "tool_name": into(new(string)), "cache_control": r.native})
			}
			return r.block(block, kind, &parts)
		})(v)
		*dst = contentOf(parts)
		return err
	}
}

// contentOf returns parts as the content of a message. A single text becomes one that
// every provider takes, also as the result of a tool.
func contentOf(parts []modality.ContentPart) modality.MessageContent {
	switch {
	case len(parts) == 0:
		return modality.NewTextContent("")
	case len(parts) == 1 && parts[0].Type == "text":
		return modality.NewTextContent(parts[0].Text)
	default:
		return modality.NewPartContent(parts...)
	}
}

func (r *messagesReader) tool(v value, dst *[]modality.ToolDefinition) error {
	if kind := v.text("type"); kind != "" && kind != "custom" {
		r.reject(v, "tool_type_not_representable", "the compatibility projection supports custom tools only")
		return nil
	}
	tool := modality.ToolDefinition{Type: "function"}
	err := r.object(v, fields{
		"type":          skip,
		"name":          into(&tool.Function.Name),
		"description":   into(&tool.Function.Description),
		"input_schema":  raw(&tool.Function.Parameters),
		"strict":        into(&tool.Function.Strict),
		"cache_control": r.native,

		"defer_loading":         r.unless("false"),
		"eager_input_streaming": r.unless("false"),
		"input_examples":        r.native,
		"allowed_callers":       r.only(`["direct"]`), // others are programs that the provider runs
	})
	if err == nil && !isObject(tool.Function.Parameters) {
		err = invalid("invalid_tool_schema", "tools.input_schema", "Messages tools require input_schema to contain a JSON Schema object.")
	}
	*dst = append(*dst, tool)
	return err
}

func (r *messagesReader) toolChoice(dst *json.RawMessage) func(value) error {
	return func(v value) error {
		var kind, name string
		err := r.object(v, fields{"type": into(&kind), "name": into(&name), "disable_parallel_tool_use": func(v value) error {
			if string(v.raw) != "false" {
				r.onlyNatively(v, "parallel_tool_control_not_representable", "the normalized chat projection cannot enforce serial tool execution")
			}
			return nil
		}})
		if err != nil {
			return err
		}
		if kind != "tool" && strings.TrimSpace(name) != "" {
			return invalid("invalid_tool_choice", "tool_choice.name", "tool_choice.name is only valid when tool_choice.type is tool.")
		}
		switch kind {
		case "auto", "none":
			*dst, err = json.Marshal(kind)
		case "any":
			*dst = json.RawMessage(`"required"`)
		case "tool":
			if strings.TrimSpace(name) == "" {
				return invalid("invalid_tool_choice", "tool_choice.name", "Named tool_choice requires name.")
			}
			*dst, err = namedToolChoice(name)
		default:
			return invalid("invalid_tool_choice", "tool_choice.type", "tool_choice.type must be auto, any, none, or tool.")
		}
		return err
	}
}

func namedToolChoice(name string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": name}})
}

func (r *messagesReader) thinking(request *modality.ChatRequest) func(value) error {
	return func(v value) error {
		kind := v.text("type")
		budget := 0
		err := r.object(v, fields{"type": skip, "budget_tokens": into(&budget), "display": r.native})
		switch kind {
		case "enabled":
			if budget <= 0 {
				return invalid("invalid_reasoning_budget", "thinking.budget_tokens", "Enabled thinking requires a positive budget_tokens.")
			}
		case "adaptive":
		case "disabled":
			reasoning(request).Disabled = true
		default:
			return invalid("invalid_thinking", "thinking.type", "thinking.type must be enabled, adaptive, or disabled.")
		}
		reasoning(request).BudgetTokens = budget
		return err
	}
}

func (r *messagesReader) outputConfig(request *modality.ChatRequest) func(value) error {
	return func(v value) error {
		return r.object(v, fields{
			"effort": func(v value) error { return into(&reasoning(request).Effort)(v) },
			"format": func(v value) error {
				schema := &modality.JSONSchemaWrapper{Name: "output", Strict: true}
				if v.text("type") != "json_schema" {
					return invalid("invalid_response_format", v.path+".type", "output_config.format must have the type json_schema.")
				}
				request.ResponseFormat = &modality.ResponseFormat{Type: "json_schema", JSONSchema: schema}
				return r.object(v, fields{"type": skip, "schema": raw(&schema.Schema)})
			},
		})
	}
}

// reasoning returns the reasoning options of a request, which exist from then on.
func reasoning(request *modality.ChatRequest) *modality.ReasoningOptions {
	if request.Reasoning == nil {
		request.Reasoning = new(modality.ReasoningOptions)
	}
	return request.Reasoning
}

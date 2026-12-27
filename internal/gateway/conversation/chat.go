package conversation

import (
	"maps"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/datauri"
	"github.com/gin-gonic/gin"
)

const chatCompletions = "chat_completions"

// Chat serves the Chat Completions format of OpenAI.
func (h *Handler) Chat(c *gin.Context) error {
	body, err := endpoint.ReadBody(c)
	if err != nil {
		return err
	}
	in, format, err := decodeChat(body)
	if err != nil {
		return err
	}
	return h.converse(c, format, in)
}

// chatSurface answers in the normalized form, which is that of Chat Completions.
type chatSurface struct {
	hideUsage bool // whether a stream leaves out the token counts
}

func (chatSurface) name() string { return chatCompletions }

func (chatSurface) native(modality.ChatAdapter) *nativeMethods { return nil }

func (chatSurface) render(a *answer) (any, error) {
	return chatDocument{ChatResponse: a.response, Usage: newChatUsage(a.response.Usage)}, nil
}

func (s chatSurface) stream(_ *answer, out *sink) streamWriter {
	return chatWriter{out: out, hideUsage: s.hideUsage}
}

// chatDocument and chatChunkDocument replace the usage of the normalized form.
type chatDocument struct {
	*modality.ChatResponse
	Usage chatUsage `json:"usage"`
}

type chatChunkDocument struct {
	modality.ChatChunk
	Usage *chatUsage `json:"usage,omitempty"`
}

// chatUsage repeats some counts where clients made for OpenAI look for them.
type chatUsage struct {
	modality.Usage
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func newChatUsage(usage modality.Usage) chatUsage {
	detailed := chatUsage{Usage: usage}
	detailed.PromptTokensDetails.CachedTokens = usage.CachedInputTokens
	detailed.CompletionTokensDetails.ReasoningTokens = usage.ReasoningTokens
	return detailed
}

type chatWriter struct {
	out       *sink
	hideUsage bool
}

func (w chatWriter) begin() error { return nil }

// chunk sends a chunk. The end of a choice gets one of its own, because the libraries
// of OpenAI take a text or a call for finished when something else follows it.
func (w chatWriter) chunk(chunk modality.ChatChunk) error {
	if w.hideUsage {
		chunk.Usage = nil
	}
	choices, ends := slices.Clone(chunk.Choices), []modality.ChatChunkChoice(nil)
	for i, choice := range choices {
		delta := choice.Delta
		if choice.FinishReason != nil && (delta.Content != "" || delta.Refusal != "" || len(delta.ToolCalls) > 0) {
			ends = append(ends, modality.ChatChunkChoice{Index: choice.Index, FinishReason: choice.FinishReason, Citations: choice.Citations})
			choices[i].FinishReason, choices[i].Citations = nil, nil
		}
	}
	if ends == nil {
		return w.send(chunk)
	}
	last := chunk
	last.Choices, chunk.Choices, chunk.Usage = ends, choices, nil
	if err := w.send(chunk); err != nil {
		return err
	}
	return w.send(last)
}

func (w chatWriter) send(chunk modality.ChatChunk) error {
	if len(chunk.Choices) == 0 && chunk.Usage == nil {
		return nil
	}
	document := chatChunkDocument{ChatChunk: chunk}
	if chunk.Usage != nil {
		usage := newChatUsage(*chunk.Usage)
		document.Usage = &usage
	}
	return w.out.json("", document)
}

func (w chatWriter) end(modality.Usage) error { return w.out.event("", []byte("[DONE]")) }

func (w chatWriter) fail(reason *apierror.APIError) error {
	if err := w.out.json("", reason.Envelope()); err != nil {
		return err
	}
	return w.out.event("", []byte("[DONE]"))
}

// decodeChat reads a Chat Completions request.
func decodeChat(body []byte) (*parsed, chatSurface, error) {
	d := &decoder{source: "openai.chat.completions"}
	request := new(modality.ChatRequest)
	var (
		format                   chatSurface
		maxTokens, maxCompletion int
		effort, user, safetyID   string
	)
	err := d.decode(body, fields{
		"model":                 into(&request.Model),
		"routing":               d.routing(&request.Routing),
		"messages":              d.chatMessages(&request.Messages),
		"temperature":           into(&request.Temperature),
		"top_p":                 into(&request.TopP),
		"max_tokens":            tokenLimit(&maxTokens),
		"max_completion_tokens": tokenLimit(&maxCompletion),
		"stop":                  stopSequences(&request.Stop),
		"stream":                into(&request.Stream),
		"stream_options": func(v value) error {
			includeUsage := true
			err := d.object(v, fields{"include_usage": into(&includeUsage), "include_obfuscation": d.only("false")})
			format.hideUsage = !includeUsage
			return err
		},
		"tools":             d.list(func(v value) error { return d.chatTool(v, &request.Tools) }),
		"tool_choice":       raw(&request.ToolChoice),
		"response_format":   d.responseFormat(&request.ResponseFormat),
		"reasoning":         d.reasoning(&request.Reasoning),
		"reasoning_effort":  into(&effort),
		"metadata":          into(&request.Metadata),
		"user":              into(&user),
		"safety_identifier": into(&safetyID),

		"n":                   d.only("1"),
		"store":               d.only("false"),
		"logprobs":            d.only("false"),
		"top_logprobs":        d.only("0"),
		"frequency_penalty":   d.only("0"),
		"presence_penalty":    d.only("0"),
		"logit_bias":          d.only("{}"),
		"modalities":          d.only(`["text"]`),
		"verbosity":           d.only(`"medium"`),
		"service_tier":        d.only(`"auto"`, `"default"`),
		"parallel_tool_calls": d.only("true"),
	})
	if err != nil {
		return nil, format, err
	}
	if maxTokens > 0 && maxCompletion > 0 && maxTokens != maxCompletion {
		return nil, format, invalid("invalid_max_tokens", "max_completion_tokens", "Fields 'max_tokens' and 'max_completion_tokens' must not contradict each other.")
	}
	request.MaxTokens = max(maxTokens, maxCompletion)
	if effort != "" {
		if request.Reasoning != nil {
			return nil, format, invalid("invalid_reasoning_effort", "reasoning_effort", "Fields 'reasoning' and 'reasoning_effort' must not be combined.")
		}
		request.Reasoning = &modality.ReasoningOptions{Effort: effort}
	}
	if err := setUser(request, user, safetyID); err != nil {
		return nil, format, err
	}
	return &parsed{request: request}, format, nil
}

// userID is the metadata with the caller's identifier for one of their users, the only
// one that providers get.
const userID = "user_id"

// setUser stores the identifier of a user where adapters look for it. OpenAI has given
// the field a new name and still takes the old one.
func setUser(request *modality.ChatRequest, user, safetyID string) error {
	given := slices.DeleteFunc([]string{request.Metadata[userID], user, safetyID}, func(id string) bool { return id == "" })
	given = slices.Compact(given)
	if len(given) > 1 {
		return invalid("invalid_user", "user", "Fields 'user', 'safety_identifier', and 'metadata.user_id' must not contradict each other.")
	}
	if len(given) == 1 {
		metadata := map[string]string{userID: given[0]}
		maps.Copy(metadata, request.Metadata)
		request.Metadata = metadata
	}
	return nil
}

// stopSequences reads one sequence or a list of them.
func stopSequences(dst *[]string) func(value) error {
	return func(v value) error {
		if v.kind() != '"' {
			return into(dst)(v)
		}
		*dst = make([]string, 1)
		return into(&(*dst)[0])(v)
	}
}

func (d *decoder) chatMessages(dst *[]modality.ChatMessage) func(value) error {
	return d.list(func(v value) error { return d.chatMessage(v, dst) })
}

func (d *decoder) chatMessage(v value, dst *[]modality.ChatMessage) error {
	var message modality.ChatMessage
	var refusal string
	err := d.object(v, fields{
		"role":         into(&message.Role),
		"content":      d.chatContent(&message.Content),
		"name":         into(&message.Name),
		"tool_call_id": into(&message.ToolCallID),
		"tool_calls":   d.list(func(v value) error { return d.toolCall(v, &message.ToolCalls) }),
		"refusal":      into(&refusal),
		"annotations":  d.only("[]"),
	})
	if message.Role == "developer" {
		message.Role = "system"
	}
	if refusal != "" {
		// Providers have no input for a refusal, but it is what the assistant said.
		message.Content = withText(message.Content, refusal)
	}
	*dst = append(*dst, message)
	return err
}

// withText returns content that goes on with another text.
func withText(content modality.MessageContent, text string) modality.MessageContent {
	if content.Text == nil && len(content.Parts) == 0 {
		return modality.NewTextContent(text)
	}
	if content.Text != nil {
		content = modality.NewPartContent(modality.ContentPart{Type: "text", Text: *content.Text})
	}
	content.Parts = append(content.Parts, modality.ContentPart{Type: "text", Text: text})
	return content
}

func (d *decoder) toolCall(v value, dst *[]modality.ToolCall) error {
	var call modality.ToolCall
	err := d.object(v, fields{
		"id":   into(&call.ID),
		"type": into(&call.Type),
		"function": func(v value) error {
			return d.object(v, fields{"name": into(&call.Function.Name), "arguments": arguments(&call.Function.Arguments)})
		},
		"extra_content": func(v value) error {
			if v.kind() != '{' {
				return v.mustBe("an object")
			}
			call.ExtraContent = v.raw
			return nil
		},
	})
	*dst = append(*dst, call)
	return err
}

// arguments reads those of an earlier call. A model can write something else than a JSON
// object. Its caller answers such a call with a complaint, and many providers would
// refuse the conversation then.
func arguments(dst *string) func(value) error {
	return func(v value) error {
		err := into(dst)(v)
		*dst = string(chattools.ArgumentsObject(*dst))
		return err
	}
}

func (d *decoder) chatContent(dst *modality.MessageContent) func(value) error {
	return func(v value) error {
		if v.kind() == '"' {
			var text string
			err := into(&text)(v)
			*dst = modality.NewTextContent(text)
			return err
		}
		if v.kind() != '[' {
			return v.mustBe("a string or an array of content parts")
		}
		return d.list(func(v value) error { return d.chatPart(v, &dst.Parts) })(v)
	}
}

func (d *decoder) chatPart(v value, dst *[]modality.ContentPart) error {
	if v.kind() != '{' {
		return v.mustBe("an object")
	}
	var part modality.ContentPart
	known := fields{"type": into(&part.Type)}
	switch kind := v.text("type"); kind {
	case "text":
		known["text"] = into(&part.Text)
	case "refusal":
		known["refusal"] = into(&part.Text)
	case "image_url":
		known[kind] = func(v value) error {
			part.ImageURL = new(modality.ImageURLPart)
			return d.object(v, fields{"url": into(&part.ImageURL.URL), "detail": into(&part.ImageURL.Detail)})
		}
	case "input_audio":
		known[kind] = func(v value) error {
			part.InputAudio = new(modality.InputAudioPart)
			return d.object(v, fields{"data": base64Data(&part.InputAudio.Data, "invalid_audio"), "format": into(&part.InputAudio.Format)})
		}
	case "file":
		known[kind] = d.file(&part.File)
	case "document":
		known[kind] = d.file(&part.Document)
	default:
		return invalid("invalid_content_part", v.path+".type", "Unsupported content part type.")
	}
	err := d.object(v, known)
	if part.Type == "refusal" {
		part.Type = "text"
	}
	*dst = append(*dst, part)
	return err
}

func (d *decoder) file(dst **modality.FilePart) func(value) error {
	return func(v value) error {
		file := new(modality.FilePart)
		*dst = file
		return d.object(v, fields{
			"file_id":   into(&file.FileID),
			"url":       into(&file.URL),
			"data":      base64Data(&file.Data, "invalid_file"),
			"filename":  into(&file.Filename),
			"mime_type": into(&file.MimeType),
			"citations": into(&file.Citations),
			"file_data": fileData(file),
		})
	}
}

// base64Data reads media. Clients use several variants of Base64, providers get one.
func base64Data(dst *string, code string) func(value) error {
	return func(v value) error {
		var data string
		if err := into(&data)(v); err != nil || strings.TrimSpace(data) == "" {
			return err // validation finds out if something is missing
		}
		normalized, err := datauri.NormalizeBase64(strings.TrimSpace(data))
		if err != nil {
			return invalid(code, v.path, "Field '"+v.path+"' must be a string in Base64.")
		}
		*dst = normalized
		return nil
	}
}

// fileData reads a file in the notation of OpenAI, a data URI.
func fileData(file *modality.FilePart) func(value) error {
	return func(v value) error {
		var uri string
		if err := into(&uri)(v); err != nil {
			return err
		}
		mediaType, data, err := datauri.Parse(uri)
		if err != nil {
			return invalid("invalid_file", v.path, "Field '"+v.path+"' must be a data URI such as data:application/pdf;base64,...")
		}
		file.MimeType, file.Data = mediaType, data
		return nil
	}
}

func (d *decoder) chatTool(v value, dst *[]modality.ToolDefinition) error {
	var tool modality.ToolDefinition
	err := d.object(v, fields{
		"type": into(&tool.Type),
		"function": func(v value) error {
			return d.object(v, functionDefinition(&tool.Function))
		},
		"hosted": func(v value) error {
			tool.Hosted = new(modality.HostedToolSpec)
			return d.object(v, fields{
				"name":     into(&tool.Hosted.Name),
				"provider": into(&tool.Hosted.Provider),
				"config":   into(&tool.Hosted.Config),
			})
		},
	})
	*dst = append(*dst, tool)
	return err
}

func functionDefinition(function *modality.FunctionDefinition) fields {
	return fields{
		"name":        into(&function.Name),
		"description": into(&function.Description),
		"parameters":  raw(&function.Parameters),
		"strict":      into(&function.Strict),
	}
}

func (d *decoder) responseFormat(dst **modality.ResponseFormat) func(value) error {
	return func(v value) error {
		format := new(modality.ResponseFormat)
		err := d.object(v, fields{
			"type": into(&format.Type),
			"json_schema": func(v value) error {
				format.JSONSchema = new(modality.JSONSchemaWrapper)
				return d.object(v, jsonSchema(format.JSONSchema))
			},
		})
		if format.Type != "text" { // the default
			*dst = format
		}
		return err
	}
}

func jsonSchema(schema *modality.JSONSchemaWrapper) fields {
	return fields{
		"name":        into(&schema.Name),
		"description": into(&schema.Description),
		"schema":      raw(&schema.Schema),
		"strict":      into(&schema.Strict),
	}
}

func (d *decoder) reasoning(dst **modality.ReasoningOptions) func(value) error {
	return func(v value) error {
		options := new(modality.ReasoningOptions)
		*dst = options
		return d.object(v, fields{
			"effort":          into(&options.Effort),
			"budget_tokens":   into(&options.BudgetTokens),
			"include_summary": d.only(`""`, `"none"`), // no answer has one
		})
	}
}

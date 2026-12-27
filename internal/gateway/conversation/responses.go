package conversation

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/gin-gonic/gin"
)

// Responses serves the Responses format of OpenAI.
func (h *Handler) Responses(c *gin.Context) error {
	body, err := endpoint.ReadBody(c)
	if err != nil {
		return err
	}
	in, format, err := decodeResponses(body)
	if err != nil {
		return err
	}
	return h.converse(c, format, in)
}

// responsesSurface answers in the Responses format.
type responsesSurface struct {
	settings responseSettings
}

// responseSettings are the settings of a request that its answer repeats, because the
// libraries of OpenAI count on them.
type responseSettings struct {
	Instructions *string           `json:"instructions"`
	Metadata     map[string]string `json:"metadata"`
	Temperature  *float64          `json:"temperature"`
	ToolChoice   any               `json:"tool_choice"`
	Tools        []responseTool    `json:"tools"`
	TopP         *float64          `json:"top_p"`
}

type responseTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

func settingsOf(request *modality.ChatRequest, instructions string) responseSettings {
	settings := responseSettings{
		Metadata:    request.Metadata,
		Temperature: request.Temperature,
		ToolChoice:  "auto",
		Tools:       make([]responseTool, len(request.Tools)),
		TopP:        request.TopP,
	}
	if instructions != "" {
		settings.Instructions = &instructions
	}
	if settings.Metadata == nil {
		settings.Metadata = map[string]string{}
	}
	for i, tool := range request.Tools {
		if tool.Hosted != nil {
			settings.Tools[i] = responseTool{Type: tool.Hosted.Name}
			continue
		}
		settings.Tools[i] = responseTool{
			Type:        "function",
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			Parameters:  chattools.Parameters(tool.Function.Parameters),
			Strict:      &tool.Function.Strict,
		}
	}
	if len(request.ToolChoice) > 0 {
		settings.ToolChoice = request.ToolChoice
		var named struct{ Function struct{ Name string } }
		if json.Unmarshal(request.ToolChoice, &named) == nil {
			settings.ToolChoice = responseTool{Type: "function", Name: named.Function.Name}
		}
	}
	return settings
}

func (responsesSurface) name() string { return "responses" }

func (responsesSurface) native(adapter modality.ChatAdapter) *nativeMethods {
	if speaker, ok := adapter.(modality.NativeResponsesAdapter); ok {
		return &nativeMethods{complete: speaker.CreateResponse, stream: speaker.StreamResponse}
	}
	return nil
}

func (s responsesSurface) render(a *answer) (any, error) {
	response := s.newResponse(a)
	response.finish(transcribe(a.response), a.usage)
	return response, nil
}

func (s responsesSurface) stream(a *answer, out *sink) streamWriter {
	w := &responseWriter{out: out, response: s.newResponse(a)}
	w.answer.listener = w
	return w
}

// openAIResponse is an answer in the Responses format.
type openAIResponse struct {
	ID                string             `json:"id"`
	Object            string             `json:"object"`
	CreatedAt         int64              `json:"created_at"`
	Status            string             `json:"status"`
	Error             *struct{}          `json:"error"` // always null, because a failure is not sent as a response
	IncompleteDetails *incompleteDetails `json:"incomplete_details"`
	Model             string             `json:"model"`
	Output            []any              `json:"output"` // of outputMessage and outputCall
	OutputText        string             `json:"output_text,omitempty"`
	ParallelToolCalls bool               `json:"parallel_tool_calls"`
	Store             bool               `json:"store"`
	Usage             *responseUsage     `json:"usage"`
	responseSettings

	answerID string
}

type incompleteDetails struct {
	Reason string `json:"reason"`
}

type outputMessage struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Status  string          `json:"status"`
	Role    string          `json:"role"`
	Content []outputContent `json:"content"`
}

type outputCall struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// outputContent is a text or a refusal.
type outputContent struct {
	Type        string        `json:"type"`
	Text        *string       `json:"text,omitempty"`
	Annotations *[]annotation `json:"annotations,omitempty"`
	Logprobs    *[]struct{}   `json:"logprobs,omitempty"`
	Refusal     *string       `json:"refusal,omitempty"`
}

type annotation struct {
	Type       string `json:"type"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
}

type responseUsage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens        int `json:"output_tokens"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int                       `json:"total_tokens"`
	Source      modality.TokenCountSource `json:"source"`
}

func (s responsesSurface) newResponse(a *answer) openAIResponse {
	created := time.Now().Unix()
	if a.response != nil {
		created = a.response.Created
	}
	return openAIResponse{
		ID:                "resp_" + a.id,
		Object:            "response",
		CreatedAt:         created,
		Status:            "in_progress",
		Model:             a.model.ID,
		Output:            []any{},
		ParallelToolCalls: true,
		responseSettings:  s.settings,
		answerID:          a.id,
	}
}

// finish fills in what is known at the end of an answer.
func (r *openAIResponse) finish(t *transcript, usage modality.Usage) {
	r.Status = "completed"
	if reason := t.incomplete(); reason != "" {
		r.Status, r.IncompleteDetails = "incomplete", &incompleteDetails{Reason: reason}
	}
	for _, p := range t.parts {
		r.Output = append(r.Output, r.item(t, p))
		if p.kind == textPart {
			r.OutputText += p.text.String()
		}
	}
	usage = usage.Normalized()
	counts := &responseUsage{
		InputTokens:  usage.PromptTokens,
		OutputTokens: usage.CompletionTokens,
		TotalTokens:  usage.TotalTokens,
		Source:       usage.Source,
	}
	counts.InputTokensDetails.CachedTokens = usage.CachedInputTokens
	counts.InputTokensDetails.CacheWriteTokens = usage.CacheWrite5mTokens + usage.CacheWrite1hTokens
	counts.OutputTokensDetails.ReasoningTokens = usage.ReasoningTokens
	r.Usage = counts
}

// item returns a part that has ended as an output item.
func (r *openAIResponse) item(t *transcript, p *part) any {
	status := "completed"
	if !t.whole(p) {
		status = "incomplete"
	}
	if p.kind == callPart {
		return outputCall{ID: r.itemID(p), Type: "function_call", Status: status, CallID: p.id, Name: p.name, Arguments: p.text.String()}
	}
	return outputMessage{ID: r.itemID(p), Type: "message", Status: status, Role: "assistant", Content: []outputContent{t.content(p)}}
}

func (r *openAIResponse) itemID(p *part) string {
	if p.kind == callPart {
		return fmt.Sprintf("fc_%s_%d", r.answerID, p.index)
	}
	return fmt.Sprintf("msg_%s_%d", r.answerID, p.index)
}

// content returns a text or a refusal as the content of its message. The sources of
// an answer are noted at the end of its last text, because providers do not say
// which words they belong to.
func (t *transcript) content(p *part) outputContent {
	text := p.text.String()
	if p.kind == refusalPart {
		return outputContent{Type: "refusal", Refusal: &text}
	}
	annotations := []annotation{}
	isLast := t.isLastText(p)
	for _, citation := range t.citations {
		if isLast && citation.URL != "" {
			end := len([]rune(text))
			annotations = append(annotations, annotation{Type: "url_citation", URL: citation.URL, Title: citation.Title, StartIndex: end, EndIndex: end})
		}
	}
	return outputContent{Type: "output_text", Text: &text, Annotations: &annotations, Logprobs: &[]struct{}{}}
}

// responsesReader reads a request in the Responses format. Polaris has always taken
// messages and tools in the notation of Chat Completions here as well.
type responsesReader struct {
	decoder
	foreign bool // the request uses that other notation
}

func decodeResponses(body []byte) (*parsed, responsesSurface, error) {
	r := &responsesReader{source: "openai.responses"}
	request := new(modality.ChatRequest)
	var instructions, user, safetyID string
	err := r.decode(body, fields{
		"model":             into(&request.Model),
		"routing":           r.routing(&request.Routing),
		"input":             r.input(&request.Messages),
		"instructions":      into(&instructions),
		"max_output_tokens": tokenLimit(&request.MaxTokens),
		"temperature":       into(&request.Temperature),
		"top_p":             into(&request.TopP),
		"stream":            into(&request.Stream),
		"stream_options": func(v value) error {
			return r.object(v, fields{"include_obfuscation": r.unless("false")})
		},
		"tools":       r.list(func(v value) error { return r.tool(v, &request.Tools) }),
		"tool_choice": r.toolChoice(&request.ToolChoice),
		"text": func(v value) error {
			return r.object(v, fields{"format": r.textFormat(&request.ResponseFormat), "verbosity": r.unless(`"medium"`)})
		},
		"reasoning": func(v value) error {
			return r.object(v, fields{"effort": into(&reasoning(request).Effort), "summary": r.native, "generate_summary": r.native})
		},
		"metadata":            into(&request.Metadata),
		"user":                into(&user),
		"include":             r.list(r.include),
		"prompt_cache_key":    r.native,
		"safety_identifier":   into(&safetyID),
		"truncation":          r.unless(`"disabled"`),
		"parallel_tool_calls": r.unless("true"),
		"background":          r.only("false"),
		"store":               r.only("false"),
		"service_tier":        r.only(`"auto"`, `"default"`),
		"top_logprobs":        r.only("0"),
	})
	format := responsesSurface{settings: settingsOf(request, instructions)}
	if err != nil {
		return nil, format, err
	}
	if len(request.Messages) == 0 {
		return nil, format, invalid("missing_input", "input", "Field 'input' is required.")
	}
	if err := setUser(request, user, safetyID); err != nil {
		return nil, format, err
	}
	if instructions != "" {
		request.Messages = slices.Insert(request.Messages, 0, modality.ChatMessage{Role: "system", Content: modality.NewTextContent(instructions)})
	}
	in := &parsed{request: request, nativeOnly: r.lossless()}
	if !r.foreign {
		in.native = withoutRouting(body)
	}
	return in, format, nil
}

func (r *responsesReader) input(dst *[]modality.ChatMessage) func(value) error {
	return func(v value) error {
		switch v.kind() {
		case '"':
			var text string
			err := into(&text)(v)
			*dst = []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent(text)}}
			return err
		case '{':
			r.foreign = true
			return r.chatMessage(v, dst)
		case '[':
			return r.list(func(v value) error { return r.item(v, dst) })(v)
		default:
			return invalid("invalid_input", "input", "Field 'input' must be a string, a message, or an array of input items.")
		}
	}
}

func (r *responsesReader) item(v value, dst *[]modality.ChatMessage) error {
	if v.kind() != '{' {
		return v.mustBe("an object")
	}
	switch v.text("type") {
	case "", "message":
		return r.message(v, dst)
	case "function_call":
		call := modality.ToolCall{Type: "function"}
		err := r.object(v, fields{
			"type": skip, "id": skip, "status": skip,
			"call_id":   into(&call.ID),
			"name":      into(&call.Function.Name),
			"arguments": arguments(&call.Function.Arguments),
		})
		addCall(dst, call)
		return err
	case "function_call_output":
		result := modality.ChatMessage{Role: "tool", Content: modality.NewTextContent("")}
		err := r.object(v, fields{
			"type": skip, "id": skip, "status": skip,
			"call_id": into(&result.ToolCallID),
			"output":  r.output(&result.Content),
		})
		*dst = append(*dst, result)
		return err
	case "reasoning":
		r.onlyNatively(v, "reasoning_not_representable", "only a provider that speaks this format can continue from earlier reasoning")
		*dst = append(*dst, modality.ChatMessage{Role: "assistant", Content: modality.NewTextContent(string(v.raw))})
		return nil
	default:
		r.reject(v, "input_item_not_representable", "the compatibility projection does not support input items of this type")
		return nil
	}
}

// addCall adds a function call to a conversation. All that a model says and calls in one
// turn belongs into one message, because providers expect the results right behind the
// calls.
func addCall(messages *[]modality.ChatMessage, call modality.ToolCall) {
	last := len(*messages) - 1
	if last < 0 || (*messages)[last].Role != "assistant" {
		*messages = append(*messages, modality.ChatMessage{Role: "assistant"})
		last++
	}
	(*messages)[last].ToolCalls = append((*messages)[last].ToolCalls, call)
}

// addMessage adds a message to a conversation, or to the message of the same turn if an
// assistant has already called a function there.
func addMessage(messages *[]modality.ChatMessage, message modality.ChatMessage) {
	last := len(*messages) - 1
	if message.Role != "assistant" || last < 0 || len((*messages)[last].ToolCalls) == 0 {
		*messages = append(*messages, message)
		return
	}
	calling := &(*messages)[last]
	if parts := slices.Concat(partsOf(calling.Content), partsOf(message.Content)); len(parts) > 0 {
		calling.Content = contentOf(parts)
	}
}

func partsOf(content modality.MessageContent) []modality.ContentPart {
	if content.Text != nil && *content.Text != "" {
		return []modality.ContentPart{{Type: "text", Text: *content.Text}}
	}
	return content.Parts
}

// output reads the result of a function.
func (r *responsesReader) output(dst *modality.MessageContent) func(value) error {
	return func(v value) error {
		if v.kind() == '"' {
			return into(dst.Text)(v)
		}
		var parts []modality.ContentPart
		err := r.list(func(v value) error {
			if len(parts) > 0 || v.text("type") != "input_text" {
				r.onlyNatively(v, "function_output_not_representable", "the normalized result of a function is a single text")
			}
			return r.part(v, &parts)
		})(v)
		*dst = contentOf(parts)
		return err
	}
}

func (r *responsesReader) message(v value, dst *[]modality.ChatMessage) error {
	for _, name := range []string{"name", "tool_calls", "tool_call_id", "refusal", "annotations"} {
		if v.member(name).kind() != 0 {
			r.foreign = true
			return r.chatMessage(v, dst)
		}
	}
	var message modality.ChatMessage
	err := r.object(v, fields{
		"type": skip, "id": skip, "status": skip,
		"phase": r.native,
		"role":  into(&message.Role),
		"content": func(v value) error {
			if v.kind() != '[' {
				return r.chatContent(&message.Content)(v)
			}
			return r.list(func(v value) error { return r.part(v, &message.Content.Parts) })(v)
		},
	})
	if message.Role == "developer" {
		message.Role = "system"
	}
	addMessage(dst, message)
	return err
}

func (r *responsesReader) part(v value, dst *[]modality.ContentPart) error {
	if v.kind() != '{' {
		return v.mustBe("an object")
	}
	part := modality.ContentPart{Type: "text"}
	var err error
	switch v.text("type") {
	case "input_text":
		err = r.object(v, fields{"type": skip, "text": into(&part.Text)})
	case "output_text":
		err = r.object(v, fields{"type": skip, "text": into(&part.Text), "annotations": skip, "logprobs": skip})
	case "refusal":
		err = r.object(v, fields{"type": skip, "refusal": into(&part.Text)})
	case "input_image":
		image, file := new(modality.ImageURLPart), new(modality.FilePart)
		err = r.object(v, fields{"type": skip, "image_url": into(&image.URL), "detail": into(&image.Detail), "file_id": r.fileID(file)})
		part = modality.ContentPart{Type: "image_url", ImageURL: image}
		if file.FileID != "" {
			part = modality.ContentPart{Type: "file", File: file}
			if image.URL != "" {
				return invalid("invalid_image", v.path, "Field '"+v.path+"' must have either image_url or file_id.")
			}
		}
	case "input_file":
		file := new(modality.FilePart)
		err = r.object(v, fields{
			"type": skip, "detail": r.native,
			"file_id":   r.fileID(file),
			"file_url":  into(&file.URL),
			"file_data": fileData(file),
			"filename":  into(&file.Filename),
		})
		part = modality.ContentPart{Type: "file", File: file}
	default:
		r.foreign = true
		return r.chatPart(v, dst)
	}
	*dst = append(*dst, part)
	return err
}

// fileID reads the ID of a file, which is one at Polaris and not at the provider.
func (r *responsesReader) fileID(file *modality.FilePart) func(value) error {
	return func(v value) error {
		r.foreign = true
		return into(&file.FileID)(v)
	}
}

func (r *responsesReader) tool(v value, dst *[]modality.ToolDefinition) error {
	if v.kind() != '{' {
		return v.mustBe("an object")
	}
	kind := v.text("type")
	if kind == "hosted" || v.member("function").kind() != 0 {
		r.foreign = true
		return r.chatTool(v, dst)
	}
	if kind != "function" {
		r.reject(v, "tool_type_not_representable", "the compatibility projection supports function tools only")
		return nil
	}
	tool := modality.ToolDefinition{Type: "function"}
	known := functionDefinition(&tool.Function)
	known["type"] = skip
	err := r.object(v, known)
	*dst = append(*dst, tool)
	return err
}

func (r *responsesReader) toolChoice(dst *json.RawMessage) func(value) error {
	return func(v value) error {
		switch {
		case v.kind() == '"':
			return raw(dst)(v)
		case v.member("function").kind() != 0:
			r.foreign = true
			return raw(dst)(v)
		case v.text("type") != "function":
			r.reject(v, "tool_choice_not_representable", "the compatibility projection can only require a function by its name")
			return nil
		}
		var name string
		if err := r.object(v, fields{"type": skip, "name": into(&name)}); err != nil {
			return err
		}
		if strings.TrimSpace(name) == "" {
			return invalid("invalid_tool_choice", "tool_choice.name", "Named tool_choice requires name.")
		}
		var err error
		*dst, err = namedToolChoice(name)
		return err
	}
}

func (r *responsesReader) textFormat(dst **modality.ResponseFormat) func(value) error {
	return func(v value) error {
		nested := v.member("json_schema").kind() != 0
		if nested || v.text("type") != "json_schema" {
			r.foreign = r.foreign || nested
			return r.responseFormat(dst)(v)
		}
		schema := new(modality.JSONSchemaWrapper)
		*dst = &modality.ResponseFormat{Type: "json_schema", JSONSchema: schema}
		known := jsonSchema(schema)
		known["type"] = skip
		return r.object(v, known)
	}
}

// include reads the name of something that an answer has only on request.
func (r *responsesReader) include(v value) error {
	if string(v.raw) == `"reasoning.encrypted_content"` {
		return r.native(v)
	}
	r.reject(v, "unsupported_value", "the compatibility projection cannot add this to the answer")
	return nil
}

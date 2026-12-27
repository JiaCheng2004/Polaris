package conversation

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/guardrails"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

const (
	// countingTime is how long a provider may take to count. After that the caller
	// gets an estimate, which is better than a late answer.
	countingTime = 10 * time.Second
	// assumedAnswerTokens is the length of an answer that nothing limits.
	assumedAnswerTokens = 1024
)

// CountTokens tells how many tokens a conversation has before it is sent to a model.
func (h *Handler) CountTokens(c *gin.Context) error {
	body, err := endpoint.ReadBody(c)
	if err != nil {
		return err
	}
	count, err := decodeTokenCount(body)
	if err != nil {
		return err
	}
	request := count.request
	needed := requiredCapabilities(request)
	adapter, model, err := endpoint.Select(c, h.deps.Deps, endpoint.Selection{
		Endpoint:     "token counting",
		Model:        request.Model,
		Routing:      request.Routing,
		Modality:     modality.ModalityChat,
		Capabilities: needed,
		Operation:    manifest.OperationInteractionUnary,
		Features:     endpoint.Features(needed),
	}, (*provider.Registry).GetChatAdapter)
	if err != nil {
		return err
	}
	counted, err := h.countAtProvider(c, adapter, model, count)
	if err != nil {
		return err
	}
	if counted == nil {
		counted = estimateTokens(request)
	}
	c.JSON(http.StatusOK, modality.TokenCountResponse{
		Model:                model.ID,
		InputTokens:          counted.InputTokens,
		OutputTokensEstimate: endpoint.MaxOutputTokens(model, request.MaxTokens, assumedAnswerTokens),
		Source:               counted.Source,
		Notes:                slices.Concat(count.notes, counted.Notes),
	})
	return nil
}

// countAtProvider returns nil if the provider cannot count the conversation or must
// not see it.
func (h *Handler) countAtProvider(c *gin.Context, adapter modality.ChatAdapter, model provider.Model, count *tokenCount) (*modality.TokenCountResult, error) {
	counter, ok := adapter.(modality.ConversationTokenCounter)
	if !ok || count.approximate || hasAttachments(count.request) {
		return nil, nil
	}
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return nil, err
	}
	policies, err := h.policies.compile(snapshot.Config)
	if err != nil {
		return nil, err
	}
	if policies.Select(guardrails.PhaseRequest, count.request.Model, model.ID) != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), countingTime)
	defer cancel()
	outgoing := *count.request
	outgoing.Model, outgoing.Routing = model.ID, nil
	counted, err := counter.CountTokens(ctx, &outgoing)
	if err != nil {
		return nil, nil // it is reason enough for an estimate, and no more than that
	}
	return counted, nil
}

// tokenCount is a request to count tokens.
type tokenCount struct {
	request     *modality.ChatRequest
	approximate bool // the request has parts that the normalized form does not carry
	notes       []string
}

// decodeTokenCount reads a conversation in the notation of Chat Completions or as the
// input of the Responses format.
func decodeTokenCount(body []byte) (*tokenCount, error) {
	r := &responsesReader{source: "polaris.tokens.count"}
	count := &tokenCount{request: new(modality.ChatRequest)}
	var input []modality.ChatMessage
	var format string
	err := r.decode(body, fields{
		"model":               into(&count.request.Model),
		"routing":             r.routing(&count.request.Routing),
		"messages":            r.chatMessages(&count.request.Messages),
		"input":               r.input(&input),
		"tools":               r.list(func(v value) error { return r.tool(v, &count.request.Tools) }),
		"requested_interface": into(&format),
		"max_output_tokens":   tokenLimit(&count.request.MaxTokens),
	})
	switch {
	case err != nil:
		return nil, err
	case !slices.Contains([]string{"", "chat", "responses", "messages"}, format):
		return nil, invalid("invalid_requested_interface", "requested_interface", "Field 'requested_interface' must be chat, responses, or messages.")
	case len(count.request.Messages) == 0 && len(input) == 0:
		return nil, invalid("missing_input", "messages", "Field 'messages' or 'input' is required.")
	case len(count.request.Messages) > 0 && len(input) > 0:
		return nil, invalid("invalid_input", "input", "Fields 'messages' and 'input' must not be combined.")
	case len(input) > 0:
		count.request.Messages = input
		count.notes = append(count.notes, "input was normalized into Polaris conversation messages before token counting")
	}
	count.approximate = r.lossless() != nil
	return count, validate(count.request)
}

// estimateTokens guesses how many tokens a conversation has.
func estimateTokens(request *modality.ChatRequest) *modality.TokenCountResult {
	result := &modality.TokenCountResult{
		Source: modality.TokenCountSourceEstimated,
		Notes:  []string{"provider token counts are unavailable for this endpoint; Polaris returned an estimate"},
	}
	media := false
	for _, message := range request.Messages {
		result.InputTokens += 4 + textTokens(message.Role) + textTokens(message.Name) + textTokens(message.ToolCallID)
		if message.Content.Text != nil {
			result.InputTokens += textTokens(*message.Content.Text)
		}
		for _, part := range message.Content.Parts {
			result.InputTokens += textTokens(part.Text) + mediaTokens(part)
			media = media || part.Type != "text"
		}
		for _, call := range message.ToolCalls {
			result.InputTokens += 8 + textTokens(call.ID) + textTokens(call.Function.Name) + textTokens(call.Function.Arguments)
		}
	}
	for _, tool := range request.Tools {
		result.InputTokens += 8 + textTokens(tool.Function.Name) + textTokens(tool.Function.Description) + textTokens(string(tool.Function.Parameters))
	}
	if media {
		result.Notes = append(result.Notes, "multimodal content uses coarse token estimation heuristics")
	}
	return result
}

// textTokens counts three characters or one word as a token, whichever gives more.
func textTokens(text string) int {
	text = strings.TrimSpace(text)
	return max(len(strings.Fields(text)), (utf8.RuneCountInString(text)+2)/3)
}

// mediaTokens guesses from the size of the data, or assumes a small picture.
func mediaTokens(part modality.ContentPart) int {
	const unknownSize = 256
	bySize := func(bytes, perToken, most int) int { return min(max(bytes/perToken, 64), most) }
	switch {
	case part.ImageURL != nil && strings.HasPrefix(part.ImageURL.URL, "data:"):
		return bySize(len(part.ImageURL.URL), 256, 2048)
	case part.InputAudio != nil:
		return bySize(len(part.InputAudio.Data), 128, 4096)
	case part.Type == "text":
		return 0
	}
	if file := part.Attachment(); file != nil && file.Data != "" {
		return bySize(len(file.Data), 256, 1<<20)
	}
	return unknownSize
}

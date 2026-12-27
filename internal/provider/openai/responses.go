package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/nativejson"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

func (a *ChatAdapter) CreateResponse(ctx context.Context, raw json.RawMessage, canonicalModel string) (*modality.NativeJSONResponse, error) {
	payload, err := nativeRequest(raw, core.ProviderModelName(canonicalModel, a.model))
	if err != nil {
		return nil, err
	}

	var response json.RawMessage
	result := &modality.NativeJSONResponse{Model: canonicalModel}
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/responses", payload, &response, func() error {
		var document struct {
			ID     string                  `json:"id"`
			Object string                  `json:"object"`
			Status string                  `json:"status"`
			Output []json.RawMessage       `json:"output"`
			Usage  *responsesUsage         `json:"usage"`
			Error  *openaicompat.WireError `json:"error"`
		}
		if err := json.Unmarshal(response, &document); err != nil {
			return invalidResponse("returned an invalid Responses payload.")
		}
		if document.Error != nil {
			return document.Error.Reported(a.client.ProviderName())
		}
		if strings.TrimSpace(document.ID) == "" || document.Object != "response" || document.Output == nil {
			return invalidResponse("returned an incomplete Responses payload.")
		}
		switch document.Status {
		case "completed", "failed", "incomplete", "in_progress", "queued":
		default:
			return invalidResponse("returned a Responses payload with an invalid status.")
		}
		var err error
		if result.Usage, err = document.Usage.reported(); err != nil {
			return err
		}
		result.Payload, err = nativejson.ReplaceModel(response, "response", canonicalModel)
		return err
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	return result, nil
}

func (a *ChatAdapter) StreamResponse(ctx context.Context, raw json.RawMessage, canonicalModel string) (<-chan modality.NativeJSONStreamEvent, error) {
	payload, err := nativeRequest(raw, core.ProviderModelName(canonicalModel, a.model))
	if err != nil {
		return nil, err
	}

	resp, err := a.client.Stream(ctx, http.MethodPost, "/responses", payload, transport.WithRetryable())
	if err != nil {
		return nil, err
	}

	return streaming.Decode(ctx, a.client.ProviderName(), resp.Body, modality.FailedEvent, func(dst chan<- modality.NativeJSONStreamEvent) error {
		return decodeResponsesStream(ctx, a.client.ProviderName(), resp.Body, canonicalModel, dst)
	}), nil
}

func decodeResponsesStream(ctx context.Context, provider string, r io.Reader, canonicalModel string, dst chan<- modality.NativeJSONStreamEvent) error {
	complete, err := streaming.ReadEvents(provider, r, func(_ string, data []byte) (bool, error) {
		event, err := readEvent(provider, data)
		if err != nil {
			return false, err
		}
		rewritten, err := nativejson.ReplaceModel(data, "response", canonicalModel)
		if err != nil {
			return false, streaming.Malformed(provider, err)
		}
		terminal := event.Type == "response.completed" || event.Type == "response.incomplete"
		return terminal, streaming.Send(ctx, dst, modality.NativeJSONStreamEvent{
			Event:   event.Type,
			Payload: rewritten,
			Model:   canonicalModel,
			Usage:   event.Usage,
		})
	})
	if err != nil || complete {
		return err
	}
	return streaming.Incomplete(provider)
}

// responsesEvent is what Polaris has to know of every event of a stream.
type responsesEvent struct {
	Type  string
	Usage *modality.Usage
}

// readEvent returns an error for the events that report a failure.
func readEvent(provider string, data []byte) (responsesEvent, error) {
	if string(data) == "[DONE]" {
		return responsesEvent{}, streaming.Incomplete(provider)
	}
	var wire struct {
		Type     string `json:"type"`
		Response struct {
			Usage *responsesUsage         `json:"usage"`
			Error *openaicompat.WireError `json:"error"`
		} `json:"response"`
		Error *openaicompat.WireError `json:"error"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return responsesEvent{}, streaming.Malformed(provider, err)
	}
	switch {
	case wire.Error != nil:
		return responsesEvent{}, wire.Error.Reported(provider)
	case wire.Type == "error":
		// The Responses API puts the error's members on the event itself.
		flat := &openaicompat.WireError{}
		_ = json.Unmarshal(data, flat)
		flat.Type = ""
		return responsesEvent{}, flat.Reported(provider)
	case wire.Type == "response.failed":
		return responsesEvent{}, failure(provider, wire.Response.Error)
	}
	usage, err := wire.Response.Usage.reported()
	return responsesEvent{Type: wire.Type, Usage: usage}, err
}

// failure returns the error of a failed response, which may not say what it was.
func failure(provider string, reported *openaicompat.WireError) error {
	if reported == nil {
		reported = &openaicompat.WireError{}
	}
	return reported.Reported(provider)
}

// nativeRequest fits a client's Responses request to the provider. OpenAI keeps
// every response unless told otherwise, but Polaris lets no client refer to a
// stored one, so keeping it would only retain their data.
func nativeRequest(raw json.RawMessage, model string) (json.RawMessage, error) {
	payload, err := nativejson.SetModel(raw, model, map[string]json.RawMessage{"store": json.RawMessage("false")})
	if err != nil {
		return nil, apierror.InvalidRequest("invalid_json", "", "Request body must be a valid JSON object.")
	}
	return payload, nil
}

type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"` // for both lifetimes
		CacheWrites      struct {
			For12Hours int `json:"ttl_12h_tokens"`
		} `json:"cache_write_tokens_details"`
	} `json:"input_tokens_details"`
	OutputTokens        int `json:"output_tokens"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int `json:"total_tokens"`
}

// reported returns the usage, or nil when the provider has reported none yet.
func (u *responsesUsage) reported() (*modality.Usage, error) {
	if u == nil || u.InputTokens == 0 && u.OutputTokens == 0 && u.TotalTokens == 0 {
		return nil, nil
	}
	input := u.InputTokensDetails
	longWrites := input.CacheWrites.For12Hours
	shortWrites := input.CacheWriteTokens - longWrites
	if min(u.InputTokens, u.OutputTokens, u.TotalTokens, input.CachedTokens, shortWrites, longWrites, u.OutputTokensDetails.ReasoningTokens) < 0 {
		return nil, invalidResponse("returned negative usage counters.")
	}
	return &modality.Usage{
		PromptTokens:      u.InputTokens,
		CompletionTokens:  u.OutputTokens,
		TotalTokens:       max(u.TotalTokens, u.InputTokens+u.OutputTokens),
		CachedInputTokens: input.CachedTokens,
		// The two lifetimes that Polaris counts have Anthropic's names. OpenAI's are
		// 30 minutes and 12 hours.
		CacheWrite5mTokens: shortWrites,
		CacheWrite1hTokens: longWrites,
		ReasoningTokens:    u.OutputTokensDetails.ReasoningTokens,
		Source:             modality.TokenCountSourceProviderReported,
	}, nil
}

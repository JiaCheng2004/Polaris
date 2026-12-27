package anthropic

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/nativejson"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// CreateMessage forwards a Messages request body with only its model replaced.
func (a *ChatAdapter) CreateMessage(ctx context.Context, raw json.RawMessage, canonicalModel string, betas []string) (*modality.NativeJSONResponse, error) {
	payload, err := a.nativeRequest(raw, canonicalModel)
	if err != nil {
		return nil, err
	}
	var response json.RawMessage
	result := &modality.NativeJSONResponse{Model: canonicalModel}
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/v1/messages", payload, &response, func() error {
		var parsed struct {
			ID      string            `json:"id"`
			Type    string            `json:"type"`
			Role    string            `json:"role"`
			Content []json.RawMessage `json:"content"`
			Usage   usage             `json:"usage"`
		}
		if json.Unmarshal(response, &parsed) != nil {
			return apierror.InvalidResponse("Anthropic returned an invalid message.")
		}
		// Content must be present but may be empty: a model can end its turn, or
		// decline, without output.
		if strings.TrimSpace(parsed.ID) == "" || parsed.Type != "message" || parsed.Role != "assistant" || parsed.Content == nil {
			return apierror.InvalidResponse("Anthropic returned an incomplete message.")
		}
		if parsed.Usage.negative() {
			return apierror.InvalidResponse("Anthropic returned negative usage counters.")
		}
		result.Usage = parsed.Usage.reported()
		var err error
		result.Payload, err = nativejson.ReplaceModel(response, "message", canonicalModel)
		return err
	}, transport.WithRetryable(), withBetas(betas...)); err != nil {
		return nil, err
	}
	return result, nil
}

// StreamMessage is CreateMessage for a streamed answer.
func (a *ChatAdapter) StreamMessage(ctx context.Context, raw json.RawMessage, canonicalModel string, betas []string) (<-chan modality.NativeJSONStreamEvent, error) {
	payload, err := a.nativeRequest(raw, canonicalModel)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, http.MethodPost, "/v1/messages", payload, transport.WithRetryable(), withBetas(betas...))
	if err != nil {
		return nil, err
	}
	return streaming.Decode(ctx, a.client.ProviderName(), resp.Body, modality.FailedEvent, func(dst chan<- modality.NativeJSONStreamEvent) error {
		return decodeNativeStream(ctx, resp.Body, canonicalModel, dst)
	}), nil
}

func (a *ChatAdapter) nativeRequest(raw json.RawMessage, canonicalModel string) (json.RawMessage, error) {
	payload, err := nativejson.SetModel(raw, a.wireModel(canonicalModel), nil)
	if err != nil {
		return nil, apierror.InvalidRequest("invalid_json", "", "Request body must be a valid JSON object.")
	}
	return payload, nil
}

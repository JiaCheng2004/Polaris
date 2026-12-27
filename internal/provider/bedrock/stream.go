package bedrock

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/aws"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

func decodeStream(ctx context.Context, r io.Reader, model string, dst chan<- modality.ChatChunk) error {
	state := streamState{
		created:     time.Now().Unix(),
		model:       model,
		toolIndexes: map[int]int{},
	}
	err := aws.DecodeEventStream(r, func(message aws.Message) error {
		if name := message.Exception(); name != "" {
			return streamException(name, message)
		}
		chunk, err := state.consume(message.Event(), message.Payload)
		if err != nil || chunk == nil {
			return err
		}
		return streaming.Send(ctx, dst, *chunk)
	})
	if err != nil {
		return err
	}
	if !state.stopped {
		return streaming.Incomplete(providerName)
	}
	return nil
}

// streamState folds ConverseStream events into chat chunks.
type streamState struct {
	created int64
	model   string
	stopped bool
	// toolIndexes maps a tool-use content block to its position among the calls.
	toolIndexes map[int]int
}

func (s *streamState) consume(event string, payload []byte) (*modality.ChatChunk, error) {
	decode := func(target any) error {
		if err := json.Unmarshal(payload, target); err != nil {
			return streaming.Malformed(providerName, err)
		}
		return nil
	}

	switch event {
	case "messageStart":
		return s.chunk(modality.ChatDelta{Role: "assistant"}), nil
	case "contentBlockStart":
		var block struct {
			Index int `json:"contentBlockIndex"`
			Start struct {
				ToolUse *struct {
					Name      string `json:"name"`
					ToolUseID string `json:"toolUseId"`
				} `json:"toolUse"`
			} `json:"start"`
		}
		if err := decode(&block); err != nil || block.Start.ToolUse == nil {
			return nil, err
		}
		index := len(s.toolIndexes)
		s.toolIndexes[block.Index] = index
		return s.chunk(modality.ChatDelta{ToolCalls: []modality.ToolCallDelta{{
			Index:    index,
			ID:       block.Start.ToolUse.ToolUseID,
			Type:     "function",
			Function: modality.ToolCallFunctionDelta{Name: block.Start.ToolUse.Name},
		}}}), nil
	case "contentBlockDelta":
		var block struct {
			Index int `json:"contentBlockIndex"`
			Delta struct {
				Text    string `json:"text"`
				ToolUse *struct {
					Input string `json:"input"`
				} `json:"toolUse"`
			} `json:"delta"`
		}
		if err := decode(&block); err != nil {
			return nil, err
		}
		if block.Delta.Text != "" {
			return s.chunk(modality.ChatDelta{Content: block.Delta.Text}), nil
		}
		index, isToolCall := s.toolIndexes[block.Index]
		if !isToolCall || block.Delta.ToolUse == nil || block.Delta.ToolUse.Input == "" {
			return nil, nil
		}
		return s.chunk(modality.ChatDelta{ToolCalls: []modality.ToolCallDelta{{
			Index:    index,
			Function: modality.ToolCallFunctionDelta{Arguments: block.Delta.ToolUse.Input},
		}}}), nil
	case "messageStop":
		var stop struct {
			StopReason string `json:"stopReason"`
		}
		if err := decode(&stop); err != nil {
			return nil, err
		}
		s.stopped = true
		chunk := s.chunk(modality.ChatDelta{})
		reason := finishReason(stop.StopReason)
		chunk.Choices[0].FinishReason = &reason
		return chunk, nil
	case "metadata":
		var metadata struct {
			Usage usage `json:"usage"`
		}
		if err := decode(&metadata); err != nil {
			return nil, err
		}
		if metadata.Usage.negative() {
			return nil, apierror.InvalidResponse("Amazon Bedrock returned negative usage counters.")
		}
		chunk := s.chunk(modality.ChatDelta{})
		chunk.Choices = []modality.ChatChunkChoice{}
		reported := metadata.Usage.canonical()
		chunk.Usage = &reported
		return chunk, nil
	default:
		return nil, nil
	}
}

func (s *streamState) chunk(delta modality.ChatDelta) *modality.ChatChunk {
	return &modality.ChatChunk{
		Object:  "chat.completion.chunk",
		Created: s.created,
		Model:   s.model,
		Choices: []modality.ChatChunkChoice{{Delta: delta}},
	}
}

// streamException maps an in-band exception to the status the same failure has
// before streaming, so both take the same retry and fallback path.
func streamException(name string, message aws.Message) error {
	status := http.StatusBadGateway
	switch strings.ToLower(name) {
	case "validationexception":
		status = http.StatusBadRequest
	case "throttlingexception":
		status = http.StatusTooManyRequests
	case "serviceunavailableexception":
		status = http.StatusServiceUnavailable
	}
	var exception struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(message.Payload, &exception)
	return apierror.ProviderAPIError(providerName, status, apierror.ProviderErrorDetails{
		Message: core.FirstNonEmpty(exception.Message, message.Headers[":error-message"]),
	})
}

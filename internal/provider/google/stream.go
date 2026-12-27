package google

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/googlerpc"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

func decodeStream(ctx context.Context, body io.Reader, model string, dst chan<- modality.ChatChunk) error {
	state := streamState{created: time.Now().Unix(), model: model}
	if _, err := streaming.ReadEvents(providerName, body, func(_ string, data []byte) (bool, error) {
		var event struct {
			generateResponse
			Error *googlerpc.Status `json:"error"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return false, streaming.Malformed(providerName, err)
		}
		if event.Error != nil {
			return false, event.Error.Reported(providerName)
		}
		chunk := state.consume(&event.generateResponse)
		if chunk == nil {
			return false, nil
		}
		return false, streaming.Send(ctx, dst, *chunk)
	}); err != nil {
		return err
	}
	last, err := state.finish()
	if err != nil {
		return err
	}
	return streaming.Send(ctx, dst, *last)
}

// streamState folds partial responses into chat chunks. Each of them reports the
// usage so far, and may repeat the finish reason, so the last one counts.
type streamState struct {
	id           string
	created      int64
	model        string
	started      bool
	calls        int
	usage        *usageMetadata
	finishReason string
	grounding    *groundingMetadata
}

func (s *streamState) consume(response *generateResponse) *modality.ChatChunk {
	s.id = core.FirstNonEmpty(s.id, response.ID)
	answer := response.answer()
	s.finishReason = core.FirstNonEmpty(answer.FinishReason, s.finishReason)
	if response.Usage != nil {
		s.usage = response.Usage
	}
	if answer.Grounding != nil {
		s.grounding = answer.Grounding
	}
	text, calls := answer.output()
	if text == "" && len(calls) == 0 {
		return nil
	}
	delta := modality.ChatDelta{Content: text}
	for _, call := range calls {
		delta.ToolCalls = append(delta.ToolCalls, modality.ToolCallDelta{
			Index:        s.calls,
			ID:           call.ID,
			Type:         call.Type,
			Function:     modality.ToolCallFunctionDelta(call.Function),
			ExtraContent: call.ExtraContent,
		})
		s.calls++
	}
	return s.chunk(modality.ChatChunkChoice{Delta: delta})
}

func (s *streamState) finish() (*modality.ChatChunk, error) {
	if s.finishReason == "" {
		return nil, streaming.Incomplete(providerName)
	}
	reason, err := finishReason(s.finishReason, s.calls > 0)
	if err != nil {
		return nil, err
	}
	usage, err := s.usage.canonical()
	if err != nil {
		return nil, err
	}
	chunk := s.chunk(modality.ChatChunkChoice{FinishReason: &reason, Citations: s.grounding.citations()})
	chunk.Usage = &usage
	return chunk, nil
}

func (s *streamState) chunk(choice modality.ChatChunkChoice) *modality.ChatChunk {
	if !s.started {
		s.started = true
		choice.Delta.Role = "assistant"
	}
	return &modality.ChatChunk{
		ID:      s.id,
		Object:  "chat.completion.chunk",
		Created: s.created,
		Model:   s.model,
		Choices: []modality.ChatChunkChoice{choice},
	}
}

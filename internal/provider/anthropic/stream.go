package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/nativejson"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
)

func decodeStream(ctx context.Context, body io.Reader, model string, dst chan<- modality.ChatChunk) error {
	state := streamState{model: model, created: time.Now().Unix(), toolIndexes: map[int]int{}}
	complete, err := streaming.ReadEvents("Anthropic", body, func(name string, data []byte) (bool, error) {
		chunk, done, err := state.consume(name, data)
		if err != nil || chunk == nil {
			return done, err
		}
		return done, streaming.Send(ctx, dst, *chunk)
	})
	if err != nil || complete {
		return err
	}
	return streaming.Incomplete("Anthropic")
}

// streamState folds the block-structured stream into chat chunks.
type streamState struct {
	model      string
	id         string
	created    int64
	usage      usage
	stopReason string
	started    bool
	// toolIndexes maps a tool_use content block to its position among the tool
	// calls. Provider-executed tool blocks are absent, so their input deltas are
	// never mistaken for the arguments of a call the client must run.
	toolIndexes map[int]int
	citations   []modality.Citation
}

type streamEvent struct {
	Index   int `json:"index"`
	Message struct {
		ID    string `json:"id"`
		Usage usage  `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta struct {
		Type        string          `json:"type"`
		Text        string          `json:"text"`
		PartialJSON string          `json:"partial_json"`
		Citation    json.RawMessage `json:"citation"`
		StopReason  string          `json:"stop_reason"`
	} `json:"delta"`
	Usage usage `json:"usage"`
}

func (s *streamState) consume(name string, payload []byte) (chunk *modality.ChatChunk, done bool, err error) {
	switch name {
	case "message_start", "content_block_start", "content_block_delta", "message_delta":
	case "message_stop":
		return s.finish(), true, nil
	case "error":
		return nil, false, reportedError(payload)
	default:
		return nil, false, nil
	}
	var event streamEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil, false, streaming.Malformed("Anthropic", err)
	}
	s.usage.merge(event.Message.Usage)
	s.usage.merge(event.Usage)

	var delta modality.ChatDelta
	switch name {
	case "message_start":
		s.id = event.Message.ID
		return nil, false, nil
	case "message_delta":
		if event.Delta.StopReason != "" {
			s.stopReason = event.Delta.StopReason
		}
		return nil, false, nil
	case "content_block_start":
		switch event.ContentBlock.Type {
		case "text":
			delta.Content = event.ContentBlock.Text
		case "tool_use":
			index := len(s.toolIndexes)
			s.toolIndexes[event.Index] = index
			delta.ToolCalls = []modality.ToolCallDelta{{
				Index:    index,
				ID:       event.ContentBlock.ID,
				Type:     "function",
				Function: modality.ToolCallFunctionDelta{Name: event.ContentBlock.Name},
			}}
		}
	case "content_block_delta":
		switch event.Delta.Type {
		case "text_delta":
			delta.Content = event.Delta.Text
		case "citations_delta":
			if citation, ok := parseCitation(event.Delta.Citation); ok {
				s.citations = append(s.citations, citation)
			}
		case "input_json_delta":
			index, isToolCall := s.toolIndexes[event.Index]
			if isToolCall && event.Delta.PartialJSON != "" {
				delta.ToolCalls = []modality.ToolCallDelta{{
					Index:    index,
					Function: modality.ToolCallFunctionDelta{Arguments: event.Delta.PartialJSON},
				}}
			}
		}
	}
	// The first block always yields a chunk, which announces the role; later ones
	// only when they tell the client something.
	if s.started && delta.Content == "" && len(delta.ToolCalls) == 0 {
		return nil, false, nil
	}
	return s.chunk(delta), false, nil
}

func (s *streamState) finish() *modality.ChatChunk {
	chunk := s.chunk(modality.ChatDelta{})
	reason := finishReason(s.stopReason)
	chunk.Choices[0].FinishReason = &reason
	chunk.Choices[0].Citations = s.citations
	usage := s.usage.normalized()
	chunk.Usage = &usage
	return chunk
}

func (s *streamState) chunk(delta modality.ChatDelta) *modality.ChatChunk {
	if !s.started {
		s.started = true
		delta.Role = "assistant"
	}
	return &modality.ChatChunk{
		ID:      s.id,
		Object:  "chat.completion.chunk",
		Created: s.created,
		Model:   s.model,
		Choices: []modality.ChatChunkChoice{{Delta: delta}},
	}
}

// decodeNativeStream forwards events unchanged except for the model name.
func decodeNativeStream(ctx context.Context, body io.Reader, model string, dst chan<- modality.NativeJSONStreamEvent) error {
	var total usage
	complete, err := streaming.ReadEvents("Anthropic", body, func(name string, data []byte) (bool, error) {
		switch name {
		case "ping":
			return false, nil
		case "error":
			return false, reportedError(data)
		}
		var event streamEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return false, streaming.Malformed("Anthropic", err)
		}
		total.merge(event.Message.Usage)
		total.merge(event.Usage)
		rewritten, err := nativejson.ReplaceModel(data, "message", model)
		if err != nil {
			return false, streaming.Malformed("Anthropic", err)
		}
		return name == "message_stop", streaming.Send(ctx, dst, modality.NativeJSONStreamEvent{
			Event:   name,
			Payload: rewritten,
			Model:   model,
			Usage:   total.reported(),
		})
	})
	if err != nil || complete {
		return err
	}
	return streaming.Incomplete("Anthropic")
}

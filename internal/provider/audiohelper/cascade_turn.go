package audiohelper

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

// audioChunkBytes is one second of client audio.
const audioChunkBytes = ClientSampleRateHz * bytesPerSample

// cascadeTurn is one response, from its request to its last event.
type cascadeTurn struct {
	id       string
	ctx      context.Context
	stop     context.CancelFunc
	settings modality.AudioSessionConfig
	history  []modality.ChatMessage
	input    turnInput

	// The session's lock guards these.
	usage    modality.AudioUsage    // empty if nobody knows what the turn has used
	exchange []modality.ChatMessage // the question and, once known, its answer
}

// unused is the usage of a turn as long as no model has worked for it.
var unused = modality.AudioUsage{Source: modality.TokenCountSourceProviderReported}

// respond takes turn through its steps and reports each result once it is known.
func (s *cascadeSession) respond(turn *cascadeTurn) error {
	question, err := turn.input.messages(turn.ctx)
	if err != nil {
		return err
	}
	s.emit(turn, modality.AudioServerEvent{Type: modality.AudioServerEventResponseCreated})

	reply, complete, err := s.answer(turn, question)
	if err != nil {
		return err
	}
	s.emit(turn, modality.AudioServerEvent{Type: modality.AudioServerEventResponseTextDelta, Text: reply})
	s.emit(turn, modality.AudioServerEvent{Type: modality.AudioServerEventResponseTextDone, Text: reply})
	s.emit(turn, modality.AudioServerEvent{Type: modality.AudioServerEventResponseTranscriptDelta, Transcript: reply})
	s.emit(turn, modality.AudioServerEvent{Type: modality.AudioServerEventResponseTranscriptDone, Transcript: reply})

	speech, err := s.speak(turn, reply)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(speech, audioChunkBytes) {
		s.emit(turn, modality.AudioServerEvent{
			Type:  modality.AudioServerEventResponseAudioDelta,
			Audio: base64.StdEncoding.EncodeToString(chunk),
		})
	}
	s.emit(turn, modality.AudioServerEvent{Type: modality.AudioServerEventResponseAudioDone})

	last := modality.AudioServerEvent{Type: modality.AudioServerEventResponseCompleted, ResponseID: turn.id}
	if !complete {
		last = ResponseIncomplete(turn.id, "max_output_tokens")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish(turn, last, true)
	return nil
}

// answer asks the chat model. It reports false if the reply hit the token limit.
func (s *cascadeSession) answer(turn *cascadeTurn, question []modality.ChatMessage) (string, bool, error) {
	messages := make([]modality.ChatMessage, 0, 1+len(turn.history)+len(question))
	if turn.settings.Instructions != "" {
		messages = append(messages, textMessage("system", turn.settings.Instructions))
	}
	messages = append(messages, turn.history...)
	messages = append(messages, question...)

	var calls execution.Calls
	s.mu.Lock()
	turn.usage = modality.AudioUsage{}
	s.mu.Unlock()
	response, err := s.options.Chat.Complete(calls.Follow(turn.ctx), &modality.ChatRequest{
		Model:     s.options.Pipeline.ChatModel,
		Messages:  messages,
		MaxTokens: turn.settings.MaxOutputTokens,
	})
	if err != nil {
		if calls.Exposure() != execution.Exposed {
			s.mu.Lock()
			turn.usage = unused
			s.mu.Unlock()
		}
		return "", false, err
	}
	if response == nil {
		return "", false, apierror.InvalidResponse("Audio chat provider returned an empty assistant response.")
	}
	reply := replyText(response)

	s.mu.Lock()
	turn.usage.InputTextTokens = response.Usage.PromptTokens
	turn.usage.CachedTextTokens = response.Usage.CachedInputTokens
	turn.usage.OutputTextTokens = response.Usage.CompletionTokens
	turn.usage.TotalTokens = response.Usage.TotalTokens
	turn.usage.Source = response.Usage.Source
	if reply != "" {
		turn.exchange = append(slices.Clone(question), textMessage("assistant", reply))
	}
	s.mu.Unlock()

	if reply == "" {
		return "", false, apierror.InvalidResponse("Audio chat provider returned an empty assistant response.")
	}
	return reply, response.Choices[0].FinishReason != "length", nil
}

// speak returns text as client audio.
func (s *cascadeSession) speak(turn *cascadeTurn, text string) ([]byte, error) {
	speech, err := s.options.Synthesize(turn.ctx, &modality.TTSRequest{
		Model:          s.options.Pipeline.TTSModel,
		Input:          text,
		Voice:          turn.settings.Voice,
		ResponseFormat: "pcm",
	})
	if err != nil {
		return nil, err
	}
	if speech == nil || len(speech.Data) < bytesPerSample {
		return nil, apierror.InvalidResponse("Audio synthesis provider returned an empty response.")
	}
	s.mu.Lock()
	turn.usage.OutputAudioSeconds = PCMSeconds(speech.Data, s.options.SynthesisRateHz)
	s.mu.Unlock()
	return NewResampler(s.options.SynthesisRateHz, ClientSampleRateHz).Resample(speech.Data), nil
}

// transcript returns the words in pcm.
func (s *cascadeSession) transcript(pcm []byte) (string, error) {
	wav, err := wavFile(pcm)
	if err != nil {
		return "", err
	}
	ctx, endScope := execution.WithChildScope(s.ctx)
	defer endScope()
	response, err := s.options.Transcribe(ctx, &modality.STTRequest{
		Model:          s.options.Pipeline.STTModel,
		File:           wav,
		Filename:       "input.wav",
		ContentType:    "audio/wav",
		ResponseFormat: "json",
	})
	if err != nil || response == nil {
		return "", err
	}
	return strings.TrimSpace(response.Text), nil
}

func withOverrides(settings modality.AudioSessionConfig, overrides *modality.AudioResponseConfig) modality.AudioSessionConfig {
	if overrides != nil {
		settings.Voice = core.FirstNonEmpty(strings.TrimSpace(overrides.Voice), settings.Voice)
		settings.Instructions = core.FirstNonEmpty(strings.TrimSpace(overrides.Instructions), settings.Instructions)
	}
	return settings
}

// replyText returns what the model said. A model that declines to answer says so
// in its refusal, which is spoken like any other reply.
func replyText(response *modality.ChatResponse) string {
	if len(response.Choices) == 0 {
		return ""
	}
	message := response.Choices[0].Message
	var texts []string
	if message.Content.Text != nil {
		texts = append(texts, *message.Content.Text)
	}
	for _, part := range message.Content.Parts {
		if part.Type == "text" && part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	return strings.TrimSpace(core.FirstNonEmpty(strings.Join(texts, "\n"), message.Refusal))
}

func textMessage(role, text string) modality.ChatMessage {
	return modality.ChatMessage{Role: role, Content: modality.NewTextContent(text)}
}

package openai

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// The commands of the Realtime API that Polaris uses.
const (
	commandUpdateSession  = "session.update"
	commandAppendAudio    = "input_audio_buffer.append"
	commandCommitAudio    = "input_audio_buffer.commit"
	commandCreateItem     = "conversation.item.create"
	commandCreateResponse = "response.create"
	commandCancelResponse = "response.cancel"
)

// openSessionID identifies the first session.update of a session.
const openSessionID = "session.open"

// realtimeCommand is an event for OpenAI. Members that are not set are left out,
// because OpenAI takes an empty voice or a pause of zero milliseconds literally.
type realtimeCommand struct {
	EventID    string           `json:"event_id"`
	Type       string           `json:"type"`
	Session    realtimeSettings `json:"session,omitzero"`
	Audio      string           `json:"audio,omitempty"`
	Item       *realtimeItem    `json:"item,omitempty"`
	Response   *realtimeRequest `json:"response,omitempty"`
	ResponseID string           `json:"response_id,omitempty"`
}

type realtimeSettings struct {
	Type             string        `json:"type"`
	Model            string        `json:"model,omitempty"`
	Instructions     string        `json:"instructions,omitempty"`
	OutputModalities []string      `json:"output_modalities,omitempty"`
	MaxOutputTokens  int           `json:"max_output_tokens,omitempty"`
	Audio            realtimeAudio `json:"audio,omitzero"`
}

type realtimeAudio struct {
	Input  realtimeInput  `json:"input,omitzero"`
	Output realtimeOutput `json:"output,omitzero"`
}

type realtimeInput struct {
	Format        realtimeFormat  `json:"format,omitzero"`
	TurnDetection json.RawMessage `json:"turn_detection,omitempty"`
}

type realtimeOutput struct {
	Format realtimeFormat `json:"format,omitzero"`
	Voice  string         `json:"voice,omitempty"`
}

type realtimeFormat struct {
	Type string `json:"type"`
	Rate int    `json:"rate,omitempty"`
}

type realtimeVoiceDetection struct {
	Type              string `json:"type"`
	SilenceDurationMS int    `json:"silence_duration_ms,omitempty"`
	PrefixPaddingMS   int    `json:"prefix_padding_ms,omitempty"`
	CreateResponse    bool   `json:"create_response"`
	InterruptResponse bool   `json:"interrupt_response"`
}

type realtimeItem struct {
	Type    string            `json:"type"`
	Role    string            `json:"role"`
	Content []realtimeContent `json:"content"`
}

type realtimeContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type realtimeRequest struct {
	Conversation     string        `json:"conversation"`
	OutputModalities []string      `json:"output_modalities"`
	Instructions     string        `json:"instructions,omitempty"`
	Audio            realtimeAudio `json:"audio,omitzero"`
}

// openSessionCommand applies all settings of a new session.
func openSessionCommand(providerModel string, settings modality.AudioSessionConfig) realtimeCommand {
	command := changeSessionCommand(settings)
	command.EventID = openSessionID
	command.Session.Model = providerModel
	command.Session.OutputModalities = []string{"audio"}
	command.Session.MaxOutputTokens = settings.MaxOutputTokens
	command.Session.Audio.Input.Format = realtimeFormat{Type: "audio/pcm", Rate: pcmSampleRateHz}
	command.Session.Audio.Output.Format = realtimeFormat{Type: "audio/pcm"}
	return command
}

// changeSessionCommand applies the settings that are set in changes. OpenAI keeps
// the others.
func changeSessionCommand(changes modality.AudioSessionConfig) realtimeCommand {
	return realtimeCommand{Type: commandUpdateSession, Session: realtimeSettings{
		Type:         "realtime",
		Instructions: changes.Instructions,
		Audio: realtimeAudio{
			Input:  realtimeInput{TurnDetection: realtimeTurnDetection(changes.TurnDetection)},
			Output: realtimeOutput{Voice: changes.Voice},
		},
	}}
}

// realtimeTurnDetection returns nothing to keep the mode as it is. OpenAI detects
// turns by default, so manual mode has to be requested with an explicit null.
func realtimeTurnDetection(detection *modality.TurnDetectionConfig) json.RawMessage {
	if detection == nil {
		return nil
	}
	if detection.Mode != modality.TurnDetectionServerVAD {
		return json.RawMessage("null")
	}
	encoded, _ := json.Marshal(realtimeVoiceDetection{
		Type:              "server_vad",
		SilenceDurationMS: detection.SilenceMS,
		PrefixPaddingMS:   detection.PrefixPaddingMS,
		CreateResponse:    true,
		InterruptResponse: true,
	})
	return encoded
}

func appendAudioCommand(pcm []byte) realtimeCommand {
	return realtimeCommand{Type: commandAppendAudio, Audio: base64.StdEncoding.EncodeToString(pcm)}
}

func createItemCommand(text string) realtimeCommand {
	return realtimeCommand{Type: commandCreateItem, Item: &realtimeItem{
		Type: "message", Role: "user", Content: []realtimeContent{{Type: "input_text", Text: text}},
	}}
}

// createResponseCommand requests one response. Voice and instructions apply to
// this response only.
func createResponseCommand(voice, instructions string) realtimeCommand {
	return realtimeCommand{Type: commandCreateResponse, Response: &realtimeRequest{
		Conversation:     "auto",
		OutputModalities: []string{"audio"},
		Instructions:     instructions,
		Audio:            realtimeAudio{Output: realtimeOutput{Voice: voice}},
	}}
}

// commandID returns an ID that names its command. OpenAI repeats the ID in the
// error that answers a command, and commandOf tells which one that was.
func commandID(command string, number int) string {
	return fmt.Sprintf("%s#%d", command, number)
}

func commandOf(id string) string {
	command, _, _ := strings.Cut(id, "#")
	return command
}

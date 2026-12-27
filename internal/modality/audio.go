package modality

import "context"

const (
	AudioFormatPCM16 = "pcm16"

	TurnDetectionManual    = "manual"
	TurnDetectionServerVAD = "server_vad"

	AudioClientEventSessionUpdate    = "session.update"
	AudioClientEventInputAudioAppend = "input_audio.append"
	AudioClientEventInputAudioCommit = "input_audio.commit"
	AudioClientEventInputText        = "input_text"
	AudioClientEventResponseCreate   = "response.create"
	AudioClientEventResponseCancel   = "response.cancel"
	AudioClientEventSessionClose     = "session.close"

	AudioServerEventSessionCreated          = "session.created"
	AudioServerEventSessionUpdated          = "session.updated"
	AudioServerEventInputAudioCommitted     = "input_audio.committed"
	AudioServerEventResponseCreated         = "response.created"
	AudioServerEventResponseAudioDelta      = "response.audio.delta"
	AudioServerEventResponseAudioDone       = "response.audio.done"
	AudioServerEventResponseTranscriptDelta = "response.transcript.delta"
	AudioServerEventResponseTranscriptDone  = "response.transcript.done"
	AudioServerEventResponseTextDelta       = "response.text.delta"
	AudioServerEventResponseTextDone        = "response.text.done"
	AudioServerEventResponseCompleted       = "response.completed"
	AudioServerEventError                   = "error"
)

// AudioAdapter uses a provider-neutral full-duplex session contract so gateway
// handlers can expose one realtime surface across different providers and
// transport implementations.
type AudioAdapter interface {
	// ValidateConfig statically validates a session config (model, credentials,
	// formats, and provider-specific constraints such as supported turn-detection
	// modes) without opening a provider connection. Session bootstrap calls this
	// instead of dialing the provider just to validate.
	ValidateConfig(cfg *AudioSessionConfig) error
	Connect(ctx context.Context, cfg *AudioSessionConfig) (AudioSession, error)
}

type AudioSession interface {
	// Send passes an event on. If it returns an error, the provider has not got the
	// event, and the session goes on without it.
	Send(event AudioClientEvent) error
	Events() <-chan AudioServerEvent
	Close() error
}

type AudioSessionConfig struct {
	Model             string               `json:"model"`
	Routing           *RoutingOptions      `json:"routing,omitempty"`
	Voice             string               `json:"voice,omitempty"`
	Instructions      string               `json:"instructions,omitempty"`
	InputAudioFormat  string               `json:"input_audio_format,omitempty"`
	OutputAudioFormat string               `json:"output_audio_format,omitempty"`
	SampleRateHz      int                  `json:"sample_rate_hz,omitempty"`
	TurnDetection     *TurnDetectionConfig `json:"turn_detection,omitempty"`
	// MaxOutputTokens is an internal, operator-certified per-response ceiling.
	// It is injected after model resolution and is never accepted from clients
	// or embedded in a session capability.
	MaxOutputTokens int `json:"-"`
}

type AudioSessionDescriptor struct {
	ID           string `json:"id"`
	Object       string `json:"object"`
	Model        string `json:"model"`
	ExpiresAt    int64  `json:"expires_at"`
	WebSocketURL string `json:"websocket_url"`
	ClientSecret string `json:"client_secret,omitempty"` // only for whoever creates the session
}

type TurnDetectionConfig struct {
	Mode            string `json:"mode"`
	SilenceMS       int    `json:"silence_ms,omitempty"`
	PrefixPaddingMS int    `json:"prefix_padding_ms,omitempty"`
}

type AudioResponseConfig struct {
	Voice        string `json:"voice,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

type AudioClientEvent struct {
	Type       string               `json:"type"`
	EventID    string               `json:"event_id,omitempty"`
	Session    *AudioSessionConfig  `json:"session,omitempty"`
	Audio      string               `json:"audio,omitempty"`
	Text       string               `json:"text,omitempty"`
	ResponseID string               `json:"response_id,omitempty"`
	Response   *AudioResponseConfig `json:"response,omitempty"`
}

type AudioServerEvent struct {
	Type       string                  `json:"type"`
	EventID    string                  `json:"event_id,omitempty"`
	Session    *AudioSessionDescriptor `json:"session,omitempty"`
	ResponseID string                  `json:"response_id,omitempty"`
	Audio      string                  `json:"audio,omitempty"`
	Text       string                  `json:"text,omitempty"`
	Transcript string                  `json:"transcript,omitempty"`
	Usage      *AudioUsage             `json:"usage,omitempty"`
	Error      *AudioError             `json:"error,omitempty"`

	// ResponseRefused marks the error with which the provider declined a request for
	// a response. Without it the gateway would wait, and charge, for a response that
	// never comes.
	ResponseRefused bool `json:"-"`
}

type AudioUsage struct {
	InputAudioSeconds  float64          `json:"input_audio_seconds,omitempty"`
	OutputAudioSeconds float64          `json:"output_audio_seconds,omitempty"`
	InputAudioTokens   int              `json:"input_audio_tokens,omitempty"`
	OutputAudioTokens  int              `json:"output_audio_tokens,omitempty"`
	CachedAudioTokens  int              `json:"cached_audio_tokens,omitempty"`
	CachedTextTokens   int              `json:"cached_text_tokens,omitempty"`
	InputTextTokens    int              `json:"input_text_tokens,omitempty"`
	OutputTextTokens   int              `json:"output_text_tokens,omitempty"`
	TotalTokens        int              `json:"total_tokens,omitempty"`
	Source             TokenCountSource `json:"source,omitempty"`
}

// Normalized is Usage.Normalized for realtime audio.
func (u AudioUsage) Normalized() AudioUsage {
	if u.Source == "" {
		u.Source = sourceOfCounts(u.InputTextTokens + u.OutputTextTokens + u.InputAudioTokens + u.OutputAudioTokens + u.TotalTokens)
	}
	return u
}

type AudioError struct {
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	Param   string `json:"param,omitempty"`
	// EventID is that of the client's event that was refused.
	EventID string `json:"event_id,omitempty"`
}

package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gorilla/websocket"
)

// AudioSessionRequest says what a model should do in a spoken conversation.
// Audio is 16-bit PCM with 16,000 samples per second and one channel, in both
// directions.
type AudioSessionRequest struct {
	Model             string              `json:"model"`
	Routing           *RoutingOptions     `json:"routing,omitempty"`
	Voice             string              `json:"voice,omitempty"`
	Instructions      string              `json:"instructions,omitempty"`
	InputAudioFormat  string              `json:"input_audio_format,omitempty"`
	OutputAudioFormat string              `json:"output_audio_format,omitempty"`
	SampleRateHz      int                 `json:"sample_rate_hz,omitempty"`
	TurnDetection     *AudioTurnDetection `json:"turn_detection,omitempty"`
}

// AudioTurnDetection says who decides when the model answers.
type AudioTurnDetection struct {
	// Mode is manual if the client asks for every answer, or server_vad if the model
	// answers when the speaker pauses. The latter is refused for the keys of a
	// project, because no budget could limit it.
	Mode            string `json:"mode"`
	SilenceMS       int    `json:"silence_ms,omitempty"`
	PrefixPaddingMS int    `json:"prefix_padding_ms,omitempty"`
}

// AudioSession can be opened until it expires. Whoever has the ClientSecret can
// use it; the event session.created comes without it.
type AudioSession struct {
	ID           string `json:"id"`
	Object       string `json:"object"`
	Model        string `json:"model"`
	ExpiresAt    int64  `json:"expires_at"`
	WebSocketURL string `json:"websocket_url"`
	ClientSecret string `json:"client_secret"`
}

// AudioClientEvent is an event for the gateway. Type says which members it has.
type AudioClientEvent struct {
	Type string `json:"type"`
	// EventID is a name of your choice. An error about the event repeats it.
	EventID    string               `json:"event_id,omitempty"`
	Session    *AudioSessionChanges `json:"session,omitempty"`
	Audio      string               `json:"audio,omitempty"` // base64
	Text       string               `json:"text,omitempty"`
	ResponseID string               `json:"response_id,omitempty"`
	Response   *AudioResponseConfig `json:"response,omitempty"`
}

// AudioSessionChanges are new settings for the rest of a session. What is empty
// stays as it is.
type AudioSessionChanges struct {
	Voice         string              `json:"voice,omitempty"`
	Instructions  string              `json:"instructions,omitempty"`
	TurnDetection *AudioTurnDetection `json:"turn_detection,omitempty"`
}

// AudioResponseConfig has settings for one answer.
type AudioResponseConfig struct {
	Voice        string `json:"voice,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

// AudioServerEvent is an event of the gateway. Type says which members it has.
type AudioServerEvent struct {
	Type       string        `json:"type"`
	EventID    string        `json:"event_id,omitempty"`
	Session    *AudioSession `json:"session,omitempty"`
	ResponseID string        `json:"response_id,omitempty"`
	Audio      string        `json:"audio,omitempty"` // base64
	Text       string        `json:"text,omitempty"`
	Transcript string        `json:"transcript,omitempty"`
	Usage      *AudioUsage   `json:"usage,omitempty"`
	Error      *AudioError   `json:"error,omitempty"`
}

// AudioUsage is what one answer has used.
type AudioUsage struct {
	InputAudioSeconds  float64 `json:"input_audio_seconds,omitempty"`
	OutputAudioSeconds float64 `json:"output_audio_seconds,omitempty"`
	InputAudioTokens   int     `json:"input_audio_tokens,omitempty"`
	OutputAudioTokens  int     `json:"output_audio_tokens,omitempty"`
	CachedAudioTokens  int     `json:"cached_audio_tokens,omitempty"`
	CachedTextTokens   int     `json:"cached_text_tokens,omitempty"`
	InputTextTokens    int     `json:"input_text_tokens,omitempty"`
	OutputTextTokens   int     `json:"output_text_tokens,omitempty"`
	TotalTokens        int     `json:"total_tokens,omitempty"`
	Source             string  `json:"source,omitempty"`
}

// AudioError says why an event was refused or why an answer did not become
// complete. Its Type is response_cancelled or response_incomplete if nothing
// failed.
type AudioError struct {
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	Param   string `json:"param,omitempty"`
	// EventID is that of your event which was refused.
	EventID string `json:"event_id,omitempty"`
}

// AudioSessionConn is the WebSocket connection of an audio session. One goroutine
// may send while another one receives.
type AudioSessionConn struct {
	conn *websocket.Conn
}

// CreateAudioSession creates an audio session.
func (c *Client) CreateAudioSession(ctx context.Context, req *AudioSessionRequest) (*AudioSession, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	var response AudioSession
	if err := c.doJSON(ctx, http.MethodPost, "/v1/realtime/sessions", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// DialAudioSession opens the WebSocket of an audio session.
func (c *Client) DialAudioSession(ctx context.Context, session *AudioSession) (*AudioSessionConn, error) {
	if session == nil {
		return nil, fmt.Errorf("session is required")
	}
	conn, err := c.dialSession(ctx, session.WebSocketURL, "/v1/realtime/sessions", session.ID, session.ClientSecret)
	if err != nil {
		return nil, fmt.Errorf("dial audio session: %w", err)
	}
	return &AudioSessionConn{conn: conn}, nil
}

// Send sends a message on the connection.
func (s *AudioSessionConn) Send(event *AudioClientEvent) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("audio session connection is not initialized")
	}
	if event == nil {
		return fmt.Errorf("event is required")
	}
	return s.conn.WriteJSON(event)
}

// Receive receives the next message from the connection.
func (s *AudioSessionConn) Receive() (*AudioServerEvent, error) {
	if s == nil || s.conn == nil {
		return nil, fmt.Errorf("audio session connection is not initialized")
	}
	var event AudioServerEvent
	if err := s.conn.ReadJSON(&event); err != nil {
		return nil, fmt.Errorf("read audio session event: %w", err)
	}
	return &event, nil
}

// Close closes the underlying connection.
func (s *AudioSessionConn) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}

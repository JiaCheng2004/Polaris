package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gorilla/websocket"
)

// StreamingTranscriptionSessionRequest says what a model should tell about live
// speech. Audio is 16-bit PCM with 16,000 samples per second and one channel.
type StreamingTranscriptionSessionRequest struct {
	Model            string          `json:"model"`
	Routing          *RoutingOptions `json:"routing,omitempty"`
	InputAudioFormat string          `json:"input_audio_format,omitempty"`
	SampleRateHz     int             `json:"sample_rate_hz,omitempty"`
	Language         string          `json:"language,omitempty"`
	InterimResults   *bool           `json:"interim_results,omitempty"`
	ReturnUtterances *bool           `json:"return_utterances,omitempty"`
}

// StreamingTranscriptionSession can be opened until it expires. Whoever has the
// ClientSecret can use it.
type StreamingTranscriptionSession struct {
	ID           string `json:"id"`
	Object       string `json:"object"`
	Model        string `json:"model"`
	ExpiresAt    int64  `json:"expires_at"`
	WebSocketURL string `json:"websocket_url"`
	ClientSecret string `json:"client_secret"`
}

// StreamingTranscriptionClientEvent is an event for the gateway. Type says
// which members it has.
type StreamingTranscriptionClientEvent struct {
	Type    string                                `json:"type"`
	EventID string                                `json:"event_id,omitempty"` // see AudioClientEvent
	Session *StreamingTranscriptionSessionChanges `json:"session,omitempty"`
	Audio   string                                `json:"audio,omitempty"` // base64
}

// StreamingTranscriptionSessionChanges are new settings for the rest of a session.
// What is empty stays as it is. The language cannot change once audio was sent.
type StreamingTranscriptionSessionChanges struct {
	Language         string `json:"language,omitempty"`
	InterimResults   *bool  `json:"interim_results,omitempty"`
	ReturnUtterances *bool  `json:"return_utterances,omitempty"`
}

// StreamingTranscriptionEvent is an event of the gateway. Type says which
// members it has.
type StreamingTranscriptionEvent struct {
	Type       string                         `json:"type"`
	EventID    string                         `json:"event_id,omitempty"`
	Session    *StreamingTranscriptionSession `json:"session,omitempty"`
	Text       string                         `json:"text,omitempty"`
	Segment    *TranscriptSegment             `json:"segment,omitempty"`
	Transcript *TranscriptionResponse         `json:"transcript,omitempty"`
	Error      *AudioError                    `json:"error,omitempty"`
}

// StreamingTranscriptionConn is the WebSocket connection of a streaming
// transcription session. One goroutine may send while another one receives.
type StreamingTranscriptionConn struct {
	conn *websocket.Conn
}

// CreateStreamingTranscriptionSession creates a streaming transcription session.
func (c *Client) CreateStreamingTranscriptionSession(ctx context.Context, req *StreamingTranscriptionSessionRequest) (*StreamingTranscriptionSession, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	var response StreamingTranscriptionSession
	if err := c.doJSON(ctx, http.MethodPost, "/v1/audio/transcriptions/stream", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// DialStreamingTranscriptionSession opens the WebSocket of a streaming
// transcription session.
func (c *Client) DialStreamingTranscriptionSession(ctx context.Context, session *StreamingTranscriptionSession) (*StreamingTranscriptionConn, error) {
	if session == nil {
		return nil, fmt.Errorf("session is required")
	}
	conn, err := c.dialSession(ctx, session.WebSocketURL, "/v1/audio/transcriptions/stream", session.ID, session.ClientSecret)
	if err != nil {
		return nil, fmt.Errorf("dial streaming transcription session: %w", err)
	}
	return &StreamingTranscriptionConn{conn: conn}, nil
}

// Send sends a message on the connection.
func (s *StreamingTranscriptionConn) Send(event *StreamingTranscriptionClientEvent) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("streaming transcription connection is not initialized")
	}
	if event == nil {
		return fmt.Errorf("event is required")
	}
	return s.conn.WriteJSON(event)
}

// Receive receives the next message from the connection.
func (s *StreamingTranscriptionConn) Receive() (*StreamingTranscriptionEvent, error) {
	if s == nil || s.conn == nil {
		return nil, fmt.Errorf("streaming transcription connection is not initialized")
	}
	var event StreamingTranscriptionEvent
	if err := s.conn.ReadJSON(&event); err != nil {
		return nil, fmt.Errorf("read streaming transcription event: %w", err)
	}
	return &event, nil
}

// Close closes the underlying connection.
func (s *StreamingTranscriptionConn) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}

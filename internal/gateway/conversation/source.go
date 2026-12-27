package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
)

// Nothing is sent to the caller before the provider has produced output, because
// until then another target can still take over. The limits keep a provider that
// only announces its answer from holding the caller up for long.
const (
	maxHeldEvents = 64
	maxHoldTime   = heartbeatInterval
)

// weight says what an event of a stream is worth.
type weight int

const (
	weightNone    weight = iota // nothing is left of it, so it is dropped
	weightStartup               // it announces output
	weightOutput                // it is output, or the end of it
)

// source is the stream of a provider.
type source[T any] struct {
	provider string
	events   <-chan T
	inspect  func(event *T) (weight, error)
	last     func() (*T, error) // what the end of the stream adds; may be nil
	held     []T                // events that open has read
}

// open reads the stream up to its first output.
func (s *source[T]) open(ctx context.Context) error {
	var patience <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-patience:
			return nil
		case event, more := <-s.events:
			if !more {
				if err := ctx.Err(); err != nil {
					return err
				}
				return streaming.Incomplete(s.provider)
			}
			worth, err := s.inspect(&event)
			if err != nil {
				return err
			}
			if worth != weightNone {
				s.held = append(s.held, event)
			}
			if worth == weightOutput || len(s.held) == maxHeldEvents {
				return nil
			}
			if patience == nil {
				timer := time.NewTimer(maxHoldTime)
				defer timer.Stop()
				patience = timer.C
			}
		}
	}
}

// relay hands every event to handle until the stream ends. In the meantime it keeps
// the connection to the caller alive.
func (s *source[T]) relay(ctx context.Context, out *sink, handle func(T) error) error {
	for _, event := range s.held {
		if err := handle(event); err != nil {
			return err
		}
	}
	s.held = nil
	timer := time.NewTimer(out.interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			next, err := out.keepAlive()
			if err != nil {
				return err
			}
			timer.Reset(next)
		case event, more := <-s.events:
			if !more {
				return s.finish(ctx, handle)
			}
			worth, err := s.inspect(&event)
			if err == nil && worth != weightNone {
				err = handle(event)
			}
			if err != nil {
				return err
			}
		}
	}
}

// finish handles the end of the stream. A decoder also ends it, without an error,
// when the request is over.
func (s *source[T]) finish(ctx context.Context, handle func(T) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.last == nil {
		return nil
	}
	event, err := s.last()
	if err != nil || event == nil {
		return err
	}
	return handle(*event)
}

// inspectNative checks the events of a provider's own format. They are passed on
// as they are, but one without a type, or with a name that contradicts it, would
// confuse the client.
func inspectNative(provider string) func(*modality.NativeJSONStreamEvent) (weight, error) {
	return func(event *modality.NativeJSONStreamEvent) (weight, error) {
		if event.Err != nil {
			return weightNone, event.Err
		}
		var envelope struct {
			Type string `json:"type"`
		}
		err := json.Unmarshal(event.Payload, &envelope)
		if err == nil && (strings.TrimSpace(envelope.Type) == "" || event.Event != envelope.Type) {
			err = errors.New("the event has no type, or another one than its name says")
		}
		if err != nil {
			return weightNone, streaming.Malformed(provider, err)
		}
		switch envelope.Type {
		case "message_start", "ping", "content_block_start",
			"response.created", "response.queued", "response.in_progress", "response.output_item.added", "response.content_part.added":
			return weightStartup, nil
		default:
			return weightOutput, nil
		}
	}
}

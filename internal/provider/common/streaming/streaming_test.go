package streaming

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

type event struct {
	value int
	err   error
}

type trackedBody struct {
	io.Reader
	marked error
	closed bool
}

func (b *trackedBody) Close() error                          { b.closed = true; return nil }
func (b *trackedBody) MarkProviderResponseFailure(err error) { b.marked = err }

func collect(stream <-chan event) (values []int, err error) {
	for item := range stream {
		if item.err != nil {
			err = item.err
			continue
		}
		values = append(values, item.value)
	}
	return values, err
}

func failed(err error) event { return event{err: err} }

func TestDecodeDeliversValuesThenFailure(t *testing.T) {
	body := &trackedBody{Reader: strings.NewReader("")}
	broken := errors.New("broken")
	values, err := collect(Decode(context.Background(), "Acme", body, failed, func(dst chan<- event) error {
		if err := Send(context.Background(), dst, event{value: 1}); err != nil {
			return err
		}
		return broken
	}))
	if len(values) != 1 || !errors.Is(err, broken) {
		t.Fatalf("values = %v, err = %v", values, err)
	}
	if !body.closed || !errors.Is(body.marked, broken) {
		t.Fatalf("body closed = %t, marked = %v", body.closed, body.marked)
	}
}

func TestDecodeContainsPanics(t *testing.T) {
	body := &trackedBody{Reader: strings.NewReader("")}
	_, err := collect(Decode(context.Background(), "Acme", body, failed, func(chan<- event) error {
		panic("a defect")
	}))
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "provider_invalid_response" {
		t.Fatalf("err = %v, want provider_invalid_response", err)
	}
	if strings.Contains(apiErr.Message, "nil map") {
		t.Fatalf("message %q exposes the panic", apiErr.Message)
	}
	if !body.closed || body.marked == nil {
		t.Fatal("a panic must close the body and count against the provider")
	}
}

func TestDecodeStopsWhenConsumerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := Decode(ctx, "Acme", &trackedBody{Reader: strings.NewReader("")}, failed, func(dst chan<- event) error {
		return Send(ctx, dst, event{value: 1})
	})
	for range stream {
		// The channel must close even though nobody received the values.
	}
}

func TestSendStopsWhenConsumerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Send(ctx, make(chan int), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send() = %v, want context canceled", err)
	}
}

func TestReadEvents(t *testing.T) {
	const events = "event: start\ndata: {}\n\n: keep-alive\n\ndata:\n\ndata: 1\n\ndata: [DONE]\n\ndata: 2\n\n"
	var seen []string
	collect := func(last string) func(string, []byte) (bool, error) {
		seen = nil
		return func(name string, data []byte) (bool, error) {
			seen = append(seen, name+"="+string(data))
			return string(data) == last, nil
		}
	}
	complete, err := ReadEvents("Acme", strings.NewReader(events), collect("[DONE]"))
	if want := []string{"start={}", "=1", "=[DONE]"}; !complete || err != nil || !slices.Equal(seen, want) {
		t.Errorf("ReadEvents() = %t, %v after %q, want true after %q", complete, err, seen, want)
	}
	if complete, err := ReadEvents("Acme", strings.NewReader(events), collect("never")); complete || err != nil || len(seen) != 4 {
		t.Errorf("a body that just ends: %t, %v after %q", complete, err, seen)
	}

	broken := errors.New("broken")
	if _, err := ReadEvents("Acme", strings.NewReader(events), func(string, []byte) (bool, error) { return false, broken }); !errors.Is(err, broken) {
		t.Errorf("a handler that fails: %v", err)
	}
	for want, body := range map[string]io.Reader{
		"provider_response_too_large": strings.NewReader("data: " + strings.Repeat("x", transport.DefaultMaxSSEEventBytes+1)),
		"provider_transport_error":    io.MultiReader(strings.NewReader("data: 1\n\n"), iotest.ErrReader(io.ErrUnexpectedEOF)),
	} {
		var apiErr *apierror.APIError
		if _, err := ReadEvents("Acme", body, collect("")); !errors.As(err, &apiErr) || apiErr.Code != want {
			t.Errorf("error = %v, want code %s", err, want)
		}
	}
}

func TestFailuresHideWhatTheProviderSent(t *testing.T) {
	malformed := Malformed("Acme", errors.New("invalid character 's' looking for a value"))
	if malformed.Code != "provider_stream_error" || strings.Contains(malformed.Message, "character") || !strings.Contains(malformed.Upstream, "character") {
		t.Errorf("Malformed() = %+v", malformed)
	}
	if incomplete := Incomplete("Acme"); incomplete.Code != "provider_incomplete_stream" || !strings.HasPrefix(incomplete.Message, "Acme ") {
		t.Errorf("Incomplete() = %+v", incomplete)
	}
}

package execution

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// pipeBody is a response body whose sender the test controls.
func pipeBody(t *testing.T, timeout time.Duration) (io.ReadCloser, *io.PipeWriter) {
	t.Helper()
	ctx, cancel := WithScope(context.Background(), 1, time.Minute, timeout)
	t.Cleanup(cancel)
	reader, writer := io.Pipe()
	body := WrapResponseBody(ctx, reader)
	t.Cleanup(func() { _ = body.Close() })
	return body, writer
}

func TestSilentProviderTimesOut(t *testing.T) {
	body, sender := pipeBody(t, 20*time.Millisecond)
	if _, err := body.Read(make([]byte, 1)); !errors.Is(err, ErrStreamIdleTimeout) {
		t.Fatalf("Read() = %v, want %v", err, ErrStreamIdleTimeout)
	}
	if _, err := sender.Write([]byte("x")); err == nil {
		t.Fatal("the body stayed open after the timeout")
	}
	if _, err := body.Read(make([]byte, 1)); !errors.Is(err, ErrStreamIdleTimeout) {
		t.Fatalf("second Read() = %v, want %v", err, ErrStreamIdleTimeout)
	}
}

func TestEveryReadHasItsOwnTimeout(t *testing.T) {
	body, sender := pipeBody(t, 200*time.Millisecond)
	go func() {
		for range 6 {
			time.Sleep(50 * time.Millisecond)
			_, _ = sender.Write([]byte("x"))
		}
		_ = sender.Close()
	}()
	if content, err := io.ReadAll(body); err != nil || string(content) != "xxxxxx" {
		t.Fatalf("ReadAll() = %q, %v", content, err)
	}
}

func TestSlowConsumerDoesNotTimeOut(t *testing.T) {
	body, sender := pipeBody(t, 20*time.Millisecond)
	go func() {
		_, _ = sender.Write([]byte("ab"))
		_ = sender.Close()
	}()
	if _, err := body.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if rest, err := io.ReadAll(body); err != nil || string(rest) != "b" {
		t.Fatalf("after a pause: %q, %v", rest, err)
	}
}

type closingBody struct {
	io.Reader
	closed int
}

func (b *closingBody) Close() error {
	b.closed++
	return errors.New("closed")
}

// A body that stays open keeps its connection.
func TestCloseEndsTheBody(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 1, time.Minute, time.Second)
	defer cancel()
	upstream := &closingBody{Reader: strings.NewReader("x")}
	body := WrapResponseBody(ctx, upstream)
	for range 2 {
		if err := body.Close(); err == nil || err.Error() != "closed" || upstream.closed != 1 {
			t.Errorf("Close() = %v after the body was closed %d times", err, upstream.closed)
		}
	}
}

func TestBodyWithoutScopeIsNotWrapped(t *testing.T) {
	body := io.NopCloser(strings.NewReader("x"))
	if WrapResponseBody(context.Background(), body) != body {
		t.Fatal("a body without an idle timeout was wrapped")
	}
	ctx, cancel := WithScope(context.Background(), 1, time.Minute, time.Second)
	defer cancel()
	if WrapResponseBody(ctx, nil) != nil {
		t.Fatal("a missing body was wrapped")
	}
}

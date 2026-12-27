package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// sessionHandler greets every WebSocket client with the path it asked for.
func sessionHandler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer session-secret" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("Upgrade() error = %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteJSON(map[string]string{"type": r.URL.RequestURI(), "future": "member"})
	}
}

func TestDialedSessionURLs(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, sessionHandler(t))
	client := newTestClient(t, server.URL+"/polaris", WithAPIKey("must-not-be-sent"))
	for websocketURL, want := range map[string]string{
		"":                             "/polaris/v1/realtime/sessions/a%2F..%2Fb/ws",
		"/v1/realtime/sessions/abc/ws": "/polaris/v1/realtime/sessions/abc/ws",
		"ws" + server.URL[len("http"):] + "/elsewhere": "/elsewhere",
	} {
		conn, err := client.DialAudioSession(context.Background(), &AudioSession{ID: "a/../b", ClientSecret: "session-secret", WebSocketURL: websocketURL})
		if err != nil {
			t.Errorf("%q: error = %v", websocketURL, err)
			continue
		}
		if event, err := conn.Receive(); err != nil || event.Type != want {
			t.Errorf("%q: event = %v, error = %v, want %s", websocketURL, event, err, want)
		}
		_ = conn.Close()
	}

	conn, err := client.DialStreamingTranscriptionSession(context.Background(), &StreamingTranscriptionSession{ID: "s 1", ClientSecret: "session-secret"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if event, err := conn.Receive(); err != nil || event.Type != "/polaris/v1/audio/transcriptions/stream/s%201/ws" {
		t.Fatalf("event = %v, error = %v", event, err)
	}
}

func TestDialUsesTheTLSSettingsOfTheClient(t *testing.T) {
	t.Parallel()
	server := httptest.NewUnstartedServer(sessionHandler(t))
	server.EnableHTTP2 = true
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true}
	client := newTestClient(t, server.URL, WithHTTPClient(&http.Client{Transport: transport}))
	session := &AudioSession{ID: "id", ClientSecret: "session-secret"}

	conn, err := client.DialAudioSession(context.Background(), session)
	if err != nil {
		t.Fatalf("DialAudioSession() error = %v", err)
	}
	_ = conn.Close()

	_, err = newTestClient(t, server.URL).DialAudioSession(context.Background(), session)
	if _, ok := errors.AsType[*RequestError](err); !ok {
		t.Fatalf("an unknown certificate was accepted: %v", err)
	}
}

func TestDialUsesTheProxyAndDialerOfTheClient(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, sessionHandler(t))
	var proxied, dialed atomic.Int64
	client := newTestClient(t, server.URL, WithHTTPClient(&http.Client{Transport: &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) { proxied.Add(1); return nil, nil },
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed.Add(1)
			return new(net.Dialer).DialContext(ctx, network, address)
		},
	}}))
	conn, err := client.DialAudioSession(context.Background(), &AudioSession{ID: "id", ClientSecret: "session-secret"})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if proxied.Load() != 1 || dialed.Load() != 1 {
		t.Fatalf("proxy calls = %d, dial calls = %d", proxied.Load(), dialed.Load())
	}
}

func TestRejectedHandshakeReturnsTheGatewayError(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "req_ws")
		w.WriteHeader(http.StatusGone)
		_, _ = io.WriteString(w, `{"error":{"message":"expired","type":"invalid_request_error","code":"session_expired"}}`)
	})
	_, err := newTestClient(t, server.URL).DialAudioSession(context.Background(), &AudioSession{ID: "id", ClientSecret: "x"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusGone || apiErr.Code != "session_expired" || apiErr.RequestID != "req_ws" {
		t.Fatalf("error = %#v", err)
	}
}

func TestHandshakeIsLimitedByTheTimeout(t *testing.T) {
	t.Parallel()
	testWithFakeClock(t, func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}, func(t *testing.T, _ *memoryNetwork, transport *http.Transport) {
		client := newTestClient(t, "http://gateway.example", WithHTTPClient(&http.Client{Transport: transport}))
		started := time.Now()
		_, err := client.DialAudioSession(t.Context(), &AudioSession{ID: "id", ClientSecret: "x"})
		if waited := time.Since(started); err == nil || waited != defaultTimeout {
			t.Fatalf("error = %v after %s", err, waited)
		}
	})
}

func TestDialRejectsIncompleteSessions(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, "http://127.0.0.1:1")
	for name, session := range map[string]*AudioSession{
		"nil":            nil,
		"no secret":      {ID: "id"},
		"no ID, no URL":  {ClientSecret: "x"},
		"other host":     {ClientSecret: "x", WebSocketURL: "ws://example.com/ws"},
		"other port":     {ClientSecret: "x", WebSocketURL: "ws://127.0.0.1:2/ws"},
		"other scheme":   {ClientSecret: "x", WebSocketURL: "wss://127.0.0.1:1/ws"},
		"unknown scheme": {ClientSecret: "x", WebSocketURL: "ftp://127.0.0.1:1/ws"},
		"user info":      {ClientSecret: "x", WebSocketURL: "ws://user@127.0.0.1:1/ws"},
	} {
		var requestErr *RequestError
		if _, err := client.DialAudioSession(context.Background(), session); err == nil || errors.As(err, &requestErr) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

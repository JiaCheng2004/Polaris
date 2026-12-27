package openai

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func scoped(t *testing.T, deadline, idle time.Duration) context.Context {
	t.Helper()
	ctx, cancel := execution.WithScope(t.Context(), 1, deadline, idle)
	t.Cleanup(cancel)
	return ctx
}

func TestRealtimeRefusedAdmissionSendsNothing(t *testing.T) {
	fake := startFakeRealtime(t)
	ctx, gate := executiontest.Record(scoped(t, time.Minute, time.Minute))
	gate.Refusal = errors.New("circuit open")
	client := connectRealtime(t, ctx, fake.baseURL, nil)
	client.send(textInput("hello"))
	client.refused(responseCreate, "provider_unavailable")
	client.failed("provider_unavailable")
	client.refused(responseCreate, "session_closed")
	if attempts := execution.Attempts(ctx); attempts != 0 || fake.dialed() != 0 {
		t.Fatalf("attempts = %d, connections = %d", attempts, fake.dialed())
	}
}

func TestRealtimeHoldsItsAdmissionUntilItCloses(t *testing.T) {
	for name, end := range map[string]func(*realtimeClient, context.CancelFunc){
		"close": func(client *realtimeClient, _ context.CancelFunc) { _ = client.Close() },
		"session.close": func(client *realtimeClient, _ context.CancelFunc) {
			client.send(modality.AudioClientEvent{Type: "session.close"})
		},
		"context": func(_ *realtimeClient, cancel context.CancelFunc) { cancel() },
	} {
		t.Run(name, func(t *testing.T) {
			fake := startFakeRealtime(t)
			ctx, gate := executiontest.Record(execution.WithModel(scoped(t, time.Minute, time.Minute), "openai/gpt-realtime-2.1"))
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			client := connectRealtime(t, ctx, fake.baseURL, nil)
			client.send(audioInput(speech(20)))
			client.expect(sessionUpdated)
			time.Sleep(20 * time.Millisecond) // until the session waits for OpenAI again
			if got := gate.Events(); !slices.Equal(got, []string{"admit openai openai/gpt-realtime-2.1", "streaming"}) {
				t.Fatalf("events of an open session: %q", got)
			}
			end(client, cancel)
			if name == "context" { // Nobody waits for the connection to close.
				eventually(t, func() bool { return len(gate.Outcomes()) > 0 })
			}
			if outcome := gate.Only(t); outcome.Err != nil || outcome.Status != http.StatusSwitchingProtocols {
				t.Fatalf("outcome = %+v", outcome)
			}
			client.refused(responseCreate, "session_closed")
		})
	}
}

func TestRealtimeHandshakeErrorsKeepTheirClass(t *testing.T) {
	for _, test := range []struct {
		status    int
		body      string
		wantCode  string
		wantClass apierror.Class
	}{
		{401, `{"error":{"message":"Incorrect API key provided: sk-openai","type":"invalid_request_error","code":"invalid_api_key"}}`, "provider_auth_failed", apierror.ClassAccount},
		{403, `{"error":{"message":"Project proj_7 has no access","type":"invalid_request_error"}}`, "provider_auth_failed", apierror.ClassAccount},
		{404, `{"error":{"message":"The model does not exist","code":"model_not_found"}}`, "provider_model_unavailable", apierror.ClassAccount},
		{429, `{"error":{"message":"Rate limit reached","type":"requests","code":"rate_limit_exceeded"}}`, "rate_limit_exceeded", apierror.ClassTransient},
		{429, `{"error":{"message":"You exceeded your current quota","code":"insufficient_quota"}}`, "quota_exceeded", apierror.ClassAccount},
		{503, `<html>upstream connect error at 10.0.0.7</html>`, "provider_server_error", apierror.ClassTransient},
		{200, `welcome`, "provider_transport_error", apierror.ClassTransient},
	} {
		t.Run(test.wantCode, func(t *testing.T) {
			ctx, gate := executiontest.Record(t.Context())
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			client := connectRealtime(t, ctx, server.URL+"/v1", nil)
			client.send(textInput("hello"))
			err := client.Send(responseCreate)
			var reported *apierror.APIError
			if !errors.As(err, &reported) || reported.Code != test.wantCode || reported.Class() != test.wantClass {
				t.Fatalf("error = %#v", err)
			}
			for _, secret := range []string{"sk-openai", "proj_7", "10.0.0.7"} {
				if strings.Contains(reported.Message, secret) {
					t.Errorf("message = %q", reported.Message)
				}
			}
			if test.status == 429 && reported.RetryAfter != 7*time.Second {
				t.Errorf("retry after %v", reported.RetryAfter)
			}
			client.failed(test.wantCode)
			client.refused(responseCreate, "session_closed")
			if outcome := gate.Only(t); outcome.Status != test.status || outcome.Local || (outcome.Err != nil) != (test.status == 200) {
				t.Errorf("outcome = %+v", outcome)
			}
		})
	}
}

func TestRealtimeUnreachableOpenAI(t *testing.T) {
	ctx, gate := executiontest.Record(t.Context())
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	client := connectRealtime(t, ctx, server.URL+"/v1", nil)
	client.refused(audioInput(speech(20)), "provider_transport_error")
	client.failed("provider_transport_error")
	if outcome := gate.Only(t); outcome.Err == nil || !outcome.Unreachable || outcome.Local {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestRealtimeReportsLostConnections(t *testing.T) {
	for _, test := range []struct {
		name     string
		lose     func(*fakeRealtime)
		wantCode string
	}{
		{"cut", (*fakeRealtime).drop, "provider_transport_error"},
		{"closed by OpenAI", (*fakeRealtime).hangUp, "provider_transport_error"},
		{"garbage", func(fake *fakeRealtime) { fake.sendRaw("<html>") }, "provider_invalid_response"},
		{"event without its response", func(fake *fakeRealtime) { fake.send(wireEvent{"type": "response.output_text.delta", "delta": "Hi"}) }, "provider_invalid_response"},
		{"oversized", func(fake *fakeRealtime) {
			fake.sendRaw(`{"type":"noise","data":"` + strings.Repeat("x", maxRealtimeMessageBytes) + `"}`)
		}, "provider_transport_error"},
	} {
		for _, running := range []bool{true, false} {
			t.Run(test.name, func(t *testing.T) {
				ctx, gate := executiontest.Record(t.Context())
				client, fake := beginIn(ctx, t, nil)
				wantID := "resp_1"
				if !running {
					fake.finish(nil)
					client.expect(completed)
					wantID = ""
				}
				test.lose(fake)
				event := client.next()
				if event.Type != failed || event.ResponseID != wantID || event.Error.Type != "provider_error" || event.Error.Code != test.wantCode {
					t.Fatalf("event = %s", toJSON(t, event))
				}
				client.ended()
				client.refused(responseCreate, "session_closed")
				client.refused(responseCancel, "session_closed")
				_ = client.Close()
				if outcome := gate.Only(t); outcome.Err == nil || outcome.Unreachable || outcome.Local {
					t.Fatalf("outcome = %+v", outcome)
				}
			})
		}
	}
}

// Here OpenAI could still be heard, but no longer understands the session.
func TestRealtimeEndsAfterAFailedWrite(t *testing.T) {
	ctx, gate := executiontest.Record(t.Context())
	client, fake := beginIn(ctx, t, nil)
	fake.busy.Lock()
	defer fake.busy.Unlock()
	client.send(audioInput(speech(20)))
	socket := client.AudioSession.(*realtimeSession).connection().socket
	if err := socket.NetConn().(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	client.refused(audioInput(speech(20)), "provider_transport_error")
	if event := client.next(); event.Type != failed || event.ResponseID != "resp_1" {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	client.ended()
	client.refused(audioInput(speech(20)), "session_closed")
	if outcome := gate.Only(t); outcome.Err == nil || outcome.Local {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// Errors inside the session count like the same errors as an HTTP status, and a
// mistake of the client does not hide what happens after it.
func TestRealtimeReportsFailuresOfOpenAIOnly(t *testing.T) {
	overload := wireEvent{"type": "error", "error": wireEvent{"type": "server_error", "message": "The server had an error."}}
	mistake := wireEvent{"type": "error", "error": wireEvent{"type": "invalid_request_error", "code": "invalid_value"}}
	quota := wireEvent{"type": "error", "error": wireEvent{"type": "insufficient_quota", "code": "insufficient_quota"}}
	for _, test := range []struct {
		name   string
		events []wireEvent
		want   apierror.Class
	}{
		{"server error", []wireEvent{overload, quota}, apierror.ClassTransient},
		{"client error", []wireEvent{mistake}, apierror.ClassFinal},
		{"account error", []wireEvent{quota, overload}, apierror.ClassAccount},
		{"server error after a client error", []wireEvent{mistake, overload}, apierror.ClassTransient},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, gate := executiontest.Record(t.Context())
			client, fake := beginIn(ctx, t, nil)
			for _, event := range test.events {
				fake.send(event)
				client.expect(failed)
			}
			fake.finish(nil)
			client.expect(completed)
			_ = client.Close()
			outcome := gate.Only(t)
			if test.want == apierror.ClassFinal {
				if outcome.Err != nil {
					t.Fatalf("OpenAI was blamed for %v", outcome.Err)
				}
			} else if outcome.Err == nil || apierror.From(outcome.Err).Class() != test.want {
				t.Fatalf("outcome = %+v, want class %v", outcome, test.want)
			}
		})
	}
}

func TestRealtimeCloseInterruptsAHangingWrite(t *testing.T) {
	client, fake := begin(t, nil)
	fake.busy.Lock()
	defer fake.busy.Unlock()
	audio := audioInput(speech(30_000))
	var sent atomic.Int64
	result := make(chan error, 1)
	go func() {
		for {
			if err := client.Send(audio); err != nil {
				result <- err
				return
			}
			sent.Add(1)
		}
	}()
	for before := int64(-1); before != sent.Load(); time.Sleep(500 * time.Millisecond) {
		before = sent.Load()
	}
	started := time.Now()
	_ = client.Close()
	if elapsed := time.Since(started); elapsed > 3*realtimeCloseTimeout {
		t.Errorf("Close() took %v", elapsed)
	}
	select {
	case err := <-result:
		if apiErrorCode(err) != "session_closed" {
			t.Errorf("Send() = %v", err)
		}
	case <-time.After(realtimeTestTimeout):
		t.Fatal("Send() still hangs")
	}
}

func TestRealtimeCloseDuringTheHandshake(t *testing.T) {
	ctx, gate := executiontest.Record(t.Context())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	client := connectRealtime(t, ctx, "http://"+listener.Addr().String()+"/v1", nil)
	result := make(chan error, 1)
	go func() { result <- client.Send(audioInput(speech(20))) }()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	client.ended()
	_ = conn.Close()
	if err := <-result; apiErrorCode(err) != "session_closed" {
		t.Fatalf("Send() = %v", err)
	}
	if outcome := gate.Only(t); !outcome.Local {
		t.Fatalf("outcome = %+v, want one that does not blame OpenAI", outcome)
	}
}

func TestRealtimeSilenceIsNoFailure(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, scoped(t, time.Minute, 500*time.Millisecond), fake.baseURL, nil)
	client.send(textInput("hello"), responseCreate)
	client.expect(sessionUpdated, responseCreated)
	select {
	case event, open := <-client.Events():
		t.Fatalf("event %s (open: %t) although OpenAI answers every ping", toJSON(t, event), open)
	case <-time.After(1200 * time.Millisecond):
	}
	fake.finish(nil)
	client.expect(completed)
}

func TestRealtimeUnresponsiveOpenAI(t *testing.T) {
	ctx, gate := executiontest.Record(scoped(t, time.Minute, 500*time.Millisecond))
	fake := startFakeRealtime(t)
	client := connectRealtime(t, ctx, fake.baseURL, nil)
	client.send(textInput("hello"), responseCreate)
	client.expect(sessionUpdated, responseCreated)
	fake.busy.Lock() // no longer answers pings
	defer fake.busy.Unlock()
	client.send(audioInput(speech(20)))
	event := client.next()
	if event.Error == nil || event.Error.Code != "provider_timeout" || event.ResponseID != "resp_1" {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	client.ended()
	_ = client.Close()
	if outcome := gate.Only(t); outcome.Err == nil || outcome.Local {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestRealtimeEndsAtItsDeadline(t *testing.T) {
	ctx, gate := executiontest.Record(scoped(t, time.Second, time.Minute))
	fake := startFakeRealtime(t)
	client := connectRealtime(t, ctx, fake.baseURL, nil)
	client.send(textInput("hello"), responseCreate)
	client.expect(sessionUpdated, responseCreated)
	client.ended()
	client.refused(responseCancel, "session_closed")
	_ = client.Close()
	if outcome := gate.Only(t); outcome.Err != nil || !outcome.Local {
		t.Fatalf("outcome = %+v, want a session that the gateway ended", outcome)
	}
}

func TestRealtimeContainsPanics(t *testing.T) {
	client, fake := begin(t, nil)
	session := client.AudioSession.(*realtimeSession)
	session.mu.Lock()
	session.output = nil
	session.mu.Unlock()
	fake.speak(ramp(6))
	event := client.next()
	if event.Error == nil || event.Error.Code != "provider_invalid_response" || event.ResponseID != "resp_1" {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	client.ended()
}

// The proxy settings are read once per process and never apply to local
// addresses, so this test connects from a process of its own.
func TestRealtimeUsesTheProxyOfTheEnvironment(t *testing.T) {
	const host, inside = "realtime.example.test", "POLARIS_TEST_BEHIND_PROXY"
	if os.Getenv(inside) != "" {
		client := connectRealtime(t, t.Context(), "http://"+host+"/v1", nil)
		client.send(textInput("hello"), responseCreate)
		client.expect(sessionUpdated, responseCreated)
		return
	}
	fake := startFakeRealtime(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != host+":80" {
			t.Errorf("proxy request = %s %s", r.Method, r.Host)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		upstream, err := net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(fake.baseURL, "http://"), "/v1"))
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = upstream.Close() }()
		w.WriteHeader(http.StatusOK)
		downstream, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = downstream.Close() }()
		go func() { _, _ = io.Copy(upstream, buffered) }() // The client may have sent something already.
		_, _ = io.Copy(downstream, upstream)
	}))
	defer proxy.Close()
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	command.Env = append(os.Environ(), inside+"=1", "HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if dials := fake.dialed(); dials != 1 {
		t.Fatalf("%d connections through the proxy", dials)
	}
}

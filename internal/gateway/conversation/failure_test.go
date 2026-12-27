package conversation

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
)

// Until something has been sent, a failure of a provider is a reason to ask the next
// one. A mistake of the caller is not.
func TestFailover(t *testing.T) {
	inBand := `{"error":{"message":"overloaded","type":"server_error"}}`
	unary := map[string]struct {
		script   http.HandlerFunc
		failover bool
		status   int
		code     string
	}{
		"server error":      {fails(500, "secret detail"), true, 502, "provider_server_error"},
		"overloaded":        {fails(503, "secret detail"), true, 502, "provider_server_error"},
		"rate limit":        {fails(429, "secret detail"), true, 429, "some_error"},
		"bad credentials":   {fails(401, "secret detail"), true, 502, "provider_auth_failed"},
		"unknown model":     {fails(404, "secret detail"), true, 502, "provider_model_unavailable"},
		"broken answer":     {sends(`{"choices":`), true, 502, "provider_invalid_response"},
		"empty answer":      {sends(`{"choices":[]}`), true, 502, "provider_invalid_response"},
		"mistake of ours":   {fails(400, "temperature is too high"), false, 400, "some_error"},
		"request too large": {fails(413, "too many tokens"), false, 413, "some_error"},
	}
	streamed := map[string]struct {
		script   http.HandlerFunc
		failover bool
		status   int
		code     string
	}{
		"server error":            {fails(500, "secret detail"), true, 502, "provider_server_error"},
		"nothing":                 {streams(), true, 502, "provider_incomplete_stream"},
		"only an announcement":    {streams(chatFrame(`{"role":"assistant"}`)), true, 502, "provider_incomplete_stream"},
		"an error as an event":    {streams(chatFrame(`{"role":"assistant"}`), inBand), true, 502, "provider_server_error"},
		"something else entirely": {streams(`<html>`), true, 502, "provider_stream_error"},
		"mistake of ours":         {fails(400, "temperature is too high"), false, 400, "some_error"},
	}
	for kind, cases := range map[string]map[string]struct {
		script   http.HandlerFunc
		failover bool
		status   int
		code     string
	}{"unary": unary, "stream": streamed} {
		for name, test := range cases {
			t.Run(kind+"/"+name, func(t *testing.T) {
				members, answers := "", completion("pong")
				if kind == "stream" {
					members, answers = `"stream":true`, completionStream("pong")
				}
				g := newGateway(t, fallback(openaiModel, xaiModel))
				g.openai.answers(test.script)
				g.xai.answers(answers)
				response := g.post(chatPath, ask(chatPath, assistant, members))
				if !test.failover {
					refusal := wantRefusal(t, response, test.status, test.code)
					if strings.Contains(fmt.Sprint(refusal), "secret") {
						t.Errorf("the caller reads %v", refusal)
					}
					g.wantCalls(1, 0, 0)
					return
				}
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "pong") {
					t.Fatalf("status = %d: %s", response.Code, response.Body)
				}
				g.wantCalls(1, 0, 1)
				if got := response.Header(); got.Get("X-Polaris-Fallback") != xaiModel || got.Get("X-Polaris-Resolved-Model") != xaiModel || got.Get("X-Polaris-Resolved-Provider") != "xai" {
					t.Errorf("headers = %v", got)
				}
				// Only an HTTP error shows that the failed attempt cost nothing.
				answered := httptest.NewRecorder()
				test.script(answered, nil)
				outcome := g.reported()
				if outcome.Model != xaiModel || outcome.FallbackModel != xaiModel || outcome.FallbackProvider != "openai" ||
					outcome.StatusCode != 200 || outcome.UsageComplete != (answered.Code >= 400) {
					t.Errorf("outcome = %+v", outcome)
				}

				// Without a fallback the same failure is the answer.
				g = newGateway(t, nil)
				g.openai.answers(test.script)
				refusal := wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, members)), test.status, test.code)
				if strings.Contains(fmt.Sprint(refusal), "secret") {
					t.Errorf("the caller reads %v", refusal)
				}
				if outcome := g.reported(); outcome.StatusCode != test.status || outcome.Model != openaiModel || outcome.ErrorType == "" {
					t.Errorf("outcome = %+v", outcome)
				}
			})
		}
	}
}

func TestFallbacksInTurn(t *testing.T) {
	g := newGateway(t, fallback(openaiModel, xaiModel, anthropicModel, assistant, "openai/unknown"))
	g.openai.answers(fails(500, "one"))
	g.xai.answers(fails(429, "two"))
	g.anthropic.answers(anthropicMessageOf("pong"))
	body := document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)
	if at(body, "choices", 0, "message", "content") != "pong" || body["model"] != anthropicModel {
		t.Errorf("answer = %v", body)
	}
	g.wantCalls(1, 1, 1)

	g.anthropic.answers(fails(529, "three"))
	g.openai.answers(fails(500, "one"))
	g.xai.answers(fails(429, "two"))
	wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusBadGateway, "provider_server_error")
	if outcome := g.reported(); outcome.Model != anthropicModel || outcome.FallbackModel != anthropicModel {
		t.Errorf("the outcome does not belong to the last attempt: %+v", outcome)
	}

	// Who names a model exactly gets its fallbacks too, but told so.
	g.openai.answers(fails(500, "one"))
	g.xai.answers(completion("pong"))
	response := g.post(chatPath, ask(chatPath, openaiModel, ""))
	if response.Code != http.StatusOK || response.Header().Get("X-Polaris-Fallback") != xaiModel {
		t.Errorf("status = %d, headers = %v", response.Code, response.Header())
	}

	// A provider that the caller rules out does not answer in place of another one.
	g.openai.answers(fails(500, "one"))
	g.anthropic.answers(anthropicMessageOf("pong"))
	asked := len(g.xai.calls())
	response = g.post(chatPath, ask(chatPath, assistant, `"routing":{"exclude_providers":["xai"]}`))
	if response.Code != http.StatusOK || response.Header().Get("X-Polaris-Fallback") != anthropicModel || len(g.xai.calls()) != asked {
		t.Errorf("status = %d, headers = %v", response.Code, response.Header())
	}
}

// A fallback can lack what the first target has. Then the next one may still answer,
// and if none does, the caller wants to know why the first one failed.
func TestRefusalOfAFallback(t *testing.T) {
	g := newGateway(t, fallback(openaiModel, xaiModel, anthropicModel))
	unsupported := fails(400, "xAI does not support this")
	g.openai.answers(fails(503, "down"))
	g.xai.answers(unsupported)
	g.anthropic.answers(anthropicMessageOf("pong"))
	if model := document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)["model"]; model != anthropicModel {
		t.Errorf("%v answered", model)
	}

	g.anthropic.answers(unsupported)
	refusal := wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusBadGateway, "provider_server_error")
	if strings.Contains(fmt.Sprint(refusal), "xAI") {
		t.Errorf("error = %v", refusal)
	}
	if outcome := g.reported(); outcome.Model != openaiModel || outcome.StatusCode != 502 || outcome.FallbackModel != "" {
		t.Errorf("outcome = %+v", outcome)
	}
}

// Whatever a hedge says, the first target decides whether the request is at fault.
func TestRefusalWhileHedging(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) {
		fallback(openaiModel, xaiModel, anthropicModel)(cfg)
		cfg.Routing.Policies = []config.RoutePolicy{{Hedge: config.HedgeConfig{DelayMs: 20, MaxExtra: 1}}}
	})
	for name, hedge := range map[string]http.HandlerFunc{"refuses": fails(400, "the hedge"), "fails": fails(500, "the hedge")} {
		t.Run("the hedge "+name, func(t *testing.T) {
			g.openai.answers(then(waits(200*time.Millisecond), fails(400, "the first")))
			g.xai.answers(hedge)
			g.anthropic.answers(then(waits(400*time.Millisecond), fails(500, "the last")))
			refusal := wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusBadRequest, "some_error")
			if refusal["message"] != "the first" {
				t.Errorf("error = %v", refusal)
			}
		})
	}
}

// Once a part of the answer has been sent, an error can only end it.
func TestStreamThatBreaksOff(t *testing.T) {
	broken := streams(append(chatPieces("po"), `{"error":{"message":"secret detail","type":"server_error"}}`)...)
	silent := streams(chatPieces("po")...)
	for path, check := range map[string]func(*testing.T, []wireEvent, string){
		chatPath: func(t *testing.T, events []wireEvent, code string) {
			if failure := events[len(events)-2]; at(failure.data, "error", "code") != code || failure.name != "" || events[len(events)-1].raw != "[DONE]" {
				t.Errorf("the stream ends with %+v", events[len(events)-2:])
			}
		},
		responsesPath: func(t *testing.T, events []wireEvent, code string) {
			if last := events[len(events)-1]; last.name != "error" || last.data["type"] != "error" || last.data["code"] != code || last.data["sequence_number"] != float64(len(events)-1) {
				t.Errorf("the stream ends with %+v", last)
			}
		},
		messagesPath: func(t *testing.T, events []wireEvent, _ string) {
			if last := events[len(events)-1]; last.name != "error" || last.data["type"] != "error" || at(last.data, "error", "type") == nil || at(last.data, "error", "message") == nil {
				t.Errorf("the stream ends with %+v", last)
			}
		},
		interactionsPath: func(t *testing.T, events []wireEvent, code string) {
			interaction := foldInteraction(t, events)
			if interaction["status"] != "failed" || at(interaction, "error", "code") != code || at(interaction, "usage", "completeness") != "unknown" ||
				at(interaction, "output", 0, "message", "content", 0, "text") != "po" || at(interaction, "output", 0, "status") != "incomplete" {
				t.Errorf("interaction = %s", pretty(interaction))
			}
		},
	} {
		for code, script := range map[string]http.HandlerFunc{"provider_server_error": broken, "provider_incomplete_stream": silent} {
			t.Run(path+"/"+code, func(t *testing.T) {
				g := newGateway(t, fallback(xaiModel, openaiModel))
				g.xai.answers(script)
				var headers []string
				members := `"stream":true`
				if path == interactionsPath {
					members, headers = "", []string{"Accept", "text/event-stream"}
				}
				response := g.post(path, ask(path, grok, members), headers...)
				if strings.Contains(response.Body.String(), "secret") {
					t.Errorf("the caller reads %s", response.Body)
				}
				check(t, parseEvents(t, response.Body.String()), code)
				g.wantCalls(0, 0, 1)
				outcome := g.reported()
				if outcome.StatusCode != 502 || outcome.ErrorType != "provider_error" || outcome.UsageComplete {
					t.Errorf("outcome = %+v", outcome)
				}
				var logged *apierror.APIError
				if len(g.errors) != 1 || !errors.As(g.errors[0], &logged) || logged.Code != code {
					t.Errorf("the access log gets %v", g.errors)
				}
			})
		}
	}
}

func TestNativeStreamThatBreaksOff(t *testing.T) {
	started := `message_start {"type":"message_start","message":{"id":"msg_up","type":"message","role":"assistant","model":"claude-test","content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`
	said := `content_block_delta {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"po"}}`
	overloaded := `error {"type":"error","error":{"type":"overloaded_error","message":"secret detail"}}`

	g := newGateway(t, fallback(anthropicModel, xaiModel))
	g.anthropic.answers(streams(started, overloaded))
	g.xai.answers(completionStream("pong"))
	response := g.post(messagesPath, ask(messagesPath, claude, `"stream":true`))
	if body := response.Body.String(); !strings.Contains(body, "pong") || strings.Contains(body, "msg_up") || response.Header().Get("X-Polaris-Fallback") != xaiModel {
		t.Errorf("before any output a translated fallback should answer: %s", body)
	}

	for _, script := range []http.HandlerFunc{streams(started, said, overloaded), streams(started, said)} {
		g.anthropic.answers(script)
		g.xai.answers(completionStream("pong"))
		response = g.post(messagesPath, ask(messagesPath, claude, `"stream":true`))
		events := parseEvents(t, response.Body.String())
		if last := events[len(events)-1]; len(events) != 3 || last.name != "error" || at(last.data, "error", "type") == nil || strings.Contains(last.raw, "secret") {
			t.Errorf("events = %s", response.Body)
		}
		g.wantCalls(0, 1, 0)
		if outcome := g.reported(); outcome.StatusCode != 502 || outcome.UsageComplete || outcome.PromptTokens != 5 {
			t.Errorf("outcome = %+v", outcome)
		}
	}

	g.openai.answers(streams(
		`response.created {"type":"response.created","sequence_number":0,"response":{"id":"resp_up","object":"response","created_at":5,"status":"in_progress","model":"gpt-test","output":[]}}`,
		`response.output_text.delta {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_up","output_index":0,"content_index":0,"delta":"po"}`,
	))
	response = g.post(responsesPath, ask(responsesPath, assistant, `"stream":true`))
	events := parseEvents(t, response.Body.String())
	if last := events[len(events)-1]; last.name != "error" || last.data["sequence_number"] != 2.0 {
		t.Errorf("events = %s", response.Body)
	}
}

// What a provider speaking the format could honor is refused for the others, and the
// fallbacks that do not speak it are left out.
func TestNativeOnlyRequests(t *testing.T) {
	const phase = `"thinking":{"type":"adaptive","display":"omitted"}`
	g := newGateway(t, func(cfg *config.Config) {
		fallback(anthropicModel, xaiModel)(cfg)
		fallback(xaiModel, anthropicModel)(cfg)
	})
	g.anthropic.answers(fails(500, "down"))
	wantRefusal(t, g.post(messagesPath, ask(messagesPath, claude, phase)), http.StatusBadGateway, "provider_server_error")
	g.wantCalls(0, 1, 0)

	g.anthropic.answers(anthropicMessageOf("pong"))
	response := g.post(messagesPath, ask(messagesPath, grok, phase))
	if document(t, response, http.StatusOK)["id"] != "msg_up" || response.Header().Get("X-Polaris-Resolved-Model") != anthropicModel {
		t.Errorf("headers = %v: %s", response.Header(), response.Body)
	}
	g.wantCalls(0, 1, 0)

	g = newGateway(t, nil)
	refusal := wantRefusal(t, g.post(messagesPath, ask(messagesPath, grok, phase)), http.StatusUnprocessableEntity, "compatibility_projection_not_supported")
	if refusal["param"] != "thinking.display" {
		t.Errorf("error = %v", refusal)
	}
	g.wantCalls(0, 0, 0)
}

// Anthropic's libraries ask for beta features in a header.
func TestBetaFeatures(t *testing.T) {
	const header, features = "anthropic-beta", "context-hints-2026-01-01,other-2026-02-02"
	g := newGateway(t, nil)
	g.anthropic.answers(anthropicMessageOf("pong"))
	document(t, g.post(messagesPath, ask(messagesPath, claude, ""), header, features), http.StatusOK)
	if got := g.anthropic.last(t).header.Get(header); got != features {
		t.Errorf("the provider got %q", got)
	}
	g.anthropic.answers(anthropicStream("pong"))
	g.post(messagesPath, ask(messagesPath, claude, `"stream":true`), header, features)
	if got := g.anthropic.last(t).header.Get(header); got != features {
		t.Errorf("the provider got %q for a stream", got)
	}
	refusal := wantRefusal(t, g.post(messagesPath, ask(messagesPath, grok, ""), header, features), http.StatusUnprocessableEntity, "compatibility_projection_not_supported")
	if refusal["param"] != header {
		t.Errorf("error = %v", refusal)
	}
	g.wantCalls(0, 1, 0)
}

func TestCallerWhoLeaves(t *testing.T) {
	g := newGateway(t, fallback(xaiModel, openaiModel))
	server := httptest.NewServer(g.engine)
	defer server.Close()
	ended := make(chan struct{})
	forever := func(events ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			defer func() { ended <- struct{}{} }()
			streams(events...)(w, r)
			waits(10*time.Second)(w, r)
		}
	}
	send := func(ctx context.Context, members string) *http.Response {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+chatPath, strings.NewReader(ask(chatPath, grok, members)))
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return nil
		}
		return response
	}
	wantOutcome := func(status int) {
		t.Helper()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("the provider still works for a caller who has gone")
		}
		var outcome middleware.RequestOutcome
		for deadline := time.Now().Add(5 * time.Second); outcome.ErrorType == "" && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			outcome = g.reported()
		}
		if outcome.ErrorType != "client_disconnected" || outcome.StatusCode != status || outcome.UsageComplete {
			t.Errorf("outcome = %+v", outcome)
		}
		g.wantCalls(0, 0, 1)
		g.mu.Lock()
		g.outcome = middleware.RequestOutcome{}
		g.mu.Unlock()
	}

	g.xai.answers(forever(chatPieces("po")...))
	ctx, cancel := context.WithCancel(t.Context())
	response := send(ctx, `"stream":true`)
	if response == nil {
		t.Fatal("no stream")
	}
	reader := bufio.NewReader(response.Body)
	for line := ""; !strings.Contains(line, `"po"`); {
		var err error
		if line, err = reader.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	_ = response.Body.Close()
	wantOutcome(200)

	g.xai.answers(func(w http.ResponseWriter, r *http.Request) {
		defer func() { ended <- struct{}{} }()
		waits(10*time.Second)(w, r)
	})
	ctx, cancel = context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if response := send(ctx, ""); response != nil {
		t.Errorf("status = %d", response.StatusCode)
	}
	wantOutcome(499)
}

// Whoever hangs up while a file is read is no reason to look for a fault of the database.
func TestCallerWhoLeavesWhileAFileIsRead(t *testing.T) {
	g := newGateway(t, nil)
	g.files.add("pl_file_text", "project", "text/plain", "some text")
	body := `{"model":"grok","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"pl_file_text"}}]}]}`
	ctx, leave := context.WithCancel(t.Context())
	g.files.reading = leave
	wantRefusal(t, g.send(ctx, chatPath, body), 499, "client_disconnected")
	g.wantCalls(0, 0, 0)
}

func TestHedging(t *testing.T) {
	hedged := func(strategy string, extra int) func(*config.Config) {
		return func(cfg *config.Config) {
			fallback(openaiModel, xaiModel, anthropicModel)(cfg)
			cfg.Routing.Policies = []config.RoutePolicy{{Strategy: strategy, Hedge: config.HedgeConfig{DelayMs: 30, MaxExtra: extra}}}
		}
	}
	t.Run("the faster answer wins", func(t *testing.T) {
		g := newGateway(t, hedged("static", 1))
		g.openai.answers(waits(5 * time.Second))
		g.xai.answers(completion("pong"))
		began := time.Now()
		response := g.post(chatPath, ask(chatPath, assistant, ""))
		if at(document(t, response, http.StatusOK), "choices", 0, "message", "content") != "pong" || time.Since(began) > 3*time.Second {
			t.Errorf("after %v: %s", time.Since(began), response.Body)
		}
		if outcome := g.reported(); !outcome.Hedged || outcome.FallbackModel != xaiModel {
			t.Errorf("outcome = %+v", outcome)
		}
		g.wantCalls(1, 0, 1)
	})
	t.Run("a fast answer needs no hedge", func(t *testing.T) {
		g := newGateway(t, hedged("static", 1))
		g.openai.answers(completion("pong"))
		document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)
		if outcome := g.reported(); outcome.Hedged || outcome.FallbackModel != "" {
			t.Errorf("outcome = %+v", outcome)
		}
		g.wantCalls(1, 0, 0)
	})
	t.Run("without extra requests the fallbacks remain", func(t *testing.T) {
		g := newGateway(t, hedged("static", 0))
		g.openai.answers(fails(500, "down"))
		g.xai.answers(completion("pong"))
		document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)
		if g.reported().Hedged {
			t.Error("the answer counts as hedged")
		}
	})
	t.Run("not for a model that the caller names, nor for streams", func(t *testing.T) {
		for model, members := range map[string]string{openaiModel: "", assistant: `"stream":true`} {
			g := newGateway(t, hedged("static", 1))
			answer := completion("pong")
			if members != "" {
				answer = completionStream("pong")
			}
			g.openai.answers(then(waits(100*time.Millisecond), answer))
			if response := g.post(chatPath, ask(chatPath, model, members)); response.Code != http.StatusOK {
				t.Errorf("status = %d", response.Code)
			}
			g.wantCalls(1, 0, 0)
		}
	})
}

func TestRoutingStrategy(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) {
		fallback(openaiModel, xaiModel, anthropicModel)(cfg)
		cfg.Routing.Policies = []config.RoutePolicy{{Match: config.RouteMatch{Model: "openai/*", Modality: "chat"}, Strategy: "round_robin"}}
	})
	g.openai.answers(completion("a"))
	g.xai.answers(completion("b"))
	g.anthropic.answers(anthropicMessageOf("c"))
	for range 3 {
		response := g.post(chatPath, ask(chatPath, assistant, ""))
		model := document(t, response, http.StatusOK)["model"]
		if response.Header().Get("X-Polaris-Resolved-Model") != model || response.Header().Get("X-Polaris-Fallback") != "" {
			t.Errorf("%v answered with the headers %v", model, response.Header())
		}
	}
	g.wantCalls(1, 1, 1)
	for range 3 {
		document(t, g.post(chatPath, ask(chatPath, openaiModel, "")), http.StatusOK)
	}
	g.wantCalls(4, 1, 1)
}

func TestHardBudget(t *testing.T) {
	project := func(adapt func(*config.Config)) func(*config.Config) {
		return func(cfg *config.Config) {
			cfg.Auth.Mode = config.AuthModeProject
			cfg.ControlPlane.Admission.DefaultReservationNanos = 777
			if adapt != nil {
				adapt(cfg)
			}
		}
	}
	t.Run("refused", func(t *testing.T) {
		g := newGateway(t, project(nil))
		g.budget.refusal = errors.New("connection refused")
		wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusServiceUnavailable, "budget_authority_unavailable")
		g.wantCalls(0, 0, 0)
	})
	t.Run("not dispatched", func(t *testing.T) {
		g := newGateway(t, project(fallback(openaiModel, xaiModel)))
		g.budget.undispatch = errors.New("connection refused")
		wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusServiceUnavailable, "budget_dispatch_failed")
		g.wantCalls(0, 0, 0)
	})
	t.Run("once for all attempts", func(t *testing.T) {
		g := newGateway(t, project(fallback(openaiModel, xaiModel)))
		g.openai.answers(fails(500, "down"))
		g.xai.answers(completion("pong"))
		document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)
		if b := g.budget; len(b.reserved) != 1 || b.dispatched != 1 || len(b.settled) != 1 || b.released != 0 {
			t.Errorf("budget = %+v", b)
		}
	})
	t.Run("given back if no provider was asked", func(t *testing.T) {
		g := newGateway(t, project(nil))
		body := strings.Replace(ask(chatPath, assistant, ""), `"content":"ping"`, `"content":[{"type":"file","file":{"file_id":"pl_file_gone"}}]`, 1)
		wantRefusal(t, g.post(chatPath, body), http.StatusNotFound, "file_not_found")
		if b := g.budget; len(b.reserved) != 1 || b.dispatched != 0 || b.released != 1 || len(b.settled) != 0 {
			t.Errorf("budget = %+v", b)
		}
		g.wantCalls(0, 0, 0)
	})
}

// The size of an image is not known beforehand, but its tokens are in the provider's
// report. The price of audio is not.
func TestHardBudgetForMedia(t *testing.T) {
	const upload = `{"id":"file_up","type":"file","filename":"name","mime_type":"text/plain","size_bytes":9,"created_at":"2026-05-06T00:00:00Z"}`
	for name, test := range map[string]struct {
		model, part string
		paid        int64
	}{
		"image":         {assistant, `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}`, 12_000},
		"document":      {assistant, `{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg==","filename":"a.pdf"}}`, 12_000},
		"sent file":     {grok, `{"type":"file","file":{"file_id":"pl_file_text"}}`, 12_000},
		"provider file": {claude, `{"type":"file","file":{"file_id":"pl_file_text"}}`, 12_000},
		"audio":         {assistant, `{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}`, 50_000},
	} {
		g := newGateway(t, func(cfg *config.Config) {
			cfg.Auth.Mode = config.AuthModeProject
			cfg.ControlPlane.Admission.DefaultReservationNanos = 50_000
		})
		g.files.add("pl_file_text", "project", "text/plain", "some text")
		g.prices(perToken(1e-6))
		g.openai.answers(completion("pong"))
		g.xai.answers(completion("pong"))
		g.anthropic.answers(sends(upload), anthropicMessageOf("pong"))
		body := strings.Replace(ask(chatPath, test.model, ""), `"content":"ping"`, `"content":[`+test.part+`]`, 1)
		if response := g.post(chatPath, body); response.Code != http.StatusOK {
			t.Errorf("%s: %d: %s", name, response.Code, response.Body)
			continue
		}
		if b := g.budget; b.reserved[0] != 50_000 || !slices.Equal(b.settled, []int64{test.paid}) {
			t.Errorf("%s: reserved %d and paid %d, want %d", name, b.reserved, b.settled, test.paid)
		}
	}
}

// faultyWriter panics where an answer begins.
type faultyWriter struct{ http.ResponseWriter }

func (faultyWriter) Write([]byte) (int, error) { panic("bug") }
func (faultyWriter) Flush()                    {}

// A bug must not hide what a request was for, since its project has to pay.
func TestPanicsAreReported(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Auth.Mode = config.AuthModeProject })
	g.prices(perToken(1e-6))
	g.openai.answers(completionStream("pong"))
	func() {
		defer func() { _ = recover() }()
		request := httptest.NewRequest(http.MethodPost, chatPath, strings.NewReader(ask(chatPath, assistant, `"stream":true`)))
		g.engine.ServeHTTP(faultyWriter{httptest.NewRecorder()}, request)
	}()
	outcome := g.reported()
	if outcome.Model != openaiModel || outcome.StatusCode != http.StatusInternalServerError || outcome.ErrorType != "internal_error" {
		t.Errorf("outcome = %+v", outcome)
	}
	if b := g.budget; !slices.Equal(b.settled, b.reserved) {
		t.Errorf("paid %v of %v", b.settled, b.reserved)
	}
}

// A project pays for what a provider can charge. An outage must not use up its budget.
func TestHardBudgetDuringFailures(t *testing.T) {
	const whole, answered = "the whole reservation", "one answer"
	cutOff := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"id":`)
	}
	unreachable := func(u *upstream) { u.Close() }
	script := func(handlers ...http.HandlerFunc) func(*upstream) {
		return func(u *upstream) { u.answers(handlers...) }
	}
	hedge := func(cfg *config.Config) {
		cfg.Routing.Policies = []config.RoutePolicy{{Hedge: config.HedgeConfig{DelayMs: 20, MaxExtra: 1}}}
	}
	retry := func(cfg *config.Config) {
		openai := cfg.Providers["openai"]
		openai.Retry = config.RetryConfig{MaxAttempts: 3, InitialDelay: time.Millisecond}
		cfg.Providers["openai"] = openai
	}
	for name, test := range map[string]struct {
		adapt   func(*config.Config)
		first   func(*upstream)
		second  func(*upstream)
		members string
		status  int
		paid    any
	}{
		"no failure":                      {first: script(completion("pong")), second: script(), status: 200, paid: answered},
		"fallback after an error":         {first: script(fails(500, "down")), second: script(completion("pong")), status: 200, paid: answered},
		"fallback of a stream":            {first: script(fails(429, "slow down")), second: script(completionStream("pong")), members: `"stream":true`, status: 200, paid: answered},
		"fallback from an unreachable":    {first: unreachable, second: script(completion("pong")), status: 200, paid: answered},
		"fallback after a lost answer":    {first: script(cutOff), second: script(completion("pong")), status: 200, paid: whole},
		"fallback after a proxy's error":  {first: script(fails(504, "gave up")), second: script(completion("pong")), status: 200, paid: whole},
		"fallback after a broken stream":  {first: script(streams(chatFrame(`{"role":"assistant"}`))), second: script(completionStream("pong")), members: `"stream":true`, status: 200, paid: whole},
		"retry after an error":            {adapt: retry, first: script(fails(503, "down"), completion("pong")), second: script(), status: 200, paid: answered},
		"retry after a proxy's error":     {adapt: retry, first: script(fails(504, "gave up"), completion("pong")), second: script(), status: 200, paid: whole},
		"stream after a proxy's error":    {adapt: retry, first: script(fails(502, "gave up"), completionStream("pong")), second: script(), members: `"stream":true`, status: 200, paid: whole},
		"only errors":                     {first: script(fails(500, "down")), second: script(fails(429, "slow down")), status: 429, paid: 0},
		"nobody reachable":                {first: unreachable, second: unreachable, status: 502, paid: 0},
		"request refused by the provider": {first: script(fails(400, "bad")), second: script(), status: 400, paid: 0},
		"lost answer":                     {first: script(cutOff), second: script(fails(500, "down")), status: 502, paid: whole},
		"hedge overtakes":                 {adapt: hedge, first: script(waits(5 * time.Second)), second: script(completion("pong")), status: 200, paid: whole},
		"hedge is refused":                {adapt: hedge, first: script(then(waits(200*time.Millisecond), completion("pong"))), second: script(fails(429, "slow down")), status: 200, paid: answered},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, func(cfg *config.Config) {
				cfg.Auth.Mode = config.AuthModeProject
				fallback(openaiModel, xaiModel)(cfg)
				if test.adapt != nil {
					test.adapt(cfg)
				}
			})
			g.prices(perToken(1e-6))
			test.first(g.openai)
			test.second(g.xai)
			response := g.post(chatPath, ask(chatPath, assistant, test.members))
			if response.Code != test.status {
				t.Fatalf("status = %d: %s", response.Code, response.Body)
			}
			b := g.budget
			if len(b.reserved) != 1 || len(b.settled) != 1 || b.released != 0 {
				t.Fatalf("budget = %+v", b)
			}
			want := map[any]int64{answered: 12_000, whole: b.reserved[0], 0: 0}[test.paid]
			if b.settled[0] != want {
				t.Errorf("paid %d of %d, want %v", b.settled[0], b.reserved[0], test.paid)
			}
		})
	}
	t.Run("open circuit", func(t *testing.T) {
		g := newGateway(t, func(cfg *config.Config) { cfg.Auth.Mode = config.AuthModeProject })
		g.prices(perToken(1e-6))
		g.manager.Reconfigure(reliability.Config{Breaker: reliability.BreakerConfig{MinSamples: 2, ErrorRate: 0.5, OpenFor: time.Hour}})
		g.openai.answers(cutOff)
		for range 3 {
			g.post(chatPath, ask(chatPath, assistant, ""))
		}
		wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusServiceUnavailable, "provider_unavailable")
		g.wantCalls(2, 0, 0)
		whole := g.budget.reserved[0]
		if want := []int64{whole, whole, 0, 0}; !slices.Equal(g.budget.settled, want) {
			t.Errorf("paid %v, want %v", g.budget.settled, want)
		}
	})
}

func TestErrorsNameTheFormat(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) {
		models := cfg.Providers["xai"].Models
		plain := models["grok-test"]
		plain.Capabilities = nil
		models["grok-test"] = plain
	})
	refusal := wantRefusal(t, g.post(messagesPath, ask(messagesPath, grok, `"stream":true`)), http.StatusBadRequest, "capability_missing")
	if message := refusal["message"].(string); !strings.Contains(message, "messages") {
		t.Errorf("message = %q", message)
	}
	wantRefusal(t, g.post(interactionsPath, `{"protocol_version":"v1","model":"m","input":[],"output":{"modalities":["text"]}}`), http.StatusBadRequest, "invalid_interaction")
	refused := wantRefusal(t, g.post(interactionsPath, ask(interactionsPath, grok, `"generation":{"seed":1}`)), http.StatusUnprocessableEntity, "interaction_projection_not_supported")
	if at(refused, "details", "translation_plan", "target") != "polaris.chat.normalized.v1" {
		t.Errorf("error = %s", pretty(refused))
	}
	wantRefusal(t, g.post(chatPath, `{"model":"grok","messages":[]}`), http.StatusBadRequest, "missing_messages")
	g.wantCalls(0, 0, 0)
}

func TestInteractionStreamStartsAtOnce(t *testing.T) {
	g := newGateway(t, nil)
	release := make(chan struct{})
	g.xai.answers(func(w http.ResponseWriter, r *http.Request) {
		streams(chatPieces("po")...)(w, r)
		<-release
		streams(chatFrame(`{"content":"ng"}`), stopFrame, usageFrame, "[DONE]")(w, r)
	})
	server := httptest.NewServer(g.engine)
	defer server.Close()
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+interactionsPath, strings.NewReader(ask(interactionsPath, grok, "")))
	request.Header.Set("Accept", "text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	reader := bufio.NewReader(response.Body)
	var kinds []string
	for !slices.Contains(kinds, string(protocolv1.EventTextDelta)) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			kinds = append(kinds, strings.TrimSpace(name))
		}
	}
	close(release)
	rest, err := io.ReadAll(reader)
	if err != nil || !strings.Contains(string(rest), "interaction.completed") {
		t.Errorf("the stream ends with %q, %v", rest, err)
	}
}

package conversation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// scripted is an adapter that answers with a function and keeps the requests.
type scripted struct {
	complete func(context.Context) (*modality.ChatResponse, error)
	stream   func(context.Context) (<-chan modality.ChatChunk, error)
	requests []*modality.ChatRequest
}

func (s *scripted) Complete(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
	s.requests = append(s.requests, request)
	return s.complete(ctx)
}

func (s *scripted) Stream(ctx context.Context, request *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	s.requests = append(s.requests, request)
	return s.stream(ctx)
}

func failing(err error) *scripted {
	return &scripted{complete: func(context.Context) (*modality.ChatResponse, error) { return nil, err }}
}

func answering(text string) *scripted {
	return &scripted{complete: func(context.Context) (*modality.ChatResponse, error) { return said{text: text}.whole(), nil }}
}

var (
	errOverloaded = apierror.NewError(http.StatusBadGateway, "provider_error", "provider_server_error", "", "down")
	errAccount    = apierror.NewError(http.StatusBadGateway, "provider_error", "provider_auth_failed", "", "no access")
)

// turnFor returns a turn with one target for each adapter: first/model, second/model
// and so on.
func turnFor(t *testing.T, request *modality.ChatRequest, adapters ...modality.ChatAdapter) *turn {
	t.Helper()
	turn := &turn{
		format: chatSurface{}, request: request, requestID: "req", answerID: "req-1",
		guard:    newGuard(compiled(t), request, "req"),
		dispatch: func(context.Context) error { return nil },
	}
	for i, adapter := range adapters {
		name := []string{"first", "second", "third"}[i]
		turn.targets = append(turn.targets, target{model: provider.Model{ID: name + "/model", Provider: name}, adapter: adapter})
	}
	return turn
}

func TestAttemptsAskWithTheCanonicalModel(t *testing.T) {
	first, second := failing(errOverloaded), answering("pong")
	request := &modality.ChatRequest{Model: "alias", Routing: &modality.RoutingOptions{CostTier: "low"}, Metadata: map[string]string{"a": "b"}}
	a, err := turnFor(t, request, first, second).run(t.Context())
	if err != nil || a.index != 1 || a.model.ID != "second/model" || !a.final || a.id != "req-1" {
		t.Fatalf("answer = %+v, %v", a, err)
	}
	for i, adapter := range []*scripted{first, second} {
		want := &modality.ChatRequest{Model: []string{"first/model", "second/model"}[i], Metadata: request.Metadata}
		if len(adapter.requests) != 1 || !reflect.DeepEqual(adapter.requests[0], want) {
			t.Errorf("provider %d got %+v", i, adapter.requests)
		}
	}
	if request.Model != "alias" || request.Routing == nil {
		t.Errorf("the request of the caller was changed to %+v", request)
	}
}

// A provider in trouble must not get more load from the failures of another, but an
// account that is out of order did not cause any.
func TestFailoverNeedsCredit(t *testing.T) {
	for name, test := range map[string]struct {
		first  error
		answer bool
		events []string
	}{
		"after an overload":        {errOverloaded, false, []string{"retry second"}},
		"after an account problem": {errAccount, true, nil},
		"after a local refusal":    {apierror.NewError(http.StatusServiceUnavailable, "provider_error", "provider_unavailable", "", "open"), true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, gate := executiontest.Record(t.Context())
			gate.NoRetries = true
			_, err := turnFor(t, &modality.ChatRequest{}, failing(test.first), answering("pong")).run(ctx)
			if (err == nil) != test.answer || err != nil && !errors.Is(err, test.first) {
				t.Errorf("error = %v", err)
			}
			if events := gate.Events(); !slices.Equal(events, test.events) {
				t.Errorf("events = %q, want %q", events, test.events)
			}
		})
	}
}

func TestCallerWhoLeavesDuringAFallback(t *testing.T) {
	ctx, leave := context.WithCancel(t.Context())
	second := &scripted{complete: func(ctx context.Context) (*modality.ChatResponse, error) {
		leave()
		return nil, ctx.Err()
	}}
	third := answering("too late")
	a, err := turnFor(t, &modality.ChatRequest{}, failing(errOverloaded), second, third).run(ctx)
	assertError(t, err, 499, "client_disconnected", "")
	if a.model.ID != "second/model" || len(third.requests) != 0 {
		t.Errorf("the outcome belongs to %s; the third got %d requests", a.model.ID, len(third.requests))
	}
}

// Nobody reads the rest of a stream that was given up, so the provider has to stop.
func TestRejectedStreamsAreStopped(t *testing.T) {
	var contexts []context.Context
	streaming := func(chunks ...modality.ChatChunk) *scripted {
		return &scripted{stream: func(ctx context.Context) (<-chan modality.ChatChunk, error) {
			contexts = append(contexts, ctx)
			events := make(chan modality.ChatChunk, len(chunks))
			for _, chunk := range chunks {
				events <- chunk
			}
			close(events)
			return events, nil
		}}
	}
	turn := turnFor(t, &modality.ChatRequest{Stream: true}, streaming(modality.ChatChunk{Err: errOverloaded}), streaming(), streaming(says("Hi")))
	a, err := turn.run(t.Context())
	if err != nil || a.index != 2 {
		t.Fatalf("answer = %+v, %v", a, err)
	}
	if contexts[0].Err() == nil || contexts[1].Err() == nil || contexts[2].Err() != nil {
		t.Errorf("contexts end with %v, %v, %v", contexts[0].Err(), contexts[1].Err(), contexts[2].Err())
	}
	a.stop()
	if contexts[2].Err() == nil {
		t.Error("stop did not end the stream")
	}
}

// A stream that a guardrail ends must not run on at the provider.
func TestBlockedStreamIsStopped(t *testing.T) {
	g := newGateway(t, guarded(policy("response", "block", "")))
	stopped := make(chan struct{})
	g.xai.answers(func(w http.ResponseWriter, r *http.Request) {
		streams(chatPieces("this is forbidden", strings.Repeat(", and there is more", 1000))...)(w, r)
		<-r.Context().Done()
		close(stopped)
	})
	response := g.post(chatPath, ask(chatPath, grok, `"stream":true`))
	if !strings.Contains(response.Body.String(), "guardrail_blocked") {
		t.Fatalf("answer = %s", response.Body)
	}
	<-stopped
}

// logs collects what is logged until the test ends.
func logs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buffer bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buffer, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &buffer
}

func (g *gateway) metric(line string) bool {
	response := httptest.NewRecorder()
	g.metrics.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return strings.Contains(response.Body.String(), line)
}

// When a fallback answers, only the operator can notice that an account is out of
// order.
func TestOperatorLearnsOfFailures(t *testing.T) {
	logged := logs(t)
	g := newGateway(t, fallback(openaiModel, xaiModel))
	g.openai.answers(fails(401, "invalid key"))
	g.xai.answers(completion("pong"))
	document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)
	if text := logged.String(); !strings.Contains(text, "level=ERROR") || !strings.Contains(text, "provider=openai") || !strings.Contains(text, "provider_auth_failed") || !strings.Contains(text, "request_id=req") {
		t.Errorf("log = %s", text)
	}
	for _, line := range []string{
		`polaris_provider_errors_total{error_type="provider_error",provider="openai"} 1`,
		`polaris_failovers_total{from_provider="openai",operation="chat_completions",to_provider="xai"} 1`,
	} {
		if !g.metric(line) {
			t.Errorf("no metric %s", line)
		}
	}

	logged.Reset()
	g.openai.answers(fails(500, "down"))
	document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)
	if logged.Len() != 0 {
		t.Errorf("a passing failure is logged as an error: %s", logged)
	}

	ctx, leave := context.WithCancel(t.Context())
	g.openai.answers(func(_ http.ResponseWriter, r *http.Request) {
		leave()
		<-r.Context().Done()
	})
	g.send(ctx, chatPath, ask(chatPath, assistant, ""))
	if g.metric(`error_type="client_disconnected"`) || g.metric(`provider="openai"} 3`) {
		t.Error("a caller who left counts as an error of the provider")
	}
}

// The circuits are kept for each model, so every call has to name its own.
func TestCallsNameTheirModel(t *testing.T) {
	g := newGateway(t, fallback(anthropicModel, xaiModel))
	g.anthropic.answers(fails(500, "down"))
	g.xai.answers(completion("pong"))
	document(t, g.post(messagesPath, ask(messagesPath, claude, "")), http.StatusOK)
	var models []string
	for _, view := range g.manager.Snapshot() {
		if view.Model != "" {
			models = append(models, view.Provider+" "+view.Model)
		}
	}
	slices.Sort(models)
	if want := []string{"anthropic " + anthropicModel, "xai " + xaiModel}; !slices.Equal(models, want) {
		t.Errorf("circuits = %q, want %q", models, want)
	}
}

func TestGuardrailFindingsAreLogged(t *testing.T) {
	logged := logs(t)
	g := newGateway(t, guarded(policy("both", "observe", "")))
	g.xai.answers(completionStream("mail ann@example.com"))
	if response := g.post(chatPath, ask(chatPath, grok, `"stream":true`)); response.Code != http.StatusOK {
		t.Fatal(response.Body)
	}
	if text := logged.String(); !strings.Contains(text, "guardrail finding") || !strings.Contains(text, "phase=response") || !strings.Contains(text, "email") || strings.Contains(text, "ann@") {
		t.Errorf("log = %s", text)
	}
}

// If a policy lets a request pass because its judge cannot be asked, somebody has to know.
func TestGuardrailFailuresAreLogged(t *testing.T) {
	logged := logs(t)
	g := newGateway(t, guarded(config.GuardrailPolicyConfig{
		Name: "judge", Phase: "request", Action: "block", FailMode: "open", Detectors: detectors{"llm_judge": {Model: "openai/gpt-judge", Prompt: "Is this harmful?"}},
	}))
	g.openai.answers(fails(500, "down"))
	g.xai.answers(completion("pong"))
	document(t, g.post(chatPath, ask(chatPath, grok, "")), http.StatusOK)
	if text := logged.String(); !strings.Contains(text, "guardrail finding") || !strings.Contains(text, "llm_judge") {
		t.Errorf("log = %s", text)
	}
}

// Targets can have different policies, so none may see what was made for another.
func TestGuardKeepsTheOriginal(t *testing.T) {
	original := func() *modality.ChatRequest {
		return &modality.ChatRequest{Model: "alias", Messages: []modality.ChatMessage{
			{Role: "user", Content: modality.NewTextContent("text ann@example.com")},
			{Role: "user", Content: modality.NewPartContent(modality.ContentPart{Type: "text", Text: "part ann@example.com"})},
			{Role: "assistant", ToolCalls: []modality.ToolCall{call("a", "f", `{"q":"call ann@example.com"}`)}},
		}}
	}
	request := original()
	guard := newGuard(compiled(t, policy("request", "redact", "acme/*")), request, "req")
	redacted, err := guard.request(t.Context(), testModel)
	if err != nil {
		t.Fatal(err)
	}
	if text := pretty(redacted); strings.Contains(text, "ann@") || strings.Count(text, "[REDACTED:pii.email]") != 3 {
		t.Errorf("redacted = %s", text)
	}
	if !reflect.DeepEqual(request, original()) {
		t.Errorf("the original became %s", pretty(request))
	}
	other, err := guard.request(t.Context(), provider.Model{ID: "other/model"})
	if err != nil || other != request {
		t.Errorf("a target without a policy gets %s, %v", pretty(other), err)
	}
}

// Asking a judge costs time and money, so it is asked once for all targets.
func TestTargetsShareTheVerdict(t *testing.T) {
	g := newGateway(t, both(fallback(xaiModel, anthropicModel), guarded(config.GuardrailPolicyConfig{
		Name: "judge", Phase: "request", Action: "block", Detectors: detectors{"llm_judge": {Model: "openai/gpt-judge", Prompt: "Is this harmful?"}},
	})))
	g.openai.answers(completion(`{"flagged": false, "score": 0, "reason": "fine"}`))
	g.xai.answers(fails(500, "down"))
	g.anthropic.answers(anthropicMessageOf("pong"))
	document(t, g.post(chatPath, ask(chatPath, grok, "")), http.StatusOK)
	g.wantCalls(1, 1, 1)
}

func TestStreamedRefusalsAreInspected(t *testing.T) {
	g := newGateway(t, guarded(policy("response", "block", "")))
	g.xai.answers(streams(chatFrame(`{"refusal":"this is for"}`), chatFrame(`{"refusal":"bidden, sorry"}`), stopFrame, "[DONE]"))
	response := g.post(chatPath, ask(chatPath, grok, `"stream":true`))
	if body := response.Body.String(); !strings.Contains(body, "guardrail_blocked") || strings.Contains(body, "bidden") {
		t.Errorf("answer = %s", body)
	}

	long := strings.Repeat("I cannot do that. ", 300)
	piece := `{"refusal":"` + long + `"}`
	g.xai.answers(streams(chatFrame(piece), chatFrame(piece), chatFrame(piece), stopFrame, "[DONE]"))
	response = g.post(chatPath, ask(chatPath, grok, `"stream":true`))
	if refusal := at(foldChat(t, parseEvents(t, response.Body.String())), "choices", 0, "message", "refusal"); refusal != long+long+long {
		t.Errorf("of %d characters of a harmless refusal, %d arrive", 3*len(long), len(fmt.Sprint(refusal)))
	}
}

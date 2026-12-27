package conversation

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/guardrails"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gin-gonic/gin"
)

// limitedWriter is a connection that breaks after some events.
type limitedWriter struct {
	*httptest.ResponseRecorder
	left, late int
}

func (w *limitedWriter) Write(event []byte) (int, error) {
	if w.left == 0 {
		w.late++
		return 0, errors.New("broken pipe")
	}
	w.left--
	return w.ResponseRecorder.Write(event)
}

func (w *limitedWriter) WriteString(event string) (int, error) { return w.Write([]byte(event)) }

// Whatever event the caller misses first, nothing may follow it.
func TestWritersStopWhenTheCallerHasGone(t *testing.T) {
	chunks := []modality.ChatChunk{
		says("Looking."), delta(modality.ChatDelta{Refusal: "No."}), calls(fragment(0, "a", "f", `{"q":`), fragment(1, "b", "g", "{}")), calls(fragment(0, "", "", "1}")),
		{Choices: ends("tool_calls").Choices, Usage: &modality.Usage{PromptTokens: 1}},
	}
	chunks[4].Choices[0].Citations = []modality.Citation{{Title: "nowhere"}}
	for _, format := range formats {
		t.Run(format.surface.name(), func(t *testing.T) {
			for events := 0; ; events++ {
				connection := &limitedWriter{ResponseRecorder: httptest.NewRecorder(), left: events}
				c, _ := gin.CreateTestContext(connection)
				out := openSink(c)
				a := testAnswer()
				stream := make(chan modality.ChatChunk, len(chunks))
				for _, chunk := range chunks {
					stream <- chunk
				}
				close(stream)
				a.chunks = chunkSource(stream)
				if err := a.chunks.open(t.Context()); err != nil {
					t.Fatal(err)
				}
				err := a.relayChunks(t.Context(), nil, format.surface.stream(a, out), out)
				if err == nil {
					if events < 5 {
						t.Errorf("only %d events", events)
					}
					return
				}
				var unwritten *writeError
				if !errors.As(err, &unwritten) || connection.late != 1 {
					t.Errorf("after %d events: %v, and %d attempts to write more", events, err, connection.late)
				}
			}
		})
	}
}

func TestCallerWhoCannotBeReached(t *testing.T) {
	g := newGateway(t, nil)
	g.xai.answers(completionStream("po", "ng"))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, chatPath, strings.NewReader(ask(chatPath, grok, `"stream":true`)))
	connection := &limitedWriter{ResponseRecorder: httptest.NewRecorder(), left: 1}
	g.engine.ServeHTTP(connection, request)
	if outcome := g.reported(); outcome.ErrorType != "stream_write_error" || outcome.UsageComplete || connection.late != 1 {
		t.Errorf("outcome = %+v after %d attempts to write more", outcome, connection.late)
	}
	if len(g.errors) != 0 {
		t.Errorf("the provider is blamed for %v", g.errors)
	}
}

func compiled(t *testing.T, policies ...config.GuardrailPolicyConfig) *guardrails.Set {
	t.Helper()
	set, err := guardrails.Compile(chatPolicies(config.GuardrailsConfig{Enabled: true, Policies: policies}), guardrails.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// A citation repeats what a source says, so it is inspected like the answer.
func TestGuardReadsCitations(t *testing.T) {
	quoting := func() *modality.ChatResponse {
		return said{text: "See there.", reason: "stop", citations: []modality.Citation{{
			Title: "Letter", CitedText: "from ann@example.com", RawMeta: []byte(`{"cited_text":"from ann@example.com"}`),
		}}}.whole()
	}
	request := &modality.ChatRequest{Model: "assistant"}
	for action, want := range map[string]struct {
		quote string
		raw   bool
	}{"redact": {"", false}, "observe": {"from ann@example.com", true}} {
		guard := newGuard(compiled(t, policy("response", action, "")), request, "req")
		response := quoting()
		if err := guard.response(t.Context(), testModel, response); err != nil {
			t.Fatal(err)
		}
		citation := response.Choices[0].Citations[0]
		if (citation.RawMeta != nil) != want.raw || want.quote != "" && citation.CitedText != want.quote || want.quote == "" && strings.Contains(citation.CitedText, "ann") {
			t.Errorf("%s: citation = %+v", action, citation)
		}

		stream := guard.stream(t.Context(), testModel)
		last := ends("stop")
		last.Choices[0].Citations = quoting().Choices[0].Citations
		if err := stream.chunk(&last); err != nil {
			t.Fatal(err)
		}
		if streamedCitation := last.Choices[0].Citations[0]; streamedCitation.CitedText != citation.CitedText || (streamedCitation.RawMeta != nil) != want.raw {
			t.Errorf("%s: streamed citation = %+v", action, streamedCitation)
		}
	}
	blocking := newGuard(compiled(t, config.GuardrailPolicyConfig{Name: "p", Action: "block", Detectors: detectors{"content": {Terms: []string{"Letter"}}}}), request, "req")
	assertError(t, blocking.response(t.Context(), testModel, quoting()), 400, "guardrail_blocked", "")
}

// Text that was held back must not follow a call that the model made after it.
func TestStreamGuardKeepsTheOrder(t *testing.T) {
	guard := newGuard(compiled(t, policy("response", "redact", "")), &modality.ChatRequest{}, "req").stream(t.Context(), testModel)
	var order []string
	for _, chunk := range []modality.ChatChunk{says("mail ann"), calls(fragment(0, "a", "f", "{}")), says("after"), ends("tool_calls")} {
		if err := guard.chunk(&chunk); err != nil {
			t.Fatal(err)
		}
		for _, choice := range chunk.Choices {
			if choice.Delta.Content != "" {
				order = append(order, choice.Delta.Content)
			}
			for _, call := range choice.Delta.ToolCalls {
				order = append(order, call.ID+call.Function.Arguments)
			}
		}
	}
	if got := strings.Join(order, "|"); !strings.HasPrefix(got, "mail ann|a|after") || !strings.HasSuffix(got, "{}") {
		t.Errorf("order = %s", got)
	}
}

func TestOwnCalls(t *testing.T) {
	ctx := context.Background()
	if _, err := (ownCalls{}).Complete(ctx, "openai/gpt-judge", "?"); err == nil {
		t.Error("a judge without a registry answered")
	}
	g := newGateway(t, nil)
	own := ownCalls{runtime: g.holder}
	for _, name := range []string{"nobody", "openai/embed-test"} {
		if _, err := own.Complete(ctx, name, "?"); err == nil {
			t.Errorf("%s judged", name)
		}
	}
	if _, err := own.Embed(ctx, "openai/gpt-judge", "?"); err == nil {
		t.Error("a chat model embedded")
	}
	g.openai.answers(completionOf(`{"index":0,"message":{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"thinking","thinking":"b"},{"type":"text","text":"c"}]},"finish_reason":"stop"}`))
	if answer, err := own.Complete(ctx, "openai/gpt-judge", "?"); err != nil || answer != "ac" {
		t.Errorf("Complete() = %q, %v", answer, err)
	}
	g.openai.answers(fails(500, "down"))
	if _, err := own.Complete(ctx, "openai/gpt-judge", "?"); err == nil {
		t.Error("a failure is an answer")
	}
}

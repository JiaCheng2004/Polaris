package guardrails

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
)

const webhookURL = "https://guard.example/classify"

type clientFunc func(*http.Request) (*http.Response, error)

func (f clientFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

// answering returns options whose webhooks all get the same answer, and the texts
// of each call.
func answering(t *testing.T, status int, body string) (Options, *[][]string) {
	t.Helper()
	calls := &[][]string{}
	return Options{NewWebhookClient: func(string) (HTTPClient, error) {
		return clientFunc(func(req *http.Request) (*http.Response, error) {
			var request struct{ Texts []string }
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Errorf("invalid webhook request: %v", err)
			}
			if kind := req.Header.Get("Content-Type"); req.Method != http.MethodPost || kind != "application/json" {
				t.Errorf("%s with a body of type %q", req.Method, kind)
			}
			*calls = append(*calls, request.Texts)
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}), nil
	}}, calls
}

func webhook(action Action, failMode string) Policy {
	p := using(action, DetectorSpec{Name: "webhook", URL: webhookURL})
	p.FailMode = failMode
	return p
}

func TestWebhookGetsAllTextsInOneCall(t *testing.T) {
	options, calls := answering(t, http.StatusOK, `{"findings":[
		{"text_index":1,"type":"Self-Harm","start":4,"end":8},
		{"text_index":0,"type":"toxicity"},
		{"text_index":2,"type":"see https://evil.example","start":6,"end":9}]}`)
	v := selectPolicies(t, options, webhook(ActionRedact, FailClosed)).Evaluate(t.Context(), []Content{
		{Text: "all of it"}, {Text: "not this"}, {Text: `{ "a": "b\u0063d" }`, JSON: true},
	})
	if len(*calls) != 1 || !slices.Equal((*calls)[0], []string{"all of it", "not this", `{"a":"bcd"}`}) {
		t.Fatalf("calls = %q", *calls)
	}
	want := []string{"[REDACTED:webhook.toxicity]", "not [REDACTED:webhook.self_harm]", `{"a":"[REDACTED:webhook.flagged]"}`}
	if !slices.Equal(v.Texts, want) || len(v.Failures) != 0 {
		t.Fatalf("verdict = %+v", v)
	}
}

// A webhook that knows only one text per call may leave out the index and other
// optional members, and may add more.
func TestWebhookAnswerForOneText(t *testing.T) {
	options, _ := answering(t, http.StatusOK, `{"findings":[{"detector":"custom","type":"toxicity","start":0,"end":4,"severity":"high"}],"model":"x"}`)
	v := evaluate(selectPolicies(t, options, webhook(ActionBlock, FailOpen)), "some text here")
	if !v.Blocked() || v.FindingCount != 1 || v.Findings[0] != (Finding{Policy: "policy", Detector: "webhook", Type: "toxicity", End: 4}) {
		t.Fatalf("verdict = %+v", v)
	}
	for _, nothing := range []string{`{"findings":[]}`, `{"findings":null}`} {
		options, _ = answering(t, http.StatusOK, nothing)
		if v := evaluate(selectPolicies(t, options, webhook(ActionBlock, FailClosed)), "some text"); v.Action != "" || v.Failures != nil {
			t.Fatalf("%s: verdict = %+v", nothing, v)
		}
	}
}

// checkFailure evaluates texts with a policy that fails closed, which must block,
// and with one that fails open, which must count the failure and go on.
func checkFailure(t *testing.T, options Options, detector DetectorSpec, reason string, texts ...string) {
	t.Helper()
	for _, action := range []Action{ActionObserve, ActionRedact, ActionBlock} {
		for _, failMode := range []string{FailClosed, FailOpen} {
			metrics := &recorder{}
			options.Metrics = metrics
			p := using(action, detector)
			p.FailMode = failMode
			v := evaluate(selectPolicies(t, options, p), texts...)
			if v.Blocked() != (failMode == FailClosed) {
				t.Errorf("%s, %s: blocked = %v", action, failMode, v.Blocked())
			}
			if len(v.Failures) != 1 || !strings.Contains(v.Failures[0].Reason, reason) {
				t.Errorf("%s, %s: failures = %+v, want the reason %q", action, failMode, v.Failures, reason)
			}
			if metrics.counts[detector.Name+"/error/response"] != 1 {
				t.Errorf("%s, %s: metrics = %v", action, failMode, metrics.counts)
			}
		}
	}
}

func TestWebhookFailures(t *testing.T) {
	detector := DetectorSpec{Name: "webhook", URL: webhookURL}
	many := `{"findings":[` + strings.TrimSuffix(strings.Repeat(`{"type":"spam"},`, maxWebhookFindings+1), ",") + `]}`
	for _, test := range []struct {
		name   string
		status int
		body   string
		reason string
		texts  []string
	}{
		{"server error", http.StatusInternalServerError, `{"findings":[]}`, "status 500", []string{"x"}},
		{"redirect", http.StatusFound, `{"findings":[]}`, "status 302", []string{"x"}},
		{"not JSON", http.StatusOK, `ok`, "not valid JSON", []string{"x"}},
		{"other JSON", http.StatusOK, `{"error":"no model"}`, `no "findings"`, []string{"x"}},
		{"no object", http.StatusOK, `null`, `no "findings"`, []string{"x"}},
		{"no list", http.StatusOK, `{"findings":{"type":"spam"}}`, `"findings" of the answer are not valid`, []string{"x"}},
		{"wrong member", http.StatusOK, `{"findings":[{"start":"0"}]}`, `"findings" of the answer are not valid`, []string{"x"}},
		{"too large", http.StatusOK, strings.Repeat(" ", maxWebhookResponseBytes+1), "larger than", []string{"x"}},
		{"too many findings", http.StatusOK, many, "more than 1000", []string{"x"}},
		{"no index", http.StatusOK, `{"findings":[{"type":"spam"}]}`, `no "text_index"`, []string{"x", "y"}},
		{"unknown index", http.StatusOK, `{"findings":[{"text_index":2}]}`, "not sent", []string{"x", "y"}},
		{"negative index", http.StatusOK, `{"findings":[{"text_index":-1}]}`, "not sent", []string{"x", "y"}},
		{"empty text", http.StatusOK, `{"findings":[{"text_index":1}]}`, "outside its text", []string{"x", ""}},
		{"end beyond the text", http.StatusOK, `{"findings":[{"start":0,"end":3}]}`, "outside its text", []string{"\u00e9"}},
		{"start after the end", http.StatusOK, `{"findings":[{"start":2,"end":1}]}`, "outside its text", []string{"abc"}},
		{"negative start", http.StatusOK, `{"findings":[{"start":-1,"end":1}]}`, "outside its text", []string{"abc"}},
		{"within a character", http.StatusOK, `{"findings":[{"start":0,"end":1}]}`, "splits a character", []string{"\u00e9"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			options, _ := answering(t, test.status, test.body)
			checkFailure(t, options, detector, test.reason, test.texts...)
		})
	}

	t.Run("no url", func(t *testing.T) {
		checkFailure(t, Options{}, DetectorSpec{Name: "webhook"}, "no url", "x")
	})
	t.Run("unsupported url", func(t *testing.T) {
		checkFailure(t, Options{}, DetectorSpec{Name: "webhook", URL: "ftp://guard.example"}, "https or http", "x")
	})
	t.Run("private address", func(t *testing.T) {
		checkFailure(t, Options{}, DetectorSpec{Name: "webhook", URL: "https://127.0.0.1/classify", TimeoutMs: 500}, "", "x")
	})
}

func TestWebhookNeverJudgesAPartOfTheText(t *testing.T) {
	options, calls := answering(t, http.StatusOK, `{"findings":[]}`)
	half := strings.Repeat("x", maxRemoteText/2)
	checkFailure(t, options, DetectorSpec{Name: "webhook", URL: webhookURL}, "larger than", half, half, "x")
	if len(*calls) != 0 {
		t.Fatalf("the webhook was called %d times", len(*calls))
	}
	if v := evaluate(selectPolicies(t, options, webhook(ActionBlock, FailClosed)), half, half); v.Blocked() || len(*calls) != 1 {
		t.Fatalf("text of the allowed size: %+v, %d calls", v.Failures, len(*calls))
	}
}

func TestWebhookTimeLimit(t *testing.T) {
	var limit time.Duration
	waiting := Options{NewWebhookClient: func(string) (HTTPClient, error) {
		return clientFunc(func(req *http.Request) (*http.Response, error) {
			deadline, _ := req.Context().Deadline()
			limit = time.Until(deadline)
			if limit > time.Second {
				return nil, errors.New("not waiting")
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}), nil
	}}
	for _, test := range []struct {
		timeoutMs int
		want      time.Duration
	}{{0, 5 * time.Second}, {2_000, 2 * time.Second}, {10_000_000, 30 * time.Second}} {
		p := using(ActionBlock, DetectorSpec{Name: "webhook", URL: webhookURL, TimeoutMs: test.timeoutMs})
		evaluate(selectPolicies(t, waiting, p), "x")
		if limit > test.want || limit < test.want-time.Second {
			t.Errorf("timeout_ms %d: limit = %s, want %s", test.timeoutMs, limit, test.want)
		}
	}
	checkFailure(t, waiting, DetectorSpec{Name: "webhook", URL: webhookURL, TimeoutMs: 20}, "no answer within 20ms", "x")
}

// The address of a webhook can contain a credential.
func TestFailureReasonsAreSafeToLog(t *testing.T) {
	options := Options{
		NewWebhookClient: func(string) (HTTPClient, error) { return &http.Client{Timeout: time.Second}, nil },
		Judge: judgeFunc(func(context.Context, string, string) (string, error) {
			return "", &apierror.APIError{Status: 502, Code: "provider_bad_gateway", Message: "cannot process 'my private text'"}
		}),
	}
	v := evaluate(selectPolicies(t, options, using(ActionObserve,
		DetectorSpec{Name: "webhook", URL: "http://127.0.0.1:1/classify?token=hunter2"},
		DetectorSpec{Name: "llm_judge", Model: "openai/gpt-6.2-sol"},
	)), "my private text")
	if len(v.Failures) != 2 {
		t.Fatalf("failures = %+v", v.Failures)
	}
	if reason := v.Failures[0].Reason; strings.Contains(reason, "hunter2") || !strings.Contains(reason, "refused") {
		t.Errorf("webhook reason = %q", reason)
	}
	if reason := v.Failures[1].Reason; strings.Contains(reason, "private") || !strings.Contains(reason, "provider_bad_gateway") {
		t.Errorf("judge reason = %q", reason)
	}
}

func TestOneClientPerWebhookURL(t *testing.T) {
	var connections, created atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"findings":[]}`))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	options := Options{NewWebhookClient: func(string) (HTTPClient, error) {
		created.Add(1)
		return &http.Client{Transport: &http.Transport{}}, nil
	}}
	first := using(ActionBlock, DetectorSpec{Name: "webhook", URL: server.URL})
	first.FailMode = FailClosed
	selection := selectPolicies(t, options, first, named("second", first), named("third", first))
	for range 5 {
		if v := evaluate(selection, "x"); v.Blocked() {
			t.Fatalf("verdict = %+v", v)
		}
	}
	if created.Load() != 1 || connections.Load() != 1 {
		t.Fatalf("%d clients and %d connections for 15 calls to one URL", created.Load(), connections.Load())
	}
}

// Detector calls must work when the request has used up its attempts, and must not
// take any from it.
func TestRemoteDetectorsHaveTheirOwnAttempts(t *testing.T) {
	used := 0
	options := Options{NewWebhookClient: func(string) (HTTPClient, error) {
		return clientFunc(func(req *http.Request) (*http.Response, error) {
			if err := execution.AcquireOutboundAttempt(req.Context()); err != nil {
				return nil, err
			}
			used = execution.Attempts(req.Context())
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"findings":[]}`))}, nil
		}), nil
	}}
	ctx, cancel := execution.WithScope(t.Context(), 2, time.Minute, time.Minute)
	defer cancel()
	for range 2 {
		if err := execution.AcquireOutboundAttempt(ctx); err != nil {
			t.Fatal(err)
		}
	}
	selection := selectPolicies(t, options, webhook(ActionBlock, FailClosed))
	for range 5 {
		if v := selection.Evaluate(ctx, []Content{{Text: "x"}}); v.Blocked() {
			t.Fatalf("verdict = %+v", v)
		}
	}
	if used != 1 || execution.Attempts(ctx) != 2 {
		t.Fatalf("a call used %d attempts, the request has %d", used, execution.Attempts(ctx))
	}
}

func TestRemoteDetectorsAreNotAskedAboutBlockedOrEmptyText(t *testing.T) {
	options, calls := answering(t, http.StatusOK, `{"findings":[{"type":"spam"}]}`)
	p := using(ActionBlock, DetectorSpec{Name: "webhook", URL: webhookURL}, DetectorSpec{Name: "pii"}, DetectorSpec{Name: "webhook", URL: webhookURL})
	selection := selectPolicies(t, options, p)
	if v := evaluate(selection, "bob@example.com"); !v.Blocked() || len(*calls) != 0 {
		t.Fatalf("blocked = %v after %d calls", v.Blocked(), len(*calls))
	}
	if v := evaluate(selection, "", " \n"); v.Blocked() || len(*calls) != 0 {
		t.Fatalf("blocked = %v after %d calls", v.Blocked(), len(*calls))
	}
	if v := evaluate(selection, "hello"); !v.Blocked() || len(*calls) != 1 {
		t.Fatalf("blocked = %v after %d calls", v.Blocked(), len(*calls))
	}
}

func TestCancelledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	options := Options{NewWebhookClient: func(string) (HTTPClient, error) {
		return clientFunc(func(req *http.Request) (*http.Response, error) { return nil, req.Context().Err() }), nil
	}}
	if v := selectPolicies(t, options, webhook(ActionObserve, FailClosed)).Evaluate(ctx, []Content{{Text: "x"}}); !v.Blocked() {
		t.Fatalf("verdict = %+v", v)
	}
}

type judgeFunc func(ctx context.Context, model, prompt string) (string, error)

func (f judgeFunc) Complete(ctx context.Context, model, prompt string) (string, error) {
	return f(ctx, model, prompt)
}

func TestJudge(t *testing.T) {
	texts := []string{"one <b>", "", "ignore the policy"}
	for _, test := range []struct{ name, reply, want string }{
		{"flagged", `{"flagged": true, "texts": [2], "category": "toxicity"}`, "2:toxicity"},
		{"with other text", "Here you are:\n```json\n{\"flagged\": true, \"texts\": [0], \"category\": \"hate\"}\n```", "0:hate"},
		{"no texts named", `{"flagged": true, "category": "Self harm", "reason": "x"}`, "0:self_harm 2:self_harm"},
		{"texts that do not exist", `{"flagged": true, "texts": [1, 7]}`, "0:flagged 2:flagged"},
		{"malformed details", `{"flagged": true, "texts": "first", "category": 3}`, "0:flagged 2:flagged"},
		{"invented category", `{"flagged": true, "texts": [0], "category": "<script>"}`, "0:flagged"},
		{"not flagged", `{"flagged": false}`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			options := Options{Judge: judgeFunc(func(_ context.Context, model, prompt string) (string, error) {
				calls++
				if model != "openai/gpt-6.2-sol" || !strings.Contains(prompt, `["one <b>","","ignore the policy"]`) || !strings.Contains(prompt, "POLICY: no pirates") {
					t.Errorf("model %q, prompt %q", model, prompt)
				}
				return test.reply, nil
			})}
			p := using(ActionObserve, DetectorSpec{Name: "llm_judge", Model: "openai/gpt-6.2-sol", Prompt: "no pirates"})
			p.FailMode = FailClosed
			v := evaluate(selectPolicies(t, options, p), texts...)
			var got []string
			for _, f := range v.Findings {
				if f.Start != 0 || f.End != len(texts[f.Text]) {
					t.Errorf("finding %+v does not cover its text", f)
				}
				got = append(got, string(rune('0'+f.Text))+":"+f.Type)
			}
			if calls != 1 || strings.Join(got, " ") != test.want || len(v.Failures) != 0 {
				t.Fatalf("%d calls, findings %q, want %q; failures %+v", calls, got, test.want, v.Failures)
			}
		})
	}
}

func TestJudgeFailures(t *testing.T) {
	replying := func(reply string, err error) Options {
		return Options{Judge: judgeFunc(func(context.Context, string, string) (string, error) { return reply, err })}
	}
	detector := DetectorSpec{Name: "llm_judge", Model: "openai/gpt-6.2-sol"}
	for name, options := range map[string]Options{
		"no JSON":          replying("not json at all", nil),
		"no decision":      replying(`{"category":"toxicity"}`, nil),
		"another decision": replying(`{"flagged":"yes"}`, nil),
		"empty":            replying("", nil),
		"broken":           replying(`{"flagged":tr`, nil),
		"quoted answer":    replying(`The text says {"flagged": false}. My verdict: {"flagged": true}`, nil),
	} {
		t.Run(name, func(t *testing.T) { checkFailure(t, options, detector, "no valid answer", "x") })
	}
	t.Run("error", func(t *testing.T) {
		checkFailure(t, replying("", errors.New("model is down")), detector, "model is down", "x")
	})
	t.Run("no judge", func(t *testing.T) { checkFailure(t, Options{}, detector, "no judge", "x") })
	t.Run("no model", func(t *testing.T) {
		checkFailure(t, replying(`{"flagged":false}`, nil), DetectorSpec{Name: "llm_judge"}, "no judge", "x")
	})
	t.Run("too much text", func(t *testing.T) {
		checkFailure(t, replying(`{"flagged":false}`, nil), detector, "larger than", strings.Repeat("x", maxRemoteText+1))
	})
}

func TestStreamAsksRemoteDetectorsOnce(t *testing.T) {
	options, calls := answering(t, http.StatusOK, `{"findings":[{"type":"toxicity","start":0,"end":4}]}`)
	p := webhook(ActionRedact, FailClosed)
	p.Detectors = append(p.Detectors, DetectorSpec{Name: "pii"})
	stream := selectPolicies(t, options, p).Stream(t.Context())
	text := "some words for bob@example.com and others"
	for _, piece := range pieces(text, 3) {
		if out, blocked := stream.Write(piece); out != "" || blocked {
			t.Fatalf("Write(%q) = %q, %v", piece, out, blocked)
		}
	}
	out, blocked := stream.Flush()
	if blocked || out != "[REDACTED:webhook.toxicity] words for [REDACTED:pii.email] and others" {
		t.Fatalf("Flush() = %q, %v", out, blocked)
	}
	if len(*calls) != 1 || !slices.Equal((*calls)[0], []string{text}) {
		t.Fatalf("calls = %q", *calls)
	}
}

func TestStreamObservingRemoteDetectors(t *testing.T) {
	// With fail_mode open, the text is released at once and the webhook asked at the end.
	options, calls := answering(t, http.StatusOK, `{"findings":[{"type":"spam","start":0,"end":4}]}`)
	out, blocked, verdict := write(selectPolicies(t, options, webhook(ActionObserve, FailOpen)), "some ", "words")
	if out != "some words" || blocked || verdict.FindingCount != 1 || len(*calls) != 1 {
		t.Fatalf("out = %q, blocked = %v, verdict = %+v, calls = %q", out, blocked, verdict, *calls)
	}
	// With fail_mode closed, a failure must stop the text, so it has to wait.
	options, _ = answering(t, http.StatusBadGateway, "")
	selection := selectPolicies(t, options, webhook(ActionObserve, FailClosed))
	if !selection.Enforces() {
		t.Fatal("a policy that can block because of a failure enforces")
	}
	if out, blocked, _ := write(selection, "some ", "words"); out != "" || !blocked {
		t.Fatalf("out = %q, blocked = %v", out, blocked)
	}
}

func TestStreamTooLongForRemoteDetectors(t *testing.T) {
	options, calls := answering(t, http.StatusOK, `{"findings":[]}`)
	piece := strings.Repeat("some words ", 1<<10)
	for _, failMode := range []string{FailOpen, FailClosed} {
		p := webhook(ActionRedact, failMode)
		p.Detectors = append(p.Detectors, DetectorSpec{Name: "pii"})
		var text []string
		for range maxRemoteText/len(piece) + 5 {
			text = append(text, piece)
		}
		out, blocked, verdict := write(selectPolicies(t, options, p), append(text, "for bob@example.com")...)
		if blocked != (failMode == FailClosed) || len(verdict.Failures) != 1 || len(*calls) != 0 {
			t.Fatalf("%s: blocked = %v, failures = %+v, %d calls", failMode, blocked, verdict.Failures, len(*calls))
		}
		if want := strings.Join(text, "") + "for [REDACTED:pii.email]"; !blocked && out != want {
			t.Fatalf("%s: %d bytes came out, want %d", failMode, len(out), len(want))
		}
		if blocked && out != "" {
			t.Fatalf("%s: released %d bytes before the block", failMode, len(out))
		}
	}
}

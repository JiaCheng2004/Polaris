package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// validRequests has a request of every type that the client checks before it sends it.
func validRequests() map[reflect.Type]any {
	requests := map[reflect.Type]any{}
	for _, request := range []any{
		&MessagesRequest{MaxTokens: 1}, &VideoGenerationRequest{Duration: 4},
		&CreateHardBudgetRequest{Name: "n", LimitNanos: "1", Window: BudgetWindowDaily},
		&UpdateHardBudgetRequest{Name: "n", LimitNanos: "1", Window: BudgetWindowDaily, ExpectedVersion: 1},
		&CreateServiceAccountRequest{DisplayName: "n", Roles: []string{"reader"}},
		&CreateProjectAPIKeyRequest{Name: "n", PrincipalID: "p"},
		&FileUploadRequest{File: []byte("x")}, &FileReaderUploadRequest{Reader: strings.NewReader("x"), Size: 1},
		&FileURLUploadRequest{URL: "https://files.example/a.pdf"},
		interactionSDKRequest(),
	} {
		requests[reflect.TypeOf(request)] = request
	}
	return requests
}

// callEveryMethod calls each method that sends a request, with the argument for its pointer.
func callEveryMethod(t *testing.T, client *Client, argument func(reflect.Type) reflect.Value, check func(name string, optional bool, err error)) {
	t.Helper()
	value := reflect.ValueOf(client)
	for method, function := range value.Methods() {
		kind := function.Type()
		if kind.NumIn() == 0 || kind.In(0) != reflect.TypeFor[context.Context]() || strings.HasPrefix(method.Name, "Dial") {
			continue
		}
		arguments, optional := []reflect.Value{reflect.ValueOf(t.Context())}, true
		for in := range kind.Ins() {
			switch in.Kind() {
			case reflect.Interface: // the context
			case reflect.String:
				arguments = append(arguments, reflect.ValueOf("v1"))
			case reflect.Bool:
				arguments = append(arguments, reflect.ValueOf(true))
			case reflect.Int64:
				arguments = append(arguments, reflect.ValueOf(int64(1)))
			case reflect.Pointer:
				name := in.Elem().Name()
				optional = optional && (strings.HasSuffix(name, "Params") || strings.HasSuffix(name, "Options") || name == "CachePurgeRequest")
				arguments = append(arguments, argument(in))
			default:
				t.Fatalf("%s has an argument of the unknown type %s", method.Name, in)
			}
		}
		results := function.Call(arguments)
		err, _ := results[len(results)-1].Interface().(error)
		for _, result := range results[:len(results)-1] {
			if err != nil {
				if !result.IsZero() {
					t.Errorf("%s returns %v together with the error %v", method.Name, result, err)
				}
				continue
			}
			switch open := result.Interface().(type) {
			case io.Closer:
				_ = open.Close()
			case *FileContent:
				_ = open.Body.Close()
			}
		}
		check(method.Name, optional, err)
	}
}

// watchedTransport knows whether the client has released the last response.
type watchedTransport struct {
	ctx    context.Context
	closed bool
}

func (w *watchedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	if err == nil {
		w.ctx, w.closed = request.Context(), false
		response.Body = &watchedBody{response.Body, w}
	}
	return response, err
}

type watchedBody struct {
	io.ReadCloser
	watch *watchedTransport
}

func (b *watchedBody) Close() error {
	b.watch.closed = true
	return b.ReadCloser.Close()
}

// A response that stays open keeps its connection, and a context that nobody ends stays in
// the context of the caller.
func TestMethodsReleaseEveryResponse(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		transport := &watchedTransport{}
		client := newTestClient(t, newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			if accepted := r.Header.Get("Accept"); accepted == "text/event-stream" {
				w.Header().Set("Content-Type", accepted)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "{}")
		}).URL, WithHTTPClient(&http.Client{Transport: transport}))
		requests, opened := validRequests(), 0
		callEveryMethod(t, client, func(kind reflect.Type) reflect.Value {
			transport.ctx = nil
			if request, ok := requests[kind]; ok {
				return reflect.ValueOf(request)
			}
			return reflect.New(kind.Elem())
		}, func(name string, _ bool, err error) {
			if transport.ctx == nil {
				t.Fatalf("%s sent nothing: %v", name, err)
			}
			if err == nil {
				opened++
			}
			if !transport.closed || transport.ctx.Err() == nil {
				t.Errorf("%s with status %d: closed = %t, context = %v", name, status, transport.closed, transport.ctx.Err())
			}
		})
		if status == http.StatusOK && opened < 40 || status != http.StatusOK && opened != 0 {
			t.Errorf("%d methods succeeded with status %d", opened, status)
		}
	}
}

// The gateway knows each parameter by the name of its field.
func TestEveryParameterIsSent(t *testing.T) {
	var query atomic.Pointer[string]
	client := newTestClient(t, newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		query.Store(&r.URL.RawQuery)
		w.WriteHeader(http.StatusTeapot)
	}).URL)
	at := time.Date(2026, time.July, 31, 23, 59, 59, 500e6, time.FixedZone("CET", 3600)) // half a second before midnight
	wire := regexp.MustCompile("([a-z])([A-Z])")
	expected := map[string]url.Values{
		"ListBudgets": {"project_id": {"v1"}}, "ListPolicies": {"project_id": {"v1"}}, "ListProjects": {"include_archived": {"true"}},
		"ListModels": {"include_aliases": {"true"}}, "ListModelCapabilities": {"include_aliases": {"true"}}, "ArchiveHardBudget": {"expected_version": {"1"}},
	}
	requests, structures, sent := validRequests(), 0, url.Values{}
	callEveryMethod(t, client, func(kind reflect.Type) reflect.Value {
		if request, ok := requests[kind]; ok {
			return reflect.ValueOf(request)
		}
		argument := reflect.New(kind.Elem())
		if !strings.HasSuffix(kind.Elem().Name(), "Params") {
			return argument
		}
		structures++
		for field, value := range argument.Elem().Fields() {
			name := strings.ToLower(wire.ReplaceAllString(field.Name, "${1}_${2}"))
			switch value.Interface().(type) {
			case string:
				value.SetString("the " + name)
				sent.Set(name, "the "+name)
			case int:
				value.SetInt(100)
				sent.Set(name, "100")
			case *bool:
				value.Set(reflect.ValueOf(new(false)))
				sent.Set(name, "false")
			case *time.Time:
				value.Set(reflect.ValueOf(&at))
				sent.Set(name, "2026-07-31T22:59:59.5Z")
			default:
				t.Fatalf("%s.%s has an unknown type", kind, field.Name)
			}
		}
		return argument
	}, func(name string, _ bool, _ error) {
		if want, ok := expected[name]; ok {
			sent = want
		}
		if got := *query.Load(); got != sent.Encode() {
			t.Errorf("%s sent %q, want %q", name, got, sent.Encode())
		}
		sent = url.Values{}
	})
	if structures < 7 {
		t.Errorf("only %d methods have parameters", structures)
	}
}

func TestMethodsNeedTheirRequest(t *testing.T) {
	var sent atomic.Int32
	client := newTestClient(t, newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}).URL)
	refused := 0
	callEveryMethod(t, client, reflect.Zero, func(name string, optional bool, err error) {
		if optional {
			return
		}
		refused++
		if err == nil || !strings.Contains(err.Error(), "request is required") {
			t.Errorf("%s without a request: %v", name, err)
		}
	})
	if refused < 20 {
		t.Errorf("only %d methods need a request", refused)
	}
	before := sent.Load()
	callEveryMethod(t, client, reflect.Zero, func(string, bool, error) {})
	if after := sent.Load(); after-before != before {
		t.Errorf("the methods sent %d requests, then %d", before, after-before)
	}
}

func TestMethodsReportWhatTheGatewayRefuses(t *testing.T) {
	var path atomic.Value
	client := newTestClient(t, newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		path.Store(r.Method + " " + r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"Slow down.","type":"rate_limit_error","code":"rate_limit_exceeded"}}`)
	}).URL)
	requests, routes := validRequests(), map[string]string{}
	callEveryMethod(t, client, func(kind reflect.Type) reflect.Value {
		if request, ok := requests[kind]; ok {
			return reflect.ValueOf(request)
		}
		return reflect.New(kind.Elem())
	}, func(name string, _ bool, err error) {
		var refusal *APIError
		if !errors.As(err, &refusal) || refusal.StatusCode != http.StatusTooManyRequests || refusal.Code != "rate_limit_exceeded" {
			t.Errorf("%s: %v", name, err)
			return
		}
		routes[name], _ = path.Load().(string)
	})
	for name, want := range map[string]string{
		"ListPolicies": "GET /v1/policies", "ListBudgets": "GET /v1/budgets", "ListTools": "GET /v1/tools", "ListToolsets": "GET /v1/toolsets",
		"ListMCPBindings": "GET /v1/mcp/bindings", "UploadFileURL": "POST /v1/files", "EditImage": "POST /v1/images/edits",
	} {
		if routes[name] != want {
			t.Errorf("%s calls %s, want %s", name, routes[name], want)
		}
	}
}

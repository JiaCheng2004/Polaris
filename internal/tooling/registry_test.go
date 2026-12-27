package tooling

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeTool func(ctx context.Context) (Result, error)

func (t fakeTool) Execute(ctx context.Context, _ json.RawMessage) (Result, error) { return t(ctx) }
func (fakeTool) Schema() string                                                   { return `{"type":"object"}` }

func answers(text string) fakeTool {
	return func(context.Context) (Result, error) { return Result{Text: text}, nil }
}

func TestRegister(t *testing.T) {
	r := NewRegistry()
	if err := r.Register("mine", answers("first")); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if err := r.Register("mine", answers("second")); err == nil {
		t.Fatal("a second tool with the same name was accepted")
	}
	if result, err := r.Execute(t.Context(), "mine", nil); err != nil || result.Text != "first" {
		t.Fatalf("Execute() = %+v, %v", result, err)
	}
	if !r.Has("mine") || r.Has("other") || r.Schema("mine") != `{"type":"object"}` || r.Schema("other") != "{}" {
		t.Fatal("the registry does not know its tools")
	}
}

func TestExecuteFailures(t *testing.T) {
	r := NewRegistry()
	tools := map[string]fakeTool{
		"panics":  func(context.Context) (Result, error) { panic("boom") },
		"refuses": func(context.Context) (Result, error) { return Result{Text: "partial"}, errors.New("no such city") },
		"waits":   func(ctx context.Context) (Result, error) { <-ctx.Done(); return Result{}, ctx.Err() },
	}
	for name, tool := range tools {
		if err := r.Register(name, tool); err != nil {
			t.Fatal(err)
		}
	}
	if result, err := r.Execute(t.Context(), "refuses", nil); err != nil || !result.Failed || result.Text != "no such city" {
		t.Errorf("an error of the tool: %+v, %v", result, err)
	}
	for name, want := range map[string]string{"panics": "boom", "unknown": "no tool"} {
		if result, err := r.Execute(t.Context(), name, nil); err == nil || !strings.Contains(err.Error(), want) || result != (Result{}) {
			t.Errorf("%s: %+v, %v", name, result, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if _, err := r.Execute(ctx, "waits", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an ended context: %v", err)
	}
}

func TestBundledTools(t *testing.T) {
	r := NewRegistry()
	for _, test := range []struct {
		tool, arguments, text string
		failed                bool
	}{
		{"echo", `{"text":"hi"}`, "hi", false},
		{"echo", `{"text":""}`, "", false},
		{"echo", `{}`, "'text' is required", true},
		{"echo", ``, "'text' is required", true},
		{"echo", `{"text":1}`, "input schema", true},
		{"echo", `[]`, "input schema", true},
		{"math.add", `{"a":2,"b":3}`, "5", false},
		{"math.add", `{"a":0.1,"b":-0.1}`, "0", false},
		{"math.add", `{"a":2}`, "'a' and 'b' are required", true},
		{"math.add", `{"a":"2","b":3}`, "input schema", true},
		{"math.add", `{"a":1e308,"b":1e308}`, "too large", true},
	} {
		result, err := r.Execute(t.Context(), test.tool, json.RawMessage(test.arguments))
		if err != nil || result.Failed != test.failed || !strings.Contains(result.Text, test.text) {
			t.Errorf("%s(%s) = %+v, %v", test.tool, test.arguments, result, err)
		}
	}
	result, err := r.Execute(t.Context(), "time.now", nil)
	if now, parseErr := time.Parse(time.RFC3339, result.Text); err != nil || parseErr != nil || time.Since(now) > time.Minute {
		t.Errorf("time.now = %+v, %v", result, err)
	}
	for _, name := range []string{"echo", "time.now", "math.add"} {
		var schema struct{ Type string }
		if err := json.Unmarshal([]byte(r.Schema(name)), &schema); err != nil || schema.Type != "object" {
			t.Errorf("schema of %s = %s", name, r.Schema(name))
		}
	}
}

func TestRegistryConcurrentAccess(t *testing.T) {
	r := NewRegistry()
	var group sync.WaitGroup
	for range 50 {
		group.Go(func() { _ = r.Register("shared", answers("ok")) })
		group.Go(func() { _, _ = r.Has("shared"), r.Schema("shared") })
	}
	group.Wait()
	if !r.Has("shared") {
		t.Fatal("the registered tool is missing")
	}
}

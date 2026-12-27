// Package tooling holds the tools that Polaris itself can execute.
package tooling

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/obs"
	"go.opentelemetry.io/otel/attribute"
)

// Result is what a tool returned, for the model that called it.
type Result struct {
	Text       string
	Structured any
	Failed     bool // Text says why the tool did not do what it was asked for.
}

// LocalTool is a tool in this process. Its errors are for the caller, such as one about
// the arguments: they become a Result that says why the tool failed.
type LocalTool interface {
	Execute(ctx context.Context, arguments json.RawMessage) (Result, error)
	Schema() string // of the arguments, as JSON Schema
}

// Registry holds the tools by the name of their implementation.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]LocalTool
}

// NewRegistry returns a Registry with the tools that come with Polaris.
func NewRegistry() *Registry {
	return &Registry{tools: map[string]LocalTool{"echo": echoTool{}, "time.now": timeNowTool{}, "math.add": addTool{}}}
}

// Register adds a tool. It fails if there is one with that name already.
func (r *Registry) Register(name string, tool LocalTool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.tools[name]; taken {
		return fmt.Errorf("there is a tool %q already", name)
	}
	r.tools[name] = tool
	return nil
}

func (r *Registry) find(name string) (LocalTool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tool, ok := r.tools[name]
	return tool, ok
}

// Has reports whether there is a tool with this name.
func (r *Registry) Has(name string) bool {
	_, ok := r.find(name)
	return ok
}

// Schema returns the JSON Schema of the arguments of a tool.
func (r *Registry) Schema(name string) string {
	if tool, ok := r.find(name); ok {
		return tool.Schema()
	}
	return "{}"
}

// Execute runs a tool. It returns an error only if the tool did not finish: it is unknown
// or panicked, or the context ended.
func (r *Registry) Execute(ctx context.Context, name string, arguments json.RawMessage) (result Result, err error) {
	ctx, span := obs.StartInternalSpan(ctx, "tool.execute", attribute.String("polaris.tool_name", name))
	defer span.End()
	defer func() {
		if recovered := recover(); recovered != nil {
			result, err = Result{}, fmt.Errorf("tool %q panicked: %v", name, recovered)
		}
		obs.RecordSpanError(span, err)
	}()
	tool, ok := r.find(name)
	if !ok {
		return Result{}, fmt.Errorf("there is no tool %q", name)
	}
	result, err = tool.Execute(ctx, arguments)
	switch {
	case err == nil:
		return result, nil
	case ctx.Err() != nil:
		return Result{}, err
	}
	return Result{Text: err.Error(), Failed: true}, nil
}

// decode reads the arguments of a call into the fields of a tool.
func decode(arguments json.RawMessage, fields any) error {
	if len(arguments) == 0 {
		return nil
	}
	if err := json.Unmarshal(arguments, fields); err != nil {
		return errors.New("the arguments do not match the input schema of the tool")
	}
	return nil
}

type echoTool struct{}

func (echoTool) Execute(_ context.Context, arguments json.RawMessage) (Result, error) {
	var call struct {
		Text *string `json:"text"`
	}
	if err := decode(arguments, &call); err != nil {
		return Result{}, err
	}
	if call.Text == nil {
		return Result{}, errors.New("the argument 'text' is required")
	}
	return Result{Text: *call.Text, Structured: map[string]any{"text": *call.Text}}, nil
}

func (echoTool) Schema() string {
	return `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`
}

type timeNowTool struct{}

func (timeNowTool) Execute(context.Context, json.RawMessage) (Result, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	return Result{Text: now, Structured: map[string]any{"now": now}}, nil
}

func (timeNowTool) Schema() string { return `{"type":"object","properties":{}}` }

type addTool struct{}

func (addTool) Execute(_ context.Context, arguments json.RawMessage) (Result, error) {
	var call struct {
		A *float64 `json:"a"`
		B *float64 `json:"b"`
	}
	if err := decode(arguments, &call); err != nil {
		return Result{}, err
	}
	if call.A == nil || call.B == nil {
		return Result{}, errors.New("the arguments 'a' and 'b' are required")
	}
	sum := *call.A + *call.B
	if math.IsInf(sum, 0) {
		return Result{}, errors.New("the sum is too large")
	}
	return Result{Text: fmt.Sprintf("%g", sum), Structured: map[string]any{"sum": sum}}, nil
}

func (addTool) Schema() string {
	return `{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}},"required":["a","b"]}`
}

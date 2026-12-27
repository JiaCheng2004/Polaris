package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/JiaCheng2004/Polaris/internal/obs"
	"go.opentelemetry.io/otel/attribute"
)

// nameSeparator stands between the name of a source and the name of its tool. Providers of
// models accept only letters, digits, "_" and "-" in the name of a tool.
const nameSeparator = "_"

// Source is a part of an Aggregate. Its tools are called "name_tool" there. In the gateway,
// the name is the ID of an MCP binding.
type Source struct {
	Name  string
	Tools ToolSource
}

// use calls the source inside of a span, which shows how long it took.
func (s Source) use(ctx context.Context, call func(ctx context.Context) error) error {
	ctx, span := obs.StartInternalSpan(ctx, "mcp.source", attribute.String("polaris.mcp_binding_id", s.Name))
	defer span.End()
	err := call(ctx)
	obs.RecordSpanError(span, err)
	return err
}

// Aggregate offers the tools of several sources as one.
type Aggregate struct {
	Sources []Source
}

// PartialError says that the tools of some sources are missing from a list, or are
// not all there.
type PartialError struct {
	failed map[string]error
}

// Sources returns the names of these sources in order.
func (e *PartialError) Sources() []string { return slices.Sorted(maps.Keys(e.failed)) }

func (e *PartialError) Error() string {
	var reasons []string
	for _, name := range e.Sources() {
		reasons = append(reasons, fmt.Sprintf("source %q: %v", name, e.failed[name]))
	}
	return strings.Join(reasons, "; ")
}

// ListTools asks all sources at the same time. If some of them fail, it returns the tools
// of the others and a *PartialError; if all fail, only an error.
func (a *Aggregate) ListTools(ctx context.Context) ([]Tool, error) {
	lists := make([][]Tool, len(a.Sources))
	errs := make([]error, len(a.Sources))
	var group sync.WaitGroup
	for i, source := range a.Sources {
		group.Go(func() {
			errs[i] = source.use(ctx, func(ctx context.Context) (err error) {
				lists[i], err = source.Tools.ListTools(ctx)
				return err
			})
		})
	}
	group.Wait()

	tools := []Tool{}
	failed := map[string]error{}
	for i, source := range a.Sources {
		if errs[i] != nil {
			failed[source.Name] = errs[i]
		}
		for _, tool := range lists[i] {
			tool.Name = source.Name + nameSeparator + tool.Name
			tools = append(tools, tool)
		}
	}
	if len(failed) == 0 {
		return tools, nil
	}
	partial := &PartialError{failed: failed}
	if !slices.Contains(errs, nil) {
		return nil, errors.New(partial.Error())
	}
	return tools, partial
}

// CallTool passes the call to the source that the name of the tool starts with.
func (a *Aggregate) CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error) {
	for _, source := range a.Sources {
		tool, ok := strings.CutPrefix(name, source.Name+nameSeparator)
		if !ok {
			continue
		}
		var result ToolResult
		err := source.use(ctx, func(ctx context.Context) (err error) {
			result, err = source.Tools.CallTool(ctx, tool, arguments)
			return err
		})
		return result, err
	}
	return ToolResult{}, UnknownTool(name)
}

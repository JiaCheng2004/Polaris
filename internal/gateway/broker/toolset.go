package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/mcp"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

// toolset offers the enabled tools of a toolset.
type toolset struct {
	h  *Handler
	id string
}

func (t toolset) tools(ctx context.Context) ([]store.ToolDefinition, error) {
	set, err := t.h.deps.Store.GetToolset(ctx, t.id)
	if err != nil {
		return nil, fmt.Errorf("toolset %s: %w", t.id, err)
	}
	var tools []store.ToolDefinition
	for _, id := range set.ToolIDs {
		tool, err := t.h.deps.Store.GetToolDefinition(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("tool %s of toolset %s: %w", id, t.id, err)
		}
		if tool.Enabled {
			tools = append(tools, *tool)
		}
	}
	return tools, nil
}

func (t toolset) ListTools(ctx context.Context) ([]mcp.Tool, error) {
	tools, err := t.tools(ctx)
	if err != nil {
		return nil, err
	}
	var result []mcp.Tool
	for _, tool := range tools {
		schema, _ := mcp.InputSchema(json.RawMessage(tool.InputSchema)) // Damaged ones do no harm.
		result = append(result, mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: schema})
	}
	return result, nil
}

// CallTool executes a tool. The case of its name does not matter.
func (t toolset) CallTool(ctx context.Context, name string, arguments json.RawMessage) (mcp.ToolResult, error) {
	tools, err := t.tools(ctx)
	if err != nil {
		return mcp.ToolResult{}, err
	}
	for _, tool := range tools {
		if strings.EqualFold(tool.Name, name) {
			return t.execute(ctx, tool, arguments)
		}
	}
	return mcp.ToolResult{}, mcp.UnknownTool(name)
}

func (t toolset) execute(ctx context.Context, tool store.ToolDefinition, arguments json.RawMessage) (mcp.ToolResult, error) {
	done, err := t.h.deps.Tools.Execute(ctx, tool.Implementation, arguments)
	status := "ok"
	if err != nil || done.Failed {
		status = "error"
	}
	t.h.deps.Metrics.IncToolInvocation(status)
	if err != nil {
		return mcp.ToolResult{}, err
	}
	result, err := mcp.TextResult(done.Text, done.Structured)
	result.IsError = done.Failed
	return result, err
}

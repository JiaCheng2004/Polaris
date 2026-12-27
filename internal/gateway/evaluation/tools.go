package evaluation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/mcp"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

type toolDocument struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Description    string    `json:"description,omitempty"`
	Implementation string    `json:"implementation"`
	InputSchema    string    `json:"input_schema"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
}

func describeTool(tool store.ToolDefinition) toolDocument {
	return toolDocument{
		ID: tool.ID, Name: tool.Name, Description: tool.Description, Implementation: tool.Implementation,
		InputSchema: tool.InputSchema, Enabled: tool.Enabled, CreatedAt: tool.CreatedAt.UTC(),
	}
}

// CreateTool handles POST /v1/tools.
func (h *Handler) CreateTool(c *gin.Context) error {
	var request struct {
		Name           string          `json:"name"`
		Description    string          `json:"description"`
		Implementation string          `json:"implementation"`
		InputSchema    json.RawMessage `json:"input_schema"`
		Enabled        *bool           `json:"enabled"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	tool := store.ToolDefinition{ID: "tool_" + store.NewID(), Enabled: request.Enabled == nil || *request.Enabled, CreatedAt: now()}
	var err error
	if tool.Name, err = required("name", request.Name); err != nil {
		return err
	}
	if tool.Description, err = description(request.Description); err != nil {
		return err
	}
	if tool.Implementation, err = required("implementation", request.Implementation); err != nil {
		return err
	}
	if !h.deps.Tools.Has(tool.Implementation) {
		return apierror.InvalidRequest("unknown_tool_implementation", "implementation", "Tool implementation is not registered in this Polaris runtime.")
	}
	if schema := bytes.TrimSpace(request.InputSchema); len(schema) == 0 || string(schema) == "null" {
		tool.InputSchema = h.deps.Tools.Schema(tool.Implementation)
	} else {
		schema, err := mcp.InputSchema(request.InputSchema)
		if err != nil {
			return invalid("input_schema", `must be a JSON object, and its type "object"`)
		}
		var compact bytes.Buffer
		_ = json.Compact(&compact, schema) // It has been decoded already.
		tool.InputSchema = compact.String()
	}
	return h.create(c, "", "tool", tool.ID, map[string]any{"name": tool.Name, "implementation": tool.Implementation}, describeTool(tool),
		func(ctx context.Context) error { return h.deps.Store.CreateToolDefinition(ctx, tool) })
}

// ListTools handles GET /v1/tools.
func (h *Handler) ListTools(c *gin.Context) error {
	return list(c, describeTool, h.deps.Store.ListToolDefinitions)
}

type toolsetDocument struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	ToolIDs     []string  `json:"tool_ids"`
	CreatedAt   time.Time `json:"created_at"`
}

func describeToolset(toolset store.Toolset) toolsetDocument {
	return toolsetDocument{
		ID: toolset.ID, Name: toolset.Name, Description: toolset.Description,
		ToolIDs: endpoint.Slice(toolset.ToolIDs), CreatedAt: toolset.CreatedAt.UTC(),
	}
}

// CreateToolset handles POST /v1/toolsets.
func (h *Handler) CreateToolset(c *gin.Context) error {
	var request struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		ToolIDs     []string `json:"tool_ids"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	toolset := store.Toolset{ID: "ts_" + store.NewID(), CreatedAt: now()}
	var err error
	if toolset.Name, err = required("name", request.Name); err != nil {
		return err
	}
	if toolset.Description, err = description(request.Description); err != nil {
		return err
	}
	if len(request.ToolIDs) == 0 {
		return missing("tool_ids")
	}
	if toolset.ToolIDs, err = names("tool_ids", request.ToolIDs); err != nil {
		return err
	}
	called := map[string]bool{}
	for _, id := range toolset.ToolIDs {
		tool, err := find(c.Request.Context(), h.deps.Store.GetToolDefinition, id, "tool", "tool_ids")
		if err != nil {
			return err
		}
		if name := strings.ToLower(tool.Name); called[name] {
			return invalid("tool_ids", fmt.Sprintf("must not contain two tools with the name '%s'", tool.Name))
		} else {
			called[name] = true
		}
	}
	return h.create(c, "", "toolset", toolset.ID, map[string]any{"name": toolset.Name}, describeToolset(toolset),
		func(ctx context.Context) error { return h.deps.Store.CreateToolset(ctx, toolset) })
}

// ListToolsets handles GET /v1/toolsets.
func (h *Handler) ListToolsets(c *gin.Context) error {
	return list(c, describeToolset, h.deps.Store.ListToolsets)
}

// bindingDocument is a binding as callers see it. Its headers can be credentials, so it
// says only whether there are any.
type bindingDocument struct {
	ID                string               `json:"id"`
	Name              string               `json:"name"`
	Kind              store.MCPBindingKind `json:"kind"`
	UpstreamURL       string               `json:"upstream_url,omitempty"`
	ToolsetID         string               `json:"toolset_id,omitempty"`
	HeadersConfigured bool                 `json:"headers_configured"`
	Enabled           bool                 `json:"enabled"`
	CreatedAt         time.Time            `json:"created_at"`
}

func describeBinding(binding store.MCPBinding) bindingDocument {
	headers := strings.TrimSpace(binding.HeadersJSON)
	return bindingDocument{
		ID: binding.ID, Name: binding.Name, Kind: binding.Kind, UpstreamURL: binding.UpstreamURL, ToolsetID: binding.ToolsetID,
		HeadersConfigured: headers != "" && headers != "{}" && headers != "null",
		Enabled:           binding.Enabled, CreatedAt: binding.CreatedAt.UTC(),
	}
}

// CreateMCPBinding handles POST /v1/mcp/bindings.
func (h *Handler) CreateMCPBinding(c *gin.Context) error {
	var request struct {
		Name        string            `json:"name"`
		Kind        string            `json:"kind"`
		UpstreamURL string            `json:"upstream_url"`
		ToolsetID   string            `json:"toolset_id"`
		Headers     map[string]string `json:"headers"`
		Enabled     *bool             `json:"enabled"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	name, err := required("name", request.Name)
	if err != nil {
		return err
	}
	binding := store.MCPBinding{
		// The names of the tools of the aggregate begin with this ID, and some providers of
		// models accept names of 64 characters at most. So it is shorter than other IDs.
		ID: "mcp_" + store.NewID()[:12], Name: name, Kind: store.MCPBindingKind(request.Kind),
		UpstreamURL: strings.TrimSpace(request.UpstreamURL), ToolsetID: strings.TrimSpace(request.ToolsetID),
		Enabled: request.Enabled == nil || *request.Enabled, CreatedAt: now(),
	}
	switch binding.Kind {
	case store.MCPBindingKindLocalToolset:
		if binding.UpstreamURL != "" || len(request.Headers) > 0 {
			return apierror.InvalidRequest("invalid_binding", "", "A binding of a local toolset has no 'upstream_url' and no 'headers'.")
		}
		if binding.ToolsetID, err = required("toolset_id", binding.ToolsetID); err != nil {
			return err
		}
		if _, err := find(c.Request.Context(), h.deps.Store.GetToolset, binding.ToolsetID, "toolset", "toolset_id"); err != nil {
			return err
		}
	case store.MCPBindingKindUpstreamProxy:
		if binding.ToolsetID != "" {
			return apierror.InvalidRequest("invalid_binding", "toolset_id", "A binding of an upstream server has no 'toolset_id'.")
		}
		if binding.UpstreamURL == "" {
			return missing("upstream_url")
		}
		if err := mcp.CheckUpstreamURL(binding.UpstreamURL); err != nil {
			return invalid("upstream_url", err.Error())
		}
		if err := mcp.CheckUpstreamHeaders(request.Headers); err != nil {
			return apierror.InvalidRequest("invalid_upstream_headers", "headers", fmt.Sprintf("Field 'headers' %s.", err))
		}
		if len(request.Headers) > 0 {
			headers, _ := json.Marshal(request.Headers)
			binding.HeadersJSON = string(headers)
		}
	default:
		return invalid("kind", "must be upstream_proxy or local_toolset")
	}
	return h.create(c, "", "mcp_binding", binding.ID, map[string]any{"name": binding.Name, "kind": binding.Kind}, describeBinding(binding),
		func(ctx context.Context) error { return h.deps.Store.CreateMCPBinding(ctx, binding) })
}

// ListMCPBindings handles GET /v1/mcp/bindings.
func (h *Handler) ListMCPBindings(c *gin.Context) error {
	return list(c, describeBinding, h.deps.Store.ListMCPBindings)
}

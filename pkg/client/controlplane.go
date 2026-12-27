package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CreateProjectRequest describes a new project of an evaluation gateway.
type CreateProjectRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Project is a project of an evaluation gateway.
type Project struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
}

// ProjectList has the projects of an evaluation gateway.
type ProjectList struct {
	Object string    `json:"object"`
	Data   []Project `json:"data"`
}

// CreateVirtualKeyRequest describes a new virtual key of a project. An empty
// AllowedModels stands for all models, and an empty AllowedModalities for all
// modalities.
type CreateVirtualKeyRequest struct {
	ProjectID         string   `json:"project_id"`
	Name              string   `json:"name"`
	RateLimit         string   `json:"rate_limit,omitempty"` // such as 60/min
	AllowedModels     []string `json:"allowed_models,omitempty"`
	AllowedModalities []string `json:"allowed_modalities,omitempty"`
	AllowedToolsets   []string `json:"allowed_toolsets,omitempty"`
	AllowedMCP        []string `json:"allowed_mcp_bindings,omitempty"`
	IsAdmin           bool     `json:"is_admin,omitempty"`
	ExpiresAt         string   `json:"expires_at,omitempty"` // in the format of RFC 3339
}

// ListVirtualKeysParams selects virtual keys.
type ListVirtualKeysParams struct {
	ProjectID      string
	IncludeRevoked *bool
}

// VirtualKey is a key of a project. Key is set only in the answer that creates
// it.
type VirtualKey struct {
	ID                string     `json:"id"`
	ProjectID         string     `json:"project_id,omitempty"`
	Name              string     `json:"name"`
	Key               string     `json:"key,omitempty"`
	KeyPrefix         string     `json:"key_prefix"`
	RateLimit         string     `json:"rate_limit,omitempty"`
	AllowedModels     []string   `json:"allowed_models"`
	AllowedModalities []string   `json:"allowed_modalities,omitempty"`
	AllowedToolsets   []string   `json:"allowed_toolsets,omitempty"`
	AllowedMCP        []string   `json:"allowed_mcp_bindings,omitempty"`
	IsAdmin           bool       `json:"is_admin"`
	CreatedAt         time.Time  `json:"created_at"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	IsRevoked         bool       `json:"is_revoked,omitempty"`
}

// VirtualKeyList has virtual keys.
type VirtualKeyList struct {
	Object string       `json:"object"`
	Data   []VirtualKey `json:"data"`
}

// CreatePolicyRequest describes a new policy for the virtual keys of a project.
// A policy with an empty list does not limit what the list is about.
type CreatePolicyRequest struct {
	ProjectID         string   `json:"project_id"`
	Name              string   `json:"name"`
	Description       string   `json:"description,omitempty"`
	AllowedModels     []string `json:"allowed_models,omitempty"`
	AllowedModalities []string `json:"allowed_modalities,omitempty"`
	AllowedToolsets   []string `json:"allowed_toolsets,omitempty"`
	AllowedMCP        []string `json:"allowed_mcp_bindings,omitempty"`
}

// Policy limits the virtual keys of a project. If a project has several
// policies, a key may do what any of them permits.
type Policy struct {
	ID                string    `json:"id"`
	ProjectID         string    `json:"project_id"`
	Name              string    `json:"name"`
	Description       string    `json:"description,omitempty"`
	AllowedModels     []string  `json:"allowed_models,omitempty"`
	AllowedModalities []string  `json:"allowed_modalities,omitempty"`
	AllowedToolsets   []string  `json:"allowed_toolsets,omitempty"`
	AllowedMCP        []string  `json:"allowed_mcp_bindings,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
}

// PolicyList has policies.
type PolicyList struct {
	Object string   `json:"object"`
	Data   []Policy `json:"data"`
}

// CreateBudgetRequest describes a new budget of a project. It needs at least
// one limit, and a limit of 0 is none.
type CreateBudgetRequest struct {
	ProjectID      string  `json:"project_id"`
	Name           string  `json:"name"`
	Mode           string  `json:"mode"` // hard refuses requests, soft does not
	LimitUSD       float64 `json:"limit_usd,omitempty"`
	LimitRequests  int64   `json:"limit_requests,omitempty"`
	LimitFileBytes int64   `json:"limit_file_bytes,omitempty"`
	LimitFileCount int64   `json:"limit_file_count,omitempty"`
	Window         string  `json:"window,omitempty"` // daily, monthly, lifetime
}

// Budget limits a project of an evaluation gateway. Requests that run at the
// same time can exceed it together.
type Budget struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"project_id"`
	Name           string    `json:"name"`
	Mode           string    `json:"mode"`
	LimitUSD       float64   `json:"limit_usd"`
	LimitRequests  int64     `json:"limit_requests"`
	LimitFileBytes int64     `json:"limit_file_bytes"`
	LimitFileCount int64     `json:"limit_file_count"`
	Window         string    `json:"window"`
	CreatedAt      time.Time `json:"created_at"`
}

// BudgetList has budgets of an evaluation gateway.
type BudgetList struct {
	Object string   `json:"object"`
	Data   []Budget `json:"data"`
}

// CreateToolRequest describes a new tool. Its Implementation is a function that
// is built into Polaris: echo, time.now, or math.add. Without an InputSchema
// the tool has that of the function.
type CreateToolRequest struct {
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	Implementation string          `json:"implementation"`
	InputSchema    json.RawMessage `json:"input_schema,omitempty"`
	Enabled        *bool           `json:"enabled,omitempty"`
}

// ToolDefinitionResponse is a tool that Polaris executes. InputSchema is the
// JSON Schema of the arguments as text.
type ToolDefinitionResponse struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Description    string    `json:"description,omitempty"`
	Implementation string    `json:"implementation"`
	InputSchema    string    `json:"input_schema"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
}

// ToolDefinitionList has tools.
type ToolDefinitionList struct {
	Object string                   `json:"object"`
	Data   []ToolDefinitionResponse `json:"data"`
}

// CreateToolsetRequest describes a new group of tools, which must have
// different names.
type CreateToolsetRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	ToolIDs     []string `json:"tool_ids"`
}

// Toolset is a group of tools.
type Toolset struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	ToolIDs     []string  `json:"tool_ids"`
	CreatedAt   time.Time `json:"created_at"`
}

// ToolsetList has toolsets.
type ToolsetList struct {
	Object string    `json:"object"`
	Data   []Toolset `json:"data"`
}

// CreateMCPBindingRequest describes a new MCP server below /mcp. The kind
// "local_toolset" needs a ToolsetID, and "upstream_proxy" an UpstreamURL.
// Headers are sent with all requests to the other server.
type CreateMCPBindingRequest struct {
	Name        string            `json:"name"`
	Kind        string            `json:"kind"`
	UpstreamURL string            `json:"upstream_url,omitempty"`
	ToolsetID   string            `json:"toolset_id,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Enabled     *bool             `json:"enabled,omitempty"`
}

// MCPBinding is an MCP server below /mcp. HeadersConfigured says whether it has
// headers, which are never shown.
type MCPBinding struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Kind              string    `json:"kind"`
	UpstreamURL       string    `json:"upstream_url,omitempty"`
	ToolsetID         string    `json:"toolset_id,omitempty"`
	HeadersConfigured bool      `json:"headers_configured"`
	Enabled           bool      `json:"enabled"`
	CreatedAt         time.Time `json:"created_at"`
}

// MCPBindingList has MCP bindings.
type MCPBindingList struct {
	Object string       `json:"object"`
	Data   []MCPBinding `json:"data"`
}

// CreateProject creates an evaluation-mode legacy project.
//
// Deprecated: production projects are provisioned atomically by the Polaris
// bootstrap command. Use GetCurrentProject to inspect the authenticated scope.
func (c *Client) CreateProject(ctx context.Context, req *CreateProjectRequest) (*Project, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var response Project
	if err := c.doJSON(ctx, http.MethodPost, "/v1/projects", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListProjects lists evaluation-mode legacy projects.
//
// Deprecated: use GetCurrentProject for the production project selected by the
// authenticated credential.
func (c *Client) ListProjects(ctx context.Context, includeArchived bool) (*ProjectList, error) {
	query := url.Values{}
	if includeArchived {
		query.Set("include_archived", "true")
	}
	var response ProjectList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/projects", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// CreateVirtualKey creates an evaluation-mode virtual key.
//
// Deprecated: use CreateServiceAccount and CreateProjectAPIKey in production.
func (c *Client) CreateVirtualKey(ctx context.Context, req *CreateVirtualKeyRequest) (*VirtualKey, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var response VirtualKey
	if err := c.doJSON(ctx, http.MethodPost, "/v1/virtual_keys", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListVirtualKeys lists evaluation-mode virtual keys.
//
// Deprecated: use ListProjectAPIKeys in production.
func (c *Client) ListVirtualKeys(ctx context.Context, params *ListVirtualKeysParams) (*VirtualKeyList, error) {
	query := url.Values{}
	if params != nil {
		if strings.TrimSpace(params.ProjectID) != "" {
			query.Set("project_id", strings.TrimSpace(params.ProjectID))
		}
		if params.IncludeRevoked != nil {
			query.Set("include_revoked", strconv.FormatBool(*params.IncludeRevoked))
		}
	}
	var response VirtualKeyList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/virtual_keys", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// DeleteVirtualKey deletes an evaluation-mode virtual key.
//
// Deprecated: use RevokeProjectAPIKey in production.
func (c *Client) DeleteVirtualKey(ctx context.Context, id string) error {
	return c.deleteResource(ctx, "/v1/virtual_keys/", id, nil)
}

// CreatePolicy creates an evaluation-mode legacy policy.
//
// Deprecated: production authorization is managed through project service
// accounts and API-key roles or actions.
func (c *Client) CreatePolicy(ctx context.Context, req *CreatePolicyRequest) (*Policy, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var response Policy
	if err := c.doJSON(ctx, http.MethodPost, "/v1/policies", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListPolicies lists evaluation-mode legacy policies.
//
// Deprecated: use GetCurrentPrincipal to inspect production grants.
func (c *Client) ListPolicies(ctx context.Context, projectID string) (*PolicyList, error) {
	query := url.Values{}
	if trimmed := strings.TrimSpace(projectID); trimmed != "" {
		query.Set("project_id", trimmed)
	}
	var response PolicyList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/policies", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// CreateBudget creates an evaluation-mode floating-point budget.
//
// Deprecated: use CreateHardBudget, which uses exact integer nano-USD.
func (c *Client) CreateBudget(ctx context.Context, req *CreateBudgetRequest) (*Budget, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var response Budget
	if err := c.doJSON(ctx, http.MethodPost, "/v1/budgets", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListBudgets lists evaluation-mode floating-point budgets.
//
// Deprecated: use ListHardBudgets in production.
func (c *Client) ListBudgets(ctx context.Context, projectID string) (*BudgetList, error) {
	query := url.Values{}
	if trimmed := strings.TrimSpace(projectID); trimmed != "" {
		query.Set("project_id", trimmed)
	}
	var response BudgetList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/budgets", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// CreateTool creates an evaluation-mode gateway-managed tool.
//
// Deprecated: gateway-managed tools are evaluation-only in v0.1.
func (c *Client) CreateTool(ctx context.Context, req *CreateToolRequest) (*ToolDefinitionResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var response ToolDefinitionResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/tools", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListTools lists evaluation-mode gateway-managed tools.
//
// Deprecated: gateway-managed tools are evaluation-only in v0.1.
func (c *Client) ListTools(ctx context.Context) (*ToolDefinitionList, error) {
	var response ToolDefinitionList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/tools", nil, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// CreateToolset creates an evaluation-mode toolset.
//
// Deprecated: gateway-managed toolsets are evaluation-only in v0.1.
func (c *Client) CreateToolset(ctx context.Context, req *CreateToolsetRequest) (*Toolset, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var response Toolset
	if err := c.doJSON(ctx, http.MethodPost, "/v1/toolsets", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListToolsets lists evaluation-mode toolsets.
//
// Deprecated: gateway-managed toolsets are evaluation-only in v0.1.
func (c *Client) ListToolsets(ctx context.Context) (*ToolsetList, error) {
	var response ToolsetList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/toolsets", nil, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// CreateMCPBinding creates an evaluation-mode MCP binding.
//
// Deprecated: gateway-managed MCP is evaluation-only in v0.1.
func (c *Client) CreateMCPBinding(ctx context.Context, req *CreateMCPBindingRequest) (*MCPBinding, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	var response MCPBinding
	if err := c.doJSON(ctx, http.MethodPost, "/v1/mcp/bindings", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListMCPBindings lists evaluation-mode MCP bindings.
//
// Deprecated: gateway-managed MCP is evaluation-only in v0.1.
func (c *Client) ListMCPBindings(ctx context.Context) (*MCPBindingList, error) {
	var response MCPBindingList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/mcp/bindings", nil, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

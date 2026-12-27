package sqlstore

import (
	"cmp"
	"context"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

const (
	keyColumns = `id, name, key_hash, key_prefix, COALESCE(owner_id, ''), COALESCE(rate_limit, ''),
		allowed_models, is_admin, created_at, last_used_at, expires_at, is_revoked`
	projectColumns     = `id, name, COALESCE(description, ''), created_at, archived_at`
	selectedVirtualKey = `id, project_id, name, key_hash, key_prefix, COALESCE(rate_limit, ''),
		allowed_models, allowed_modalities, allowed_toolsets, allowed_mcp, is_admin, created_at, last_used_at, expires_at, is_revoked`
	policyColumns = `id, project_id, name, COALESCE(description, ''),
		allowed_models, allowed_modalities, allowed_toolsets, allowed_mcp, created_at`
	budgetColumns = `id, project_id, name, mode, limit_usd, limit_requests, limit_file_bytes, limit_file_count,
		"window", created_at`
	toolColumns       = `id, name, COALESCE(description, ''), implementation, input_schema, enabled, created_at`
	toolsetColumns    = `id, name, COALESCE(description, ''), tool_ids, created_at`
	mcpBindingColumns = `id, name, kind, COALESCE(upstream_url, ''), COALESCE(toolset_id, ''), headers_json, enabled, created_at`
)

// CreateAPIKey stores a key. A key without models may use all of them.
func (c Common) CreateAPIKey(ctx context.Context, key store.APIKey) error {
	return Insert(ctx, c.db, "create api key", `
		INSERT INTO api_keys (id, name, key_hash, key_prefix, owner_id, rate_limit,
			allowed_models, is_admin, created_at, last_used_at, expires_at, is_revoked)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`, cmp.Or(key.ID, store.NewID()), key.Name, key.KeyHash, key.KeyPrefix,
		NullString(key.OwnerID), NullString(key.RateLimit), Models(key.AllowedModels),
		key.IsAdmin, TimeOrNow(key.CreatedAt), NullTime(key.LastUsedAt),
		NullTime(key.ExpiresAt), key.IsRevoked)
}

// GetAPIKeyByHash finds the key of a request.
func (c Common) GetAPIKeyByHash(ctx context.Context, keyHash string) (*store.APIKey, error) {
	return Get(ctx, c.db, "look up api key", ScanAPIKey,
		`SELECT `+keyColumns+` FROM api_keys WHERE key_hash = $1`, keyHash)
}

// ListAPIKeys returns the newest keys first.
func (c Common) ListAPIKeys(ctx context.Context, ownerID string, includeRevoked bool) ([]store.APIKey, error) {
	var filter Filter
	if ownerID != "" {
		filter.Add("owner_id = %s", ownerID)
	}
	if !includeRevoked {
		filter.Add("NOT is_revoked")
	}
	return List(ctx, c.db, "list api keys", ScanAPIKey,
		`SELECT `+keyColumns+` FROM api_keys`+filter.Where()+` ORDER BY created_at DESC`, filter.Args...)
}

// RevokeAPIKey ends the use of a key. The row stays for the usage reports.
func (c Common) RevokeAPIKey(ctx context.Context, id string) error {
	return ExecOne(ctx, c.db, "revoke api key", `UPDATE api_keys SET is_revoked = TRUE WHERE id = $1`, id)
}

// UpdateAPIKeyLastUsed records the use of a key.
func (c Common) UpdateAPIKeyLastUsed(ctx context.Context, id string, usedAt time.Time) error {
	return ExecOne(ctx, c.db, "record api key use",
		`UPDATE api_keys SET last_used_at = $2 WHERE id = $1`, id, Time(usedAt))
}

// CreateProject stores a project.
func (c Common) CreateProject(ctx context.Context, project store.Project) error {
	return Insert(ctx, c.db, "create project", `
		INSERT INTO projects (id, name, description, created_at, archived_at) VALUES ($1, $2, $3, $4, $5)
	`, cmp.Or(project.ID, store.NewID()), project.Name, NullString(project.Description),
		TimeOrNow(project.CreatedAt), NullTime(project.ArchivedAt))
}

// ListProjects returns the newest projects first.
func (c Common) ListProjects(ctx context.Context, includeArchived bool) ([]store.Project, error) {
	var filter Filter
	if !includeArchived {
		filter.Add("archived_at IS NULL")
	}
	return List(ctx, c.db, "list projects", ScanProject,
		`SELECT `+projectColumns+` FROM projects`+filter.Where()+` ORDER BY created_at DESC`)
}

// GetProject returns one project.
func (c Common) GetProject(ctx context.Context, id string) (*store.Project, error) {
	return Get(ctx, c.db, "get project", ScanProject,
		`SELECT `+projectColumns+` FROM projects WHERE id = $1`, id)
}

// CreateVirtualKey stores a key. A key without models may use all of them.
func (c Common) CreateVirtualKey(ctx context.Context, key store.VirtualKey) error {
	return Insert(ctx, c.db, "create virtual key", `
		INSERT INTO virtual_keys (id, project_id, name, key_hash, key_prefix, rate_limit,
			allowed_models, allowed_modalities, allowed_toolsets, allowed_mcp,
			is_admin, created_at, last_used_at, expires_at, is_revoked)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	`, cmp.Or(key.ID, store.NewID()), key.ProjectID, key.Name, key.KeyHash, key.KeyPrefix, NullString(key.RateLimit),
		Models(key.AllowedModels), JSON(key.AllowedModalities), JSON(key.AllowedToolsets), JSON(key.AllowedMCP),
		key.IsAdmin, TimeOrNow(key.CreatedAt), NullTime(key.LastUsedAt),
		NullTime(key.ExpiresAt), key.IsRevoked)
}

// GetVirtualKeyByHash finds the key of a request.
func (c Common) GetVirtualKeyByHash(ctx context.Context, keyHash string) (*store.VirtualKey, error) {
	return Get(ctx, c.db, "look up virtual key", ScanVirtualKey,
		`SELECT `+selectedVirtualKey+` FROM virtual_keys WHERE key_hash = $1`, keyHash)
}

// ListVirtualKeys returns the newest keys first.
func (c Common) ListVirtualKeys(ctx context.Context, projectID string, includeRevoked bool) ([]store.VirtualKey, error) {
	filter := ProjectFilter(projectID)
	if !includeRevoked {
		filter.Add("NOT is_revoked")
	}
	return List(ctx, c.db, "list virtual keys", ScanVirtualKey,
		`SELECT `+selectedVirtualKey+` FROM virtual_keys`+filter.Where()+` ORDER BY created_at DESC`, filter.Args...)
}

// RevokeVirtualKey returns the project of the key. The row stays for the usage reports.
func (c Common) RevokeVirtualKey(ctx context.Context, id string) (string, error) {
	project, err := Get(ctx, c.db, "revoke virtual key", Scalar[string],
		`UPDATE virtual_keys SET is_revoked = TRUE WHERE id = $1 RETURNING project_id`, id)
	if err != nil {
		return "", err
	}
	return *project, nil
}

// UpdateVirtualKeyLastUsed records the use of a key.
func (c Common) UpdateVirtualKeyLastUsed(ctx context.Context, id string, usedAt time.Time) error {
	return ExecOne(ctx, c.db, "record virtual key use",
		`UPDATE virtual_keys SET last_used_at = $2 WHERE id = $1`, id, Time(usedAt))
}

// CreatePolicy stores a project policy.
func (c Common) CreatePolicy(ctx context.Context, policy store.Policy) error {
	return Insert(ctx, c.db, "create policy", `
		INSERT INTO policies (id, project_id, name, description,
			allowed_models, allowed_modalities, allowed_toolsets, allowed_mcp, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, cmp.Or(policy.ID, store.NewID()), policy.ProjectID, policy.Name, NullString(policy.Description),
		JSON(policy.AllowedModels), JSON(policy.AllowedModalities),
		JSON(policy.AllowedToolsets), JSON(policy.AllowedMCP), TimeOrNow(policy.CreatedAt))
}

// ListPolicies returns the newest policies first.
func (c Common) ListPolicies(ctx context.Context, projectID string) ([]store.Policy, error) {
	filter := ProjectFilter(projectID)
	return List(ctx, c.db, "list policies", ScanPolicy,
		`SELECT `+policyColumns+` FROM policies`+filter.Where()+` ORDER BY created_at DESC`, filter.Args...)
}

// CreateBudget stores a project budget.
func (c Common) CreateBudget(ctx context.Context, budget store.Budget) error {
	return Insert(ctx, c.db, "create budget", `
		INSERT INTO budgets (id, project_id, name, mode, limit_usd, limit_requests,
			limit_file_bytes, limit_file_count, "window", created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, cmp.Or(budget.ID, store.NewID()), budget.ProjectID, budget.Name, string(budget.Mode), budget.LimitUSD, budget.LimitRequests,
		budget.LimitFileBytes, budget.LimitFileCount, budget.Window, TimeOrNow(budget.CreatedAt))
}

// ListBudgets returns the newest budgets first.
func (c Common) ListBudgets(ctx context.Context, projectID string) ([]store.Budget, error) {
	filter := ProjectFilter(projectID)
	return List(ctx, c.db, "list budgets", ScanBudget,
		`SELECT `+budgetColumns+` FROM budgets`+filter.Where()+` ORDER BY created_at DESC`, filter.Args...)
}

// ProjectFilter selects the rows of one project, or all without a project.
func ProjectFilter(projectID string) *Filter {
	filter := &Filter{}
	if projectID != "" {
		filter.Add("project_id = %s", projectID)
	}
	return filter
}

// CreateToolDefinition stores a tool.
func (c Common) CreateToolDefinition(ctx context.Context, tool store.ToolDefinition) error {
	return Insert(ctx, c.db, "create tool", `
		INSERT INTO tool_definitions (id, name, description, implementation, input_schema, enabled, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, cmp.Or(tool.ID, store.NewID()), tool.Name, NullString(tool.Description), tool.Implementation,
		cmp.Or(tool.InputSchema, "{}"), tool.Enabled, TimeOrNow(tool.CreatedAt))
}

// ListToolDefinitions returns the newest tools first.
func (c Common) ListToolDefinitions(ctx context.Context) ([]store.ToolDefinition, error) {
	return List(ctx, c.db, "list tools", ScanToolDefinition,
		`SELECT `+toolColumns+` FROM tool_definitions ORDER BY created_at DESC`)
}

// GetToolDefinition returns one tool.
func (c Common) GetToolDefinition(ctx context.Context, id string) (*store.ToolDefinition, error) {
	return Get(ctx, c.db, "get tool", ScanToolDefinition,
		`SELECT `+toolColumns+` FROM tool_definitions WHERE id = $1`, id)
}

// CreateToolset stores a toolset.
func (c Common) CreateToolset(ctx context.Context, toolset store.Toolset) error {
	return Insert(ctx, c.db, "create toolset", `
		INSERT INTO toolsets (id, name, description, tool_ids, created_at) VALUES ($1, $2, $3, $4, $5)
	`, cmp.Or(toolset.ID, store.NewID()), toolset.Name, NullString(toolset.Description),
		JSON(toolset.ToolIDs), TimeOrNow(toolset.CreatedAt))
}

// ListToolsets returns the newest toolsets first.
func (c Common) ListToolsets(ctx context.Context) ([]store.Toolset, error) {
	return List(ctx, c.db, "list toolsets", ScanToolset,
		`SELECT `+toolsetColumns+` FROM toolsets ORDER BY created_at DESC`)
}

// GetToolset returns one toolset.
func (c Common) GetToolset(ctx context.Context, id string) (*store.Toolset, error) {
	return Get(ctx, c.db, "get toolset", ScanToolset,
		`SELECT `+toolsetColumns+` FROM toolsets WHERE id = $1`, id)
}

// CreateMCPBinding stores an MCP binding.
func (c Common) CreateMCPBinding(ctx context.Context, binding store.MCPBinding) error {
	return Insert(ctx, c.db, "create mcp binding", `
		INSERT INTO mcp_bindings (id, name, kind, upstream_url, toolset_id, headers_json, enabled, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`, cmp.Or(binding.ID, store.NewID()), binding.Name, string(binding.Kind),
		NullString(binding.UpstreamURL), NullString(binding.ToolsetID),
		cmp.Or(binding.HeadersJSON, "{}"), binding.Enabled, TimeOrNow(binding.CreatedAt))
}

// ListMCPBindings returns the newest bindings first.
func (c Common) ListMCPBindings(ctx context.Context) ([]store.MCPBinding, error) {
	return List(ctx, c.db, "list mcp bindings", ScanMCPBinding,
		`SELECT `+mcpBindingColumns+` FROM mcp_bindings ORDER BY created_at DESC`)
}

// GetMCPBinding returns one binding.
func (c Common) GetMCPBinding(ctx context.Context, id string) (*store.MCPBinding, error) {
	return Get(ctx, c.db, "get mcp binding", ScanMCPBinding,
		`SELECT `+mcpBindingColumns+` FROM mcp_bindings WHERE id = $1`, id)
}

package sqlstore

import (
	"github.com/JiaCheng2004/Polaris/internal/store"
)

// The scan functions expect the columns in the order of the record's fields,
// and nullable text columns as COALESCE(column, '').

// ScanAPIKey reads an API key.
func ScanAPIKey(row Row) (key store.APIKey, err error) {
	err = row.Scan(&key.ID, &key.Name, &key.KeyHash, &key.KeyPrefix, &key.OwnerID, &key.RateLimit,
		FromJSON(&key.AllowedModels), &key.IsAdmin, &key.CreatedAt, &key.LastUsedAt, &key.ExpiresAt, &key.IsRevoked)
	return key, err
}

// ScanProject reads a project.
func ScanProject(row Row) (project store.Project, err error) {
	err = row.Scan(&project.ID, &project.Name, &project.Description, &project.CreatedAt, &project.ArchivedAt)
	return project, err
}

// ScanVirtualKey reads a virtual key.
func ScanVirtualKey(row Row) (key store.VirtualKey, err error) {
	err = row.Scan(&key.ID, &key.ProjectID, &key.Name, &key.KeyHash, &key.KeyPrefix, &key.RateLimit,
		FromJSON(&key.AllowedModels), FromJSON(&key.AllowedModalities), FromJSON(&key.AllowedToolsets), FromJSON(&key.AllowedMCP),
		&key.IsAdmin, &key.CreatedAt, &key.LastUsedAt, &key.ExpiresAt, &key.IsRevoked)
	return key, err
}

// ScanPolicy reads a project policy.
func ScanPolicy(row Row) (policy store.Policy, err error) {
	err = row.Scan(&policy.ID, &policy.ProjectID, &policy.Name, &policy.Description,
		FromJSON(&policy.AllowedModels), FromJSON(&policy.AllowedModalities), FromJSON(&policy.AllowedToolsets), FromJSON(&policy.AllowedMCP),
		&policy.CreatedAt)
	return policy, err
}

// ScanBudget reads a project budget.
func ScanBudget(row Row) (budget store.Budget, err error) {
	err = row.Scan(&budget.ID, &budget.ProjectID, &budget.Name, &budget.Mode, &budget.LimitUSD, &budget.LimitRequests,
		&budget.LimitFileBytes, &budget.LimitFileCount, &budget.Window, &budget.CreatedAt)
	return budget, err
}

// ScanToolDefinition reads a tool.
func ScanToolDefinition(row Row) (tool store.ToolDefinition, err error) {
	err = row.Scan(&tool.ID, &tool.Name, &tool.Description, &tool.Implementation, &tool.InputSchema, &tool.Enabled, &tool.CreatedAt)
	return tool, err
}

// ScanToolset reads a toolset.
func ScanToolset(row Row) (toolset store.Toolset, err error) {
	err = row.Scan(&toolset.ID, &toolset.Name, &toolset.Description, FromJSON(&toolset.ToolIDs), &toolset.CreatedAt)
	return toolset, err
}

// ScanMCPBinding reads an MCP binding.
func ScanMCPBinding(row Row) (binding store.MCPBinding, err error) {
	err = row.Scan(&binding.ID, &binding.Name, &binding.Kind, &binding.UpstreamURL, &binding.ToolsetID,
		&binding.HeadersJSON, &binding.Enabled, &binding.CreatedAt)
	return binding, err
}

// ScanIdempotencyKey reads a stored response.
func ScanIdempotencyKey(row Row) (record store.IdempotencyKey, err error) {
	err = row.Scan(&record.Key, &record.Owner, &record.Endpoint, &record.RequestHash,
		&record.ResponseStatus, &record.ResponseBody, &record.CreatedAt, &record.ExpiresAt)
	return record, err
}

// ScanAuditEvent reads an audit event without its organization.
func ScanAuditEvent(row Row) (event store.AuditEvent, err error) {
	err = row.Scan(&event.ID, &event.ProjectID, &event.RequestID, &event.ActorKeyID, &event.Kind,
		&event.ResourceType, &event.ResourceID, &event.MetadataJSON, &event.CreatedAt)
	return event, err
}

// ScanDailyUsage reads the usage of one day.
func ScanDailyUsage(row Row) (usage store.DailyUsage, err error) {
	err = row.Scan(&usage.Date, &usage.Requests, &usage.Tokens, &usage.CostUSD)
	return usage, err
}

// ScanModelUsage reads the usage of one model.
func ScanModelUsage(row Row) (usage store.ModelUsage, err error) {
	err = row.Scan(&usage.Model, &usage.Requests, &usage.Tokens, &usage.CostUSD)
	return usage, err
}

// SourceUsage is the usage whose cost comes from one source.
type SourceUsage struct {
	CostSource string
	Requests   int64
	Tokens     int64
	CostUSD    float64
}

// ScanSourceUsage reads the usage of one cost source.
func ScanSourceUsage(row Row) (usage SourceUsage, err error) {
	err = row.Scan(&usage.CostSource, &usage.Requests, &usage.Tokens, &usage.CostUSD)
	return usage, err
}

// UsageTotals adds up the usage of all cost sources.
func UsageTotals(sources []SourceUsage) store.UsageReport {
	report := store.UsageReport{CostSourceBreakdown: make(map[string]int64, len(sources))}
	for _, usage := range sources {
		report.TotalRequests += usage.Requests
		report.TotalTokens += usage.Tokens
		report.TotalCost += usage.CostUSD
		report.CostSourceBreakdown[usage.CostSource] = usage.Requests
	}
	return report
}

// ScanUsageSummary reads one group of request logs.
func ScanUsageSummary(row Row) (summary store.UsageSummaryRow, err error) {
	err = row.Scan(&summary.Key, &summary.Requests, &summary.InputTokens, &summary.OutputTokens, &summary.CachedInputTokens,
		&summary.CacheWriteTokens, &summary.TotalTokens, &summary.CostUSD, &summary.Errors,
		&summary.ProviderLatencySumMs, &summary.TotalLatencySumMs)
	return summary, err
}

// ScanFile reads a file. Queries that do not need the content select NULL for
// it; the column after it says whether the row has any.
func ScanFile(row Row) (file store.File, err error) {
	err = row.Scan(&file.PolarisID, &file.OrganizationID, &file.ProjectID, &file.KeyID, &file.Sha256, &file.Size,
		&file.MimeType, &file.OriginalFilename, &file.Purpose, &file.InlineBytes, &file.HasInlineBytes,
		&file.BlobKey, &file.BlobNamespace, FromJSON(&file.Metadata), &file.LifecycleState,
		&file.CreatedAt, &file.ExpiresAt, &file.DeletedAt)
	return file, err
}

// ScanProviderHandle reads a provider file handle.
func ScanProviderHandle(row Row) (handle store.FileProviderHandle, err error) {
	err = row.Scan(&handle.PolarisID, &handle.Provider, &handle.Namespace, &handle.CleanupScope, &handle.ModelID,
		&handle.Operation, &handle.ProviderFileID, &handle.Purpose, &handle.SizeBytes, &handle.MimeType,
		&handle.ExpiresAt, &handle.CreatedAt, &handle.RetiredAt)
	return handle, err
}

// ScanMaterializationClaim reads the claim on a provider upload.
func ScanMaterializationClaim(row Row) (claim store.FileProviderMaterializationClaim, err error) {
	err = row.Scan(&claim.ClaimID, &claim.PolarisID, &claim.Provider, &claim.Namespace, &claim.CleanupScope,
		&claim.ModelID, &claim.Operation, &claim.Purpose, &claim.LeaseExpiresAt, &claim.CreatedAt)
	return claim, err
}

// ScanCleanupTask reads a cleanup task.
func ScanCleanupTask(row Row) (task store.FileCleanupTask, err error) {
	err = row.Scan(&task.ID, &task.OrganizationID, &task.ProjectID, &task.PolarisID, &task.Kind,
		&task.BlobKey, &task.BlobNamespace, &task.Provider, &task.ProviderNamespace, &task.ProviderCleanupScope,
		&task.ProviderFileID, &task.ModelID, &task.Operation, &task.Purpose, &task.ProviderExpiresAt,
		&task.AttemptCount, &task.AvailableAt, &task.LeaseToken, &task.LeaseExpiresAt, &task.LastError, &task.CreatedAt)
	return task, err
}

// ScanCleanupScope reads a place in which files may have to be deleted.
func ScanCleanupScope(row Row) (scope store.FileCleanupScope, err error) {
	err = row.Scan(&scope.Kind, &scope.Provider, &scope.Scope)
	return scope, err
}

package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// CurrentProject is the project of the API key.
type CurrentProject struct {
	ID             string     `json:"id"`
	OrganizationID string     `json:"organization_id"`
	Slug           string     `json:"slug"`
	Name           string     `json:"name"`
	Version        int64      `json:"version"`
	CreatedAt      time.Time  `json:"created_at"`
	ArchivedAt     *time.Time `json:"archived_at"`
}

// CurrentPrincipal says who the API key belongs to and what it may do.
type CurrentPrincipal struct {
	Object         string          `json:"object"`
	Authenticated  bool            `json:"authenticated"`
	OrganizationID string          `json:"organization_id"`
	ProjectID      string          `json:"project_id"`
	PrincipalID    string          `json:"principal_id"`
	PrincipalKind  string          `json:"principal_kind"`
	CredentialID   string          `json:"credential_id"`
	KeyPrefix      string          `json:"key_prefix"`
	Roles          []string        `json:"roles"`
	Actions        []ProjectAction `json:"actions"`
	AuthMode       string          `json:"auth_mode"`
	TokenSource    string          `json:"token_source"`
}

// ProjectAction is an authorization action granted to a project principal.
type ProjectAction string

const (
	// ProjectActionInteractionCreate permits canonical interaction creation.
	ProjectActionInteractionCreate ProjectAction = "interaction:create"
	// ProjectActionEmbeddingCreate permits embedding creation.
	ProjectActionEmbeddingCreate ProjectAction = "embedding:create"
	// ProjectActionFileRead permits project file reads.
	ProjectActionFileRead ProjectAction = "file:read"
	// ProjectActionFileWrite permits project file writes.
	ProjectActionFileWrite ProjectAction = "file:write"
	// ProjectActionMediaCreate permits image, video, and audio creation.
	ProjectActionMediaCreate ProjectAction = "media:create"
	// ProjectActionRealtimeCreate permits realtime session creation.
	ProjectActionRealtimeCreate ProjectAction = "realtime:create"
	// ProjectActionToolInvoke permits gateway tool invocation when enabled.
	ProjectActionToolInvoke ProjectAction = "tool:invoke"
	// ProjectActionProjectRead permits project control-plane reads.
	ProjectActionProjectRead ProjectAction = "project:read"
	// ProjectActionProjectAdmin permits project control-plane administration.
	ProjectActionProjectAdmin ProjectAction = "project:admin"
)

// ControlPlaneCreateOptions configures the creation of a control-plane
// resource.
type ControlPlaneCreateOptions struct {
	// IdempotencyKey makes a repeated request return the original resource. If it
	// is empty, the client creates a key and reports it in the error of a failed
	// request.
	IdempotencyKey string
}

// CreateServiceAccountRequest describes a new service account. Without Actions
// it may do everything but administer the project. Roles are labels of your
// own.
type CreateServiceAccountRequest struct {
	DisplayName string          `json:"display_name"`
	Roles       []string        `json:"roles,omitempty"`
	Actions     []ProjectAction `json:"actions,omitempty"`
}

// ServiceAccount is a program that uses a project.
type ServiceAccount struct {
	ID             string          `json:"id"`
	OrganizationID string          `json:"organization_id"`
	ProjectID      string          `json:"project_id"`
	DisplayName    string          `json:"display_name"`
	Roles          []string        `json:"roles"`
	Actions        []ProjectAction `json:"actions"`
	Version        int64           `json:"version"`
	CreatedAt      time.Time       `json:"created_at"`
	RevokedAt      *time.Time      `json:"revoked_at"`
}

// ServiceAccountList is a page of service accounts. NextCursor selects the next
// page.
type ServiceAccountList struct {
	Object     string           `json:"object"`
	Data       []ServiceAccount `json:"data"`
	HasMore    bool             `json:"has_more"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

// ListServiceAccountsParams configures cursor pagination.
type ListServiceAccountsParams struct {
	Limit  int
	Cursor string
}

// CreateProjectAPIKeyRequest describes a new key of a service account. Without
// Actions or Roles it has those of the account.
type CreateProjectAPIKeyRequest struct {
	Name        string          `json:"name"`
	PrincipalID string          `json:"principal_id"`
	Roles       []string        `json:"roles,omitempty"`
	Actions     []ProjectAction `json:"actions,omitempty"`
	ExpiresAt   *time.Time      `json:"expires_at,omitempty"`
}

// CreatedProjectAPIKey is a new key. Only a repeated request with the same
// idempotency key shows Key again.
type CreatedProjectAPIKey struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	ProjectID   string          `json:"project_id"`
	PrincipalID string          `json:"principal_id"`
	Key         string          `json:"key"`
	KeyPrefix   string          `json:"key_prefix"`
	Roles       []string        `json:"roles"`
	Actions     []ProjectAction `json:"actions"`
	ExpiresAt   *time.Time      `json:"expires_at"`
}

// ProjectAPIKey describes a key without its secret.
type ProjectAPIKey struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	ProjectID   string          `json:"project_id"`
	PrincipalID string          `json:"principal_id"`
	KeyPrefix   string          `json:"key_prefix"`
	Roles       []string        `json:"roles"`
	Actions     []ProjectAction `json:"actions"`
	CreatedAt   time.Time       `json:"created_at"`
	ExpiresAt   *time.Time      `json:"expires_at"`
	RevokedAt   *time.Time      `json:"revoked_at"`
	LastUsedAt  *time.Time      `json:"last_used_at"`
}

// ProjectAPIKeyList is a page of keys. NextCursor selects the next page.
type ProjectAPIKeyList struct {
	Object     string          `json:"object"`
	Data       []ProjectAPIKey `json:"data"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// ListProjectAPIKeysParams selects a page of keys.
type ListProjectAPIKeysParams struct {
	IncludeRevoked *bool
	Limit          int
	Cursor         string
}

// NanoUSD is an exact integer number of nano-US dollars encoded as a decimal
// string. Keeping monetary values as strings preserves the full int64 domain
// across Go, JSON, and JavaScript clients.
type NanoUSD string

// BudgetWindow is a calendar window used by a hard budget.
type BudgetWindow string

const (
	// BudgetWindowDaily resets the budget each UTC day.
	BudgetWindowDaily BudgetWindow = "daily"
	// BudgetWindowMonthly resets the budget each UTC calendar month.
	BudgetWindowMonthly BudgetWindow = "monthly"
	// BudgetWindowLifetime never resets the budget.
	BudgetWindowLifetime BudgetWindow = "lifetime"
)

// CreateHardBudgetRequest describes a new hard budget.
type CreateHardBudgetRequest struct {
	Name       string       `json:"name"`
	LimitNanos NanoUSD      `json:"limit_nanos"`
	Window     BudgetWindow `json:"window"`
}

// UpdateHardBudgetRequest changes the name and the limit of a hard budget. Window
// must be the current one, because it cannot be changed. ExpectedVersion is the
// Version of the budget that the change is based on.
type UpdateHardBudgetRequest struct {
	Name            string       `json:"name"`
	LimitNanos      NanoUSD      `json:"limit_nanos"`
	Window          BudgetWindow `json:"window"`
	ExpectedVersion int64        `json:"expected_version"`
}

// HardBudget is a limit that a project cannot exceed. Every change increases
// its Version.
type HardBudget struct {
	ID             string           `json:"id"`
	OrganizationID string           `json:"organization_id"`
	ProjectID      string           `json:"project_id"`
	Name           string           `json:"name"`
	LimitNanos     NanoUSD          `json:"limit_nanos"`
	Currency       string           `json:"currency"`
	Window         BudgetWindow     `json:"window"`
	Version        int64            `json:"version"`
	CreatedAt      time.Time        `json:"created_at"`
	Usage          *HardBudgetUsage `json:"usage,omitempty"`
}

// HardBudgetUsage is the state of a budget in its current window. Reserved is
// held for requests that are still running.
type HardBudgetUsage struct {
	WindowStart    time.Time `json:"window_start"`
	WindowEnd      time.Time `json:"window_end"`
	SpentNanos     NanoUSD   `json:"spent_nanos"`
	ReservedNanos  NanoUSD   `json:"reserved_nanos"`
	RemainingNanos NanoUSD   `json:"remaining_nanos"`
}

// HardBudgetList has the budgets of a project.
type HardBudgetList struct {
	Object string       `json:"object"`
	Data   []HardBudget `json:"data"`
}

// GetCurrentProject returns the production project selected by the
// authenticated API key.
func (c *Client) GetCurrentProject(ctx context.Context) (*CurrentProject, error) {
	var response CurrentProject
	if err := c.doJSON(ctx, http.MethodGet, "/v1/project", nil, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// GetCurrentPrincipal returns the authenticated identity and its effective
// project grants.
func (c *Client) GetCurrentPrincipal(ctx context.Context) (*CurrentPrincipal, error) {
	var response CurrentPrincipal
	if err := c.doJSON(ctx, http.MethodGet, "/v1/auth/me", nil, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// CreateServiceAccount creates a production project service account.
func (c *Client) CreateServiceAccount(ctx context.Context, req *CreateServiceAccountRequest) (*ServiceAccount, error) {
	return c.CreateServiceAccountWithOptions(ctx, req, nil)
}

// CreateServiceAccountWithOptions creates a service account with explicit
// idempotency options.
func (c *Client) CreateServiceAccountWithOptions(ctx context.Context, req *CreateServiceAccountRequest, options *ControlPlaneCreateOptions) (*ServiceAccount, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	if name := strings.TrimSpace(req.DisplayName); name == "" || utf8.RuneCountInString(name) > 200 {
		return nil, fmt.Errorf("display_name must contain 1 to 200 characters")
	}
	if err := validateControlPlaneGrants(req.Roles, req.Actions); err != nil {
		return nil, err
	}
	var response ServiceAccount
	if err := c.createJSON(ctx, "/v1/service-accounts", options.key(), req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListServiceAccounts lists production service accounts in the authenticated
// project.
func (c *Client) ListServiceAccounts(ctx context.Context) (*ServiceAccountList, error) {
	return c.ListServiceAccountsPage(ctx, nil)
}

// ListServiceAccountsPage returns one bounded cursor page.
func (c *Client) ListServiceAccountsPage(ctx context.Context, params *ListServiceAccountsParams) (*ServiceAccountList, error) {
	if params == nil {
		params = &ListServiceAccountsParams{}
	}
	query, err := controlPlanePageQuery(params.Limit, params.Cursor)
	if err != nil {
		return nil, err
	}
	var response ServiceAccountList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/service-accounts", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// RevokeServiceAccount revokes a service-account membership and its project
// credentials.
func (c *Client) RevokeServiceAccount(ctx context.Context, id string) error {
	return c.deleteResource(ctx, "/v1/service-accounts/", id, nil)
}

// CreateProjectAPIKey creates a production project API key. The gateway returns
// the secret only for this request and for repetitions with the same
// idempotency key.
func (c *Client) CreateProjectAPIKey(ctx context.Context, req *CreateProjectAPIKeyRequest) (*CreatedProjectAPIKey, error) {
	return c.CreateProjectAPIKeyWithOptions(ctx, req, nil)
}

// CreateProjectAPIKeyWithOptions creates a project API key with explicit
// idempotency options.
func (c *Client) CreateProjectAPIKeyWithOptions(ctx context.Context, req *CreateProjectAPIKeyRequest, options *ControlPlaneCreateOptions) (*CreatedProjectAPIKey, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	if name := strings.TrimSpace(req.Name); name == "" || utf8.RuneCountInString(name) > 200 {
		return nil, fmt.Errorf("name must contain 1 to 200 characters")
	}
	if strings.TrimSpace(req.PrincipalID) == "" {
		return nil, fmt.Errorf("principal_id is required")
	}
	if err := validateControlPlaneGrants(req.Roles, req.Actions); err != nil {
		return nil, err
	}
	var response CreatedProjectAPIKey
	if err := c.createJSON(ctx, "/v1/api-keys", options.key(), req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListProjectAPIKeys lists non-secret production key metadata in the
// authenticated project.
func (c *Client) ListProjectAPIKeys(ctx context.Context, params *ListProjectAPIKeysParams) (*ProjectAPIKeyList, error) {
	if params == nil {
		params = &ListProjectAPIKeysParams{}
	}
	query, err := controlPlanePageQuery(params.Limit, params.Cursor)
	if err != nil {
		return nil, err
	}
	if params.IncludeRevoked != nil {
		query.Set("include_revoked", strconv.FormatBool(*params.IncludeRevoked))
	}
	var response ProjectAPIKeyList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/api-keys", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// RevokeProjectAPIKey revokes a production project API key.
func (c *Client) RevokeProjectAPIKey(ctx context.Context, id string) error {
	return c.deleteResource(ctx, "/v1/api-keys/", id, nil)
}

// CreateHardBudget creates a hard budget for the project of the API key.
func (c *Client) CreateHardBudget(ctx context.Context, req *CreateHardBudgetRequest) (*HardBudget, error) {
	return c.CreateHardBudgetWithOptions(ctx, req, nil)
}

// CreateHardBudgetWithOptions creates a hard budget with explicit idempotency
// options.
func (c *Client) CreateHardBudgetWithOptions(ctx context.Context, req *CreateHardBudgetRequest, options *ControlPlaneCreateOptions) (*HardBudget, error) {
	if err := validateHardBudget(req); err != nil {
		return nil, err
	}
	var response HardBudget
	if err := c.createJSON(ctx, "/v1/budgets", options.key(), req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListHardBudgets lists active production budgets and exact current-window
// usage for the authenticated project.
func (c *Client) ListHardBudgets(ctx context.Context) (*HardBudgetList, error) {
	var response HardBudgetList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/budgets", nil, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// UpdateHardBudget changes the name and the limit of a hard budget, unless it
// changed since req.ExpectedVersion. What was already spent counts against the new
// limit.
func (c *Client) UpdateHardBudget(ctx context.Context, id string, req *UpdateHardBudgetRequest) (*HardBudget, error) {
	path, err := resourcePath("/v1/budgets/", "id", id)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	if err := validateHardBudget(&CreateHardBudgetRequest{Name: req.Name, LimitNanos: req.LimitNanos, Window: req.Window}); err != nil {
		return nil, err
	}
	if req.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("expected_version must be greater than zero")
	}
	var response HardBudget
	if err := c.doJSON(ctx, http.MethodPatch, path, nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ArchiveHardBudget archives a hard budget, unless it changed since
// expectedVersion.
func (c *Client) ArchiveHardBudget(ctx context.Context, id string, expectedVersion int64) error {
	if expectedVersion <= 0 {
		return fmt.Errorf("expected_version must be greater than zero")
	}
	query := url.Values{"expected_version": []string{strconv.FormatInt(expectedVersion, 10)}}
	return c.deleteResource(ctx, "/v1/budgets/", id, query)
}

func validateHardBudget(req *CreateHardBudgetRequest) error {
	if req == nil {
		return fmt.Errorf("request is required")
	}
	if name := strings.TrimSpace(req.Name); name == "" || utf8.RuneCountInString(name) > 200 {
		return fmt.Errorf("name must contain 1 to 200 characters")
	}
	value := string(req.LimitNanos)
	if value == "" || value[0] < '1' || value[0] > '9' {
		return fmt.Errorf("limit_nanos must be a positive canonical decimal string")
	}
	for index := 1; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return fmt.Errorf("limit_nanos must be a positive canonical decimal string")
		}
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return fmt.Errorf("limit_nanos must be a positive canonical decimal int64: %w", err)
	}
	if parsed <= 0 {
		return fmt.Errorf("limit_nanos must be a positive canonical decimal int64")
	}
	switch req.Window {
	case BudgetWindowDaily, BudgetWindowMonthly, BudgetWindowLifetime:
	default:
		return fmt.Errorf("window must be daily, monthly, or lifetime")
	}
	return nil
}

func (options *ControlPlaneCreateOptions) key() string {
	if options == nil {
		return ""
	}
	return options.IdempotencyKey
}

func validateControlPlaneGrants(roles []string, actions []ProjectAction) error {
	if len(roles) > 32 {
		return fmt.Errorf("roles must contain at most 32 unique values")
	}
	seenRoles := make(map[string]struct{}, len(roles))
	for _, role := range roles {
		trimmed := strings.TrimSpace(role)
		if role != trimmed || trimmed == "" || utf8.RuneCountInString(trimmed) > 128 {
			return fmt.Errorf("roles must contain values of 1 to 128 characters with no surrounding whitespace")
		}
		if _, duplicate := seenRoles[role]; duplicate {
			return fmt.Errorf("roles must contain unique values")
		}
		seenRoles[role] = struct{}{}
	}
	seenActions := make(map[ProjectAction]struct{}, len(actions))
	for _, action := range actions {
		if !validProjectAction(action) {
			return fmt.Errorf("actions contains unrecognized value %q", action)
		}
		if _, duplicate := seenActions[action]; duplicate {
			return fmt.Errorf("actions must contain unique values")
		}
		seenActions[action] = struct{}{}
	}
	return nil
}

func validProjectAction(action ProjectAction) bool {
	switch action {
	case ProjectActionInteractionCreate,
		ProjectActionEmbeddingCreate,
		ProjectActionFileRead,
		ProjectActionFileWrite,
		ProjectActionMediaCreate,
		ProjectActionRealtimeCreate,
		ProjectActionToolInvoke,
		ProjectActionProjectRead,
		ProjectActionProjectAdmin:
		return true
	default:
		return false
	}
}

func controlPlanePageQuery(limit int, cursor string) (url.Values, error) {
	query := url.Values{}
	if limit != 0 {
		if limit < 1 || limit > 100 {
			return nil, fmt.Errorf("limit must be between 1 and 100")
		}
		query.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		if strings.TrimSpace(cursor) == "" || len(cursor) > 1024 {
			return nil, fmt.Errorf("cursor must contain 1 to 1024 bytes")
		}
		query.Set("cursor", cursor)
	}
	return query, nil
}

func (c *Client) deleteResource(ctx context.Context, pathPrefix string, id string, query url.Values) error {
	path, err := resourcePath(pathPrefix, "id", id)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, path, query, nil, nil)
}

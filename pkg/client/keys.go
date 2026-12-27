package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CreateKeyRequest describes a new key of an evaluation gateway. An empty
// AllowedModels stands for all models.
type CreateKeyRequest struct {
	Name          string   `json:"name"`
	OwnerID       string   `json:"owner_id,omitempty"`
	ProjectID     string   `json:"project_id,omitempty"`
	RateLimit     string   `json:"rate_limit,omitempty"` // such as 60/min
	AllowedModels []string `json:"allowed_models,omitempty"`
	IsAdmin       bool     `json:"is_admin,omitempty"`
	ExpiresAt     string   `json:"expires_at,omitempty"` // in the format of RFC 3339
}

// ListKeysParams selects keys of an evaluation gateway.
type ListKeysParams struct {
	OwnerID        string
	IncludeRevoked *bool
}

// APIKey is a key of an evaluation gateway. Key is set only in the answer that
// creates it.
type APIKey struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Key           string     `json:"key,omitempty"`
	KeyPrefix     string     `json:"key_prefix"`
	OwnerID       string     `json:"owner_id,omitempty"`
	RateLimit     string     `json:"rate_limit,omitempty"`
	AllowedModels []string   `json:"allowed_models"`
	IsAdmin       bool       `json:"is_admin"`
	CreatedAt     time.Time  `json:"created_at"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	ExpiresAt     *time.Time `json:"expires_at"`
	IsRevoked     bool       `json:"is_revoked,omitempty"`
}

// APIKeyList has the keys of an evaluation gateway.
type APIKeyList struct {
	Object string   `json:"object"`
	Data   []APIKey `json:"data"`
}

// CreateKey creates an evaluation-mode legacy key.
//
// Deprecated: use CreateServiceAccount and CreateProjectAPIKey in production.
func (c *Client) CreateKey(ctx context.Context, req *CreateKeyRequest) (*APIKey, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	var response APIKey
	if err := c.doJSON(ctx, http.MethodPost, "/v1/keys", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListKeys lists evaluation-mode legacy keys.
//
// Deprecated: use ListProjectAPIKeys in production.
func (c *Client) ListKeys(ctx context.Context, params *ListKeysParams) (*APIKeyList, error) {
	query := url.Values{}
	if params != nil {
		if strings.TrimSpace(params.OwnerID) != "" {
			query.Set("owner_id", strings.TrimSpace(params.OwnerID))
		}
		if params.IncludeRevoked != nil {
			query.Set("include_revoked", strconv.FormatBool(*params.IncludeRevoked))
		}
	}

	var response APIKeyList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/keys", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// DeleteKey deletes an evaluation-mode legacy key.
//
// Deprecated: use RevokeProjectAPIKey in production.
func (c *Client) DeleteKey(ctx context.Context, id string) error {
	return c.deleteResource(ctx, "/v1/keys/", id, nil)
}

// Package audit persists security-sensitive control-plane mutations in the
// same PostgreSQL transaction as the resource change they describe.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
)

const (
	// MaxMetadataBytes bounds one audit event before it enters PostgreSQL. The
	// database independently caps the canonical JSONB text representation.
	MaxMetadataBytes   = 8 << 10
	maxEventIDChars    = 128
	maxRequestIDChars  = 256
	maxKindChars       = 128
	maxResourceIDChars = 256
)

type Event struct {
	ID             string
	OrganizationID string
	ProjectID      string
	RequestID      string
	ActorKeyID     string
	Kind           string
	ResourceType   string
	ResourceID     string
	Metadata       json.RawMessage
	CreatedAt      time.Time
}

func (event *Event) normalize() error {
	if event == nil {
		return errors.New("audit event is required")
	}
	if event.ID == "" {
		event.ID = uuid.New().String()
	}
	if event.OrganizationID == "" || event.ProjectID == "" || strings.TrimSpace(event.Kind) == "" ||
		strings.TrimSpace(event.ResourceType) == "" || strings.TrimSpace(event.ResourceID) == "" {
		return errors.New("audit organization, project, kind, resource type, and resource id are required")
	}
	if utf8.RuneCountInString(event.ID) > maxEventIDChars ||
		utf8.RuneCountInString(event.RequestID) > maxRequestIDChars ||
		utf8.RuneCountInString(event.ActorKeyID) > maxEventIDChars ||
		utf8.RuneCountInString(event.Kind) > maxKindChars ||
		utf8.RuneCountInString(event.ResourceType) > maxKindChars ||
		utf8.RuneCountInString(event.ResourceID) > maxResourceIDChars {
		return errors.New("audit identifiers exceed their durable length limits")
	}
	if len(event.Metadata) == 0 {
		event.Metadata = json.RawMessage(`{}`)
	}
	if len(event.Metadata) > MaxMetadataBytes {
		return fmt.Errorf("audit metadata exceeds %d bytes", MaxMetadataBytes)
	}
	var object map[string]any
	if err := json.Unmarshal(event.Metadata, &object); err != nil || object == nil {
		return errors.New("audit metadata must be a JSON object")
	}
	canonical, err := json.Marshal(object)
	if err != nil || len(canonical) > MaxMetadataBytes {
		return fmt.Errorf("audit metadata exceeds %d canonical bytes", MaxMetadataBytes)
	}
	event.Metadata = canonical
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	} else {
		event.CreatedAt = event.CreatedAt.UTC()
	}
	return nil
}

func Insert(ctx context.Context, tx pgx.Tx, event Event) error {
	if tx == nil {
		return errors.New("audit transaction is required")
	}
	if err := event.normalize(); err != nil {
		return fmt.Errorf("validate audit event: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO audit_events (
			id, organization_id, project_id, request_id, actor_key_id, kind,
			resource_type, resource_id, metadata_json, created_at
		) VALUES ($1, $2::uuid, $3::uuid, $4, NULLIF($5, ''), $6, $7, $8, $9::jsonb, $10)
	`, event.ID, event.OrganizationID, event.ProjectID, event.RequestID, event.ActorKeyID, event.Kind,
		event.ResourceType, event.ResourceID, event.Metadata, event.CreatedAt); err != nil {
		return fmt.Errorf("insert transactional audit event: %w", err)
	}
	return nil
}

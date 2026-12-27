// Package controlplane stores organizations, projects, service accounts, and
// API keys in PostgreSQL. Every change commits together with its audit event.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lastUsedResolution bounds how often one process records the use of a key.
const lastUsedResolution = time.Minute

type Repository struct {
	pool         *pgxpool.Pool
	recentlyUsed *store.TTLCache[struct{}]
}

func New(pool *pgxpool.Pool) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("control-plane pool is required")
	}
	return &Repository{pool: pool, recentlyUsed: store.NewTTLCache[struct{}](lastUsedResolution)}, nil
}

func (repository *Repository) GetProject(ctx context.Context, organizationID, projectID string) (Project, error) {
	var project Project
	err := repository.pool.QueryRow(ctx, `
		SELECT id::text, organization_id::text, slug, name, version, created_at, archived_at
		FROM projects
		WHERE organization_id = $1::uuid AND id = $2::uuid
	`, organizationID, projectID).Scan(
		&project.ID,
		&project.OrganizationID,
		&project.Slug,
		&project.Name,
		&project.Version,
		&project.CreatedAt,
		&project.ArchivedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	if err != nil {
		return Project{}, fmt.Errorf("get project: %w", err)
	}
	return project, nil
}

// lockProjectForQuota serializes the creation of resources that a project may
// only have a limited number of. The lock must stay compatible with the
// key-share lock that every insert with a foreign key to the project takes, or
// steady traffic would block it.
func lockProjectForQuota(ctx context.Context, tx pgx.Tx, organizationID, projectID string) error {
	var active bool
	err := tx.QueryRow(ctx, `
		SELECT project.state = 'active' AND organization.state = 'active'
		FROM projects AS project
		JOIN organizations AS organization ON organization.id = project.organization_id
		WHERE project.organization_id = $1::uuid AND project.id = $2::uuid
		FOR NO KEY UPDATE OF project
	`, organizationID, projectID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock project for control-plane quota: %w", err)
	}
	if !active {
		return ErrInactive
	}
	return nil
}

func writeError(operation string, err error) error {
	var databaseError *pgconn.PgError
	if errors.As(err, &databaseError) && databaseError.Code == "23505" {
		return fmt.Errorf("%s: %w: %w", operation, ErrConflict, err)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

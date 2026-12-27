package schema

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrLegacySchema = errors.New("legacy pre-v0.1 PostgreSQL schema detected")

// Preflight rejects the legacy evaluation PostgreSQL layout before any durable
// migration is applied. The pre-1.0 schemas use incompatible `projects` keys;
// silently merging them would corrupt tenant ownership. Operators must use a
// fresh production database and explicitly re-bootstrap identities.
func Preflight(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("production schema preflight requires a PostgreSQL pool")
	}
	var projectsExists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('projects') IS NOT NULL`).Scan(&projectsExists); err != nil {
		return fmt.Errorf("inspect production projects table: %w", err)
	}
	if !projectsExists {
		return nil
	}
	var organizationColumn bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'projects'
			  AND column_name = 'organization_id'
		)
	`).Scan(&organizationColumn); err != nil {
		return fmt.Errorf("inspect production projects schema: %w", err)
	}
	if !organizationColumn {
		return fmt.Errorf("%w: v0.1 production requires a fresh database; export application data and re-bootstrap organizations, projects, service accounts, and API keys", ErrLegacySchema)
	}
	return nil
}

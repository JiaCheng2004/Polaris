package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	"github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/JiaCheng2004/Polaris/internal/durable/migrate"
	"github.com/JiaCheng2004/Polaris/internal/durable/schema"
	"github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/JiaCheng2004/Polaris/internal/store/postgres"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
	"github.com/jackc/pgx/v5/pgxpool"
)

// databaseCloseTime is how long statements may still run when the process ends.
const databaseCloseTime = 5 * time.Second

// database holds the tables that every mode uses, and in production also those of projects.
type database struct {
	store.Store
	projects *projectStores // nil in the evaluation modes
}

// projectStores are the PostgreSQL repositories of projects.
type projectStores struct {
	pool          *pgxpool.Pool
	directory     *controlplane.Repository
	budgets       *budget.Repository
	idempotency   *idempotency.Repository
	jobs          *jobs.Repository
	sessions      *session.Repository
	authenticator *identity.APIKeyAuthenticator
}

// openDatabase connects to the database. The evaluation modes create their tables
// themselves. In production the schema has to be current already unless upgrade is set.
func openDatabase(ctx context.Context, cfg *config.Config, upgrade bool) (*database, error) {
	if cfg.Deployment.Profile == config.DeploymentProduction {
		return openProduction(ctx, cfg, upgrade)
	}
	var tables store.Store
	var err error
	if cfg.Store.Driver == "postgres" {
		tables, err = postgres.New(cfg.Store)
	} else {
		tables, err = sqlite.New(cfg.Store)
	}
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	db := &database{Store: tables}
	if err := db.Migrate(ctx); err != nil {
		_ = db.close()
		return nil, fmt.Errorf("create the tables: %w", err)
	}
	return db, nil
}

func openProduction(ctx context.Context, cfg *config.Config, upgrade bool) (*database, error) {
	settings, err := pgxpool.ParseConfig(cfg.Store.DSN)
	if err != nil {
		// The error may quote the password.
		return nil, errors.New("store.dsn is not a PostgreSQL connection string")
	}
	if cfg.Store.MaxConnections < 1 || cfg.Store.MaxConnections > math.MaxInt32 {
		return nil, errors.New("store.max_connections is out of range")
	}
	settings.MaxConns = int32(cfg.Store.MaxConnections)
	pool, err := pgxpool.NewWithConfig(ctx, settings)
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	db, err := connectProduction(ctx, cfg, pool, upgrade)
	if err != nil {
		pool.Close()
		return nil, err
	}
	return db, nil
}

func connectProduction(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, upgrade bool) (*database, error) {
	if err := pool.Ping(ctx); err != nil {
		return nil, fmt.Errorf("reach the database: %w", err)
	}
	if err := schema.Preflight(ctx, pool); err != nil {
		return nil, fmt.Errorf("check the database: %w", err)
	}
	migrations := migrate.New(pool, migrate.DefaultAdvisoryLockKey)
	if upgrade {
		if _, err := migrations.Run(ctx, schema.Migrations()); err != nil {
			return nil, fmt.Errorf("migrate the database: %w", err)
		}
	} else if _, err := migrations.ValidateCurrent(ctx, schema.Migrations()); err != nil {
		return nil, fmt.Errorf("the database schema does not fit this version: %w", err)
	}

	peppers, err := identity.NewPepperSet(cfg.Auth.APIKeys.ActivePepperID, cfg.Auth.APIKeys.Peppers)
	if err != nil {
		return nil, fmt.Errorf("auth.api_keys: %w", err)
	}
	projects := &projectStores{pool: pool}
	for _, open := range []func() error{
		func() (err error) { projects.directory, err = controlplane.New(pool); return },
		func() (err error) { projects.budgets, err = budget.New(pool); return },
		func() (err error) { projects.idempotency, err = idempotency.New(pool); return },
		func() (err error) { projects.jobs, err = jobs.New(pool); return },
		func() (err error) { projects.sessions, err = session.New(pool, projects.budgets); return },
	} {
		if err := open(); err != nil {
			return nil, err
		}
	}
	projects.authenticator = &identity.APIKeyAuthenticator{Store: projects.directory, Peppers: peppers}
	tables, err := postgres.NewFromPool(pool)
	if err != nil {
		return nil, err
	}
	return &database{Store: tables, projects: projects}, nil
}

// close waits for running statements, but not forever.
func (db *database) close() error {
	closed := make(chan error, 1)
	go func() {
		err := db.Close()
		if db.projects != nil {
			db.projects.pool.Close()
		}
		closed <- err
	}()
	select {
	case err := <-closed:
		return err
	case <-time.After(databaseCloseTime):
		return errors.New("statements are still running")
	}
}

// openCache does not connect yet.
func openCache(cfg config.CacheConfig) (cache.Cache, error) {
	if cfg.Driver == "memory" {
		return cache.NewMemory(), nil
	}
	remote, err := cache.NewRedis(cfg.URL, cache.TLSOptions{
		CAFile: cfg.TLS.CAFile, CertFile: cfg.TLS.CertFile, KeyFile: cfg.TLS.KeyFile, ServerName: cfg.TLS.ServerName,
	})
	if err != nil {
		return nil, fmt.Errorf("open the cache: %w", err)
	}
	return remote, nil
}

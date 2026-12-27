package gateway

import (
	"errors"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/analytics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/broker"
	"github.com/JiaCheng2004/Polaris/internal/gateway/evaluation"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/operations"
	"github.com/JiaCheng2004/Polaris/internal/gateway/uploads"
)

// ProductionStore is what all routes need from the database: files, usage and audit events
// of projects, and whether it answers. The tables of the evaluation control plane are not
// part of it.
type ProductionStore interface {
	operations.Dependency
	uploads.Store
	files.ResolverStore
	analytics.Store
}

// EvaluationStore adds the tables that only the evaluation modes use: keys, policies,
// budgets, tools, MCP bindings and idempotency keys.
type EvaluationStore interface {
	ProductionStore
	uploads.Evaluation
	evaluation.Store
	broker.Store
	middleware.EvaluationAuthStore
	middleware.EvaluationBudgetStore
	middleware.EvaluationIdempotencyStore
}

// Persistence is the database as the routes see it. That of production contains no way to
// the tables of the evaluation control plane.
type Persistence struct {
	production ProductionStore
	evaluation EvaluationStore
}

// NewProductionPersistence is for the project mode.
func NewProductionPersistence(database ProductionStore) Persistence {
	return Persistence{production: database}
}

// NewEvaluationPersistence is for the evaluation modes.
func NewEvaluationPersistence(database EvaluationStore) Persistence {
	return Persistence{production: database, evaluation: database}
}

// resolve returns the persistence that the routes for cfg may use.
func (p Persistence) resolve(cfg *config.Config) (Persistence, error) {
	if p.production == nil {
		return Persistence{}, errors.New("the database is required")
	}
	if servesProjects(cfg) {
		// Even if the caller supplied them by accident, these routes must not reach the
		// tables of the evaluation control plane.
		p.evaluation = nil
		return p, nil
	}
	if p.evaluation == nil {
		return Persistence{}, errors.New("the evaluation modes need the evaluation database")
	}
	return p, nil
}

// servesProjects tells whether the routes are those for projects, with their control plane
// in PostgreSQL, or those of the evaluation modes.
func servesProjects(cfg *config.Config) bool {
	return cfg.Deployment.Profile == config.DeploymentProduction || cfg.Auth.Mode == config.AuthModeProject
}

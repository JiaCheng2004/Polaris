package store

import (
	"context"
	"errors"
	"time"
)

// EvaluationProjects are the projects of the evaluation modes, which can come into being
// because somebody names them.
type EvaluationProjects interface {
	GetProject(ctx context.Context, id string) (*Project, error)
	CreateProject(ctx context.Context, project Project) error
}

// EnsureProject creates a project if it does not exist.
func EnsureProject(ctx context.Context, projects EvaluationProjects, id, description string) error {
	_, err := projects.GetProject(ctx, id)
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	err = projects.CreateProject(ctx, Project{ID: id, Name: id, Description: description, CreatedAt: time.Now().UTC()})
	if errors.Is(err, ErrConflict) {
		return nil // Another request was faster.
	}
	return err
}

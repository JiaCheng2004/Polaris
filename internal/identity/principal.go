package identity

import (
	"errors"
	"slices"
	"strings"
	"time"
)

type PrincipalKind string

const (
	PrincipalUser           PrincipalKind = "user"
	PrincipalServiceAccount PrincipalKind = "service_account"
)

func (action Action) Valid() bool {
	switch action {
	case ActionInteract, ActionEmbed, ActionFileRead, ActionFileWrite,
		ActionMediaCreate, ActionRealtimeCreate, ActionToolInvoke,
		ActionProjectRead, ActionProjectAdmin:
		return true
	default:
		return false
	}
}

func AllActions() []Action {
	return []Action{
		ActionInteract,
		ActionEmbed,
		ActionFileRead,
		ActionFileWrite,
		ActionMediaCreate,
		ActionRealtimeCreate,
		ActionToolInvoke,
		ActionProjectRead,
		ActionProjectAdmin,
	}
}

type Action string

const (
	ActionInteract       Action = "interaction:create"
	ActionEmbed          Action = "embedding:create"
	ActionFileRead       Action = "file:read"
	ActionFileWrite      Action = "file:write"
	ActionMediaCreate    Action = "media:create"
	ActionRealtimeCreate Action = "realtime:create"
	ActionToolInvoke     Action = "tool:invoke"
	ActionProjectRead    Action = "project:read"
	ActionProjectAdmin   Action = "project:admin"
)

type Principal struct {
	ID              string
	OrganizationID  string
	ProjectID       string
	Kind            PrincipalKind
	CredentialID    string
	TokenSource     string
	Roles           []string
	Actions         []Action
	AuthenticatedAt time.Time
}

var (
	ErrUnauthenticated = errors.New("principal is not authenticated")
	ErrWrongProject    = errors.New("principal cannot access the project")
	ErrForbidden       = errors.New("principal is not allowed to perform the action")
)

func (p Principal) Validate() error {
	if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.ProjectID) == "" {
		return ErrUnauthenticated
	}
	switch p.Kind {
	case PrincipalUser, PrincipalServiceAccount:
		return nil
	default:
		return ErrUnauthenticated
	}
}

func (p Principal) Authorize(projectID string, action Action) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if projectID == "" || p.ProjectID != projectID {
		return ErrWrongProject
	}
	if slices.Contains(p.Actions, ActionProjectAdmin) || slices.Contains(p.Actions, action) {
		return nil
	}
	return ErrForbidden
}

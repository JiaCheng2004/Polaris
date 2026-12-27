package controlplane

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/identity"
)

var (
	ErrNotFound      = errors.New("control-plane resource not found")
	ErrConflict      = errors.New("control-plane resource conflict")
	ErrInactive      = errors.New("control-plane resource is inactive")
	ErrInvalidGrant  = errors.New("invalid project membership grant")
	ErrQuotaExceeded = errors.New("control-plane project resource quota exceeded")
)

const (
	MaxNameChars                       = 200
	MaxRoleChars                       = 128
	MaxGrantItems                      = 32
	MaxActiveServiceAccountsPerProject = 100
	MaxActiveAPIKeysPerProject         = 100
	DefaultPageSize                    = 50
	MaxPageSize                        = 100
)

type Organization struct {
	ID   string
	Slug string
	Name string
}

func (organization Organization) validateNew() error {
	if strings.TrimSpace(organization.ID) == "" || !validSlug(organization.Slug) || !ValidName(organization.Name) {
		return errors.New("organization id, slug, and name are required")
	}
	return nil
}

type Project struct {
	ID             string
	OrganizationID string
	Slug           string
	Name           string
	Version        int64
	CreatedAt      time.Time
	ArchivedAt     *time.Time
}

func (project Project) validateNew() error {
	if strings.TrimSpace(project.ID) == "" || strings.TrimSpace(project.OrganizationID) == "" ||
		!validSlug(project.Slug) || !ValidName(project.Name) {
		return errors.New("project id, organization id, slug, and name are required")
	}
	return nil
}

type PrincipalRecord struct {
	ID             string
	OrganizationID string
	Kind           identity.PrincipalKind
	DisplayName    string
	Version        int64
	CreatedAt      time.Time
	DisabledAt     *time.Time
}

func (principal PrincipalRecord) validateNew() error {
	if strings.TrimSpace(principal.ID) == "" || strings.TrimSpace(principal.OrganizationID) == "" ||
		!ValidName(principal.DisplayName) {
		return errors.New("principal id, organization id, and display name are required")
	}
	if principal.Kind != identity.PrincipalServiceAccount {
		return errors.New("principal kind must be service_account")
	}
	return nil
}

type Membership struct {
	OrganizationID string
	ProjectID      string
	PrincipalID    string
	Roles          []string
	Actions        []identity.Action
	Version        int64
	CreatedAt      time.Time
	RevokedAt      *time.Time
}

type ServiceAccount struct {
	Principal  PrincipalRecord
	Membership Membership
}

// APIKeyMetadata is safe for control-plane responses. SecretHash is
// intentionally absent so a database verifier is never exposed over HTTP.
type APIKeyMetadata struct {
	ID          string
	Name        string
	ProjectID   string
	PrincipalID string
	KeyPrefix   string
	Roles       []string
	Actions     []identity.Action
	CreatedAt   time.Time
	ExpiresAt   *time.Time
	RevokedAt   *time.Time
	LastUsedAt  *time.Time
}

type PageRequest struct {
	Limit           int
	BeforeCreatedAt *time.Time
	BeforeID        string
}

func (page PageRequest) normalized() (PageRequest, error) {
	if page.Limit == 0 {
		page.Limit = DefaultPageSize
	}
	if page.Limit < 1 || page.Limit > MaxPageSize {
		return PageRequest{}, fmt.Errorf("page limit must be between 1 and %d", MaxPageSize)
	}
	if (page.BeforeCreatedAt == nil) != (strings.TrimSpace(page.BeforeID) == "") {
		return PageRequest{}, errors.New("page cursor timestamp and id must be supplied together")
	}
	if page.BeforeCreatedAt != nil {
		value := page.BeforeCreatedAt.UTC()
		page.BeforeCreatedAt = &value
	}
	return page, nil
}

type ServiceAccountPage struct {
	Data       []ServiceAccount
	HasMore    bool
	NextCursor *PageCursor
}

type APIKeyPage struct {
	Data       []APIKeyMetadata
	HasMore    bool
	NextCursor *PageCursor
}

type PageCursor struct {
	CreatedAt time.Time
	ID        string
}

func (membership Membership) validate() error {
	if membership.OrganizationID == "" || membership.ProjectID == "" || membership.PrincipalID == "" {
		return fmt.Errorf("%w: organization, project, and principal are required", ErrInvalidGrant)
	}
	if _, err := normalizeRoles(membership.Roles); err != nil {
		return err
	}
	if _, err := normalizeActions(membership.Actions); err != nil {
		return err
	}
	return nil
}

func normalizeRoles(values []string) ([]string, error) {
	if len(values) > MaxGrantItems {
		return nil, fmt.Errorf("%w: at most %d roles are permitted", ErrInvalidGrant, MaxGrantItems)
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if !ValidRole(value) {
			return nil, fmt.Errorf("%w: role names must consist of 1 to %d ASCII letters, digits, and _.:/- and begin with a letter or digit", ErrInvalidGrant, MaxRoleChars)
		}
		if !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	slices.Sort(result)
	return result, nil
}

func normalizeActions(values []identity.Action) ([]string, error) {
	if len(values) > MaxGrantItems {
		return nil, fmt.Errorf("%w: at most %d actions are permitted", ErrInvalidGrant, MaxGrantItems)
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		text := strings.TrimSpace(string(value))
		if text == "" || utf8.RuneCountInString(text) > MaxRoleChars {
			return nil, fmt.Errorf("%w: actions must contain 1 to 128 characters", ErrInvalidGrant)
		}
		if !slices.Contains(result, text) {
			result = append(result, text)
		}
	}
	slices.Sort(result)
	return result, nil
}

// ValidName reports whether a resource can have this name.
func ValidName(name string) bool {
	return strings.TrimSpace(name) != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= MaxNameChars &&
		!strings.ContainsFunc(name, unicode.IsControl)
}

var rolePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]*$`)

// ValidRole reports whether a membership can have this role. Roles are labels of the
// operator; only actions give rights.
func ValidRole(role string) bool {
	return len(role) <= MaxRoleChars && rolePattern.MatchString(role)
}

func stringsSubset(requested, allowed []string) bool {
	for _, value := range requested {
		if !slices.Contains(allowed, value) {
			return false
		}
	}
	return true
}

func stringsIntersection(requested, allowed []string) []string {
	result := make([]string, 0, len(requested))
	for _, value := range requested {
		if slices.Contains(allowed, value) && !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	slices.Sort(result)
	return result
}

func validSlug(value string) bool {
	if value == "" || len(value) > 63 ||
		((value[0] < 'a' || value[0] > 'z') && (value[0] < '0' || value[0] > '9')) {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
			return false
		}
	}
	return true
}

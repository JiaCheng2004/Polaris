package realtime

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/gateway/capability"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// headerReserve is the part of the header limit that is left for everything but
// the secret.
const headerReserve = 64 << 10

// grant is what the secret of a session stands for. Clients can read it, but not
// change it.
type grant[Config any] struct {
	Nonce             string        `json:"nonce"` // also in the public ID of the session
	Provider          string        `json:"provider"`
	Model             string        `json:"model"`
	Revision          string        `json:"revision"` // of the provider's connection
	PricingTier       string        `json:"pricing_tier,omitempty"`
	PricingDeployment string        `json:"pricing_deployment,omitempty"`
	Lifetime          time.Duration `json:"lifetime"`

	AuthMode       string `json:"auth_mode"`
	KeyID          string `json:"key_id,omitempty"`
	OrganizationID string `json:"organization_id,omitempty"`
	ProjectID      string `json:"project_id,omitempty"`
	PrincipalID    string `json:"principal_id,omitempty"`

	ReservationID    string `json:"reservation_id,omitempty"`
	ReservationNanos int64  `json:"reservation_nanos,omitempty"`
	Estimated        bool   `json:"estimated,omitempty"` // see middleware.HardBudgetHold

	Config Config `json:"config"`
}

func newGrant[Config any](auth middleware.AuthContext, model provider.Model, lifetime time.Duration, cfg Config) grant[Config] {
	var nonce [24]byte
	_, _ = rand.Read(nonce[:]) // never fails
	return grant[Config]{
		Nonce:             hex.EncodeToString(nonce[:]),
		Provider:          model.Provider,
		Model:             model.ID,
		Revision:          model.ConnectionDeploymentID,
		PricingTier:       model.PricingTier,
		PricingDeployment: model.PricingDeployment,
		Lifetime:          lifetime,
		AuthMode:          auth.Mode,
		KeyID:             auth.KeyID,
		OrganizationID:    auth.OrganizationID,
		ProjectID:         auth.ProjectID,
		PrincipalID:       auth.PrincipalID,
		Config:            cfg,
	}
}

// ofProject reports whether the session is recorded and paid by a project.
func (g *grant[Config]) ofProject() bool { return g.AuthMode == string(config.AuthModeProject) }

// caller returns who opened the session.
func (g *grant[Config]) caller() middleware.AuthContext {
	return middleware.AuthContext{
		OrganizationID: g.OrganizationID,
		ProjectID:      g.ProjectID,
		PrincipalID:    g.PrincipalID,
		KeyID:          g.KeyID,
		Mode:           g.AuthMode,
		TokenSource:    "session_secret",
		Actions:        []identity.Action{identity.ActionRealtimeCreate},
	}
}

func (g *grant[Config]) durable(kind durablesession.Kind, expiresAt time.Time) durablesession.Claims {
	return durablesession.Claims{
		JTI:                    g.Nonce,
		Kind:                   kind,
		OrganizationID:         g.OrganizationID,
		ProjectID:              g.ProjectID,
		PrincipalID:            g.PrincipalID,
		CredentialID:           g.KeyID,
		Provider:               g.Provider,
		Model:                  g.Model,
		ProviderRevision:       g.Revision,
		BudgetReservationID:    g.ReservationID,
		BudgetReservationNanos: g.ReservationNanos,
		ExpiresAt:              expiresAt.UTC(),
	}
}

// issue describes the session to its client.
func (p *protocol[Config, In, Out]) issue(cfg *config.Config, granted grant[Config], expiresAt time.Time) (modality.AudioSessionDescriptor, error) {
	secret, err := capability.Issue(cfg.Security.TokenSigning, p.secretPrefix, granted, expiresAt)
	if errors.Is(err, capability.ErrNoKey) {
		return modality.AudioSessionDescriptor{}, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "token_signing_unavailable", "", "Sessions cannot be created without a token signing key.")
	}
	if err != nil {
		return modality.AudioSessionDescriptor{}, err
	}
	if len("Authorization: Bearer ")+len(secret) > cfg.Server.MaxHeaderBytes-headerReserve {
		return modality.AudioSessionDescriptor{}, apierror.InvalidRequest("session_capability_too_large", "instructions", "The session configuration is too large for the configured WebSocket header limit.")
	}
	descriptor := p.describe(p.idPrefix+granted.Nonce, granted.Model, expiresAt)
	descriptor.ClientSecret = secret
	return descriptor, nil
}

func (p *protocol[Config, In, Out]) describe(id, model string, expiresAt time.Time) modality.AudioSessionDescriptor {
	return modality.AudioSessionDescriptor{
		ID:           id,
		Object:       p.object,
		Model:        model,
		ExpiresAt:    expiresAt.Unix(),
		WebSocketURL: p.path + id + "/ws",
	}
}

// open checks the secret for the session with the given ID.
func (p *protocol[Config, In, Out]) open(cfg *config.Config, id, authorization string) (*grant[Config], time.Time, error) {
	scheme, secret, _ := strings.Cut(strings.TrimSpace(authorization), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return nil, time.Time{}, sessionNotFound()
	}
	granted, expiresAt, err := capability.Open[grant[Config]](cfg.Security.TokenSigning, p.secretPrefix, strings.TrimSpace(secret))
	if err != nil || id != p.idPrefix+granted.Nonce {
		return nil, time.Time{}, sessionNotFound()
	}
	return &granted, expiresAt, nil
}

// resume returns the connection on which the session was created, and the model at
// the price that was agreed.
func (p *protocol[Config, In, Out]) resume(snapshot *gwruntime.Snapshot, granted *grant[Config]) (*provider.Registry, provider.Model, error) {
	registry, model, err := snapshot.Registry.Continuation(granted.Provider, granted.Revision, granted.Model)
	if err != nil {
		return nil, provider.Model{}, apierror.NewError(http.StatusConflict, "conflict_error", "session_authority_unavailable", "session", "The provider revision that owns this session is not active.")
	}
	if err := endpoint.Admit(registry, model.ID, p.wanted(&granted.Config)); err != nil {
		return nil, provider.Model{}, err
	}
	model.PricingTier, model.PricingDeployment = granted.PricingTier, granted.PricingDeployment
	return registry, model, nil
}

// sessionNotFound does not reveal what is wrong with a secret.
func sessionNotFound() error {
	return apierror.NewError(http.StatusUnauthorized, "authentication_error", "session_not_found", "session", "The session does not exist, has expired, or was already used.")
}

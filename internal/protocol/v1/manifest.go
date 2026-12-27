package v1

import (
	"encoding/json"
	"time"
)

type DistributionTier string

const (
	DistributionTierCore         DistributionTier = "core"
	DistributionTierExperimental DistributionTier = "experimental"
)

type UpstreamStability string

const (
	UpstreamStabilityGA         UpstreamStability = "ga"
	UpstreamStabilityPreview    UpstreamStability = "preview"
	UpstreamStabilityBeta       UpstreamStability = "beta"
	UpstreamStabilityDeprecated UpstreamStability = "deprecated"
	UpstreamStabilityRetired    UpstreamStability = "retired"
)

type SupportMode string

const (
	SupportModeNative            SupportMode = "native"
	SupportModeFaithfulEmulation SupportMode = "faithful_emulation"
	SupportModeUnsupported       SupportMode = "unsupported"
)

type CertificationStatus string

const (
	CertificationStatusCertified   CertificationStatus = "certified"
	CertificationStatusQuarantined CertificationStatus = "quarantined"
	CertificationStatusRetired     CertificationStatus = "retired"
)

type EvidenceType string

const (
	EvidenceTypeDocumentation EvidenceType = "documentation"
	EvidenceTypeSchema        EvidenceType = "schema"
	EvidenceTypeFixture       EvidenceType = "fixture"
	EvidenceTypeLiveProbe     EvidenceType = "live_probe"
	EvidenceTypeSecurity      EvidenceType = "security"
)

type ProviderManifest struct {
	ProviderID       string           `json:"provider_id"`
	DistributionTier DistributionTier `json:"distribution_tier"`
	AdapterRevision  string           `json:"adapter_revision"`
	Surfaces         []SurfaceProfile `json:"surfaces"`
}

type SurfaceProfile struct {
	Name             string             `json:"name"`
	UpstreamRevision string             `json:"upstream_revision"`
	Stability        UpstreamStability  `json:"stability"`
	Operations       []OperationProfile `json:"operations"`
}

type OperationKey string

type OperationProfile struct {
	Key           OperationKey     `json:"key"`
	Deployment    string           `json:"deployment,omitempty"`
	Region        string           `json:"region,omitempty"`
	Models        ModelSelector    `json:"models"`
	Features      []FeatureSupport `json:"features"`
	Limits        []OperationLimit `json:"limits,omitempty"`
	Certification Certification    `json:"certification"`
	Extensions    json.RawMessage  `json:"extensions,omitempty"`
}

type ModelSelector struct {
	ExactModels    []string `json:"exact_models,omitempty"`
	Family         string   `json:"family,omitempty"`
	DigestRequired bool     `json:"digest_required,omitempty"`
}

type FeatureSupport struct {
	Feature     string          `json:"feature"`
	Mode        SupportMode     `json:"mode"`
	Constraints json.RawMessage `json:"constraints,omitempty"`
	Conditions  []string        `json:"conditions,omitempty"`
	Reason      string          `json:"reason,omitempty"`
}

type OperationLimit struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Unit  string `json:"unit"`
}

type Certification struct {
	Status           CertificationStatus `json:"status"`
	CertifiedAt      *time.Time          `json:"certified_at,omitempty"`
	ExpiresAt        *time.Time          `json:"expires_at,omitempty"`
	UpstreamRevision string              `json:"upstream_revision,omitempty"`
	FixtureSHA256    string              `json:"fixture_sha256,omitempty"`
	Evidence         []EvidenceRef       `json:"evidence,omitempty"`
}

type EvidenceRef struct {
	Type       EvidenceType `json:"type"`
	Locator    string       `json:"locator"`
	SHA256     string       `json:"sha256,omitempty"`
	ObservedAt time.Time    `json:"observed_at"`
}

package v1

import (
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
	"time"
)

func (m ProviderManifest) Validate() error {
	return m.ValidateAt(time.Now().UTC())
}

func (m ProviderManifest) ValidateAt(now time.Time) error {
	v := &validator{}
	requireName(v, "manifest.provider_id", m.ProviderID)
	if m.DistributionTier != DistributionTierCore && m.DistributionTier != DistributionTierExperimental {
		v.add("manifest.distribution_tier", "invalid_enum", "must be core or experimental")
	}
	if strings.TrimSpace(m.AdapterRevision) == "" {
		v.add("manifest.adapter_revision", "required", "must not be empty")
	}
	if len(m.Surfaces) == 0 {
		v.add("manifest.surfaces", "required", "must contain at least one API surface")
	}
	distinct := v.distinct("API surface and revision must be unique")
	for path, surface := range each(v, "manifest.surfaces", m.Surfaces) {
		surface.validate(v, path, m.DistributionTier, now)
		distinct(path, surface.Name+"\x00"+surface.UpstreamRevision)
	}
	return v.err()
}

func (s SurfaceProfile) validate(v *validator, path string, tier DistributionTier, now time.Time) {
	requireName(v, path+".name", s.Name)
	if strings.TrimSpace(s.UpstreamRevision) == "" {
		v.add(path+".upstream_revision", "required", "must not be empty")
	}
	if !validUpstreamStability(s.Stability) {
		v.add(path+".stability", "invalid_enum", "unknown upstream stability")
	}
	if len(s.Operations) == 0 {
		v.add(path+".operations", "required", "must contain at least one operation")
	}
	distinct := v.distinct("operation/deployment/region profile must be unique")
	for operationPath, operation := range each(v, path+".operations", s.Operations) {
		operation.validate(v, operationPath, tier, s.Stability, s.UpstreamRevision, now)
		distinct(operationPath, string(operation.Key)+"\x00"+operation.Deployment+"\x00"+operation.Region)
	}
}

func (o OperationProfile) validate(v *validator, path string, tier DistributionTier, stability UpstreamStability, upstreamRevision string, now time.Time) {
	if strings.TrimSpace(string(o.Key)) == "" {
		v.add(path+".key", "required", "must not be empty")
	}
	o.Models.validate(v, path+".models")
	if len(o.Features) == 0 {
		v.add(path+".features", "required", "must contain at least one feature")
	}
	feature := v.distinct("feature must be unique")
	for featurePath, support := range each(v, path+".features", o.Features) {
		support.validate(v, featurePath)
		feature(featurePath+".feature", support.Feature)
	}
	limitName := v.distinct("limit name must be unique")
	for limitPath, limit := range each(v, path+".limits", o.Limits) {
		requireName(v, limitPath+".name", limit.Name)
		if strings.TrimSpace(limit.Value) == "" || strings.TrimSpace(limit.Unit) == "" {
			v.add(limitPath, "required", "limit value and unit are required")
		}
		limitName(limitPath+".name", limit.Name)
	}
	if len(o.Extensions) > 0 {
		validateJSONObject(v, path+".extensions", o.Extensions)
	}
	o.Certification.validate(v, path+".certification", tier, stability, upstreamRevision, now)
}

func (m ModelSelector) validate(v *validator, path string) {
	if (len(m.ExactModels) == 0) == (strings.TrimSpace(m.Family) == "") {
		v.add(path, "one_of", "exactly one of exact_models or family is required")
	}
	validateUniqueStrings(v, path+".exact_models", m.ExactModels)
	if m.Family != "" && !namePattern.MatchString(m.Family) {
		v.add(path+".family", "invalid_identifier", "family has an invalid format")
	}
}

func (f FeatureSupport) validate(v *validator, path string) {
	if strings.TrimSpace(f.Feature) == "" {
		v.add(path+".feature", "required", "must not be empty")
	}
	if f.Mode != SupportModeNative && f.Mode != SupportModeFaithfulEmulation && f.Mode != SupportModeUnsupported {
		v.add(path+".mode", "invalid_enum", "unknown support mode")
	}
	if len(f.Constraints) > 0 {
		validateJSONObject(v, path+".constraints", f.Constraints)
	}
	validateUniqueStrings(v, path+".conditions", f.Conditions)
	if f.Mode == SupportModeFaithfulEmulation && len(f.Conditions) == 0 {
		v.add(path+".conditions", "required", "faithful emulation must declare its conditions")
	}
	if f.Mode == SupportModeUnsupported && strings.TrimSpace(f.Reason) == "" {
		v.add(path+".reason", "required", "unsupported feature must explain why")
	}
}

func (c Certification) validate(v *validator, path string, tier DistributionTier, stability UpstreamStability, upstreamRevision string, now time.Time) {
	if c.Status != CertificationStatusCertified && c.Status != CertificationStatusQuarantined && c.Status != CertificationStatusRetired {
		v.add(path+".status", "invalid_enum", "unknown certification status")
	}
	if c.CertifiedAt != nil && c.ExpiresAt != nil && !c.ExpiresAt.After(*c.CertifiedAt) {
		v.add(path+".expires_at", "invalid_range", "must follow certified_at")
	}
	if c.CertifiedAt != nil && c.CertifiedAt.After(now) {
		v.add(path+".certified_at", "future", "cannot be in the future")
	}
	if c.FixtureSHA256 != "" {
		validateSHA256(v, path+".fixture_sha256", c.FixtureSHA256, false)
	}
	distinct := v.distinct("evidence reference must be unique")
	for evidencePath, evidence := range each(v, path+".evidence", c.Evidence) {
		evidence.validate(v, evidencePath, now)
		distinct(evidencePath, string(evidence.Type)+"\x00"+evidence.Locator)
	}
	if c.Status != CertificationStatusCertified {
		return
	}
	if tier != DistributionTierCore {
		v.add(path+".status", "tier_conflict", "experimental distributions cannot be certified")
	}
	if stability != UpstreamStabilityGA {
		v.add(path+".status", "stability_conflict", "only GA upstream surfaces can be certified")
	}
	if c.CertifiedAt == nil || c.ExpiresAt == nil {
		v.add(path, "required", "certified_at and expires_at are required")
	} else if !c.ExpiresAt.After(now) {
		v.add(path+".expires_at", "expired", "certification is stale")
	}
	if c.UpstreamRevision == "" || c.UpstreamRevision != upstreamRevision {
		v.add(path+".upstream_revision", "revision_mismatch", "must match the API surface revision")
	}
	validateSHA256(v, path+".fixture_sha256", c.FixtureSHA256, true)
	for _, required := range []EvidenceType{EvidenceTypeDocumentation, EvidenceTypeFixture, EvidenceTypeLiveProbe, EvidenceTypeSecurity} {
		if !slices.ContainsFunc(c.Evidence, func(evidence EvidenceRef) bool { return evidence.Type == required }) {
			v.add(path+".evidence", "missing_evidence", "certification requires "+string(required)+" evidence")
		}
	}
}

func (e EvidenceRef) validate(v *validator, path string, now time.Time) {
	if e.Type != EvidenceTypeDocumentation && e.Type != EvidenceTypeSchema &&
		e.Type != EvidenceTypeFixture && e.Type != EvidenceTypeLiveProbe && e.Type != EvidenceTypeSecurity {
		v.add(path+".type", "invalid_enum", "unknown evidence type")
	}
	if strings.TrimSpace(e.Locator) == "" {
		v.add(path+".locator", "required", "must not be empty")
	} else if e.Type == EvidenceTypeDocumentation {
		parsed, err := url.Parse(e.Locator)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			v.add(path+".locator", "invalid_url", "documentation evidence must use an absolute HTTPS URL")
		}
	}
	if e.ObservedAt.IsZero() || e.ObservedAt.After(now) {
		v.add(path+".observed_at", "invalid_time", "must be a non-future timestamp")
	}
	requireHash := e.Type == EvidenceTypeSchema || e.Type == EvidenceTypeFixture
	validateSHA256(v, path+".sha256", e.SHA256, requireHash)
}

func validateSHA256(v *validator, path, value string, required bool) {
	if value == "" && !required {
		return
	}
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != 32 || value != strings.ToLower(value) {
		v.add(path, "invalid_sha256", "must be 64 lowercase hexadecimal characters")
	}
}

func validUpstreamStability(stability UpstreamStability) bool {
	switch stability {
	case UpstreamStabilityGA, UpstreamStabilityPreview, UpstreamStabilityBeta,
		UpstreamStabilityDeprecated, UpstreamStabilityRetired:
		return true
	default:
		return false
	}
}

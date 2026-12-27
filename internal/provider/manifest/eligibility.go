package manifest

import (
	"slices"
	"time"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

// Policy lists what may be used without a current certification. Its zero value
// admits certified operations of stable upstream surfaces only.
type Policy struct {
	AllowQuarantined       bool
	AllowPreview           bool
	AllowExperimental      bool
	AllowDeprecated        bool
	AllowFaithfulEmulation bool
}

// Query names an operation, the model that is to perform it, and what the
// request needs from it.
type Query struct {
	At          time.Time
	ProviderID  string
	Operation   protocolv1.OperationKey
	Model       string // canonical ID
	ModelDigest string
	Deployment  string
	Region      string
	Features    []string
	Policy      Policy
}

// Evaluation is the verdict on one surface that declares the operation.
type Evaluation struct {
	Surface string
	// Reasons speak against the surface. The operation may use it if there are none.
	Reasons []Ineligibility
}

// Ineligibility is one reason against a surface.
type Ineligibility struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Evaluate judges every surface on which the provider declares the operation. An
// undeclared operation has none. Certifications are judged as of query.At, so one
// that expires stops counting while the process runs.
func (c *Catalog) Evaluate(query Query) []Evaluation {
	if c == nil {
		return nil
	}
	profiles := c.profiles[profileKey{query.ProviderID, query.Operation}]
	evaluations := make([]Evaluation, len(profiles))
	for index := range profiles {
		evaluations[index] = Evaluation{
			Surface: profiles[index].surface,
			Reasons: profiles[index].reasonsAgainst(query, c.maxEvidenceAge),
		}
	}
	return evaluations
}

func (p *profile) reasonsAgainst(query Query, maxEvidenceAge time.Duration) []Ineligibility {
	var reasons []Ineligibility
	object := func(code, message string) {
		reasons = append(reasons, Ineligibility{Code: code, Message: message})
	}

	p.checkCertification(query, maxEvidenceAge, object)
	if p.tier == protocolv1.DistributionTierExperimental && !query.Policy.AllowExperimental {
		object("experimental_provider", "provider distribution is experimental")
	}
	switch p.stability {
	case protocolv1.UpstreamStabilityGA:
	case protocolv1.UpstreamStabilityDeprecated:
		if !query.Policy.AllowDeprecated {
			object("deprecated_upstream", "upstream surface is deprecated")
		}
	case protocolv1.UpstreamStabilityRetired:
		object("retired_upstream", "upstream surface is retired")
	default:
		if !query.Policy.AllowPreview {
			object("preview_upstream", "upstream surface is not GA")
		}
	}

	switch declared := p.operation.Deployment; {
	case declared == "" || declared == query.Deployment:
	case query.Deployment == "":
		object("deployment_required", "operation is scoped to deployment "+declared)
	default:
		object("deployment_mismatch", "operation deployment does not match")
	}
	switch declared := p.operation.Region; {
	case declared == "" || declared == query.Region:
	case query.Region == "":
		object("region_required", "operation is scoped to region "+declared)
	default:
		object("region_mismatch", "operation region does not match")
	}

	// A profile without exact models describes a whole group. The loader never
	// lets such a profile count as certified.
	models := p.operation.Models
	if len(models.ExactModels) > 0 && !slices.Contains(models.ExactModels, query.Model) {
		object("model_mismatch", "model is not listed by the operation manifest")
	}
	if models.DigestRequired && query.ModelDigest == "" {
		object("model_digest_required", "operation requires an immutable model digest")
	}

	for _, feature := range query.Features {
		p.checkFeature(feature, query.Policy, object)
	}
	return reasons
}

func (p *profile) checkCertification(query Query, maxEvidenceAge time.Duration, object func(code, message string)) {
	certification := p.operation.Certification
	switch certification.Status {
	case protocolv1.CertificationStatusCertified:
		if certification.CertifiedAt == nil || certification.CertifiedAt.After(query.At) {
			object("certification_not_active", "certification is not active at evaluation time")
		}
		if certification.ExpiresAt == nil || !certification.ExpiresAt.After(query.At) {
			object("certification_expired", "certification expired before evaluation")
		}
		stale := func(evidence protocolv1.EvidenceRef) bool {
			return evidence.ObservedAt.Before(query.At.Add(-maxEvidenceAge))
		}
		if slices.ContainsFunc(certification.Evidence, stale) {
			object("stale_evidence", "certification evidence is stale at evaluation time")
		}
	case protocolv1.CertificationStatusQuarantined:
		if !query.Policy.AllowQuarantined {
			object("not_certified", "operation certification is quarantined")
		}
	case protocolv1.CertificationStatusRetired:
		object("retired_certification", "operation certification is retired")
	default:
		object("invalid_certification", "operation certification status is invalid")
	}
}

func (p *profile) checkFeature(name string, policy Policy, object func(code, message string)) {
	index := slices.IndexFunc(p.operation.Features, func(declared protocolv1.FeatureSupport) bool {
		return declared.Feature == name
	})
	if index < 0 {
		object("feature_missing", "feature "+name+" is not declared")
		return
	}
	feature := p.operation.Features[index]
	switch {
	case feature.Mode == protocolv1.SupportModeUnsupported:
		object("feature_unsupported", "feature "+name+" is unsupported")
	case feature.Mode == protocolv1.SupportModeFaithfulEmulation:
		// An emulation always declares conditions. Who allows emulation accepts them.
		if !policy.AllowFaithfulEmulation {
			object("feature_emulated", "feature "+name+" is only faithfully emulated")
		}
	case len(feature.Conditions) > 0:
		// The gateway cannot tell whether a request meets a condition in prose.
		object("feature_condition_unsatisfied", "feature "+name+" is only supported under conditions")
	}
}

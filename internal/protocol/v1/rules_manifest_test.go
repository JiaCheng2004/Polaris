package v1

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// Manifests are no part of the HTTP contract, so these rules stand alone.
func TestManifestRules(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	encoded, err := json.Marshal(validManifest(now))
	if err != nil {
		t.Fatal(err)
	}
	document := string(encoded)
	const operation = "surfaces.0.operations.0."
	const quarantined = `{"status": "quarantined"}`
	hash := strings.Repeat("a", 64)

	for _, rule := range []rule{
		{"+", `{}`, ""},
		{"provider_id", `""`, "invalid_identifier"},
		{"distribution_tier", `"other"`, "invalid_enum, " + operation + "certification.status tier_conflict"},
		{"distribution_tier", `"experimental"`, operation + "certification.status tier_conflict"},
		{"adapter_revision", `" "`, "required"},
		{"surfaces", `[]`, "required"},
		{"surfaces.0.name", `"a b"`, "invalid_identifier"},
		{"surfaces.0.upstream_revision", `" "`, "required, " + operation + "certification.upstream_revision revision_mismatch"},
		{"surfaces.0.stability", `"other"`, "invalid_enum, " + operation + "certification.status stability_conflict"},
		{"surfaces.0.operations", `[]`, "required"},
		{operation + "key", `" "`, "required"},
		{operation + "models", `{}`, "one_of"},
		{operation + "models", `{"family": "m", "exact_models": ["m"]}`, "one_of"},
		{operation + "models", `{"family": "m"}`, ""},
		{operation + "models", `{"family": "a b"}`, operation + "models.family invalid_identifier"},
		{operation + "models", `{"exact_models": ["m", "m"]}`, operation + "models.exact_models.1 duplicate"},
		{operation + "features", `[]`, "required"},
		{operation + "features.1.feature", `"text"`, "duplicate"},
		{operation + "features.0.feature", `" "`, "required"},
		{operation + "features.0.mode", `"other"`, "invalid_enum"},
		{operation + "features.0.mode", `"unsupported"`, operation + "features.0.reason required"},
		{operation + "features.0+", `{"mode": "unsupported", "reason": "x"}`, ""},
		{operation + "features.0.constraints", `{}`, ""},
		{operation + "features.0.constraints", `[]`, "invalid_json_object"},
		{operation + "features.1.conditions", `[]`, "required"},
		{operation + "features.1.conditions", `["x", "x"]`, operation + "features.1.conditions.1 duplicate"},
		{operation + "limits.0.name", `"a b"`, "invalid_identifier"},
		{operation + "limits.0.value", `" "`, operation + "limits.0 required"},
		{operation + "limits.0.unit", `" "`, operation + "limits.0 required"},
		{operation + "limits", `[{"name": "a", "value": "1", "unit": "x"}, {"name": "a", "value": "1", "unit": "x"}]`, operation + "limits.1.name duplicate"},
		{operation + "extensions", `{}`, ""},
		{operation + "extensions", `[]`, "invalid_json_object"},

		{operation + "certification", quarantined, ""},
		{operation + "certification", `{"status": "retired"}`, ""},
		{operation + "certification", `{"status": "other"}`, operation + "certification.status invalid_enum"},
		{operation + "certification.certified_at", ``, operation + "certification required"},
		{operation + "certification.expires_at", ``, operation + "certification required"},
		{operation + "certification.certified_at", `"2026-07-11T12:00:01Z"`, "future"},
		{operation + "certification.certified_at", `"2027-07-11T12:00:01Z"`, operation + "certification.expires_at invalid_range, future"},
		{operation + "certification.expires_at", `"2026-07-11T12:00:00Z"`, "expired"},
		{operation + "certification.upstream_revision", ``, "revision_mismatch"},
		{operation + "certification.fixture_sha256", ``, "invalid_sha256"},
		{operation + "certification", `{"status": "quarantined", "fixture_sha256": "x"}`, operation + "certification.fixture_sha256 invalid_sha256"},
		{operation + "certification.evidence.0.type", `"other"`, "invalid_enum, " + operation + "certification.evidence missing_evidence"},
		{operation + "certification.evidence.0.type", `"schema"`, operation + "certification.evidence.0.sha256 invalid_sha256, " + operation + "certification.evidence missing_evidence"},
		{operation + "certification.evidence.1.type", `"schema"`, operation + "certification.evidence missing_evidence"},
		{operation + "certification.evidence.2.type", `"live_probe"`, operation + "certification.evidence missing_evidence"},
		{operation + "certification.evidence.3.type", `"security"`, operation + "certification.evidence missing_evidence"},
		{operation + "certification.evidence.0.locator", `" "`, "required"},
		{operation + "certification.evidence.0.locator", `"http://example.com"`, "invalid_url"},
		{operation + "certification.evidence.0.locator", `"https://"`, "invalid_url"},
		{operation + "certification.evidence.0.locator", `":"`, "invalid_url"},
		{operation + "certification.evidence.0.observed_at", `"0001-01-01T00:00:00Z"`, "invalid_time"},
		{operation + "certification.evidence.0.observed_at", `"2026-07-11T12:00:01Z"`, "invalid_time"},
		{operation + "certification.evidence.1.sha256", ``, "invalid_sha256"},
		{operation + "certification.evidence.1.sha256", `"` + strings.ToUpper(hash) + `"`, "invalid_sha256"},
		{operation + "certification.evidence.1.sha256", `"` + hash[1:] + `"`, "invalid_sha256"},
		{operation + "certification.evidence.3.locator", `"probe-124"`, ""},
	} {
		var manifest ProviderManifest
		if err := json.Unmarshal(changed(t, document, rule), &manifest); err != nil {
			t.Errorf("%s = %s: %v", rule.at, rule.value, err)
			continue
		}
		if problems := rule.found("manifest", manifest.ValidateAt(now)); problems != rule.problems {
			t.Errorf("%s = %s\nproblems: %s\nwant:     %s", rule.at, rule.value, problems, rule.problems)
		}
	}

	// Two of a kind.
	for place, want := range map[string]string{
		"surfaces":            "manifest.surfaces[1]",
		"surfaces.operations": "manifest.surfaces[0].operations[1]",
		"evidence":            "manifest.surfaces[0].operations[0].certification.evidence[4]",
	} {
		manifest := validManifest(now)
		switch place {
		case "surfaces":
			manifest.Surfaces = append(manifest.Surfaces, manifest.Surfaces[0])
		case "surfaces.operations":
			manifest.Surfaces[0].Operations = append(manifest.Surfaces[0].Operations, manifest.Surfaces[0].Operations[0])
		default:
			certification := &manifest.Surfaces[0].Operations[0].Certification
			certification.Evidence = append(certification.Evidence, certification.Evidence[0])
		}
		var invalid *ValidationError
		if err := manifest.ValidateAt(now); !errors.As(err, &invalid) || len(invalid.Issues) != 1 || invalid.Issues[0].Path != want || invalid.Issues[0].Code != "duplicate" {
			t.Errorf("%s: error = %v, want a duplicate at %s", place, err, want)
		}
	}
}

func validManifest(now time.Time) ProviderManifest {
	certifiedAt := now.Add(-time.Hour)
	expiresAt := now.Add(24 * time.Hour)
	hash := strings.Repeat("a", 64)
	return ProviderManifest{
		ProviderID: "openai", DistributionTier: DistributionTierCore, AdapterRevision: "adapter-1",
		Surfaces: []SurfaceProfile{{
			Name: "responses", UpstreamRevision: "2026-07-01", Stability: UpstreamStabilityGA,
			Operations: []OperationProfile{{
				Key:    "interactions.text.stream",
				Models: ModelSelector{ExactModels: []string{"openai/gpt-test"}},
				Features: []FeatureSupport{
					{Feature: "text", Mode: SupportModeNative},
					{Feature: "json_schema", Mode: SupportModeFaithfulEmulation, Conditions: []string{"strict schema accepted"}},
				},
				Limits: []OperationLimit{{Name: "max_output_tokens", Value: "128000", Unit: "token"}},
				Certification: Certification{
					Status: CertificationStatusCertified, CertifiedAt: &certifiedAt, ExpiresAt: &expiresAt,
					UpstreamRevision: "2026-07-01", FixtureSHA256: hash,
					Evidence: []EvidenceRef{
						{Type: EvidenceTypeDocumentation, Locator: "https://example.com/docs", ObservedAt: certifiedAt},
						{Type: EvidenceTypeFixture, Locator: "testdata/response.json", SHA256: hash, ObservedAt: certifiedAt},
						{Type: EvidenceTypeSecurity, Locator: "security-suite", ObservedAt: certifiedAt},
						{Type: EvidenceTypeLiveProbe, Locator: "probe-123", ObservedAt: certifiedAt},
					},
				},
			}},
		}},
	}
}

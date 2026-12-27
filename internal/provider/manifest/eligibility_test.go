package manifest

import (
	"slices"
	"testing"
	"testing/fstest"
	"time"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

func TestEvaluate(t *testing.T) {
	quarantined := func(manifest *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile) {
		operation.Certification = protocolv1.Certification{Status: protocolv1.CertificationStatusQuarantined}
	}
	stability := func(value protocolv1.UpstreamStability) func(*protocolv1.ProviderManifest, *protocolv1.OperationProfile) {
		return func(manifest *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile) {
			quarantined(manifest, operation)
			manifest.Surfaces[0].Stability = value
		}
	}
	scoped := func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile) {
		operation.Deployment, operation.Region = "eu-prod", "eu-west-1"
	}

	tests := map[string]struct {
		manifest func(*protocolv1.ProviderManifest, *protocolv1.OperationProfile)
		query    func(*Query)
		want     []string // reason codes; none means that the surface may be used
	}{
		"certified": {},
		"certification not yet valid": {
			query: func(q *Query) { q.At = testNow.Add(-2 * time.Hour) },
			want:  []string{"certification_not_active"},
		},
		"certification expired while running": {
			query: func(q *Query) { q.At = testNow.Add(25 * time.Hour) },
			want:  []string{"certification_expired"},
		},
		"evidence aged while running": {
			query: func(q *Query) { q.At = testNow.Add(91 * 24 * time.Hour) },
			want:  []string{"certification_expired", "stale_evidence"},
		},
		"other model": {
			query: func(q *Query) { q.Model = "verified/model-2" },
			want:  []string{"model_mismatch"},
		},
		"quarantined": {
			manifest: quarantined,
			want:     []string{"not_certified"},
		},
		"quarantined and admitted": {
			manifest: quarantined,
			query:    func(q *Query) { q.Policy.AllowQuarantined = true },
		},
		"quarantined family covers any model": {
			manifest: func(manifest *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile) {
				quarantined(manifest, operation)
				operation.Models = protocolv1.ModelSelector{Family: "verified-models"}
			},
			query: func(q *Query) { q.Policy.AllowQuarantined, q.Model = true, "verified/anything" },
		},
		"retired certification": {
			manifest: func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile) {
				operation.Certification = protocolv1.Certification{Status: protocolv1.CertificationStatusRetired}
			},
			query: func(q *Query) { q.Policy = allowEverything },
			want:  []string{"retired_certification"},
		},
		"preview upstream": {
			manifest: stability(protocolv1.UpstreamStabilityPreview),
			query:    func(q *Query) { q.Policy.AllowQuarantined = true },
			want:     []string{"preview_upstream"},
		},
		"beta upstream admitted": {
			manifest: stability(protocolv1.UpstreamStabilityBeta),
			query:    func(q *Query) { q.Policy = allowEverything },
		},
		"deprecated upstream": {
			manifest: stability(protocolv1.UpstreamStabilityDeprecated),
			query:    func(q *Query) { q.Policy.AllowQuarantined = true },
			want:     []string{"deprecated_upstream"},
		},
		"retired upstream": {
			manifest: stability(protocolv1.UpstreamStabilityRetired),
			query:    func(q *Query) { q.Policy = allowEverything },
			want:     []string{"retired_upstream"},
		},
		"experimental provider": {
			manifest: func(manifest *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile) {
				quarantined(manifest, operation)
				manifest.DistributionTier = protocolv1.DistributionTierExperimental
			},
			query: func(q *Query) { q.Policy.AllowQuarantined = true },
			want:  []string{"experimental_provider"},
		},
		"scope unknown": {
			manifest: scoped,
			want:     []string{"deployment_required", "region_required"},
		},
		"other scope": {
			manifest: scoped,
			query:    func(q *Query) { q.Deployment, q.Region = "us-prod", "us-east-1" },
			want:     []string{"deployment_mismatch", "region_mismatch"},
		},
		"same scope": {
			manifest: scoped,
			query:    func(q *Query) { q.Deployment, q.Region = "eu-prod", "eu-west-1" },
		},
		"digest required": {
			manifest: func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile) {
				operation.Models.DigestRequired = true
			},
			want: []string{"model_digest_required"},
		},
		"undeclared feature": {
			query: func(q *Query) { q.Features = []string{"text", "audio"} },
			want:  []string{"feature_missing"},
		},
		"unsupported feature": {
			query: func(q *Query) { q.Features, q.Policy = []string{"video"}, allowEverything },
			want:  []string{"feature_unsupported"},
		},
		"emulated feature": {
			query: func(q *Query) { q.Features = []string{"json_schema"} },
			want:  []string{"feature_emulated"},
		},
		"emulated feature admitted": {
			query: func(q *Query) { q.Features, q.Policy.AllowFaithfulEmulation = []string{"json_schema"}, true },
		},
		"conditional feature": {
			query: func(q *Query) { q.Features, q.Policy = []string{"tools"}, allowEverything },
			want:  []string{"feature_condition_unsatisfied"},
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			document, files := certifiedDocument("verified")
			if test.manifest != nil {
				test.manifest(&document.Manifest, &document.Manifest.Surfaces[0].Operations[0])
			}
			catalog, diagnostics := load(t, document, files)
			if len(diagnostics) != 0 {
				t.Fatalf("diagnostics = %v, want none", diagnostics)
			}
			query := Query{
				At: testNow, ProviderID: "verified", Operation: OperationInteractionUnary,
				Model: "verified/model-1", Features: []string{"text"},
			}
			if test.query != nil {
				test.query(&query)
			}
			evaluations := catalog.Evaluate(query)
			if len(evaluations) != 1 || evaluations[0].Surface != "responses" {
				t.Fatalf("Evaluate() = %+v, want a verdict on the responses surface", evaluations)
			}
			var codes []string
			for _, reason := range evaluations[0].Reasons {
				codes = append(codes, reason.Code)
			}
			if !slices.Equal(codes, test.want) {
				t.Fatalf("reasons = %v, want %v", codes, test.want)
			}
		})
	}
}

func TestEvaluateFindsNothingUndeclared(t *testing.T) {
	document, files := certifiedDocument("verified")
	catalog, _ := load(t, document, files)
	for name, query := range map[string]Query{
		"operation": {At: testNow, ProviderID: "verified", Operation: OperationVideoCreate, Model: "verified/model-1"},
		"provider":  {At: testNow, ProviderID: "other", Operation: OperationInteractionUnary, Model: "other/model-1"},
	} {
		if evaluations := catalog.Evaluate(query); len(evaluations) != 0 {
			t.Errorf("undeclared %s: Evaluate() = %+v, want none", name, evaluations)
		}
	}
	if evaluations := (*Catalog)(nil).Evaluate(Query{Operation: OperationInteractionUnary}); evaluations != nil {
		t.Errorf("no catalog: Evaluate() = %+v, want none", evaluations)
	}
}

func TestEvaluateJudgesEverySurface(t *testing.T) {
	document, files := certifiedDocument("verified")
	second := document.Manifest.Surfaces[0]
	second.Name, second.UpstreamRevision = "chat", "2024-01-01"
	second.Operations = slices.Clone(second.Operations)
	second.Operations[0].Certification = protocolv1.Certification{Status: protocolv1.CertificationStatusQuarantined}
	document.Manifest.Surfaces = append(document.Manifest.Surfaces, second)
	files["provider.manifest.json"] = &fstest.MapFile{Data: encode(document)}

	catalog, _ := load(t, document, files)
	evaluations := catalog.Evaluate(Query{
		At: testNow, ProviderID: "verified", Operation: OperationInteractionUnary, Model: "verified/model-1",
	})
	if len(evaluations) != 2 || len(evaluations[0].Reasons) != 0 || len(evaluations[1].Reasons) != 1 {
		t.Fatalf("Evaluate() = %+v, want the first surface admitted and the second refused", evaluations)
	}
}

var allowEverything = Policy{
	AllowQuarantined: true, AllowPreview: true, AllowExperimental: true, AllowDeprecated: true, AllowFaithfulEmulation: true,
}

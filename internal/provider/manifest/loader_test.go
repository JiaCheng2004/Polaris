package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

var testNow = time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)

func TestLoadFSBelievesProvenCertification(t *testing.T) {
	document, files := certifiedDocument("verified")
	catalog, diagnostics := load(t, document, files)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", diagnostics)
	}
	if status := onlyProfile(t, catalog).operation.Certification.Status; status != protocolv1.CertificationStatusCertified {
		t.Fatalf("certification = %q, want certified", status)
	}
}

func TestLoadFSQuarantinesUnprovenCertification(t *testing.T) {
	tests := map[string]struct {
		edit func(*protocolv1.ProviderManifest, *protocolv1.OperationProfile, fstest.MapFS)
		code string
	}{
		"adapter revision mismatch": {
			func(manifest *protocolv1.ProviderManifest, _ *protocolv1.OperationProfile, _ fstest.MapFS) {
				manifest.AdapterRevision = "different-adapter"
			},
			"adapter_revision_mismatch",
		},
		"unknown adapter": {
			func(manifest *protocolv1.ProviderManifest, _ *protocolv1.OperationProfile, _ fstest.MapFS) {
				manifest.ProviderID = "unknown"
			},
			"adapter_revision_unverified",
		},
		"whole model family": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Models = protocolv1.ModelSelector{Family: "verified-models"}
			},
			"models_not_exact",
		},
		"missing evidence": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.Evidence = operation.Certification.Evidence[:3]
			},
			"missing_evidence",
		},
		"stale evidence": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.Evidence[0].ObservedAt = testNow.Add(-91 * 24 * time.Hour)
			},
			"stale_evidence",
		},
		"expired certification": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				certifiedAt, expiresAt := testNow.Add(-48*time.Hour), testNow.Add(-time.Hour)
				operation.Certification.CertifiedAt, operation.Certification.ExpiresAt = &certifiedAt, &expiresAt
			},
			"certification_expired",
		},
		"no certification window": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.ExpiresAt = nil
			},
			"certification_window_missing",
		},
		"other upstream revision": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.UpstreamRevision = "2025-01-01"
			},
			"revision_mismatch",
		},
		"changed evidence": {
			func(_ *protocolv1.ProviderManifest, _ *protocolv1.OperationProfile, files fstest.MapFS) {
				files["evidence/fixture.json"] = &fstest.MapFile{Data: []byte(`{"changed":true}`)}
			},
			"evidence_checksum_mismatch",
		},
		"absent evidence file": {
			func(_ *protocolv1.ProviderManifest, _ *protocolv1.OperationProfile, files fstest.MapFS) {
				delete(files, "evidence/live.json")
			},
			"evidence_unavailable",
		},
		"evidence without checksum": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.Evidence[2].SHA256 = ""
			},
			"evidence_checksum_missing",
		},
		"evidence above the directory": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.Evidence[2].Locator = "../live.json"
			},
			"invalid_evidence_path",
		},
		"evidence at an absolute path": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.Evidence[2].Locator = "/evidence/live.json"
			},
			"invalid_evidence_path",
		},
		"reused evidence": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				evidence := operation.Certification.Evidence
				evidence[3].Locator, evidence[3].SHA256 = evidence[2].Locator, evidence[2].SHA256
			},
			"evidence_not_independent",
		},
		"other fixture": {
			func(_ *protocolv1.ProviderManifest, operation *protocolv1.OperationProfile, _ fstest.MapFS) {
				operation.Certification.FixtureSHA256 = operation.Certification.Evidence[2].SHA256
			},
			"fixture_checksum_mismatch",
		},
		"preview upstream": {
			func(manifest *protocolv1.ProviderManifest, _ *protocolv1.OperationProfile, _ fstest.MapFS) {
				manifest.Surfaces[0].Stability = protocolv1.UpstreamStabilityPreview
			},
			"upstream_not_ga",
		},
		"experimental provider": {
			func(manifest *protocolv1.ProviderManifest, _ *protocolv1.OperationProfile, _ fstest.MapFS) {
				manifest.DistributionTier = protocolv1.DistributionTierExperimental
			},
			"experimental_tier",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			document, files := certifiedDocument("verified")
			test.edit(&document.Manifest, &document.Manifest.Surfaces[0].Operations[0], files)
			catalog, diagnostics := load(t, document, files)
			if status := onlyProfile(t, catalog).operation.Certification.Status; status != protocolv1.CertificationStatusQuarantined {
				t.Fatalf("certification = %q, want quarantined", status)
			}
			if !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool { return d.Code == test.code }) {
				t.Fatalf("diagnostics = %v, want code %s", diagnostics, test.code)
			}
		})
	}
}

func TestLoadFSRejectsUnusableFiles(t *testing.T) {
	valid, _ := certifiedDocument("valid")
	twice, _ := certifiedDocument("twice")
	operations := &twice.Manifest.Surfaces[0].Operations
	*operations = append(*operations, (*operations)[0])
	newer := valid
	newer.FormatVersion++

	tests := map[string]struct {
		files fstest.MapFS
		want  error
	}{
		"unknown field": {
			fstest.MapFS{"bad.manifest.json": {Data: []byte(`{"format_version":1,"unknown":true,"manifest":{}}`)}},
			ErrMalformed,
		},
		"content after the document": {
			fstest.MapFS{"bad.manifest.json": {Data: append(encode(valid), []byte(` {}`)...)}},
			ErrMalformed,
		},
		"unknown format version": {
			fstest.MapFS{"bad.manifest.json": {Data: encode(newer)}},
			ErrMalformed,
		},
		"duplicate operation": {
			fstest.MapFS{"bad.manifest.json": {Data: encode(twice)}},
			ErrMalformed,
		},
		"duplicate provider": {
			fstest.MapFS{"a.manifest.json": {Data: encode(valid)}, "b.manifest.json": {Data: encode(valid)}},
			ErrDuplicate,
		},
		"no manifests": {
			fstest.MapFS{"README.md": {Data: []byte("ignored")}},
			ErrNoManifests,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if _, _, err := LoadFS(test.files, LoadOptions{Now: testNow}); !errors.Is(err, test.want) {
				t.Fatalf("LoadFS() error = %v, want %v", err, test.want)
			}
		})
	}

	t.Run("oversized file", func(t *testing.T) {
		files := fstest.MapFS{"big.manifest.json": {Data: make([]byte, maxFileBytes+1)}}
		if _, _, err := LoadFS(files, LoadOptions{Now: testNow}); err == nil {
			t.Fatal("LoadFS() accepted a file above the limit")
		}
	})
}

// The bundled manifests describe what the adapters implement. None of it has been
// certified, and nothing but reviewed evidence may change that.
func TestBundledManifestsAreQuarantined(t *testing.T) {
	catalog, diagnostics, err := LoadDir("../../../config/provider-manifests", LoadOptions{Now: testNow})
	if err != nil {
		t.Fatalf("LoadDir() error = %v", err)
	}
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v, want none", diagnostics)
	}
	core := []string{"anthropic", "bytedance", "deepseek", "google", "openai", "xai"}
	operations := map[string]int{}
	for key, profiles := range catalog.profiles {
		operations[key.providerID] += len(profiles)
		for _, profile := range profiles {
			if status := profile.operation.Certification.Status; status != protocolv1.CertificationStatusQuarantined {
				t.Errorf("%s %s is %s", key.providerID, key.operation, status)
			}
			if profile.stability != protocolv1.UpstreamStabilityPreview {
				t.Errorf("%s %s claims upstream stability %s without evidence", key.providerID, key.operation, profile.stability)
			}
			if (profile.tier == protocolv1.DistributionTierCore) != slices.Contains(core, key.providerID) {
				t.Errorf("%s has distribution tier %s", key.providerID, profile.tier)
			}
		}
	}
	want := map[string]int{
		"anthropic": 3, "bedrock": 3, "bytedance": 12, "deepseek": 2, "fireworks": 2,
		"google": 6, "google-vertex": 4, "groq": 2, "mistral": 2, "nvidia": 3,
		"ollama": 2, "openai": 9, "openrouter": 2, "qwen": 5, "replicate": 4,
		"together": 2, "xai": 2,
	}
	if !maps.Equal(operations, want) {
		t.Errorf("operations by provider = %v, want %v", operations, want)
	}
}

// certifiedDocument returns a manifest whose certification has every proof, and
// the evidence files that prove it.
func certifiedDocument(providerID string) (Document, fstest.MapFS) {
	files := fstest.MapFS{
		"evidence/fixture.json":  {Data: []byte(`{"response":"fixture"}`)},
		"evidence/live.json":     {Data: []byte(`{"probe":"passed"}`)},
		"evidence/security.json": {Data: []byte(`{"suite":"passed"}`)},
	}
	certifiedAt, expiresAt := testNow.Add(-time.Hour), testNow.Add(24*time.Hour)
	artifact := func(kind protocolv1.EvidenceType, locator string) protocolv1.EvidenceRef {
		digest := sha256.Sum256(files[locator].Data)
		return protocolv1.EvidenceRef{Type: kind, Locator: locator, SHA256: hex.EncodeToString(digest[:]), ObservedAt: certifiedAt}
	}
	fixture := artifact(protocolv1.EvidenceTypeFixture, "evidence/fixture.json")
	return Document{FormatVersion: FormatVersion, Manifest: protocolv1.ProviderManifest{
		ProviderID: providerID, DistributionTier: protocolv1.DistributionTierCore, AdapterRevision: "adapter-sha",
		Surfaces: []protocolv1.SurfaceProfile{{
			Name: "responses", UpstreamRevision: "2026-07-01", Stability: protocolv1.UpstreamStabilityGA,
			Operations: []protocolv1.OperationProfile{{
				Key:    OperationInteractionUnary,
				Models: protocolv1.ModelSelector{ExactModels: []string{"verified/model-1"}},
				Features: []protocolv1.FeatureSupport{
					{Feature: "text", Mode: protocolv1.SupportModeNative},
					{Feature: "json_schema", Mode: protocolv1.SupportModeFaithfulEmulation, Conditions: []string{"strict schemas only"}},
					{Feature: "tools", Mode: protocolv1.SupportModeNative, Conditions: []string{"one call at a time"}},
					{Feature: "video", Mode: protocolv1.SupportModeUnsupported, Reason: "the upstream surface has no video input"},
				},
				Certification: protocolv1.Certification{
					Status: protocolv1.CertificationStatusCertified, CertifiedAt: &certifiedAt, ExpiresAt: &expiresAt,
					UpstreamRevision: "2026-07-01", FixtureSHA256: fixture.SHA256,
					Evidence: []protocolv1.EvidenceRef{
						{Type: protocolv1.EvidenceTypeDocumentation, Locator: "https://example.com/provider/docs", ObservedAt: certifiedAt},
						fixture,
						artifact(protocolv1.EvidenceTypeLiveProbe, "evidence/live.json"),
						artifact(protocolv1.EvidenceTypeSecurity, "evidence/security.json"),
					},
				},
			}},
		}},
	}}, files
}

func load(t *testing.T, document Document, files fstest.MapFS) (*Catalog, []Diagnostic) {
	t.Helper()
	files["provider.manifest.json"] = &fstest.MapFile{Data: encode(document)}
	catalog, diagnostics, err := LoadFS(files, LoadOptions{
		Now: testNow, AdapterRevisions: map[string]string{"verified": "adapter-sha"},
	})
	if err != nil {
		t.Fatalf("LoadFS() error = %v", err)
	}
	return catalog, diagnostics
}

func onlyProfile(t *testing.T, catalog *Catalog) profile {
	t.Helper()
	for _, profiles := range catalog.profiles {
		if len(catalog.profiles) == 1 && len(profiles) == 1 {
			return profiles[0]
		}
	}
	t.Fatalf("catalog = %+v, want one operation", catalog.profiles)
	return profile{}
}

func encode(document Document) []byte {
	payload, err := json.Marshal(document)
	if err != nil {
		panic(err)
	}
	return payload
}

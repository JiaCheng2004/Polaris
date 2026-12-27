package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestContinuationReachesOnlyTheConnectionThatStartedTheWork(t *testing.T) {
	const activeModel, retiredModel = "replicate/minimax/hailuo-02", "replicate/google/veo-3.1-fast"
	registry, _ := newRegistry(t, map[string]config.ProviderConfig{"replicate": replicateAfterRotation(time.Hour)}, config.RoutingConfig{})

	if _, err := registry.Resolve(retiredModel, "", nil); !errors.Is(err, ErrUnknownModel) {
		t.Fatalf("new requests reach the retired model: error = %v", err)
	}
	if _, err := registry.GetVideoAdapter(retiredModel); !errors.Is(err, ErrAdapterMissing) {
		t.Fatalf("GetVideoAdapter(retired) error = %v, want ErrAdapterMissing", err)
	}

	owner, model, err := registry.Continuation("replicate", "retired", retiredModel)
	if err != nil {
		t.Fatalf("Continuation(retired) error = %v", err)
	}
	if owner == registry || model.ID != retiredModel || model.ConnectionDeploymentID != "retired" {
		t.Fatalf("Continuation(retired) = %+v", model)
	}
	adapter, err := owner.GetVideoAdapter(model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Generate(context.Background(), &modality.VideoRequest{Model: retiredModel, Prompt: "x"}); !errors.Is(err, ErrContinuationAuthorityUnavailable) {
		t.Fatalf("a retained connection started a job: error = %v", err)
	}

	owner, model, err = registry.Continuation("replicate", "active", activeModel)
	if err != nil || owner != registry || model.ID != activeModel {
		t.Fatalf("Continuation(active) = %+v, %v", model, err)
	}

	for _, wrong := range [][3]string{
		{"openai", "retired", retiredModel},
		{"openai", "active", activeModel},
		{"replicate", "older", retiredModel},
		{"replicate", "retired", activeModel},
		{"replicate", "active", retiredModel},
		{"replicate", "", activeModel},
		{"", "", ""},
	} {
		if _, _, err := registry.Continuation(wrong[0], wrong[1], wrong[2]); !errors.Is(err, ErrContinuationAuthorityUnavailable) {
			t.Errorf("Continuation(%q) error = %v, want ErrContinuationAuthorityUnavailable", wrong, err)
		}
	}
}

func TestContinuationEndsWithTheRetentionPeriod(t *testing.T) {
	registry, _ := newRegistry(t, map[string]config.ProviderConfig{"replicate": replicateAfterRotation(-time.Second)}, config.RoutingConfig{})
	if _, _, err := registry.Continuation("replicate", "retired", "replicate/google/veo-3.1-fast"); !errors.Is(err, ErrContinuationAuthorityUnavailable) {
		t.Fatalf("Continuation() error = %v, want ErrContinuationAuthorityUnavailable", err)
	}
}

func replicateAfterRotation(retention time.Duration) config.ProviderConfig {
	return config.ProviderConfig{
		DeploymentID: "active", APIKey: "active-credential",
		Models: map[string]config.ModelConfig{"minimax/hailuo-02": {Modality: modality.ModalityVideo}},
		RuntimeAuthorities: []config.ProviderRuntimeAuthorityConfig{{
			DeploymentID: "retired", APIKey: "retired-credential", RetainUntil: retainFor(retention),
			Models: map[string]config.ModelConfig{"google/veo-3.1-fast": {Modality: modality.ModalityVideo}},
		}},
	}
}

func retainFor(period time.Duration) string {
	return time.Now().UTC().Add(period).Truncate(time.Second).Format(time.RFC3339)
}

// Job tokens contain this identifier, so it must not change between releases.
func TestVertexDeploymentIDIsStable(t *testing.T) {
	credentials := sha256.Sum256([]byte("credentials"))
	for want, cfg := range map[string]config.ProviderConfig{
		"gvr1_twnsw4eusqghxsj4sxj4w2nhiizjmymlszrv5wgtpsj74hz4ai3a": {DeploymentID: "vertex", ProjectID: "project", Location: "us-central1"},
		"gvr1_wihc547277imqn2sub4jcmguw7e43epvmu222urftbxw6xves2ga": {ProjectID: " project ", Location: "us-central1", BaseURL: "https://vertex.example.com/"},
	} {
		if got := vertexDeploymentID(cfg, credentials); got != want {
			t.Errorf("vertexDeploymentID(%+v) = %s, want %s", cfg, got, want)
		}
	}
}

// A credentials file can be replaced behind an unchanged path. Jobs that were
// started with the old content must then not be continued with the new one.
func TestVertexContinuationIsBoundToTheCredentialsFile(t *testing.T) {
	directory := t.TempDir()
	token := filepath.Join(directory, "subject-token")
	credentials := filepath.Join(directory, "credentials.json")
	write := func(path string, content []byte) {
		t.Helper()
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	credentialsFor := func(project string) []byte {
		content, err := json.Marshal(map[string]any{
			"type":               "external_account",
			"audience":           "//iam.googleapis.com/projects/" + project + "/locations/global/workloadIdentityPools/pool/providers/provider",
			"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
			"token_url":          "https://sts.googleapis.com/v1/token",
			"credential_source":  map[string]string{"file": token},
		})
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	write(token, []byte("subject-token"))
	write(credentials, credentialsFor("123456789"))

	const model = "google-vertex/veo-3.1-generate-001"
	retained := config.ProviderRuntimeAuthorityConfig{
		DeploymentID: "retired", RetainUntil: retainFor(time.Hour),
		ProjectID: "retired-project", Location: "us-central1", CredentialsFile: credentials,
		Models: map[string]config.ModelConfig{"veo-3.1-generate-001": {Modality: modality.ModalityVideo}},
	}
	build := func() *Registry {
		registry, _ := newRegistry(t, map[string]config.ProviderConfig{"google-vertex": {
			DeploymentID: "active", ProjectID: "active-project", Location: "us-central1",
			RuntimeAuthorities: []config.ProviderRuntimeAuthorityConfig{retained},
		}}, config.RoutingConfig{})
		return registry
	}
	revision := func(project string) string {
		var cfg config.ProviderConfig
		cfg.ProviderConnection = retained.ProviderConnection
		return vertexDeploymentID(cfg, sha256.Sum256(credentialsFor(project)))
	}

	before := build()
	started := revision("123456789")
	if !strings.HasPrefix(started, "gvr1_") || len(started) > 64 {
		t.Fatalf("revision = %q", started)
	}
	if _, _, err := before.Continuation("google-vertex", started, model); err != nil {
		t.Fatalf("Continuation() error = %v", err)
	}
	if _, _, err := before.Continuation("google-vertex", "retired", model); !errors.Is(err, ErrContinuationAuthorityUnavailable) {
		t.Fatalf("the configured deployment ID stands in for the credentials: error = %v", err)
	}

	write(credentials, credentialsFor("987654321"))
	after := build()
	if _, _, err := after.Continuation("google-vertex", started, model); !errors.Is(err, ErrContinuationAuthorityUnavailable) {
		t.Fatalf("replaced credentials continue old work: error = %v", err)
	}
	if _, _, err := after.Continuation("google-vertex", revision("987654321"), model); err != nil {
		t.Fatalf("Continuation(replaced) error = %v", err)
	}
	if _, _, err := before.Continuation("google-vertex", started, model); err != nil {
		t.Fatalf("a registry lost the credentials it was built with: %v", err)
	}
	if before.SameConnections(after) || !after.SameConnections(build()) {
		t.Fatal("the registries do not tell that the credentials were replaced")
	}
}

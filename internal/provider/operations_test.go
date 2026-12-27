package provider

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
)

func TestEnforceOperation(t *testing.T) {
	chat := func(capabilities ...modality.Capability) config.ModelConfig {
		return config.ModelConfig{Modality: modality.ModalityChat, Capabilities: capabilities}
	}
	providers := map[string]config.ProviderConfig{
		"openai": {APIKey: "key", Models: map[string]config.ModelConfig{"gpt-6.2-sol": chat()}},
		"qwen": {APIKey: "key", FilesBaseURL: "https://files.example.com/v1", Models: map[string]config.ModelConfig{
			"qwen-long": chat(modality.CapabilityFileReference), "qwen-max": chat(modality.CapabilityFileReference),
		}},
	}
	strict := registryWithManifests(t, providers, config.ProviderManifestConfig{}, "openai", "qwen")
	lenient := registryWithManifests(t, providers, config.ProviderManifestConfig{
		AllowQuarantined: true, AllowPreview: true, AllowExperimental: true,
	}, "openai")
	withQwen := registryWithManifests(t, providers, config.ProviderManifestConfig{
		AllowQuarantined: true, AllowPreview: true, AllowExperimental: true,
	}, "openai", "qwen")

	for name, test := range map[string]struct {
		registry  *Registry
		model     string
		operation protocolv1.OperationKey
		features  []string
		reason    string // none means that the operation is eligible
	}{
		"not certified":              {strict, "openai/gpt-6.2-sol", manifest.OperationInteractionUnary, nil, "not_certified"},
		"admitted by policy":         {lenient, "openai/gpt-6.2-sol", manifest.OperationInteractionUnary, nil, ""},
		"undeclared feature":         {lenient, "openai/gpt-6.2-sol", manifest.OperationInteractionUnary, []string{"function_calling"}, "feature_missing"},
		"operation of another kind":  {lenient, "openai/gpt-6.2-sol", manifest.OperationVideoCancel, nil, "operation_modality_mismatch"},
		"operation nobody knows":     {lenient, "openai/gpt-6.2-sol", "unheard.of", nil, "operation_modality_mismatch"},
		"provider without manifest":  {lenient, "qwen/qwen-long", manifest.OperationInteractionUnary, nil, "operation_not_declared"},
		"model listed by manifest":   {withQwen, "qwen/qwen-long", manifest.OperationFileMaterialize, nil, ""},
		"model unlisted by manifest": {withQwen, "qwen/qwen-max", manifest.OperationFileMaterialize, nil, "model_mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			err := test.registry.EnforceOperation(test.model, test.operation, test.features...)
			if test.reason == "" {
				if err != nil {
					t.Fatalf("EnforceOperation() error = %v", err)
				}
				return
			}
			var ineligible *OperationEligibilityError
			if !errors.Is(err, ErrOperationIneligible) || !errors.As(err, &ineligible) {
				t.Fatalf("EnforceOperation() error = %v, want an OperationEligibilityError", err)
			}
			if ineligible.ModelID != test.model || ineligible.Operation != test.operation {
				t.Errorf("error describes %s on %s", ineligible.Operation, ineligible.ModelID)
			}
			if !slices.ContainsFunc(ineligible.Rejections, func(rejection OperationRejection) bool {
				return slices.ContainsFunc(rejection.Reasons, func(reason manifest.Ineligibility) bool { return reason.Code == test.reason })
			}) {
				t.Errorf("rejections = %+v, want reason %s", ineligible.Rejections, test.reason)
			}
		})
	}

	if err := lenient.EnforceOperation("openai/none", manifest.OperationInteractionUnary); !errors.Is(err, ErrUnknownModel) {
		t.Errorf("unknown model: error = %v, want ErrUnknownModel", err)
	}
	unmanaged, _ := newRegistry(t, providers, config.RoutingConfig{})
	if err := unmanaged.EnforceOperation("openai/gpt-6.2-sol", manifest.OperationInteractionUnary, "anything"); err != nil {
		t.Errorf("without manifests: error = %v", err)
	}
}

func TestRequiredOperationCoverage(t *testing.T) {
	providers := map[string]config.ProviderConfig{"openai": {APIKey: "key", Models: map[string]config.ModelConfig{
		"gpt-6.2-sol": {Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}},
	}}}
	strict := registryWithManifests(t, providers, config.ProviderManifestConfig{}, "openai")
	coverage := strict.RequiredOperationCoverage()
	if coverage.Required != 2 || coverage.Eligible != 0 || len(coverage.Errors) != 2 {
		t.Errorf("coverage = %+v, want two operations, neither eligible", coverage)
	}
	if err := strict.ValidateRequiredOperations(); !errors.Is(err, ErrOperationIneligible) || !strings.Contains(err.Error(), "model openai/gpt-6.2-sol operation interactions.text.stream") {
		t.Errorf("ValidateRequiredOperations() error = %v", err)
	}

	unmanaged, _ := newRegistry(t, providers, config.RoutingConfig{})
	if coverage := unmanaged.RequiredOperationCoverage(); coverage.Eligible != 2 || len(coverage.Errors) != 0 {
		t.Errorf("coverage without manifests = %+v", coverage)
	}
	empty, _ := newRegistry(t, nil, config.RoutingConfig{})
	if err := empty.ValidateRequiredOperations(); err == nil {
		t.Error("a gateway without models validates")
	}
}

func TestRequiredOperations(t *testing.T) {
	for name, test := range map[string]struct {
		model Model
		want  []protocolv1.OperationKey
	}{
		"chat":           {Model{Modality: modality.ModalityChat}, []protocolv1.OperationKey{manifest.OperationInteractionUnary}},
		"chat, streamed": {Model{Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}}, []protocolv1.OperationKey{manifest.OperationInteractionUnary, manifest.OperationInteractionStream}},
		"chat, files":    {Model{Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityFileReference}}, []protocolv1.OperationKey{manifest.OperationInteractionUnary, manifest.OperationFileMaterialize}},
		"embeddings":     {Model{Modality: modality.ModalityEmbed}, []protocolv1.OperationKey{manifest.OperationEmbeddingCreate}},
		"images":         {Model{Modality: modality.ModalityImage}, []protocolv1.OperationKey{manifest.OperationImageGenerate}},
		"image editing":  {Model{Modality: modality.ModalityImage, Capabilities: []modality.Capability{modality.CapabilityEditing}}, []protocolv1.OperationKey{manifest.OperationImageEdit}},
		"images, both":   {Model{Modality: modality.ModalityImage, Capabilities: []modality.Capability{modality.CapabilityEditing, modality.CapabilityGeneration}}, []protocolv1.OperationKey{manifest.OperationImageEdit, manifest.OperationImageGenerate}},
		"video":          {Model{Modality: modality.ModalityVideo, Cancelable: true}, []protocolv1.OperationKey{manifest.OperationVideoCreate, manifest.OperationVideoGet, manifest.OperationVideoContent, manifest.OperationVideoCancel}},
		"speech":         {Model{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilityTTS}}, []protocolv1.OperationKey{manifest.OperationSpeechCreate}},
		"transcription":  {Model{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilitySTT, modality.CapabilityStreaming}}, []protocolv1.OperationKey{manifest.OperationTranscription, manifest.OperationTranscriptionLive}},
		"live audio":     {Model{Modality: modality.ModalityAudio}, []protocolv1.OperationKey{manifest.OperationRealtimeSession}},
	} {
		got := requiredOperations(&test.model)
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
		for _, operation := range got {
			if operations[operation].modality != test.model.Modality {
				t.Errorf("%s requires %s, which belongs to modality %q", name, operation, operations[operation].modality)
			}
		}
	}
}

func registryWithManifests(t *testing.T, providers map[string]config.ProviderConfig, policy config.ProviderManifestConfig, names ...string) *Registry {
	t.Helper()
	directory := t.TempDir()
	for _, name := range names {
		file := name + ".manifest.json"
		content, err := os.ReadFile(filepath.Join("..", "..", "config", "provider-manifests", file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, file), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Providers = providers
	cfg.Manifests = policy
	cfg.Manifests.Enabled, cfg.Manifests.Directory = true, directory
	registry, _, err := New(&cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return registry
}

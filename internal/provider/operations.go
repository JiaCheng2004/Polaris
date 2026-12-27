package provider

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
)

// certification decides which operations a model may perform. Without a
// manifest catalog, every model may perform every operation.
type certification struct {
	catalog  *manifest.Catalog
	policy   manifest.Policy
	contexts map[string]config.ProviderManifestContext // by provider
	digests  map[string]string                         // by model ID
}

// operations lists, for each operation, the modality of the models that perform
// it and the features that every request for it needs.
var operations = map[protocolv1.OperationKey]struct {
	modality modality.Modality
	features []string
}{
	manifest.OperationInteractionUnary:  {modality.ModalityChat, []string{"text"}},
	manifest.OperationInteractionStream: {modality.ModalityChat, []string{"text", "streaming"}},
	manifest.OperationFileMaterialize:   {modality.ModalityChat, []string{"provider_file"}},
	manifest.OperationEmbeddingCreate:   {modality.ModalityEmbed, []string{"embedding"}},
	manifest.OperationImageGenerate:     {modality.ModalityImage, []string{"text_to_image"}},
	manifest.OperationImageEdit:         {modality.ModalityImage, []string{"image_guidance"}},
	manifest.OperationVideoCreate:       {modality.ModalityVideo, []string{"text_to_video"}},
	manifest.OperationVideoGet:          {modality.ModalityVideo, []string{"job_poll"}},
	manifest.OperationVideoContent:      {modality.ModalityVideo, []string{"content_download"}},
	manifest.OperationVideoCancel:       {modality.ModalityVideo, []string{"cancellation"}},
	manifest.OperationSpeechCreate:      {modality.ModalityVoice, []string{"text_to_speech"}},
	manifest.OperationTranscription:     {modality.ModalityVoice, []string{"speech_to_text"}},
	manifest.OperationTranscriptionLive: {modality.ModalityVoice, []string{"speech_to_text", "streaming"}},
	manifest.OperationRealtimeSession:   {modality.ModalityAudio, []string{"full_duplex_audio"}},
}

// OperationEligibilityError explains why a model must not perform an operation.
type OperationEligibilityError struct {
	ModelID    string                  `json:"model"`
	Provider   string                  `json:"provider"`
	Operation  protocolv1.OperationKey `json:"operation"`
	Rejections []OperationRejection    `json:"rejections"`
}

// OperationRejection holds the reasons against one upstream surface, or against
// the operation as a whole when no surface is named.
type OperationRejection struct {
	Surface string                   `json:"surface,omitempty"`
	Reasons []manifest.Ineligibility `json:"reasons"`
}

func (e *OperationEligibilityError) Error() string {
	return fmt.Sprintf("%s: %s for %s", ErrOperationIneligible, e.Operation, e.ModelID)
}

func (e *OperationEligibilityError) Unwrap() error { return ErrOperationIneligible }

func (b *builder) loadManifests(cfg config.ProviderManifestConfig) error {
	if !cfg.Enabled {
		return nil
	}
	catalog, diagnostics, err := manifest.LoadDir(cfg.Directory, manifest.LoadOptions{
		MaxEvidenceAge:   cfg.MaxEvidenceAge,
		AdapterRevisions: adapterRevisions(b.connectors),
	})
	if err != nil {
		return fmt.Errorf("load provider manifests: %w", err)
	}
	for _, diagnostic := range diagnostics {
		b.warn("%s", diagnostic)
	}
	b.registry.certification = certification{
		catalog: catalog,
		policy: manifest.Policy{
			AllowQuarantined:       cfg.AllowQuarantined,
			AllowPreview:           cfg.AllowPreview,
			AllowExperimental:      cfg.AllowExperimental,
			AllowDeprecated:        cfg.AllowDeprecated,
			AllowFaithfulEmulation: cfg.AllowFaithfulEmulation,
		},
		contexts: cfg.Contexts,
		digests:  cfg.ModelDigests,
	}
	return nil
}

// EnforceOperation returns an OperationEligibilityError unless the provider's
// manifest admits the operation, with the named features, for the model. The
// decision is made anew for each request, since certifications expire.
func (r *Registry) EnforceOperation(modelID string, operation protocolv1.OperationKey, features ...string) error {
	if r.certification.catalog == nil {
		return nil
	}
	model, ok := r.models[modelID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownModel, modelID)
	}
	rejections := r.certification.judge(model, operation, features)
	if len(rejections) == 0 {
		return nil
	}
	return &OperationEligibilityError{
		ModelID: model.ID, Provider: model.Provider, Operation: operation, Rejections: rejections,
	}
}

// judge returns nothing if any upstream surface admits the operation, and the
// reasons against each of them otherwise.
func (c certification) judge(model *Model, operation protocolv1.OperationKey, features []string) []OperationRejection {
	known, ok := operations[operation]
	if !ok || known.modality != model.Modality {
		return rejectOperation("operation_modality_mismatch", "the operation does not match the selected model modality")
	}
	needed := slices.Concat(known.features, features)
	slices.Sort(needed)
	context := c.contexts[model.Provider]
	evaluations := c.catalog.Evaluate(manifest.Query{
		At:          time.Now(),
		ProviderID:  model.Provider,
		Operation:   operation,
		Model:       model.ID,
		ModelDigest: strings.TrimSpace(c.digests[model.ID]),
		Deployment:  strings.TrimSpace(context.Deployment),
		Region:      strings.TrimSpace(context.Region),
		Features:    slices.Compact(needed),
		Policy:      c.policy,
	})
	if len(evaluations) == 0 {
		return rejectOperation("operation_not_declared", "the provider manifest does not declare this operation")
	}
	var rejections []OperationRejection
	for _, evaluation := range evaluations {
		if len(evaluation.Reasons) == 0 {
			return nil
		}
		// A surface is listed once for each deployment or region it is scoped to.
		if !slices.ContainsFunc(rejections, func(known OperationRejection) bool {
			return known.Surface == evaluation.Surface && slices.Equal(known.Reasons, evaluation.Reasons)
		}) {
			rejections = append(rejections, OperationRejection(evaluation))
		}
	}
	return rejections
}

func rejectOperation(code, message string) []OperationRejection {
	return []OperationRejection{{Reasons: []manifest.Ineligibility{{Code: code, Message: message}}}}
}

// OperationCoverage says how many of the operations that the enabled models are
// expected to perform are currently eligible.
type OperationCoverage struct {
	Required int
	Eligible int
	Errors   []error // one for each operation that is not eligible
}

func (r *Registry) RequiredOperationCoverage() OperationCoverage {
	var coverage OperationCoverage
	for _, model := range inOrder(r.models) {
		for _, operation := range requiredOperations(model) {
			coverage.Required++
			if err := r.EnforceOperation(model.ID, operation); err != nil {
				coverage.Errors = append(coverage.Errors, fmt.Errorf("model %s operation %s: %w", model.ID, operation, err))
				continue
			}
			coverage.Eligible++
		}
	}
	if coverage.Required == 0 {
		coverage.Errors = append(coverage.Errors, errors.New("enabled models expose no supported gateway operations"))
	}
	return coverage
}

// ValidateRequiredOperations returns the errors of RequiredOperationCoverage.
func (r *Registry) ValidateRequiredOperations() error {
	return errors.Join(r.RequiredOperationCoverage().Errors...)
}

// requiredOperations returns the operations that the configuration promises for
// a model.
func requiredOperations(model *Model) []protocolv1.OperationKey {
	can := func(capability modality.Capability) bool {
		return slices.Contains(model.Capabilities, capability)
	}
	var required []protocolv1.OperationKey
	require := func(condition bool, operations ...protocolv1.OperationKey) {
		if condition {
			required = append(required, operations...)
		}
	}
	switch model.Modality {
	case modality.ModalityChat:
		require(true, manifest.OperationInteractionUnary)
		require(can(modality.CapabilityStreaming), manifest.OperationInteractionStream)
		require(can(modality.CapabilityFileReference), manifest.OperationFileMaterialize)
	case modality.ModalityEmbed:
		require(true, manifest.OperationEmbeddingCreate)
	case modality.ModalityImage:
		require(can(modality.CapabilityEditing), manifest.OperationImageEdit)
		require(can(modality.CapabilityGeneration) || !can(modality.CapabilityEditing), manifest.OperationImageGenerate)
	case modality.ModalityVideo:
		require(true, manifest.OperationVideoCreate, manifest.OperationVideoGet, manifest.OperationVideoContent)
		require(model.Cancelable, manifest.OperationVideoCancel)
	case modality.ModalityVoice:
		require(can(modality.CapabilityTTS), manifest.OperationSpeechCreate)
		require(can(modality.CapabilitySTT), manifest.OperationTranscription)
		require(can(modality.CapabilitySTT) && can(modality.CapabilityStreaming), manifest.OperationTranscriptionLive)
	case modality.ModalityAudio:
		require(true, manifest.OperationRealtimeSession)
	}
	return required
}

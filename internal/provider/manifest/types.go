package manifest

import (
	"errors"
	"fmt"
	"time"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

// FormatVersion is the version of the manifest file format.
const FormatVersion = 1

var (
	ErrMalformed   = errors.New("malformed provider manifest")
	ErrDuplicate   = errors.New("duplicate provider manifest")
	ErrNoManifests = errors.New("no provider manifests found")
)

// Document is the content of one manifest file.
type Document struct {
	FormatVersion int                         `json:"format_version"`
	Manifest      protocolv1.ProviderManifest `json:"manifest"`
}

// LoadOptions control which certifications the loader believes.
type LoadOptions struct {
	Now            time.Time     // zero means the current time
	MaxEvidenceAge time.Duration // zero means 90 days
	// AdapterRevisions names the running revision of each provider's adapter. A
	// certification for another revision does not count.
	AdapterRevisions map[string]string
}

// Diagnostic says why the loader does not believe a certification. The operation
// is loaded as quarantined instead.
type Diagnostic struct {
	Source     string
	ProviderID string
	Surface    string
	Operation  protocolv1.OperationKey
	Code       string
	Message    string
}

func (d Diagnostic) String() string {
	return fmt.Sprintf("provider manifest %s/%s/%s: %s", d.ProviderID, d.Surface, d.Operation, d.Message)
}

// Operations that a manifest can declare.
const (
	OperationInteractionUnary  protocolv1.OperationKey = "interactions.text.unary"
	OperationInteractionStream protocolv1.OperationKey = "interactions.text.stream"
	OperationEmbeddingCreate   protocolv1.OperationKey = "embeddings.create"
	OperationImageGenerate     protocolv1.OperationKey = "images.generate"
	OperationImageEdit         protocolv1.OperationKey = "images.edit"
	OperationVideoCreate       protocolv1.OperationKey = "videos.create"
	OperationVideoGet          protocolv1.OperationKey = "videos.get"
	OperationVideoContent      protocolv1.OperationKey = "videos.content"
	OperationVideoCancel       protocolv1.OperationKey = "videos.cancel"
	OperationSpeechCreate      protocolv1.OperationKey = "audio.speech"
	OperationTranscription     protocolv1.OperationKey = "audio.transcription"
	OperationTranscriptionLive protocolv1.OperationKey = "audio.transcription.stream"
	OperationRealtimeSession   protocolv1.OperationKey = "realtime.session"
	OperationFileMaterialize   protocolv1.OperationKey = "files.materialize"
)

package provider

import (
	"cmp"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/anthropic"
	"github.com/JiaCheng2004/Polaris/internal/provider/bedrock"
	"github.com/JiaCheng2004/Polaris/internal/provider/bytedance"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
	"github.com/JiaCheng2004/Polaris/internal/provider/compatible"
	"github.com/JiaCheng2004/Polaris/internal/provider/google"
	"github.com/JiaCheng2004/Polaris/internal/provider/googlevertex"
	"github.com/JiaCheng2004/Polaris/internal/provider/ollama"
	"github.com/JiaCheng2004/Polaris/internal/provider/openai"
	"github.com/JiaCheng2004/Polaris/internal/provider/qwen"
	"github.com/JiaCheng2004/Polaris/internal/provider/replicate"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// adapters serve one model. Only the members for its modality are set.
type adapters struct {
	chat          modality.ChatAdapter
	embed         modality.EmbedAdapter
	image         modality.ImageAdapter
	video         modality.VideoAdapter
	voice         modality.VoiceAdapter
	transcription modality.StreamingTranscriptionAdapter
	audio         modality.AudioAdapter
}

// connection is a provider as reached with one set of credentials. The builder
// fills in the first group of members, and a connector the second.
type connection struct {
	provider string
	config   config.ProviderConfig
	media    *transport.SSRFClient // fetches what clients refer to by URL

	// adapt returns the adapters for a model, or none when the provider has no
	// API for the model's modality. The error of a model that lacks part of its
	// configuration completes the sentence "the model is disabled because".
	adapt func(id string, model config.ModelConfig) (adapters, error)
	// files is nil when the provider does not store files.
	files modality.FilesAdapter
	// deploymentID identifies the connection in jobs and tokens that depend on
	// it. It is the configured one, unless the connector derives another.
	deploymentID string
}

// connector completes the connection to one provider.
type connector func(link *connection) error

// connectors returns the code that connects to each supported provider.
func connectors() map[string]connector {
	table := map[string]connector{
		"anthropic":     connectAnthropic,
		"bedrock":       connectBedrock,
		"bytedance":     connectByteDance,
		"google":        connectGoogle,
		"google-vertex": connectGoogleVertex,
		"ollama":        connectOllama,
		"openai":        connectOpenAI,
		"qwen":          connectQwen,
		"replicate":     connectReplicate,
	}
	for _, listed := range compatible.Providers() {
		table[listed.Slug] = connectCompatible(listed)
	}
	return table
}

// adapterRevisions names the revision of every adapter for the certification of
// its manifest. An operation only counts as certified for the revision that was
// tested, so a change to a certified adapter must change its entry here. None
// has been certified yet.
func adapterRevisions(table map[string]connector) map[string]string {
	revisions := make(map[string]string, len(table))
	for providerName := range table {
		revisions[providerName] = "unverified-pre1"
	}
	return revisions
}

func connectCompatible(listed compatible.Provider) connector {
	return func(link *connection) error {
		client := openaicompat.NewClient(listed.Profile, link.config)
		link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
			switch {
			case model.Modality == modality.ModalityChat:
				return adapters{chat: openaicompat.NewChatAdapter(client, id)}, nil
			case model.Modality == modality.ModalityEmbed && listed.Embeddings:
				return adapters{embed: openaicompat.NewEmbedAdapter(client, id)}, nil
			}
			return adapters{}, nil
		}
		return nil
	}
}

func connectAnthropic(link *connection) error {
	client := anthropic.NewClient(link.config)
	link.files = anthropic.NewFilesAdapter(client)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		if model.Modality == modality.ModalityChat {
			return adapters{chat: anthropic.NewChatAdapter(client, id, model.MaxOutputTokens)}, nil
		}
		return adapters{}, nil
	}
	return nil
}

func connectBedrock(link *connection) error {
	client := bedrock.NewClient(link.config)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		switch model.Modality {
		case modality.ModalityChat:
			return adapters{chat: bedrock.NewChatAdapter(client, id, link.media)}, nil
		case modality.ModalityEmbed:
			return adapters{embed: bedrock.NewEmbedAdapter(client, id)}, nil
		}
		return adapters{}, nil
	}
	return nil
}

func connectByteDance(link *connection) error {
	client := bytedance.NewClient(link.config)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		if err := checkByteDanceCredentials(link.config, model); err != nil {
			return adapters{}, err
		}
		switch model.Modality {
		case modality.ModalityChat:
			return adapters{chat: bytedance.NewChatAdapter(client, id, model.Endpoint)}, nil
		case modality.ModalityImage:
			return adapters{image: bytedance.NewImageAdapter(client, id, model.Endpoint)}, nil
		case modality.ModalityVideo:
			return adapters{video: bytedance.NewVideoAdapter(client, id, model.Endpoint)}, nil
		case modality.ModalityVoice:
			var served adapters
			if slices.Contains(model.Capabilities, modality.CapabilityTTS) || slices.Contains(model.Capabilities, modality.CapabilitySTT) {
				served.voice = bytedance.NewVoiceAdapter(client, id, model.Endpoint)
			}
			if slices.Contains(model.Capabilities, modality.CapabilityStreaming) {
				served.transcription = bytedance.NewStreamingTranscriptionAdapter(client, id, model.Endpoint)
			}
			return served, nil
		case modality.ModalityAudio:
			adapter := bytedance.NewAudioAdapter(client, id, model)
			if adapter == nil {
				return adapters{}, errors.New("a valid audio_pipeline or realtime_session configuration is required")
			}
			return adapters{audio: adapter}, nil
		}
		return adapters{}, nil
	}
	return nil
}

// checkByteDanceCredentials names the credential that a model lacks. ByteDance
// has separate credentials for its model, speech and realtime APIs, and any of
// them is enough to configure the provider.
func checkByteDanceCredentials(cfg config.ProviderConfig, model config.ModelConfig) error {
	type credential struct{ field, value string }
	apiKey := credential{"api_key", cfg.APIKey}
	appID := credential{"app_id", cfg.AppID}
	speechKey := credential{"speech_api_key", cfg.SpeechAPIKey}
	speechToken := credential{"speech_access_token", cfg.SpeechAccessToken}

	var required []credential
	var purpose string
	switch model.Modality {
	case modality.ModalityChat, modality.ModalityImage, modality.ModalityVideo:
		purpose, required = "ByteDance models", []credential{apiKey}
	case modality.ModalityVoice:
		if slices.Contains(model.Capabilities, modality.CapabilityStreaming) {
			purpose, required = "ByteDance streaming transcription", []credential{appID, speechToken}
		}
		if slices.Contains(model.Capabilities, modality.CapabilityTTS) || slices.Contains(model.Capabilities, modality.CapabilitySTT) {
			purpose, required = "ByteDance speech", append(required, speechKey)
		}
	case modality.ModalityAudio:
		switch {
		case strings.TrimSpace(model.RealtimeSession.Transport) == "":
			purpose, required = "ByteDance cascaded audio sessions", []credential{apiKey, appID, speechKey}
		case strings.TrimSpace(model.RealtimeSession.Auth) == "api_key":
			purpose, required = "ByteDance realtime audio sessions with realtime_session.auth=api_key", []credential{speechKey}
		default:
			purpose, required = "ByteDance realtime audio sessions", []credential{appID, speechToken}
		}
	}
	for _, needed := range required {
		if strings.TrimSpace(needed.value) == "" {
			return fmt.Errorf("providers.bytedance.%s is required for %s", needed.field, purpose)
		}
	}
	return nil
}

func connectGoogle(link *connection) error {
	client := google.NewClient(link.config)
	link.files = google.NewFilesAdapter(client)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		switch model.Modality {
		case modality.ModalityChat:
			return adapters{chat: google.NewChatAdapter(client, id)}, nil
		case modality.ModalityEmbed:
			return adapters{embed: google.NewEmbedAdapter(client, id)}, nil
		case modality.ModalityImage:
			return adapters{image: google.NewImageAdapter(client, id)}, nil
		}
		return adapters{}, nil
	}
	return nil
}

func connectGoogleVertex(link *connection) error {
	client, err := googlevertex.NewClient(link.config)
	if err != nil {
		return fmt.Errorf("credential source: %w", err)
	}
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		if model.Modality == modality.ModalityVideo {
			return adapters{video: googlevertex.NewVideoAdapter(client, id, link.media)}, nil
		}
		return adapters{}, nil
	}
	if fingerprint, explicit := client.CredentialFingerprint(); explicit {
		link.deploymentID = vertexDeploymentID(link.config, fingerprint)
	}
	return nil
}

// vertexDeploymentID includes the content of the credentials file, because that
// can be replaced without a change to the configuration. Jobs are bound to the
// result, so another encoding would orphan them.
func vertexDeploymentID(cfg config.ProviderConfig, credentials [sha256.Size]byte) string {
	location := strings.TrimSpace(cfg.Location)
	revision := sha256.Sum256(appendFields(nil,
		"polaris-google-vertex-connection-revision-v1",
		cmp.Or(strings.TrimSpace(cfg.DeploymentID), EvaluationConnectionDeploymentID),
		strings.TrimSpace(cfg.ProjectID),
		location,
		cmp.Or(strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"), "https://"+location+"-aiplatform.googleapis.com"),
		string(credentials[:]),
	))
	return "gvr1_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(revision[:]))
}

func connectOllama(link *connection) error {
	client := ollama.NewClient(link.config)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		if model.Modality == modality.ModalityChat {
			return adapters{chat: ollama.NewChatAdapter(client, id, link.media)}, nil
		}
		return adapters{}, nil
	}
	return nil
}

func connectOpenAI(link *connection) error {
	client := openai.NewClient(link.config)
	link.files = openai.NewFilesAdapter(client)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		switch model.Modality {
		case modality.ModalityChat:
			return adapters{chat: openai.NewChatAdapter(client, id)}, nil
		case modality.ModalityEmbed:
			return adapters{embed: openaicompat.NewEmbedAdapter(client, id)}, nil
		case modality.ModalityImage:
			return adapters{image: openai.NewImageAdapter(client, id)}, nil
		case modality.ModalityVoice:
			return adapters{voice: openai.NewVoiceAdapter(client, id)}, nil
		case modality.ModalityAudio:
			adapter := openai.NewAudioAdapter(client, id, model)
			if adapter == nil {
				return adapters{}, errors.New("a supported realtime_session transport or audio_pipeline.chat_model, stt_model, and tts_model are required")
			}
			return adapters{audio: adapter}, nil
		}
		return adapters{}, nil
	}
	return nil
}

func connectQwen(link *connection) error {
	client := qwen.NewClient(link.config)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		switch model.Modality {
		case modality.ModalityChat:
			return adapters{chat: qwen.NewChatAdapter(client, id)}, nil
		case modality.ModalityImage:
			return adapters{image: qwen.NewImageAdapter(client, id)}, nil
		}
		return adapters{}, nil
	}
	// Qwen serves files from another host, which the operator has to name.
	if host := link.config.FilesBaseURL; strings.TrimSpace(host) != "" {
		link.files = qwen.NewFilesAdapter(client, host)
	}
	return nil
}

func connectReplicate(link *connection) error {
	client := replicate.NewClient(link.config)
	link.adapt = func(id string, model config.ModelConfig) (adapters, error) {
		if model.Modality == modality.ModalityVideo {
			return adapters{video: replicate.NewVideoAdapter(client, id)}, nil
		}
		return adapters{}, nil
	}
	return nil
}

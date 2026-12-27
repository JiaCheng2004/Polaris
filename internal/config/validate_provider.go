package config

import (
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func validateProvider(s section, cfg *Config, name string, provider ProviderConfig) {
	production := cfg.Deployment.Profile == DeploymentProduction
	active := provider.ProviderConnection
	s.check(!production || active.DeploymentID != "", "deployment_id", "is required in production")
	if active.DeploymentID != "" {
		validateDeploymentID(s, "deployment_id", active.DeploymentID)
	}
	if provider.PricingTier != "" {
		s.oneOf("billing.tier", provider.PricingTier, "batch", "flex", "priority", "standard")
	}
	if provider.PricingDeployment != "" {
		s.check(pricingDeploymentPattern.MatchString(provider.PricingDeployment), "billing.deployment", "must match %s", pricingDeploymentPattern)
	}
	validateTransport(s.at("transport"), cfg, active)
	validateAuthorities(s, cfg, name, provider)
	validateCredentialFiles(s, cfg.Deployment.Profile, name, provider)
	if name == "bedrock" {
		hasID, hasSecret := active.AccessKeyID != "", active.AccessKeySecret != ""
		s.check(hasID == hasSecret, "credentials.access_key_id", "and access_key_secret are required together")
		s.check(!hasID || active.Location != "", "credentials.location", "is required when Bedrock credentials are configured")
	}

	s.check(len(provider.Models) > 0, "models", "must not be empty")
	serving := production && provider.RuntimeEnabled(name)
	for modelName, model := range provider.Models {
		s := s.at("models.overrides").at(modelName)
		s.check(model.Modality.Valid(), "modality", "%q is invalid", model.Modality)
		validateModel(s, cfg, model, effectiveSessionTTL(model))
		s.check(name != "qwen" || active.FilesBaseURL != "" || !needsFilesAPI(model), "", "requires providers.qwen.transport.files_base_url")
		if model.Modality == modality.ModalityAudio {
			validateAudioModel(s, cfg, name, model)
		}
		if serving && (model.Modality == modality.ModalityChat || model.Modality == modality.ModalityAudio) {
			s.check(model.MaxOutputTokens > 0, "max_output_tokens", "must declare a positive certified provider output ceiling in production")
		}
	}
}

func validateTransport(s section, cfg *Config, connection ProviderConnection) {
	s.serviceURL("base_url", connection.BaseURL, cfg.Deployment.Profile, "http", "https")
	s.serviceURL("files_base_url", connection.FilesBaseURL, cfg.Deployment.Profile, "http", "https")
	s.notNegative("timeout", int64(connection.Timeout))
	attempts := connection.Retry.MaxAttempts
	s.check(attempts >= 0 && attempts <= cfg.Reliability.AttemptBudget.MaxAttempts,
		"retry.max_attempts", "must be between zero and reliability.attempt_budget.max_attempts")
	s.notNegative("retry.initial_delay", int64(connection.Retry.InitialDelay))
}

// serviceURL checks an optional address that the gateway connects to. Only an
// evaluation gateway may use a scheme without TLS, and only to its own machine.
func (s section) serviceURL(key, raw string, profile DeploymentProfile, schemes ...string) {
	if raw == "" {
		return
	}
	address, err := url.Parse(raw)
	if err != nil || address.Host == "" || address.User != nil || address.RawQuery != "" || address.ForceQuery || address.Fragment != "" {
		s.check(false, key, "must be an absolute URL without userinfo, query, or fragment")
		return
	}
	encrypted := address.Scheme == "https" || address.Scheme == "wss"
	switch {
	case !slices.Contains(schemes, address.Scheme):
		s.check(false, key, "must use one of the schemes %s", strings.Join(schemes, ", "))
	case profile == DeploymentProduction:
		s.check(encrypted, key, "must use a TLS-protected scheme in production")
	default:
		s.check(encrypted || isLoopbackHost(address.Hostname()), key, "may use an insecure scheme only for a loopback host in evaluation")
	}
}

func isLoopbackHost(host string) bool {
	host = normalizeHost(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback()
}

// normalizeHost returns the lower-case form of a host name without the dot that
// may end a fully qualified name.
func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// validateModel checks what holds for the models of an active and of a retained
// connection.
func validateModel(s section, cfg *Config, model ModelConfig, sessionTTL time.Duration) {
	schemes := []string{"http", "https", "ws", "wss"}
	s.serviceURL("endpoint", model.Endpoint, cfg.Deployment.Profile, schemes...)
	s.serviceURL("realtime_session.url", model.RealtimeSession.URL, cfg.Deployment.Profile, schemes...)
	validateCapabilities(s, model.Capabilities)
	s.notNegative("context_window", int64(model.ContextWindow))
	s.notNegative("max_output_tokens", int64(model.MaxOutputTokens))
	s.check(model.ContextWindow <= 0 || model.MaxOutputTokens <= model.ContextWindow, "max_output_tokens", "must not exceed context_window")
	s.notNegative("session_ttl", int64(model.SessionTTL))
	s.check(sessionTTL <= cfg.Reliability.AttemptBudget.RequestDeadline, "session_ttl", "must not exceed reliability.attempt_budget.request_deadline")
	s.notNegative("min_duration_ms", int64(model.MinDurationMs))
	s.notNegative("max_duration_ms", int64(model.MaxDurationMs))
	s.check(model.MaxDurationMs <= 0 || model.MinDurationMs <= model.MaxDurationMs, "min_duration_ms", "must be less than or equal to max_duration_ms")
	s.notNegative("dimensions", int64(model.Dimensions))
	s.notNegative("max_duration", int64(model.MaxDuration))
	for key, numbers := range map[string][]int{"allowed_durations": model.AllowedDurations, "sample_rates_hz": model.SampleRatesHz} {
		for index, number := range numbers {
			s.positive(item(key, index), int64(number))
		}
	}
	for key, values := range map[string][]string{
		"output_formats": model.OutputFormats, "aspect_ratios": model.AspectRatios, "resolutions": model.Resolutions,
		"voices": model.Voices, "formats": model.Formats,
	} {
		s.noBlanks(key, values)
	}
}

func validateAudioModel(s section, cfg *Config, provider string, model ModelConfig) {
	pipeline, realtime := model.AudioPipeline, model.RealtimeSession
	hasPipeline := pipeline.ChatModel != "" || pipeline.STTModel != "" || pipeline.TTSModel != ""
	s.check(hasPipeline || realtime.Transport != "", "",
		"must define either audio_pipeline.chat_model, stt_model, and tts_model or realtime_session.transport for audio models")
	if hasPipeline {
		s.check(pipeline.ChatModel != "" && pipeline.STTModel != "" && pipeline.TTSModel != "",
			"audio_pipeline", "needs chat_model, stt_model, and tts_model together")
		s.check(cfg.Reliability.AttemptBudget.MaxAttempts >= 2,
			"audio_pipeline", "requires reliability.attempt_budget.max_attempts of at least two for atomic chat and speech synthesis")
	}
	if realtime.Transport == "" {
		return
	}
	s = s.at("realtime_session")
	switch realtime.Transport {
	case "bytedance_dialog":
		s.check(realtime.Model != "", "model", "is required for bytedance_dialog audio sessions")
		if realtime.Auth != "" {
			s.oneOf("auth", realtime.Auth, "access_token", "api_key")
		}
	case "openai_realtime":
		s.check(provider == "openai", "transport", "%q is only supported for the openai provider", realtime.Transport)
	default:
		s.oneOf("transport", realtime.Transport, "bytedance_dialog", "openai_realtime")
	}
}

// isRealtime reports whether a model serves sessions instead of single requests.
func isRealtime(model ModelConfig) bool {
	return model.Modality == modality.ModalityAudio ||
		model.Modality == modality.ModalityVoice && slices.Contains(model.Capabilities, modality.CapabilityStreaming)
}

func effectiveSessionTTL(model ModelConfig) time.Duration {
	if model.SessionTTL == 0 && isRealtime(model) {
		return DefaultRealtimeSessionTTL
	}
	return model.SessionTTL
}

// needsFilesAPI reports whether chat requests to a Qwen model can refer to files,
// which Qwen serves from a separate address.
func needsFilesAPI(model ModelConfig) bool {
	return model.Modality == modality.ModalityChat && slices.ContainsFunc(model.Capabilities, func(capability modality.Capability) bool {
		switch capability {
		case modality.CapabilityFileReference, modality.CapabilityDocumentInput, modality.CapabilityPDFInput:
			return true
		default:
			return false
		}
	})
}

// validateAuthorities checks the retired connections that a provider keeps, for
// deleting files (cleanup) or for finishing sessions and jobs (runtime).
func validateAuthorities(s section, cfg *Config, name string, provider ProviderConfig) {
	cleanup := map[string]ProviderConnection{}
	for index, authority := range provider.CleanupAuthorities {
		s := s.at(item("cleanup_authorities", index))
		validateRetainedConnection(s, cfg, name, provider, authority)
		s.check(name != "qwen" || authority.FilesBaseURL != "", "transport.files_base_url", "is required for Qwen provider-file cleanup")
		for earlier, other := range provider.CleanupAuthorities[:index] {
			s.check(!sameID(authority.DeploymentID, other.DeploymentID), "deployment_id", "duplicates cleanup_authorities[%d].deployment_id", earlier)
		}
		cleanup[authority.DeploymentID] = authority
	}
	for index, authority := range provider.RuntimeAuthorities {
		s, connection := s.at(item("runtime_authorities", index)), authority.ProviderConnection
		validateRetainedConnection(s, cfg, name, provider, connection)
		s.check(name != "google-vertex" || connection.CredentialsFile != "",
			"credentials.credentials_file", "is required for retained Google Vertex continuity; ambient ADC is active-authority only")
		for earlier, other := range provider.RuntimeAuthorities[:index] {
			s.check(!sameID(authority.DeploymentID, other.DeploymentID), "deployment_id", "duplicates runtime_authorities[%d].deployment_id", earlier)
		}
		if other, exists := cleanup[authority.DeploymentID]; exists {
			s.check(connection == other, "", "must use the same credentials and transport as cleanup_authorities entry %q", authority.DeploymentID)
		}
		validateRetainUntil(s, authority.RetainUntil)
		validateRetainedModels(s, cfg, authority.Models)
	}
}

func validateRetainedConnection(s section, cfg *Config, name string, provider ProviderConfig, connection ProviderConnection) {
	validateDeploymentID(s, "deployment_id", connection.DeploymentID)
	s.check(!sameID(connection.DeploymentID, provider.DeploymentID), "deployment_id", "must differ from the active providers.%s.deployment_id", name)
	missing := connection.missingCredentials(name)
	s.check(missing == "", "credentials", "must provide %s for the %s provider family", missing, name)
	validateTransport(s.at("transport"), cfg, connection)
}

func validateRetainUntil(s section, value string) {
	retainUntil, err := ParseProviderRuntimeAuthorityRetainUntil(value)
	if err != nil {
		s.check(false, "retain_until", "must be a canonical RFC3339 UTC timestamp: %v", err)
		return
	}
	s.check(time.Until(retainUntil) <= MaxProviderRuntimeAuthorityRetention, "retain_until", "must be no more than %s in the future", MaxProviderRuntimeAuthorityRetention)
}

func validateRetainedModels(s section, cfg *Config, models map[string]ModelConfig) {
	s.check(len(models) > 0, "models", "must not be empty")
	for name, model := range models {
		s := s.at("models.overrides").at(name)
		s.check(name != "", "", "must have a name")
		validateModel(s, cfg, model, model.SessionTTL)
		s.check(model.Modality == modality.ModalityVideo || model.Modality == modality.ModalityVoice || model.Modality == modality.ModalityAudio,
			"modality", "%q cannot be retained for continuation; only audio, streaming voice, and video are allowed", model.Modality)
		s.check(model.Modality != modality.ModalityVoice || isRealtime(model), "capabilities", "must contain streaming for continuation-only transcription")
	}
}

// validateCredentialFiles checks every credentials_file of a provider. A file
// belongs to one revision: replacing its content would change the identity behind
// a retained deployment_id.
func validateCredentialFiles(s section, profile DeploymentProfile, name string, provider ProviderConfig) {
	owners := map[string]string{}
	check := func(s section, connection ProviderConnection) {
		const key = "credentials.credentials_file"
		path := connection.CredentialsFile
		switch {
		case path == "":
		case name != "google-vertex":
			s.check(false, key, "is supported only for google-vertex")
		case strings.ContainsRune(path, 0) || !filepath.IsAbs(path) || filepath.Clean(path) != path:
			s.check(false, key, "must be a clean absolute secret-mount path")
		default:
			s.check(profile != DeploymentProduction || strings.HasPrefix(path, "/"), key, "must be an absolute POSIX secret-mount path in production")
			owner, taken := owners[path]
			s.check(!taken || owner == connection.DeploymentID, key, "must use a distinct immutable path; it is already assigned to deployment_id %q", owner)
			if !taken {
				owners[path] = connection.DeploymentID
			}
		}
	}
	check(s, provider.ProviderConnection)
	for index, authority := range provider.CleanupAuthorities {
		check(s.at(item("cleanup_authorities", index)), authority)
	}
	for index, authority := range provider.RuntimeAuthorities {
		check(s.at(item("runtime_authorities", index)), authority.ProviderConnection)
	}
}

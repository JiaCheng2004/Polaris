package config

import (
	"reflect"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestLoadReadsConnections(t *testing.T) {
	t.Setenv("RETIRED_KEY", "retired")
	retainUntil := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	cfg, warnings, problems := loadText(t, `version: 3
providers:
  openai:
    deployment_id: active
    billing: {tier: batch, deployment: us}
    credentials: {api_key: key, access_key_id: id, access_key_secret: secret, session_token: session, app_id: app, speech_api_key: speech, speech_access_token: access, project_name: name, project_id: project, location: place}
    transport: {base_url: "https://api.example.com", files_base_url: "https://files.example.com", timeout: 90s, retry: {max_attempts: 3, initial_delay: 500ms}}
    cleanup_authorities:
      - {deployment_id: cleaned, credentials: {api_key: "${RETIRED_KEY}"}, transport: {files_base_url: "https://old.example.com", timeout: 45s}}
    runtime_authorities:
      - {deployment_id: retained, retain_until: "`+retainUntil+`", credentials: {api_key: "${RETIRED_KEY}"}, transport: {base_url: "https://old.example.com", retry: {max_attempts: 2}}, models: {overrides: {film: {modality: video}}}}
    models: {overrides: {chat: {modality: chat}}}
`)
	if warnings+problems != "" {
		t.Fatal(warnings, problems)
	}
	want := ProviderConfig{
		ProviderConnection: ProviderConnection{
			DeploymentID: "active", APIKey: "key", AccessKeyID: "id", AccessKeySecret: "secret", SessionToken: "session",
			AppID: "app", SpeechAPIKey: "speech", SpeechAccessToken: "access",
			ProjectName: "name", ProjectID: "project", Location: "place",
			BaseURL: "https://api.example.com", FilesBaseURL: "https://files.example.com", Timeout: 90 * time.Second,
			Retry: RetryConfig{MaxAttempts: 3, InitialDelay: 500 * time.Millisecond},
		},
		PricingTier: "batch", PricingDeployment: "us",
		CleanupAuthorities: []ProviderCleanupAuthorityConfig{{
			DeploymentID: "cleaned", APIKey: "retired", FilesBaseURL: "https://old.example.com", Timeout: 45 * time.Second,
		}},
		RuntimeAuthorities: []ProviderRuntimeAuthorityConfig{{
			ProviderConnection: ProviderConnection{
				DeploymentID: "retained", APIKey: "retired", BaseURL: "https://old.example.com", Retry: RetryConfig{MaxAttempts: 2},
			},
			RetainUntil: retainUntil,
			Models:      map[string]ModelConfig{"film": {Modality: modality.ModalityVideo}},
		}},
		Models: map[string]ModelConfig{"chat": {Modality: modality.ModalityChat}},
	}
	if got := cfg.Providers["openai"]; !reflect.DeepEqual(got, want) {
		t.Errorf("provider = %+v\nwant       %+v", got, want)
	}
}

// Without all the credentials of its family, a provider does not serve requests.
func TestRuntimeEnabledNeedsTheCredentialsOfTheFamily(t *testing.T) {
	for family, complete := range map[string][]ProviderConnection{
		"openai":        {{APIKey: "key"}},
		"ollama":        {{}},
		"bedrock":       {{AccessKeyID: "id", AccessKeySecret: "secret", Location: "place"}},
		"google-vertex": {{ProjectID: "project", Location: "place"}},
		"bytedance": {
			{APIKey: "key"}, {AccessKeyID: "id", AccessKeySecret: "secret"},
			{SpeechAPIKey: "speech"}, {AppID: "app", SpeechAccessToken: "access"},
		},
	} {
		for _, connection := range complete {
			if !(ProviderConfig{ProviderConnection: connection}).RuntimeEnabled(family) {
				t.Errorf("%s does not serve requests with %+v", family, connection)
			}
			for index := range reflect.TypeFor[ProviderConnection]().NumField() {
				partial := connection
				field := reflect.ValueOf(&partial).Elem().Field(index)
				if field.IsZero() {
					continue
				}
				field.SetZero()
				if (ProviderConfig{ProviderConnection: partial}).RuntimeEnabled(family) {
					t.Errorf("%s serves requests with %+v", family, partial)
				}
			}
		}
	}
}

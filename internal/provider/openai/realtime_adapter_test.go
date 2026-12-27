package openai

import (
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestRealtimeAddress(t *testing.T) {
	for _, test := range []struct {
		configured, baseURL, model string
		want                       string // empty if the address is unusable
	}{
		{"", "https://api.openai.com/v1", "gpt-realtime-2.1", "wss://api.openai.com/v1/realtime?model=gpt-realtime-2.1"},
		{"", "http://127.0.0.1:8080/v1/", "gpt-realtime-2.1", "ws://127.0.0.1:8080/v1/realtime?model=gpt-realtime-2.1"},
		{" wss://eu.example.com/openai/realtime ", "https://api.openai.com/v1", "m", "wss://eu.example.com/openai/realtime?model=m"},
		{"https://eu.example.com/realtime", "", "m", "wss://eu.example.com/realtime?model=m"},
		{"http://eu.example.com/realtime", "", "m", "ws://eu.example.com/realtime?model=m"},
		{"wss://eu.example.com/realtime?api-version=1&model=old#top", "", "a b&c=d", "wss://eu.example.com/realtime?api-version=1&model=a+b%26c%3Dd"},
		{"", "", "m", ""},
		{"", "api.openai.com/v1", "m", ""},
		{"ftp://eu.example.com/realtime", "https://api.openai.com/v1", "m", ""},
		{"wss:///realtime", "https://api.openai.com/v1", "m", ""},
		{"wss://eu.example.com:port", "https://api.openai.com/v1", "m", ""},
	} {
		got, err := realtimeAddress(test.configured, test.baseURL, test.model)
		if got != test.want || (err != nil) != (test.want == "") {
			t.Errorf("realtimeAddress(%q, %q, %q) = %q, %v, want %q", test.configured, test.baseURL, test.model, got, err, test.want)
		}
	}
}

// The registry leaves out models whose adapter is nil, which has to hold for the
// interface and not only for the pointer in it.
func TestNewAudioAdapterReturnsNilForUnusableModels(t *testing.T) {
	client := NewClient(config.ProviderConfig{APIKey: "sk-openai"})
	pipeline := config.AudioPipelineConfig{ChatModel: "openai/chat", STTModel: "openai/stt", TTSModel: "openai/tts"}
	for _, test := range []struct {
		name   string
		client *Client
		cfg    config.ModelConfig
		usable bool
	}{
		{"realtime", client, config.ModelConfig{RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime"}}, true},
		{"pipeline", client, config.ModelConfig{AudioPipeline: pipeline}, true},
		{"no client", nil, config.ModelConfig{AudioPipeline: pipeline}, false},
		{"no pipeline", client, config.ModelConfig{}, false},
		{"incomplete pipeline", client, config.ModelConfig{AudioPipeline: config.AudioPipelineConfig{ChatModel: "openai/chat", STTModel: "openai/stt"}}, false},
		{"unusable address", client, config.ModelConfig{RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime", URL: "ftp://example.com"}}, false},
	} {
		if adapter := NewAudioAdapter(test.client, "openai/audio", test.cfg); (adapter != nil) != test.usable {
			t.Errorf("%s: adapter = %#v", test.name, adapter)
		}
	}
}

func TestRealtimeModel(t *testing.T) {
	client := NewClient(config.ProviderConfig{APIKey: "sk-openai"})
	for configured, want := range map[string]string{
		"":                 "wss://api.openai.com/v1/realtime?model=gpt-realtime-2.1-mini",
		" gpt-realtime-3 ": "wss://api.openai.com/v1/realtime?model=gpt-realtime-3",
	} {
		adapter := newRealtimeAdapter(client, "openai/gpt-realtime-2.1-mini", config.AudioRealtimeConfig{Model: configured})
		if got := adapter.(*realtimeAdapter).address; got != want {
			t.Errorf("address for %q = %s, want %s", configured, got, want)
		}
	}
}

func TestRealtimeSettings(t *testing.T) {
	adapter := realtimeAdapterFor(t, "https://api.openai.com/v1").(*realtimeAdapter)
	for ceiling, want := range map[int]int{-1: 0, 0: 0, 1: 1, 4096: 4096, 4097: 4096, 31999: 4096, 32000: 0, 32001: 0} {
		settings, err := adapter.settings(&modality.AudioSessionConfig{MaxOutputTokens: ceiling})
		if err != nil || settings.MaxOutputTokens != want {
			t.Errorf("ceiling of %d tokens became a limit of %d (%v), want %d", ceiling, settings.MaxOutputTokens, err, want)
		}
	}
	for _, mode := range []string{"", "manual", "server_vad"} {
		if err := adapter.ValidateConfig(&modality.AudioSessionConfig{TurnDetection: detection(mode)}); err != nil {
			t.Errorf("turn detection %q: %v", mode, err)
		}
	}
	invalid := &modality.AudioSessionConfig{TurnDetection: detection("semantic_vad")}
	if err := adapter.ValidateConfig(invalid); apiErrorCode(err) != "unsupported_turn_detection" {
		t.Errorf("ValidateConfig() = %v", err)
	}
	if session, err := adapter.Connect(t.Context(), invalid); session != nil || apiErrorCode(err) != "unsupported_turn_detection" {
		t.Errorf("Connect() = %v, %v", session, err)
	}
}

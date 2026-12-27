package bytedance

import (
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
)

// The registry leaves out models whose adapter is nil, which has to hold for the
// interface and not only for the pointer in it.
func TestNewAudioAdapterReturnsNilForUnusableModels(t *testing.T) {
	client := NewClient(config.ProviderConfig{})
	pipeline := config.AudioPipelineConfig{ChatModel: "chat", STTModel: "stt", TTSModel: "tts"}
	for _, test := range []struct {
		name   string
		client *Client
		cfg    config.ModelConfig
		usable bool
	}{
		{"realtime", client, config.ModelConfig{RealtimeSession: config.AudioRealtimeConfig{Transport: "bytedance_dialog"}}, true},
		{"pipeline", client, config.ModelConfig{AudioPipeline: pipeline}, true},
		{"no client", nil, config.ModelConfig{AudioPipeline: pipeline}, false},
		{"no pipeline", client, config.ModelConfig{}, false},
		{"incomplete pipeline", client, config.ModelConfig{AudioPipeline: config.AudioPipelineConfig{ChatModel: "chat", TTSModel: "tts"}}, false},
		{"unknown transport", client, config.ModelConfig{AudioPipeline: pipeline, RealtimeSession: config.AudioRealtimeConfig{Transport: "telepathy"}}, false},
	} {
		if adapter := NewAudioAdapter(test.client, "bytedance/audio", test.cfg); (adapter != nil) != test.usable {
			t.Errorf("%s: adapter = %#v", test.name, adapter)
		}
	}
}

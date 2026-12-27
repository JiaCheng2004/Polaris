package bytedance

import (
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/audiohelper"
)

// NewAudioAdapter returns the realtime adapter that modelCfg asks for, or nil if
// its realtime transport is unknown or its audio pipeline incomplete.
func NewAudioAdapter(client *Client, model string, modelCfg config.ModelConfig) modality.AudioAdapter {
	if client == nil {
		return nil
	}
	if strings.TrimSpace(modelCfg.RealtimeSession.Transport) != "" {
		return newRealtimeAudioAdapter(client, model, modelCfg)
	}
	pipeline, complete := audiohelper.PipelineModels("bytedance", modelCfg.AudioPipeline)
	if !complete {
		return nil
	}
	return audiohelper.NewCascadeAdapter(audiohelper.CascadeOptions{
		Model:           model,
		Pipeline:        pipeline,
		Chat:            NewChatAdapter(client, pipeline.ChatModel, ""),
		Transcribe:      NewVoiceAdapter(client, pipeline.STTModel, "").SpeechToText,
		Synthesize:      NewVoiceAdapter(client, pipeline.TTSModel, "").TextToSpeech,
		SynthesisRateHz: bytedanceSampleRate("pcm"),
	})
}

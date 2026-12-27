package openai

import (
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/audiohelper"
)

// pcmSampleRateHz is the sample rate of OpenAI's PCM audio, both in realtime
// sessions and as the "pcm" format of speech synthesis.
const pcmSampleRateHz = 24000

// NewAudioAdapter returns the realtime adapter that modelCfg asks for, or nil if
// its realtime address is unusable or its audio pipeline incomplete.
func NewAudioAdapter(client *Client, model string, modelCfg config.ModelConfig) modality.AudioAdapter {
	if client == nil {
		return nil
	}
	if strings.TrimSpace(modelCfg.RealtimeSession.Transport) == realtimeTransport {
		return newRealtimeAdapter(client, model, modelCfg.RealtimeSession)
	}
	pipeline, complete := audiohelper.PipelineModels("openai", modelCfg.AudioPipeline)
	if !complete {
		return nil
	}
	return audiohelper.NewCascadeAdapter(audiohelper.CascadeOptions{
		Model:           model,
		Pipeline:        pipeline,
		Chat:            NewChatAdapter(client, pipeline.ChatModel),
		Transcribe:      NewVoiceAdapter(client, pipeline.STTModel).SpeechToText,
		Synthesize:      NewVoiceAdapter(client, pipeline.TTSModel).TextToSpeech,
		SynthesisRateHz: pcmSampleRateHz,
	})
}

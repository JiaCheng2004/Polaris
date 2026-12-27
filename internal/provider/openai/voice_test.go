package openai

import (
	"maps"
	"net/http"
	"reflect"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func speechOf(text string) *modality.TTSRequest {
	return &modality.TTSRequest{Input: text, Voice: "nova", ResponseFormat: "wav"}
}

func TestTextToSpeech(t *testing.T) {
	t.Parallel()

	client, request := newRecordingClient(t, reply(http.StatusOK, "audio/wav", "RIFF"))
	response, err := NewVoiceAdapter(client, "openai/speech-model").TextToSpeech(t.Context(), speechOf("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if string(response.Data) != "RIFF" || response.ContentType != "audio/wav" {
		t.Errorf("response = %q %q", response.Data, response.ContentType)
	}
	if want := `{"model":"speech-model","input":"hello","voice":"nova","response_format":"wav"}`; request.path != "/v1/audio/speech" || string(request.body) != want {
		t.Errorf("request = %s %s, want %s", request.path, request.body, want)
	}
}

func TestTextToSpeechRefusesUnusableResponses(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		contentType, body, code string
	}{
		"nothing":       {"audio/wav", "", "provider_invalid_response"},
		"too large":     {"audio/wav", "12345", "provider_response_too_large"},
		"a web page":    {"text/html", "<html>", "provider_media_type_invalid"},
		"an error body": {"application/json", `{"error":{}}`, "provider_media_type_invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, _ := newRecordingClient(t, reply(http.StatusOK, tc.contentType, tc.body))
			adapter := NewVoiceAdapter(client, "openai/speech-model")
			adapter.maxAudioBytes = 4
			_, err := adapter.TextToSpeech(t.Context(), speechOf("hello"))
			wantCode(t, err, http.StatusBadGateway, tc.code)
		})
	}
}

func recordingOf(format string) *modality.STTRequest {
	temperature := 0.2
	return &modality.STTRequest{
		File: []byte("wav"), Filename: "sample.wav", ContentType: "audio/wav",
		Language: "en", ResponseFormat: format, Temperature: &temperature,
	}
}

func TestSpeechToText(t *testing.T) {
	t.Parallel()

	const (
		whisper = `{"text":"hi","language":"english","duration":3.5,"segments":[{"id":0,"start":0,"end":3.5,"text":"hi"}],"usage":{"type":"duration","seconds":4}}`
		tokens  = `{"text":"hi","usage":{"type":"tokens","input_tokens":14,"input_token_details":{"text_tokens":4,"audio_tokens":10},"output_tokens":45,"total_tokens":59}}`
		current = `{"text":"hi","languages":[{"code":"en"}],"usage":{"type":"duration","seconds":2}}`
	)
	segments := []modality.TranscriptSegment{{End: 3.5, Text: "hi"}}
	for name, tc := range map[string]struct {
		model, format, response string
		sent                    map[string]string
		want                    modality.TranscriptResponse
	}{
		"Whisper": {
			"whisper-1", "json", whisper,
			map[string]string{"response_format": "verbose_json", "timestamp_granularities[]": "segment", "language": "en"},
			modality.TranscriptResponse{Text: "hi", Language: "english", Duration: 3.5, Segments: segments, Usage: &modality.TranscriptUsage{Type: "duration", Seconds: 4}},
		},
		"captions": {
			"whisper-large-v3", "srt", `{"text":"hi","duration":3.5,"segments":[{"id":0,"start":0,"end":3.5,"text":"hi"}]}`,
			map[string]string{"response_format": "verbose_json", "timestamp_granularities[]": "segment", "language": "en"},
			modality.TranscriptResponse{Text: "hi", Duration: 3.5, Segments: segments},
		},
		"billed by tokens": {
			"other-transcriber", "text", tokens,
			map[string]string{"response_format": "json", "language": "en"},
			modality.TranscriptResponse{Text: "hi", Usage: &modality.TranscriptUsage{Type: "tokens", TranscriptTokens: &modality.TranscriptTokens{
				InputTokens: 14, InputTokenDetails: modality.TranscriptInputTokens{TextTokens: 4, AudioTokens: 10}, OutputTokens: 45, TotalTokens: 59,
			}}},
		},
		"details missing": {
			"other-transcriber", "json", `{"text":"","usage":{"type":"tokens","input_tokens":14,"output_tokens":1}}`,
			map[string]string{"response_format": "json", "language": "en"},
			modality.TranscriptResponse{Usage: &modality.TranscriptUsage{Type: "tokens", TranscriptTokens: &modality.TranscriptTokens{
				InputTokens: 14, InputTokenDetails: modality.TranscriptInputTokens{AudioTokens: 14}, OutputTokens: 1, TotalTokens: 15,
			}}},
		},
		"several languages expected": {
			"gpt-transcribe", "text", current,
			map[string]string{"response_format": "json", "languages[]": "en"},
			modality.TranscriptResponse{Text: "hi", Language: "en", Usage: &modality.TranscriptUsage{Type: "duration", Seconds: 2}},
		},
		"several languages spoken": {
			"gpt-transcribe", "json", `{"text":"hi","languages":[{"code":"en"},{"code":"fr"}],"usage":{"type":"words"}}`,
			map[string]string{"response_format": "json", "languages[]": "en"},
			modality.TranscriptResponse{Text: "hi"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, request := newRecordingClient(t, reply(http.StatusOK, "application/json", tc.response))
			response, err := NewVoiceAdapter(client, "openai/"+tc.model).SpeechToText(t.Context(), recordingOf(tc.format))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*response, tc.want) {
				t.Errorf("response = %+v, want %+v", response, tc.want)
			}
			fields, files := readForm(t, request)
			tc.sent["model"], tc.sent["temperature"] = tc.model, "0.2"
			if request.path != "/v1/audio/transcriptions" || !maps.Equal(fields, tc.sent) {
				t.Errorf("request = %s %v, want %v", request.path, fields, tc.sent)
			}
			if files["file"] != (formFile{"sample.wav", "audio/wav", "wav"}) {
				t.Errorf("file = %#v", files["file"])
			}
		})
	}
}

func TestSpeechToTextErrors(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		model, format, response, code string
		status                        int
	}{
		"no times for captions": {"gpt-transcribe", "vtt", "", "response_format_not_supported", http.StatusBadRequest},
		"malformed":             {"gpt-transcribe", "json", `{`, "provider_invalid_response", http.StatusBadGateway},
		"negative length":       {"whisper-1", "json", `{"text":"hi","duration":-1}`, "provider_invalid_response", http.StatusBadGateway},
		"negative tokens":       {"other-transcriber", "json", `{"text":"hi","usage":{"type":"tokens","output_tokens":-1}}`, "provider_invalid_response", http.StatusBadGateway},
		"reported failure":      {"whisper-1", "json", `{"error":{"message":"down","type":"server_error"}}`, "provider_server_error", http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, request := newRecordingClient(t, reply(http.StatusOK, "application/json", tc.response))
			_, err := NewVoiceAdapter(client, "openai/"+tc.model).SpeechToText(t.Context(), recordingOf(tc.format))
			wantCode(t, err, tc.status, tc.code)
			if sent := request.path != ""; sent != (tc.response != "") {
				t.Errorf("a request was sent: %t", sent)
			}
		})
	}
}

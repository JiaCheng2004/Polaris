package gateway

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const shippedManifests = "../../config/provider-manifests"

// certifiedGateway has a model for every operation, the provider manifests of a
// directory, and providers that refuse everything.
func certifiedGateway(t *testing.T, manifests string, optIn bool) (gateway http.Handler, calls *atomic.Int64) {
	t.Helper()
	calls = new(atomic.Int64)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":{"message":"No."}}`, http.StatusBadRequest)
	}))
	t.Cleanup(upstream.Close)
	model := func(kind modality.Modality, capabilities ...modality.Capability) config.ModelConfig {
		return config.ModelConfig{Modality: kind, Capabilities: capabilities, SessionTTL: time.Minute}
	}
	realtime := model(modality.ModalityAudio, modality.CapabilityAudioInput, modality.CapabilityAudioOutput)
	realtime.RealtimeSession = config.AudioRealtimeConfig{Transport: "openai_realtime"}
	cfg := goldenConfig(upstream.URL, upstream.URL)
	cfg.Security.TokenSigning = config.KeySetConfig{ActiveKeyID: "primary", Keys: map[string]string{"primary": strings.Repeat("k", 32)}}
	cfg.Manifests = config.ProviderManifestConfig{Enabled: true, Directory: manifests, AllowQuarantined: optIn, AllowPreview: optIn, AllowExperimental: optIn}
	cfg.Routing = config.RoutingConfig{}
	cfg.Providers = map[string]config.ProviderConfig{
		"openai": {APIKey: "key", BaseURL: upstream.URL, Models: map[string]config.ModelConfig{
			"chat":       model(modality.ModalityChat, modality.CapabilityStreaming, modality.CapabilityFunctionCalling),
			"embeddings": model(modality.ModalityEmbed),
			"images":     model(modality.ModalityImage, modality.CapabilityGeneration, modality.CapabilityEditing, modality.CapabilityMultiReference),
			"speech":     model(modality.ModalityVoice, modality.CapabilityTTS),
			"transcript": model(modality.ModalityVoice, modality.CapabilitySTT),
			"realtime":   realtime,
		}},
		"replicate": {APIKey: "key", BaseURL: upstream.URL, Models: map[string]config.ModelConfig{
			"owner/video": model(modality.ModalityVideo, modality.CapabilityTextToVideo),
		}},
		"bytedance": {AppID: "app", SpeechAccessToken: "token", Models: map[string]config.ModelConfig{
			"live": model(modality.ModalityVoice, modality.CapabilityStreaming),
		}},
	}
	return newGateway(t, Dependencies{Config: cfg}), calls
}

func form(t *testing.T, file string, content []byte, fields map[string]string) (body, contentType string) {
	t.Helper()
	var text bytes.Buffer
	writer := multipart.NewWriter(&text)
	part, err := writer.CreateFormFile(file, file+".wav")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(content)
	for name, value := range fields {
		_ = writer.WriteField(name, value)
	}
	_ = writer.Close()
	return text.String(), writer.FormDataContentType()
}

func sendBody(gateway http.Handler, path, contentType, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, io.NopCloser(strings.NewReader(body)))
	request.Header.Set("Content-Type", contentType)
	if contentType == "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	gateway.ServeHTTP(response, request)
	return response
}

const requestWithTools = `{"model":"openai/chat","messages":[{"role":"user","content":"ping"}],"tools":[{"type":"function","function":{"name":"now","parameters":{"type":"object"}}}]}`

// The simplest request for every operation needs the opt-in for providers that nobody has
// certified, and nothing but that.
func TestShippedManifestsDecideAboutEveryOperation(t *testing.T) {
	edit, editType := form(t, "image", tinyPNGBytes(t), map[string]string{"model": "openai/images", "prompt": "more light"})
	recording, recordingType := form(t, "file", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), map[string]string{"model": "openai/transcript"})
	const conversation = `{"model":"openai/chat","messages":[{"role":"user","content":"ping"}]`
	requests := map[string]struct{ path, contentType, body string }{
		"chat":               {"/v1/chat/completions", "", conversation + `}`},
		"chat stream":        {"/v1/chat/completions", "", conversation + `,"stream":true}`},
		"responses":          {"/v1/responses", "", `{"model":"openai/chat","input":"ping"}`},
		"messages":           {"/v1/messages", "", conversation + `,"max_tokens":5}`},
		"interaction":        {"/v1/interactions", "", `{"protocol_version":"v1","model":"openai/chat","input":[{"id":"input_1","type":"message","message":{"role":"user","content":[{"type":"input_text","text":"ping"}]}}],"output":{"modalities":["text"],"text":{"format":"text"}}}`},
		"tokens":             {"/v1/tokens/count", "", conversation + `}`},
		"embeddings":         {"/v1/embeddings", "", `{"model":"openai/embeddings","input":"ping"}`},
		"images":             {"/v1/images/generations", "", `{"model":"openai/images","prompt":"a skyline"}`},
		"image edit":         {"/v1/images/edits", editType, edit},
		"video":              {"/v1/videos", "", `{"model":"replicate/owner/video","prompt":"a skyline","duration":4}`},
		"speech":             {"/v1/audio/speech", "", `{"model":"openai/speech","input":"ping","voice":"alloy"}`},
		"transcription":      {"/v1/audio/transcriptions", recordingType, recording},
		"realtime":           {"/v1/realtime/sessions", "", `{"model":"openai/realtime"}`},
		"live transcription": {"/v1/audio/transcriptions/stream", "", `{"model":"bytedance/live"}`},
	}
	closed, calls := certifiedGateway(t, shippedManifests, false)
	open, _ := certifiedGateway(t, shippedManifests, true)
	for name, request := range requests {
		if response := sendBody(closed, request.path, request.contentType, request.body); response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"provider_operation_ineligible"`) {
			t.Errorf("%s without the opt-in = %d %s", name, response.Code, response.Body)
		}
		if response := sendBody(open, request.path, request.contentType, request.body); response.Code >= http.StatusInternalServerError {
			t.Errorf("%s with the opt-in = %d %s", name, response.Code, response.Body)
		}
	}

	// The opt-in is not one for features that the manifests do not declare.
	captions, captionsType := form(t, "file", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), map[string]string{"model": "openai/transcript", "response_format": "vtt"})
	hinted, hintedType := form(t, "file", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), map[string]string{"model": "openai/transcript", "language": "en"})
	sampled, sampledType := form(t, "file", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), map[string]string{"model": "openai/transcript", "temperature": "0"})
	masked, maskedType := form(t, "image", tinyPNGBytes(t), map[string]string{"model": "openai/images", "prompt": "more light", "mask": string(tinyPNGBytes(t))})
	for feature, request := range map[string]struct{ path, contentType, body string }{
		"function_calling":     {"/v1/chat/completions", "", requestWithTools},
		"custom_dimensions":    {"/v1/embeddings", "", `{"model":"openai/embeddings","input":"ping","dimensions":2}`},
		"reference_images":     {"/v1/images/generations", "", `{"model":"openai/images","prompt":"a skyline","reference_images":["https://example.com/a.png"]}`},
		"mask":                 {"/v1/images/edits", maskedType, masked},
		"speed_control":        {"/v1/audio/speech", "", `{"model":"openai/speech","input":"ping","voice":"alloy","speed":2}`},
		"language_hint":        {"/v1/audio/transcriptions", hintedType, hinted},
		"timed_segments":       {"/v1/audio/transcriptions", captionsType, captions},
		"sampling_temperature": {"/v1/audio/transcriptions", sampledType, sampled},
	} {
		if response := sendBody(open, request.path, request.contentType, request.body); response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "feature "+feature+" is not declared") {
			t.Errorf("%s with the opt-in = %d %s", feature, response.Code, response.Body)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("without the opt-in, the providers were called %d times", calls.Load())
	}
}

// An operator can declare a feature, as docs/PROVIDERS.md describes it.
func TestManifestsOfTheOperator(t *testing.T) {
	directory := t.TempDir()
	if err := os.CopyFS(directory, os.DirFS(shippedManifests)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "openai.manifest.json")
	manifest, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const operation = `"interactions.text.unary","models":{"family":"openai-chat-models"},"features":[`
	changed := strings.Replace(string(manifest), operation, operation+`{"feature": "function_calling", "mode": "native"},`, 1)
	if changed == string(manifest) {
		t.Fatal("the shipped manifest looks different; adapt this test")
	}
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	gateway, calls := certifiedGateway(t, directory, true)
	if response := sendBody(gateway, "/v1/chat/completions", "", requestWithTools); response.Code != http.StatusBadRequest || calls.Load() != 1 {
		t.Errorf("tools = %d %s after %d calls, want the refusal of the provider", response.Code, response.Body, calls.Load())
	}
}

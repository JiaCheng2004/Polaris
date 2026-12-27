package realtime

import (
	"reflect"
	"slices"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestInspectAudioInput(t *testing.T) {
	cfg := config.Default()
	snapshot := &gwruntime.Snapshot{Config: &cfg}
	for name, test := range map[string]struct {
		event modality.AudioClientEvent
		want  input
	}{
		"audio":    {modality.AudioClientEvent{Type: "input_audio.append", Audio: "AAAA"}, input{audio: "AAAA"}},
		"text":     {modality.AudioClientEvent{Type: "input_text", Text: "hello"}, input{text: 5}},
		"request":  {modality.AudioClientEvent{Type: "response.create", Response: &modality.AudioResponseConfig{Instructions: "Shout."}}, input{response: true, text: 6}},
		"cancel":   {modality.AudioClientEvent{Type: "response.cancel"}, input{cancel: true}},
		"settings": {modality.AudioClientEvent{Type: "session.update", Session: &modality.AudioSessionConfig{Instructions: "Sing."}}, input{text: 5}},
		"goodbye":  {modality.AudioClientEvent{Type: "session.close"}, input{close: true}},
	} {
		if got, err := inspectAudioInput(snapshot, test.event); got != test.want || err != nil {
			t.Errorf("%s: %+v, %v, want %+v", name, got, err, test.want)
		}
	}
}

func TestInspectAudioOutput(t *testing.T) {
	failure := &modality.AudioError{Type: "provider_error"}
	for name, test := range map[string]struct {
		event modality.AudioServerEvent
		want  output
	}{
		"update":     {modality.AudioServerEvent{Type: "session.updated"}, output{}},
		"start":      {modality.AudioServerEvent{Type: "response.created", ResponseID: "a"}, output{partOfResponse: true, responseID: "a"}},
		"audio":      {modality.AudioServerEvent{Type: "response.audio.delta", ResponseID: "a", Audio: "AAAA"}, output{partOfResponse: true, responseID: "a", audio: "AAAA"}},
		"text":       {modality.AudioServerEvent{Type: "response.text.delta", ResponseID: "a", Text: "hello"}, output{partOfResponse: true, responseID: "a", text: 5}},
		"transcript": {modality.AudioServerEvent{Type: "response.transcript.delta", ResponseID: "a", Transcript: "hey"}, output{partOfResponse: true, responseID: "a", text: 3}},
		"end":        {modality.AudioServerEvent{Type: "response.completed", ResponseID: "a"}, output{partOfResponse: true, responseID: "a", last: true}},
		"failure":    {modality.AudioServerEvent{Type: "error", ResponseID: "a", Error: failure}, output{responseID: "a", last: true, failure: failure}},
		"refusal":    {modality.AudioServerEvent{Type: "error", Error: failure, ResponseRefused: true}, output{last: true, refused: true, failure: failure}},
	} {
		if got := inspectAudioOutput(&test.event); got != test.want {
			t.Errorf("%s: %+v, want %+v", name, got, test.want)
		}
	}
	for source, usage := range map[modality.TokenCountSource]modality.AudioUsage{
		modality.TokenCountSourceProviderReported: {OutputAudioTokens: 3},
		modality.TokenCountSourceUnavailable:      {},
	} {
		event := modality.AudioServerEvent{Type: "response.completed", ResponseID: "a", Usage: &usage}
		if seen := inspectAudioOutput(&event); seen.usage != event.Usage || event.Usage.Source != source {
			t.Errorf("the client gets %+v, want source %s", event.Usage, source)
		}
	}
}

// Providers are certified for the features that a session uses, not in general.
func TestWantedFeatures(t *testing.T) {
	no := false
	spoken := func(mode string) []string {
		return wantedAudio(&modality.AudioSessionConfig{TurnDetection: &modality.TurnDetectionConfig{Mode: mode}}).Features
	}
	if got := spoken("manual"); got != nil {
		t.Errorf("manual turns need %q", got)
	}
	if got := spoken("server_vad"); !slices.Equal(got, []string{"server_turn_detection"}) {
		t.Errorf("automatic turns need %q", got)
	}

	cfg := modality.StreamingTranscriptionSessionConfig{Model: "m", Language: "en", InterimResults: &no}
	if err := completeTranscription(nil, &cfg); err != nil {
		t.Fatal(err)
	}
	if got := wantedTranscription(&cfg).Features; !reflect.DeepEqual(got, []string{"language_hint", "utterance_segments"}) {
		t.Errorf("features = %q", got)
	}
	cfg = modality.StreamingTranscriptionSessionConfig{Model: "m", ReturnUtterances: &no}
	if err := completeTranscription(nil, &cfg); err != nil {
		t.Fatal(err)
	}
	if got := wantedTranscription(&cfg).Features; !reflect.DeepEqual(got, []string{"interim_results"}) {
		t.Errorf("features = %q", got)
	}
}

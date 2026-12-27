package audiohelper

import (
	"errors"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestUnfinishedResponsesNeverLookCompleted(t *testing.T) {
	failure := apierror.NewError(429, "rate_limit_error", "provider_rate_limit", "", "Try again later.")
	for _, test := range []struct {
		event                modality.AudioServerEvent
		wantType, wantReason string
	}{
		{ResponseFailed("resp_1", failure), "rate_limit_error", "provider_rate_limit"},
		{ResponseCancelled("resp_1", "turn_detected"), "response_cancelled", "turn_detected"},
		{ResponseCancelled("resp_1", ""), "response_cancelled", "response_cancelled"},
		{ResponseIncomplete("resp_1", "max_output_tokens"), "response_incomplete", "max_output_tokens"},
		{ResponseIncomplete("resp_1", ""), "response_incomplete", "response_incomplete"},
	} {
		if test.event.Type != modality.AudioServerEventError || test.event.ResponseID != "resp_1" {
			t.Fatalf("event = %+v", test.event)
		}
		if got := test.event.Error; got.Type != test.wantType || got.Code != test.wantReason || got.Message == "" {
			t.Fatalf("error = %+v", got)
		}
	}
}

func TestErrorEventHidesInternalErrors(t *testing.T) {
	event := ErrorEvent(errors.New("dial tcp 10.0.0.7:443: connection refused"))
	if event.Error.Type != "internal_error" || event.Error.Message != "An internal error occurred." {
		t.Fatalf("error = %+v", event.Error)
	}
}

func TestDecodeAudio(t *testing.T) {
	if pcm, err := DecodeAudio(" AQI= "); err != nil || string(pcm) != "\x01\x02" {
		t.Fatalf("DecodeAudio() = %v, %v", pcm, err)
	}
	for encoded, want := range map[string]string{"": "missing_audio", "  ": "missing_audio", "not base64": "invalid_audio"} {
		if _, err := DecodeAudio(encoded); errorCode(err) != want {
			t.Fatalf("DecodeAudio(%q) = %v, want %s", encoded, err, want)
		}
	}
}

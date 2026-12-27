package openai

import (
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestParseRealtimeEventKeepsWhitespace(t *testing.T) {
	for _, test := range []struct {
		message string
		want    modality.AudioServerEvent
	}{
		{`{"type":"response.output_text.delta","response_id":"r","delta":" there "}`, modality.AudioServerEvent{Type: "response.text.delta", ResponseID: "r", Text: " there "}},
		{`{"type":"response.output_text.delta","response_id":"r","delta":"\n"}`, modality.AudioServerEvent{Type: "response.text.delta", ResponseID: "r", Text: "\n"}},
		{`{"type":"response.output_text.done","response_id":"r","text":"Hi there \n"}`, modality.AudioServerEvent{Type: "response.text.done", ResponseID: "r", Text: "Hi there \n"}},
		{`{"type":"response.output_audio_transcript.delta","response_id":"r","delta":" there"}`, modality.AudioServerEvent{Type: "response.transcript.delta", ResponseID: "r", Transcript: " there"}},
		{`{"type":"response.output_audio_transcript.done","response_id":"r","transcript":"Hi there "}`, modality.AudioServerEvent{Type: "response.transcript.done", ResponseID: "r", Transcript: "Hi there "}},
		{`{"type":"response.audio_transcript.delta","response_id":"r","delta":" beta "}`, modality.AudioServerEvent{Type: "response.transcript.delta", ResponseID: "r", Transcript: " beta "}},
		{`{"type":"response.text.delta","response_id":"r","delta":" beta "}`, modality.AudioServerEvent{Type: "response.text.delta", ResponseID: "r", Text: " beta "}},
	} {
		event, err := parseRealtimeEvent([]byte(test.message))
		if err != nil || event.AudioServerEvent != test.want {
			t.Errorf("%s = %+v, %v", test.message, event, err)
		}
	}
}

func TestParseRealtimeEventTranslatesLifecycle(t *testing.T) {
	for message, want := range map[string]modality.AudioServerEvent{
		`{"type":"session.updated","session":{"voice":5}}`:                                               {Type: "session.updated"},
		`{"type":"input_audio_buffer.committed","item_id":"i"}`:                                          {Type: "input_audio.committed"},
		`{"type":"response.created","response":{"id":"r","status":"in_progress","status_details":null}}`: {Type: "response.created", ResponseID: "r"},
		`{"type":"response.output_audio.done","response_id":"r"}`:                                        {Type: "response.audio.done", ResponseID: "r"},
	} {
		event, err := parseRealtimeEvent([]byte(message))
		if err != nil || event.AudioServerEvent != want {
			t.Errorf("%s = %+v, %v", message, event, err)
		}
	}
}

func TestParseRealtimeEventReadsTheVoiceOfAResponse(t *testing.T) {
	event, err := parseRealtimeEvent([]byte(`{"type":"response.created","response":{"id":"r","audio":{"output":{"format":{"type":"audio/pcm","rate":24000},"voice":"marin"}}}}`))
	if err != nil || event.voice != "marin" {
		t.Fatalf("event = %+v, %v", event, err)
	}
}

func TestParseRealtimeEventSkipsWhatDoesNotConcernClients(t *testing.T) {
	for _, message := range []string{
		`{"type":"session.created","session":{}}`,
		`{"type":"rate_limits.updated","rate_limits":[]}`,
		`{"type":"input_audio_buffer.speech_started","audio_start_ms":5}`,
		`{"type":"response.function_call_arguments.delta","response_id":7,"delta":{"unexpected":"object"}}`,
	} {
		if event, err := parseRealtimeEvent([]byte(message)); event != nil || err != nil {
			t.Errorf("%s = %+v, %v", message, event, err)
		}
	}
}

func TestParseRealtimeEventRefusesMalformedMessages(t *testing.T) {
	for _, message := range []string{
		``, `not json`, `[]`, `"text"`, `null`, `{}`, `{"type":5}`,
		`{"type":"response.output_text.delta","response_id":"r","delta":5}`,
		`{"type":"response.output_text.delta","delta":"no response"}`,
		`{"type":"response.output_audio.delta","response_id":"r","delta":"%%%"}`,
		`{"type":"response.created"}`,
		`{"type":"response.created","response":{}}`,
		`{"type":"response.done"}`,
		`{"type":"response.done","response":{"status":"completed"}}`,
		`{"type":"response.done","response":{"id":"r","status":"completed","usage":{"input_tokens":-1}}}`,
		`{"type":"response.done","response":{"id":"r","status":"completed","usage":{"output_token_details":{"audio_tokens":-3}}}}`,
		`{"type":"response.done","response":{"id":"r","status":"completed","usage":{"input_tokens":1.5}}}`,
		`{"type":"response.done","response":{"id":"r","status":"completed","usage":{"input_tokens":9223372036854775807,"output_tokens":1}}}`,
		`{"type":"response.done","response":{"id":"r","status":"completed","usage":{"input_tokens":99999999999999999999}}}`,
		`{"type":"error"}`,
	} {
		if event, err := parseRealtimeEvent([]byte(message)); event != nil || apiErrorCode(err) != "provider_invalid_response" {
			t.Errorf("%s = %+v, %v", message, event, err)
		}
	}
}

func TestResponseDoneCompletesOnlyCompletedResponses(t *testing.T) {
	for _, test := range []struct {
		response             string
		wantType             string
		wantKind, wantReason string
	}{
		{`"status":"completed"`, "response.completed", "", ""},
		{`"status":"cancelled","status_details":{"type":"cancelled","reason":"client_cancelled"}`, "error", "response_cancelled", "client_cancelled"},
		{`"status":"cancelled","status_details":{"type":"cancelled","reason":"turn_detected"}`, "error", "response_cancelled", "turn_detected"},
		{`"status":"cancelled"`, "error", "response_cancelled", "response_cancelled"},
		{`"status":"incomplete","status_details":{"type":"incomplete","reason":"max_output_tokens"}`, "error", "response_incomplete", "max_output_tokens"},
		{`"status":"incomplete","status_details":{"type":"incomplete","reason":"content_filter"}`, "error", "response_incomplete", "content_filter"},
		{`"status":"failed","status_details":{"type":"failed","error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`, "error", "rate_limit_error", "rate_limit_exceeded"},
		{`"status":"failed","status_details":{"type":"failed","error":{"type":"insufficient_quota","code":"insufficient_quota","message":"You exceeded your current quota"}}`, "error", "rate_limit_error", "quota_exceeded"},
		{`"status":"failed","status_details":{"type":"failed","error":{"type":"server_error","code":500}}`, "error", "provider_error", "provider_server_error"},
		{`"status":"failed"`, "error", "provider_error", "provider_stream_error"},
		{`"status":"in_progress"`, "error", "provider_error", "provider_invalid_response"},
		{`"status":"paused"`, "error", "provider_error", "provider_invalid_response"},
		{`"status":null`, "error", "provider_error", "provider_invalid_response"},
	} {
		event, err := parseRealtimeEvent([]byte(`{"type":"response.done","response":{"id":"r","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5},` + test.response + `}}`))
		if err != nil {
			t.Errorf("%s: %v", test.response, err)
			continue
		}
		if event.Type != test.wantType || event.ResponseID != "r" || !event.done {
			t.Errorf("%s = %+v", test.response, event)
		}
		if test.wantKind != "" && (event.Error == nil || event.Error.Type != test.wantKind || event.Error.Code != test.wantReason) {
			t.Errorf("%s: error = %+v", test.response, event.Error)
		}
		if event.Usage == nil || event.Usage.TotalTokens != 5 {
			t.Errorf("%s: usage = %+v", test.response, event.Usage)
		}
	}
}

func TestParseRealtimeErrorNamesTheRefusedCommand(t *testing.T) {
	for _, test := range []struct {
		message, wantCommand, wantCode string
	}{
		{`{"type":"error","error":{"type":"invalid_request_error","code":"input_audio_buffer_commit_empty","message":"buffer too small","event_id":"input_audio_buffer.commit#4"}}`, commandCommitAudio, "input_audio_buffer_commit_empty"},
		{`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","message":"unknown voice","param":"session.audio.output.voice","event_id":"session.open"}}`, openSessionID, "invalid_value"},
		{`{"type":"error","error":{"type":"invalid_request_error","code":"response_cancel_not_active","message":"no active response"}}`, commandCancelResponse, "response_cancel_not_active"},
		{`{"type":"error","error":{"type":"server_error","code":null,"message":"internal host db-7 is down","event_id":null}}`, "", "provider_server_error"},
		{`{"type":"error","error":{"type":"server_error","code":503}}`, "", "provider_server_error"},
		{`{"type":"error","error":"something broke"}`, "", "provider_stream_error"},
	} {
		event, err := parseRealtimeEvent([]byte(test.message))
		if err != nil {
			t.Errorf("%s: %v", test.message, err)
			continue
		}
		if event.command != test.wantCommand || event.Error.Code != test.wantCode || event.failure == nil || event.done {
			t.Errorf("%s = %+v, error %+v", test.message, event, event.Error)
		}
		if event.Error.Type != "invalid_request_error" && event.Error.Message == "internal host db-7 is down" {
			t.Errorf("%s reveals what only operators may see", test.message)
		}
	}
}

func TestRealtimeUsage(t *testing.T) {
	for _, test := range []struct {
		usage string
		want  *modality.AudioUsage
	}{
		{`null`, nil},
		{`{}`, nil},
		{`{"input_tokens":10,"output_tokens":7,"total_tokens":17,"input_token_details":{"audio_tokens":6,"cached_tokens":2,"cached_tokens_details":{"audio_tokens":1}},"output_token_details":{"audio_tokens":4}}`,
			&modality.AudioUsage{InputAudioTokens: 6, InputTextTokens: 4, CachedAudioTokens: 1, CachedTextTokens: 1, OutputAudioTokens: 4, OutputTextTokens: 3, TotalTokens: 17, Source: "provider_reported"}},
		{`{"input_tokens":10,"output_tokens":7}`,
			&modality.AudioUsage{InputTextTokens: 10, OutputTextTokens: 7, TotalTokens: 17, Source: "provider_reported"}},
		{`{"input_tokens":1,"input_token_details":{"audio_tokens":3,"cached_tokens":9,"cached_tokens_details":{"audio_tokens":8}},"output_token_details":null}`,
			&modality.AudioUsage{InputAudioTokens: 3, CachedAudioTokens: 3, CachedTextTokens: 6, TotalTokens: 1, Source: "provider_reported"}},
	} {
		event, err := parseRealtimeEvent([]byte(`{"type":"response.done","response":{"id":"r","status":"completed","usage":` + test.usage + `}}`))
		if err != nil {
			t.Errorf("%s: %v", test.usage, err)
			continue
		}
		if (event.Usage == nil) != (test.want == nil) || event.Usage != nil && *event.Usage != *test.want {
			t.Errorf("%s = %+v, want %+v", test.usage, event.Usage, test.want)
		}
	}
}

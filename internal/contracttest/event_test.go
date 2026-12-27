package contracttest

import (
	"strings"
	"testing"
)

func TestEvent(t *testing.T) {
	for _, event := range []struct{ schema, message string }{
		{"AudioServerEvent", `{"type":"response.audio.delta","event_id":"evt_1","response_id":"a","audio":"AAAA"}`},
		{"AudioClientEvent", `{"type":"session.update","session":{"turn_detection":{"mode":"manual"}}}`},
		{"StreamingTranscriptionServerEvent", `{"type":"transcript.completed","event_id":"evt_1","transcript":{"text":"Hello."}}`},
	} {
		if err := Event(event.schema, []byte(event.message)); err != nil {
			t.Error(err)
		}
	}
	for want, event := range map[string]struct{ schema, message string }{
		"additional properties 'text'": {"AudioServerEvent", `{"type":"response.audio.delta","event_id":"evt_1","response_id":"a","audio":"AAAA","text":"a"}`},
		"missing property 'audio'":     {"AudioClientEvent", `{"type":"input_audio.append"}`},
		"turn_detection/mode":          {"AudioClientEvent", `{"type":"session.update","session":{"turn_detection":{"mode":"telepathy"}}}`}, // described in the HTTP contract
		"missing property 'text'":      {"StreamingTranscriptionServerEvent", `{"type":"transcript.completed","event_id":"evt_1","transcript":{}}`},
		"unexpected EOF":               {"AudioServerEvent", `{`},
		"the schema at":                {"NoSuchEvent", `{}`},
	} {
		if err := Event(event.schema, []byte(event.message)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", event.message, err, want)
		}
	}
}

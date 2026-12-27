package media

import (
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestSpeak(t *testing.T) {
	for contentType, want := range map[string]string{
		"audio/pcm;rate=24000":     "audio/pcm;rate=24000",
		"application/octet-stream": "audio/pcm",
	} {
		g := newGateway(t, replies(contentType, "sound"))
		response := g.post("/v1/audio/speech", `{"model":"openai/speaker","input":"Grüße","voice":" Nova ","response_format":"pcm","speed":1.5}`)
		wantBody(t, response, want, "sound")
		if sent := string(g.sent[0].body); sent != `{"model":"speaker","input":"Grüße","voice":" Nova ","response_format":"pcm","speed":1.5}` {
			t.Errorf("OpenAI got %s", sent)
		}
		g.wantCost("speech", 50_000, 50_000)
		if o := g.outcome; o.Characters != 5 || o.Modality != modality.ModalityVoice || response.Header().Get("X-Polaris-Cache") != "bypass" {
			t.Errorf("outcome = %+v, %v", o, response.Header())
		}
	}

	g := newGateway(t, replies("audio/mpeg", "sound"))
	for body, want := range map[string][2]string{
		`{"input":"x","voice":"nova"}`:                                                   {"missing_model", "model"},
		`{"model":"openai/speaker","voice":"nova"}`:                                      {"missing_input", "input"},
		`{"model":"openai/speaker","input":"x"}`:                                         {"missing_voice", "voice"},
		`{"model":"openai/speaker","input":"x","voice":"sage"}`:                          {"unknown_voice", "voice"},
		`{"model":"openai/speaker","input":"x","voice":"nova","response_format":"midi"}`: {"invalid_response_format", "response_format"},
		`{"model":"openai/speaker","input":"x","voice":"nova","speed":0.2}`:              {"invalid_speed", "speed"},
		`{"model":"openai/speaker","input":"x","voice":"nova","speed":4.1}`:              {"invalid_speed", "speed"},
		`{"model":"openai/whisper-test","input":"x","voice":"nova"}`:                     {"capability_missing", "model"},
	} {
		wantRefusal(t, body, g.post("/v1/audio/speech", body), http.StatusBadRequest, want[0], want[1])
	}
	if len(g.sent) != 0 {
		t.Error("a refused request was sent to OpenAI")
	}
	for _, speed := range []string{"", `,"speed":0.25`, `,"speed":4`} {
		wantBody(t, g.post("/v1/audio/speech", `{"model":"openai/speaker","input":"x","voice":"nova"`+speed+`}`), "audio/mpeg", "sound")
	}
}

const (
	timed    = `{"text":"Hi. Bye.","language":"english","duration":3.2,"segments":[{"id":0,"start":0,"end":1.5,"text":" Hi."},{"id":1,"start":1.5,"end":3.2,"text":" Bye."}],"usage":{"type":"duration","seconds":4}}`
	byTokens = `{"text":"Hi.","usage":{"type":"tokens","input_tokens":30,"input_token_details":{"text_tokens":10,"audio_tokens":20},"output_tokens":5,"total_tokens":35}}`
)

func TestTranscribe(t *testing.T) {
	recording := upload{"file", "a.wav", "audio/wav", "RIFF"}
	for name, test := range map[string]struct {
		model, format, reply, contentType, answer string
		paid                                      int64
	}{
		"JSON": {
			"whisper-test", "", timed, "application/json; charset=utf-8",
			`{"text":"Hi. Bye.","language":"english","duration":3.2,"segments":[{"id":0,"start":0,"end":1.5,"text":" Hi."},{"id":1,"start":1.5,"end":3.2,"text":" Bye."}],"usage":{"type":"duration","seconds":4}}`, 400_000,
		},
		"billed by tokens": {
			"transcriber", "json", byTokens, "application/json; charset=utf-8", byTokens, 10*2_500 + 20*6_000 + 5*10_000,
		},
		"text":               {"transcriber", "text", byTokens, "text/plain; charset=utf-8", "Hi.", 10*2_500 + 20*6_000 + 5*10_000},
		"length only":        {"whisper-test", "text", `{"text":"Hi.","duration":3}`, "text/plain; charset=utf-8", "Hi.", 300_000},
		"nothing reported":   {"whisper-test", "text", `{"text":"Hi."}`, "text/plain; charset=utf-8", "Hi.", unknownCost},
		"silence":            {"whisper-test", "srt", `{"text":"","duration":3}`, "application/x-subrip; charset=utf-8", "", 300_000},
		"captions":           {"whisper-test", "srt", timed, "application/x-subrip; charset=utf-8", "1\n00:00:00,000 --> 00:00:01,500\nHi.\n\n2\n00:00:01,500 --> 00:00:03,200\nBye.\n\n", 400_000},
		"captions of a page": {"whisper-test", "vtt", timed, "text/vtt; charset=utf-8", "WEBVTT\n\n00:00:00.000 --> 00:00:01.500\nHi.\n\n00:00:01.500 --> 00:00:03.200\nBye.\n\n", 400_000},
	} {
		g := newGateway(t, replies("application/json", test.reply))
		fields := map[string]string{"model": "openai/" + test.model, "language": " en ", "temperature": "0.2", "routing": `{"providers":["openai"]}`}
		if test.format != "" {
			fields["response_format"] = test.format
		}
		wantBody(t, g.form("/v1/audio/transcriptions", fields, recording), test.contentType, test.answer)
		g.wantCost(name, unknownCost, test.paid)
		if tokens := test.reply == byTokens; tokens != (g.outcome.TokenSource == modality.TokenCountSourceProviderReported) {
			t.Errorf("%s: outcome = %+v", name, g.outcome)
		}
		if sent, files := g.lastForm(); sent["language"] != "en" || sent["temperature"] != "0.2" || files["file"] != recording {
			t.Errorf("%s: OpenAI got %v and %+v", name, sent, files)
		}
	}

	g := newGateway(t, replies("application/json", `{"text":"Hi.","duration":3}`))
	for _, format := range []string{"srt", "vtt"} {
		wantRefusal(t, format+" without times", g.form("/v1/audio/transcriptions", map[string]string{"model": "openai/whisper-test", "response_format": format}, recording),
			http.StatusBadGateway, "provider_invalid_response", "")
		g.wantCost(format+" without times", unknownCost, unknownCost)
		if o := g.outcome; o.StatusCode != http.StatusBadGateway {
			t.Errorf("outcome = %+v", o)
		}
	}
	for _, temperature := range []string{"0", "1"} {
		if response := g.form("/v1/audio/transcriptions", map[string]string{"model": "openai/whisper-test", "temperature": temperature}, recording); response.Code != http.StatusOK {
			t.Errorf("temperature %s: %d: %s", temperature, response.Code, response.Body)
		}
	}
}

func TestTranscribeRefusals(t *testing.T) {
	g := newGateway(t, replies("application/json", timed))
	recording := upload{"file", "a.wav", "audio/wav", "RIFF"}
	for name, test := range map[string]struct {
		fields      map[string]string
		files       []upload
		code, param string
	}{
		"no model":        {nil, []upload{recording}, "missing_model", "model"},
		"no file":         {map[string]string{"model": "openai/whisper-test"}, nil, "missing_file", "file"},
		"empty file":      {map[string]string{"model": "openai/whisper-test"}, []upload{{"file", "a.wav", "", ""}}, "missing_file", "file"},
		"another format":  {map[string]string{"model": "openai/whisper-test"}, []upload{{"file", "a.aiff", "", "FORM"}}, "unsupported_audio_format", "file"},
		"unknown content": {map[string]string{"model": "openai/whisper-test"}, []upload{{"file", "blob", "", "text"}}, "unsupported_audio_format", "file"},
		"answer format":   {map[string]string{"model": "openai/whisper-test", "response_format": "verbose_json"}, []upload{recording}, "invalid_response_format", "response_format"},
		"no captions":     {map[string]string{"model": "openai/transcriber", "response_format": "srt"}, []upload{recording}, "response_format_not_supported", "response_format"},
		"no number":       {map[string]string{"model": "openai/whisper-test", "temperature": "warm"}, []upload{recording}, "invalid_temperature", "temperature"},
		"not a number":    {map[string]string{"model": "openai/whisper-test", "temperature": "NaN"}, []upload{recording}, "invalid_temperature", "temperature"},
		"too hot":         {map[string]string{"model": "openai/whisper-test", "temperature": "1.1"}, []upload{recording}, "invalid_temperature", "temperature"},
		"too cold":        {map[string]string{"model": "openai/whisper-test", "temperature": "-0.1"}, []upload{recording}, "invalid_temperature", "temperature"},
		"routing":         {map[string]string{"model": "openai/whisper-test", "routing": `{"vendor":"x"}`}, []upload{recording}, "invalid_routing", "routing"},
		"a prompt":        {map[string]string{"model": "openai/whisper-test", "prompt": "x"}, []upload{recording}, "unknown_multipart_field", "prompt"},
		"another ability": {map[string]string{"model": "openai/speaker"}, []upload{recording}, "capability_missing", "model"},
	} {
		wantRefusal(t, name, g.form("/v1/audio/transcriptions", test.fields, test.files...), http.StatusBadRequest, test.code, test.param)
	}
	if len(g.sent) != 0 {
		t.Error("a refused recording was sent to OpenAI")
	}
	for _, paid := range g.budget.settled {
		if paid != 0 {
			t.Errorf("a refusal cost %d", paid)
		}
	}
}

// A recording of a browser has no file name, by which providers go.
func TestRecordingsWithoutAName(t *testing.T) {
	for content, want := range map[string]string{
		"RIFF\x24\x00\x00\x00WAVEfmt ": "wav",
		"\x1a\x45\xdf\xa3\x9f":         "webm",
		"ID3\x04":                      "mp3",
		"\xff\xfb\x90\x44":             "mp3",
	} {
		g := newGateway(t, replies("application/json", timed))
		response := g.form("/v1/audio/transcriptions", map[string]string{"model": "openai/whisper-test"}, upload{"file", "blob", "", content})
		if response.Code != http.StatusOK {
			t.Errorf("%q: %d: %s", content, response.Code, response.Body)
			continue
		}
		if _, files := g.lastForm(); files["file"].name != "recording."+want || files["file"].content != content {
			t.Errorf("%q: OpenAI got %+v, want %s", content, files, want)
		}
	}
	for content, want := range map[string]string{
		"fLaC\x00":                     "flac",
		"OggS\x00":                     "ogg",
		"\x00\x00\x00\x1cftypM4A \x00": "m4a",
		"\x00\x00\x00\x1cftypisom":     "mp4",
		"\xff\xf1\x50":                 "", // AAC in ADTS
		"RIFF\x24\x00\x00\x00AVI ":     "",
		"\xff":                         "",
		"":                             "",
	} {
		if got := audioFormat([]byte(content)); got != want {
			t.Errorf("audioFormat(%q) = %q, want %q", content, got, want)
		}
	}
}

func TestCaptions(t *testing.T) {
	segments := []modality.TranscriptSegment{
		{Start: -1, End: 0.0004, Text: " a\n\nb --> <c> & d "},
		{Start: 1, End: 2, Text: " \n"},
		{Start: 3723.0456, End: 3000, Text: "back"},
		{Start: 360_000, End: 360_000.9996, Text: "late"},
	}
	if got, want := string(subRip(segments)), "1\n00:00:00,000 --> 00:00:00,000\na b -> <c> & d\n\n"+
		"2\n01:02:03,046 --> 01:02:03,046\nback\n\n3\n100:00:00,000 --> 100:00:01,000\nlate\n\n"; got != want {
		t.Errorf("subRip() = %q, want %q", got, want)
	}
	if got, want := string(webVTT(segments)), "WEBVTT\n\n00:00:00.000 --> 00:00:00.000\na b --&gt; &lt;c&gt; &amp; d\n\n"+
		"01:02:03.046 --> 01:02:03.046\nback\n\n100:00:00.000 --> 100:00:01.000\nlate\n\n"; got != want {
		t.Errorf("webVTT() = %q, want %q", got, want)
	}
	if got := string(webVTT(nil)); got != "WEBVTT\n\n" {
		t.Errorf("webVTT(nil) = %q", got)
	}
}

package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/gorilla/websocket"
)

// imitation answers like OpenAI with a model that knows the questions of this package, and like
// Replicate. With nonsense, the answers have the right form but are wrong.
type imitation struct {
	nonsense bool
}

func TestSmokeChecksWithAnImitation(t *testing.T) {
	g := startGateway(t, imitation{}.replace(t))
	checks := slices.DeleteFunc(smokeChecks(t, g), func(check liveCheck) bool {
		return !strings.HasPrefix(check.name, "openai-") && check.name != "replicate-video"
	})
	if len(checks) != 12 {
		t.Errorf("there are %d checks for OpenAI and Replicate", len(checks))
	}
	t.Setenv("IMITATION_PROVIDER_REPLICATE", "1")
	runSmoke(t, g, suite{prefix: "IMITATION_", strict: true}, checks)
}

func TestSmokeChecksNoticeNonsense(t *testing.T) {
	g := startGateway(t, imitation{nonsense: true}.replace(t))
	for _, check := range smokeChecks(t, g) {
		if strings.HasPrefix(check.name, "openai-") {
			if err := check.run(t.Context(), g); err == nil {
				t.Errorf("%s accepts nonsense", check.name)
			}
		}
	}
}

func TestLoadCheckWithAnImitation(t *testing.T) {
	t.Setenv("POLARIS_LOAD_CHAT_REPEATS", "3")
	t.Setenv("POLARIS_LOAD_BURST_PARALLEL", "10")
	t.Setenv("POLARIS_LOAD_VIDEO_JOBS", "0")
	g := startGateway(t, imitation{}.replace(t))
	report := runLoad(t, g, suite{prefix: "IMITATION_"})
	for _, want := range []string{
		"| one after the other | passed | 6 |", "| from the cache | passed | 4 |", "| at the same time | passed | 10 |",
		"| realtime sessions | passed | 5 |", "| videos | skipped | 0 |",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
}

// replace points OpenAI and Replicate to the imitation. The other providers lose their
// credentials, which the environment of whoever runs the tests may have.
func (i imitation) replace(t *testing.T) func(*config.Config) {
	t.Helper()
	server := httptest.NewServer(i)
	t.Cleanup(server.Close)
	return func(cfg *config.Config) {
		forLoad(cfg)
		for name, settings := range cfg.Providers {
			settings.ProviderConnection = config.ProviderConnection{}
			if name == "openai" || name == "replicate" {
				settings.APIKey, settings.BaseURL = "key", server.URL+"/v1"
			}
			cfg.Providers[name] = settings
		}
	}
}

func (i imitation) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	content, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	request, answer := string(content), ""
	switch r.URL.Path {
	case "/v1/chat/completions":
		if strings.Contains(request, `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":`+quote(i.answer(request))+`}}]}`+"\n\n"+
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n"+
				`data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":1,"total_tokens":10}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		answer = `{"choices":[{"message":{"role":"assistant","content":` + quote(i.answer(request)) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":1,"total_tokens":10}}`
	case "/v1/responses":
		output := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":` + quote(i.answer(request)) + `}]}`
		if !i.nonsense && strings.Contains(request, `"tools"`) && !strings.Contains(request, "function_call_output") {
			output = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Paris\"}"}`
		}
		answer = `{"status":"completed","output":[` + output + `],"usage":{"input_tokens":9,"output_tokens":1,"total_tokens":10}}`
	case "/v1/embeddings":
		answer = `{"data":[{"index":0,"embedding":[0.5,0.5]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`
		if i.nonsense {
			answer = `{"data":[]}`
		}
	case "/v1/images/generations":
		answer = `{"data":[{"b64_json":"iVBORw0KGgo="}]}`
		if i.nonsense {
			answer = `{"data":[]}`
		}
	case "/v1/audio/transcriptions":
		heard := ""
		if strings.Contains(request, `filename="recording.wav"`) && strings.Contains(request, "WAVEfmt ") {
			heard = sentence
		}
		answer = `{"text":` + quote(heard) + `}`
	case "/v1/realtime":
		i.converse(w, r)
		return
	case "/v1/models/google/veo-3.1-fast":
		answer = `{"latest_version":{"openapi_schema":{"components":{"schemas":{"Input":{"properties":{"prompt":{},"duration":{},"aspect_ratio":{},"resolution":{}}}}}}}}`
	case "/v1/models/google/veo-3.1-fast/predictions", "/v1/predictions/p1":
		answer = `{"id":"p1","status":"processing","output":null}`
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, answer)
}

var (
	attachedFile  = regexp.MustCompile(`data:[a-z/-]+;base64,([A-Za-z0-9+/=]+)`)
	codeWordOfAll = regexp.MustCompile(`The code word is (\w+)`)
)

// answer is what the model says. It has to look into the attached file for some answers.
func (i imitation) answer(request string) string {
	var file []byte
	if match := attachedFile.FindStringSubmatch(request); match != nil {
		file, _ = base64.StdEncoding.DecodeString(match[1])
	}
	switch {
	case i.nonsense:
		return "I like turtles."
	case strings.Contains(request, "dense fog"):
		return "Fog lies over Paris."
	case strings.Contains(request, "17 times 23"):
		return "391"
	case strings.Contains(request, "JSON object"):
		return `{"answer": "Lighthouse"}`
	case strings.Contains(request, "Which color"):
		if picture, err := png.Decode(bytes.NewReader(file)); err == nil {
			return colorName(picture)
		}
	case strings.Contains(request, "Which code word"):
		if match := codeWordOfAll.FindSubmatch(file); match != nil {
			return string(match[1])
		}
	case strings.Contains(request, "Reply with the word lighthouse only."):
		return "Lighthouse"
	}
	return "I do not understand the question."
}

func colorName(picture image.Image) string {
	if red, green, blue, _ := picture.At(9, 9).RGBA(); red > 2*(green+blue) {
		return "Red."
	}
	return "Another color."
}

// converse answers in a realtime session with a short sound.
func (i imitation) converse(w http.ResponseWriter, r *http.Request) {
	socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = socket.Close() }()
	send := func(events ...string) {
		for _, event := range events {
			_ = socket.WriteMessage(websocket.TextMessage, []byte(event))
		}
	}
	send(`{"type":"session.created","session":{}}`)
	for {
		var command struct {
			Type string `json:"type"`
		}
		if err := socket.ReadJSON(&command); err != nil {
			return
		}
		switch command.Type {
		case "session.update":
			send(`{"type":"session.updated","session":{}}`)
		case "response.create":
			said := sentence
			if i.nonsense {
				said = "I like turtles."
			}
			send(`{"type":"response.created","response":{"id":"r","status":"in_progress"}}`,
				`{"type":"response.output_audio.delta","response_id":"r","delta":"`+base64.StdEncoding.EncodeToString(make([]byte, 4800))+`"}`,
				`{"type":"response.output_audio_transcript.done","response_id":"r","transcript":`+quote(said)+`}`,
				`{"type":"response.done","response":{"id":"r","status":"completed","usage":{"input_tokens":9,"output_tokens":3,"total_tokens":12}}}`)
		}
	}
}

func quote(text string) string {
	quoted, _ := json.Marshal(text)
	return string(quoted)
}

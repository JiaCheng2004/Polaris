package openai

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gorilla/websocket"
)

const realtimeTestTimeout = 5 * time.Second

type wireEvent = map[string]any

// fakeRealtime imitates the documented behaviour of OpenAI's Realtime API for one
// session: it handles commands in order and refuses what the API refuses. The
// test decides what the model says.
type fakeRealtime struct {
	t         *testing.T
	baseURL   string
	connected chan struct{}
	commands  chan wireEvent
	pongs     chan struct{}

	// busy delays the handling of commands while a test holds it.
	busy sync.Mutex

	mu        sync.Mutex
	socket    *websocket.Conn
	request   *http.Request
	dials     int
	refusals  []string
	voice     string // of the session
	speaker   string // voice of the latest response
	spoken    string // voice of all audio so far
	automatic bool   // voice detection is on
	buffer    []byte // audio without a commit
	utterance []byte // the last committed audio
	active    string
	responses int
}

func startFakeRealtime(t *testing.T) *fakeRealtime {
	t.Helper()
	fake := &fakeRealtime{t: t, connected: make(chan struct{}), commands: make(chan wireEvent, 10000), pongs: make(chan struct{}, 10000), voice: "marin", automatic: true}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	fake.baseURL = server.URL + "/v1"
	return fake
}

func (f *fakeRealtime) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.dials++
	f.request = r
	f.mu.Unlock()
	socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = socket.Close() }()
	socket.SetPongHandler(func(string) error {
		f.pongs <- struct{}{}
		return nil
	})
	f.mu.Lock()
	f.socket = socket
	f.mu.Unlock()
	f.send(wireEvent{"type": "session.created", "session": wireEvent{"type": "realtime"}})
	close(f.connected)
	for {
		var command wireEvent
		if err := socket.ReadJSON(&command); err != nil {
			return
		}
		f.busy.Lock()
		f.handle(command)
		f.busy.Unlock()
		f.commands <- command
	}
}

func (f *fakeRealtime) handle(command wireEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch command["type"] {
	case "session.update":
		f.updateSession(command)
	case "input_audio_buffer.append":
		pcm, err := base64.StdEncoding.DecodeString(command["audio"].(string))
		if err != nil || len(pcm) == 0 || len(pcm)%2 != 0 {
			f.refuse(command, "invalid_request_error", "invalid_value", "Invalid audio.")
			return
		}
		f.buffer = append(f.buffer, pcm...)
	case "input_audio_buffer.commit":
		// The API requires at least 100 ms.
		if len(f.buffer) < 4800 {
			f.refuse(command, "invalid_request_error", "input_audio_buffer_commit_empty", "Error committing input audio buffer: buffer too small.")
			return
		}
		f.commitBuffer()
	case "conversation.item.create":
		f.sendLocked(wireEvent{"type": "conversation.item.added"})
	case "response.create":
		if f.active != "" {
			f.refuse(command, "invalid_request_error", "conversation_already_has_active_response", "Conversation already has an active response in progress: "+f.active+".")
			return
		}
		request, _ := command["response"].(wireEvent)
		voice := f.voice
		if override, named := f.namedVoice(request); named {
			voice = override
		}
		if f.spoken != "" && voice != f.spoken {
			f.refuse(command, "invalid_request_error", "cannot_update_voice", "Cannot update a conversation's voice if assistant audio is present.")
			return
		}
		f.startLocked(voice)
	case "response.cancel":
		if id, named := command["response_id"]; f.active == "" || named && id != f.active {
			f.refuse(command, "invalid_request_error", "response_cancel_not_active", "Cancellation failed: no active response found.")
			return
		}
		f.finishLocked(wireEvent{"status": "cancelled", "status_details": wireEvent{"type": "cancelled", "reason": "client_cancelled"}})
	default:
		f.t.Errorf("unknown command %v", command)
	}
}

func (f *fakeRealtime) updateSession(command wireEvent) {
	session := command["session"].(wireEvent)
	if session["type"] != "realtime" {
		f.t.Errorf("session = %v", session)
	}
	voice, named := f.namedVoice(session)
	limit, limited := session["max_output_tokens"].(float64)
	switch {
	case limited && (limit < 1 || limit > 4096):
		f.refuse(command, "invalid_request_error", "invalid_value", "Invalid 'session.max_output_tokens'.")
		return
	case named && f.spoken != "":
		f.refuse(command, "invalid_request_error", "cannot_update_voice", "Cannot update a conversation's voice if assistant audio is present.")
		return
	case named && !slices.Contains([]string{"alloy", "coral", "marin", "nova"}, voice):
		f.refuse(command, "invalid_request_error", "invalid_value", "Invalid value: '"+voice+"'.")
		return
	case named:
		f.voice = voice
	}
	audio, _ := session["audio"].(wireEvent)
	input, _ := audio["input"].(wireEvent)
	if detection, ok := input["turn_detection"]; ok {
		f.automatic = detection != nil
	}
	f.sendLocked(wireEvent{"type": "session.updated", "session": session})
}

func (f *fakeRealtime) namedVoice(settings wireEvent) (string, bool) {
	audio, _ := settings["audio"].(wireEvent)
	output, _ := audio["output"].(wireEvent)
	voice, named := output["voice"].(string)
	return voice, named
}

func (f *fakeRealtime) refuse(command wireEvent, kind, code, message string) {
	f.refusals = append(f.refusals, code)
	f.sendLocked(wireEvent{"type": "error", "error": wireEvent{"type": kind, "code": code, "message": message, "param": nil, "event_id": command["event_id"]}})
}

func (f *fakeRealtime) commitBuffer() {
	f.utterance, f.buffer = f.buffer, nil
	f.sendLocked(wireEvent{"type": "input_audio_buffer.committed", "item_id": "item_1"})
}

// hear imitates voice detection: the speaker paused, so OpenAI commits the audio
// and starts a response.
func (f *fakeRealtime) hear() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.automatic {
		f.t.Error("voice detection is off")
	}
	f.commitBuffer()
	return f.startLocked(f.voice)
}

func (f *fakeRealtime) startLocked(voice string) string {
	f.responses++
	f.active, f.speaker = fmt.Sprintf("resp_%d", f.responses), voice
	f.sendLocked(wireEvent{"type": "response.created", "response": wireEvent{
		"id": f.active, "status": "in_progress", "status_details": nil, "usage": nil,
		"audio": wireEvent{"output": wireEvent{"format": wireEvent{"type": "audio/pcm", "rate": 24000}, "voice": voice}},
	}})
	return f.active
}

// emit sends an event of the running response.
func (f *fakeRealtime) emit(event wireEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active == "" {
		f.t.Errorf("no response is running for %v", event)
	}
	event["response_id"] = f.active
	f.sendLocked(event)
}

func (f *fakeRealtime) speak(pcm []byte) {
	f.mu.Lock()
	f.spoken = f.speaker
	f.mu.Unlock()
	f.emit(wireEvent{"type": "response.output_audio.delta", "delta": base64.StdEncoding.EncodeToString(pcm)})
}

// finish ends the running response; response overrides members of its final state.
func (f *fakeRealtime) finish(response wireEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finishLocked(response)
}

func (f *fakeRealtime) finishLocked(response wireEvent) {
	final := wireEvent{"id": f.active, "status": "completed", "status_details": nil, "usage": wireEvent{
		"input_tokens": 10, "output_tokens": 7, "total_tokens": 17,
		"input_token_details":  wireEvent{"audio_tokens": 6, "text_tokens": 4, "cached_tokens": 2, "cached_tokens_details": wireEvent{"audio_tokens": 1, "text_tokens": 1}},
		"output_token_details": wireEvent{"audio_tokens": 4, "text_tokens": 3},
	}}
	maps.Copy(final, response)
	f.active = ""
	f.sendLocked(wireEvent{"type": "response.done", "response": final})
}

func (f *fakeRealtime) send(event wireEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendLocked(event)
}

func (f *fakeRealtime) sendLocked(event wireEvent) {
	_ = f.socket.SetWriteDeadline(time.Now().Add(realtimeTestTimeout))
	_ = f.socket.WriteJSON(event)
}

func (f *fakeRealtime) sendRaw(message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.socket.WriteMessage(websocket.TextMessage, []byte(message))
}

// ping asks for an answer that a WebSocket peer only gives while it is reading.
func (f *fakeRealtime) ping() {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.socket.WriteControl(websocket.PingMessage, nil, time.Now().Add(realtimeTestTimeout))
}

// drop breaks the connection without a close frame.
func (f *fakeRealtime) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.socket.NetConn().Close()
}

func (f *fakeRealtime) hangUp() {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = f.socket.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "bye"), time.Now().Add(time.Second))
}

// next returns the next command, which must have the given type.
func (f *fakeRealtime) next(commandType string) wireEvent {
	f.t.Helper()
	select {
	case command := <-f.commands:
		if command["type"] != commandType {
			f.t.Fatalf("command = %v, want %s", command, commandType)
		}
		return command
	case <-time.After(realtimeTestTimeout):
		f.t.Fatalf("command %s did not arrive", commandType)
	}
	return nil
}

// idle checks that no further command arrives.
func (f *fakeRealtime) idle() {
	f.t.Helper()
	select {
	case command := <-f.commands:
		f.t.Fatalf("unexpected command %v", command)
	case <-time.After(50 * time.Millisecond):
	}
}

func (f *fakeRealtime) refused() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.refusals)
}

func (f *fakeRealtime) dialed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials
}

// realtimeClient is the client side of a session.
type realtimeClient struct {
	modality.AudioSession
	t *testing.T
}

func realtimeAdapterFor(t *testing.T, baseURL string) modality.AudioAdapter {
	t.Helper()
	adapter := NewAudioAdapter(
		NewClient(config.ProviderConfig{APIKey: "sk-openai", BaseURL: baseURL, Timeout: time.Second}),
		"openai/gpt-realtime-2.1",
		config.ModelConfig{
			Modality:        modality.ModalityAudio,
			RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime", Model: "gpt-realtime-2.1"},
		},
	)
	if adapter == nil {
		t.Fatal("NewAudioAdapter() = nil")
	}
	return adapter
}

func connectRealtime(t *testing.T, ctx context.Context, baseURL string, cfg *modality.AudioSessionConfig) *realtimeClient {
	t.Helper()
	session, err := realtimeAdapterFor(t, baseURL).Connect(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		expectNoRealtimeGoroutines(t)
	})
	return &realtimeClient{AudioSession: session, t: t}
}

func (c *realtimeClient) send(events ...modality.AudioClientEvent) {
	c.t.Helper()
	for _, event := range events {
		if err := c.Send(event); err != nil {
			c.t.Fatalf("Send(%s) = %v", event.Type, err)
		}
	}
}

func (c *realtimeClient) refused(event modality.AudioClientEvent, wantCode string) {
	c.t.Helper()
	if err := c.Send(event); apiErrorCode(err) != wantCode {
		c.t.Fatalf("Send(%s) = %v, want code %s", event.Type, err, wantCode)
	}
}

func (c *realtimeClient) next() modality.AudioServerEvent {
	c.t.Helper()
	select {
	case event, open := <-c.Events():
		if !open {
			c.t.Fatal("the session ended")
		}
		return event
	case <-time.After(realtimeTestTimeout):
		c.t.Fatal("no event arrived")
	}
	return modality.AudioServerEvent{}
}

// expect reads the next events, which must have the given types.
func (c *realtimeClient) expect(types ...string) []modality.AudioServerEvent {
	c.t.Helper()
	var events []modality.AudioServerEvent
	for _, want := range types {
		event := c.next()
		if event.Type != want {
			c.t.Fatalf("event = %+v (error %+v), want %s", event, event.Error, want)
		}
		events = append(events, event)
	}
	return events
}

// failed checks that the session says why it ends, and nothing else.
func (c *realtimeClient) failed(wantCode string) {
	c.t.Helper()
	if event := c.expect(modality.AudioServerEventError)[0]; event.Error.Code != wantCode {
		c.t.Fatalf("error = %+v, want code %s", event.Error, wantCode)
	}
	c.ended()
}

// ended checks that the session has nothing more to say.
func (c *realtimeClient) ended() {
	c.t.Helper()
	select {
	case event, open := <-c.Events():
		if open {
			c.t.Fatalf("event %+v after the end of the session", event)
		}
	case <-time.After(realtimeTestTimeout):
		c.t.Fatal("the event channel is still open")
	}
}

func apiErrorCode(err error) string {
	var reported *apierror.APIError
	if !errors.As(err, &reported) {
		return ""
	}
	return reported.Code
}

func textInput(text string) modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventInputText, Text: text}
}

func audioInput(pcm []byte) modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventInputAudioAppend, Audio: base64.StdEncoding.EncodeToString(pcm)}
}

func sessionUpdate(cfg modality.AudioSessionConfig) modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventSessionUpdate, Session: &cfg}
}

var (
	audioCommit    = modality.AudioClientEvent{Type: modality.AudioClientEventInputAudioCommit}
	responseCreate = modality.AudioClientEvent{Type: modality.AudioClientEventResponseCreate}
	responseCancel = modality.AudioClientEvent{Type: modality.AudioClientEventResponseCancel}
	voiceDetection = &modality.TurnDetectionConfig{Mode: modality.TurnDetectionServerVAD}
)

// ramp is audio whose samples all differ from their neighbours.
func ramp(samples int) []byte {
	pcm := make([]byte, 0, 2*samples)
	for i := range samples {
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(int16((i*37)%20000-10000)))
	}
	return pcm
}

func decodeBase64(t *testing.T, encoded string) []byte {
	t.Helper()
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func toJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// eventually waits until condition holds.
func eventually(t *testing.T, condition func() bool) bool {
	t.Helper()
	for deadline := time.Now().Add(realtimeTestTimeout); !condition(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("the expected state was not reached in time")
			return false
		}
	}
	return true
}

// expectNoRealtimeGoroutines checks that closed sessions leave nothing behind.
func expectNoRealtimeGoroutines(t *testing.T) {
	t.Helper()
	var leaked []string
	if !eventually(t, func() bool {
		buffer := make([]byte, 1<<20)
		stacks := strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n")
		leaked = slices.DeleteFunc(stacks, func(stack string) bool {
			return !strings.Contains(stack, "openai.(*realtimeSession)") && !strings.Contains(stack, "openai.(*realtimeConn)") && !strings.Contains(stack, "audiohelper.(*Outbox)")
		})
		return len(leaked) == 0
	}) {
		t.Errorf("%d goroutines outlive the session:\n%s", len(leaked), strings.Join(leaked, "\n\n"))
	}
}

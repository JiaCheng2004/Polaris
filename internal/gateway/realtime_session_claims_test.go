package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gorilla/websocket"
)

// Sessions of projects are recorded, so that each secret works once. These tests drive the
// routes; the rules themselves are tested in the package realtime.

func TestProjectSessionsAreClaimedOnce(t *testing.T) {
	g := newProjectGateway(t)
	audio := g.create("/v1/realtime/sessions", `{"model":"default-realtime","voice":"nova"}`)
	stream := g.create("/v1/audio/transcriptions/stream", `{"model":"live-captions"}`)
	issued := g.sessions.log().issued
	if len(issued) != 2 || issued[0].Kind != durablesession.KindRealtimeAudio || issued[1].Kind != durablesession.KindStreamingTranscription {
		t.Fatalf("recorded sessions = %+v", issued)
	}
	for _, claims := range issued {
		if len(claims.JTI) != 48 || claims.OrganizationID != testPrincipal.OrganizationID || claims.ProjectID != testPrincipal.ProjectID ||
			claims.PrincipalID != testPrincipal.ID || claims.CredentialID != testPrincipal.CredentialID || !claims.ExpiresAt.After(time.Now()) {
			t.Errorf("recorded session = %+v", claims)
		}
	}

	// A request that is no WebSocket handshake does not use the secret up.
	for path, secret := range map[string]string{
		audio.WebSocketURL: audio.ClientSecret, stream.WebSocketURL: stream.ClientSecret,
	} {
		request, err := http.NewRequest(http.MethodGet, g.server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+secret)
		response, err := g.server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusUpgradeRequired {
			t.Errorf("GET %s = %d", path, response.StatusCode)
		}
	}
	if claimed := g.sessions.log().claimed; claimed != 0 {
		t.Errorf("%d sessions were claimed", claimed)
	}

	socket, _ := g.dial(audio)
	var created modality.AudioServerEvent
	if err := socket.ReadJSON(&created); err != nil || created.Type != modality.AudioServerEventSessionCreated || created.Session.ID != audio.ID {
		t.Fatalf("first event = %+v, %v", created, err)
	}
	if err := socket.WriteJSON(modality.AudioClientEvent{Type: modality.AudioClientEventSessionClose}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := socket.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
		t.Errorf("the session ended with %v", err)
	}
	g.sessions.waitFor(t, func(log sessionLog) bool { return log.completed == 1 })

	g.sessions.refuse(durablesession.ErrAlreadyClaimed)
	for _, session := range []sessionDescriptor{audio, stream} {
		if socket, response := g.dial(session); socket != nil || response.StatusCode != http.StatusUnauthorized {
			t.Errorf("the secret of %s worked again", session.ID)
		}
	}
}

func TestProjectSessionIsReleasedWhenItsModelDisappears(t *testing.T) {
	g := newProjectGateway(t)
	audio := g.create("/v1/realtime/sessions", `{"model":"default-realtime","voice":"nova"}`)
	empty := *g.holder.Current().Config
	empty.Providers, empty.Routing.Aliases = map[string]config.ProviderConfig{}, nil
	registry, _, err := provider.New(&empty)
	if err != nil {
		t.Fatal(err)
	}
	g.holder.Swap(&empty, registry)
	if socket, response := g.dial(audio); socket != nil || response.StatusCode < http.StatusBadRequest {
		t.Fatalf("handshake = %d", response.StatusCode)
	}
	if log := g.sessions.log(); log.released != 1 || log.completed != 0 {
		t.Errorf("sessions = %+v", log)
	}
}

type sessionDescriptor struct {
	ID           string `json:"id"`
	ClientSecret string `json:"client_secret"`
	WebSocketURL string `json:"websocket_url"`
}

// projectGateway is a gateway for projects with a fake record of sessions.
type projectGateway struct {
	t        *testing.T
	holder   *gwruntime.Holder
	sessions *sessionRecords
	server   *httptest.Server
}

func newProjectGateway(t *testing.T) *projectGateway {
	t.Helper()
	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeProject
	cfg.Providers = map[string]config.ProviderConfig{
		"openai": {
			APIKey: "sk-openai", BaseURL: "https://api.openai.example/v1", Timeout: time.Second,
			Models: map[string]config.ModelConfig{"unpriced-voice": {
				Modality:     modality.ModalityAudio,
				Capabilities: []modality.Capability{modality.CapabilityAudioInput, modality.CapabilityAudioOutput},
				Voices:       []string{"nova"}, SessionTTL: 10 * time.Minute,
				RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime"},
			}},
		},
		"bytedance": {
			AppID: "app", SpeechAccessToken: "access", SpeechAPIKey: "speech", BaseURL: "https://ark.example/v3", Timeout: time.Second,
			Models: map[string]config.ModelConfig{"streaming-asr": {
				Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilityStreaming}, SessionTTL: 10 * time.Minute,
			}},
		},
	}
	cfg.Routing.Aliases = map[string]string{"default-realtime": "openai/unpriced-voice", "live-captions": "bytedance/streaming-asr"}
	registry, warnings, err := provider.New(cfg)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("provider.New() = %v, %v", warnings, err)
	}
	g := &projectGateway{t: t, holder: gwruntime.NewHolder(cfg, registry), sessions: &sessionRecords{}}
	g.server = httptest.NewServer(newGateway(t, Dependencies{
		Config: cfg, Runtime: g.holder, Persistence: NewProductionPersistence(&productionOnlyStore{}),
		Durable: Durable{Authenticator: staticProjectAuthenticator{}, Budgets: noBudgets{}, Sessions: g.sessions},
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *projectGateway) create(path, body string) sessionDescriptor {
	g.t.Helper()
	request, err := http.NewRequest(http.MethodPost, g.server.URL+path, strings.NewReader(body))
	if err != nil {
		g.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer project-key")
	request.Header.Set("Content-Type", "application/json")
	response, err := g.server.Client().Do(request)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var session sessionDescriptor
	if err := json.NewDecoder(response.Body).Decode(&session); err != nil || response.StatusCode != http.StatusOK {
		g.t.Fatalf("POST %s = %d %+v, %v", path, response.StatusCode, session, err)
	}
	return session
}

// dial returns the open socket of a session, or nil and the refusal.
func (g *projectGateway) dial(session sessionDescriptor) (*websocket.Conn, *http.Response) {
	g.t.Helper()
	address := strings.Replace(g.server.URL, "http://", "ws://", 1) + session.WebSocketURL
	socket, response, err := websocket.DefaultDialer.Dial(address, http.Header{"Authorization": {"Bearer " + session.ClientSecret}})
	if response == nil {
		g.t.Fatal(err)
	}
	_ = response.Body.Close()
	if err != nil {
		return nil, response
	}
	g.t.Cleanup(func() { _ = socket.Close() })
	return socket, response
}

// noBudgets is the budget repository for projects without any.
type noBudgets struct{ *budget.Repository }

func (noBudgets) HasActivePolicy(context.Context, string, string) (bool, error) { return false, nil }

// sessionLog is what happened to the sessions of a sessionRecords.
type sessionLog struct {
	issued                               []durablesession.Claims
	claimed, released, failed, completed int
}

// sessionRecords takes the place of the PostgreSQL repository.
type sessionRecords struct {
	mu      sync.Mutex
	past    sessionLog
	refusal error // of claims
}

func (r *sessionRecords) log() sessionLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	log := r.past
	log.issued = slices.Clone(log.issued)
	return log
}

func (r *sessionRecords) refuse(refusal error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refusal = refusal
}

// waitFor waits for what happens after the socket has closed.
func (r *sessionRecords) waitFor(t *testing.T, reached func(sessionLog) bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !reached(r.log()); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("sessions = %+v", r.log())
		}
	}
}

func (r *sessionRecords) Issue(_ context.Context, claims durablesession.Claims) (durablesession.Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.past.issued = append(r.past.issued, claims)
	return durablesession.Record{Claims: claims, State: durablesession.StateIssued}, nil
}

func (r *sessionRecords) Claim(_ context.Context, claims durablesession.Claims) (durablesession.Claim, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refusal != nil {
		return durablesession.Claim{}, r.refusal
	}
	r.past.claimed++
	return durablesession.Claim{JTI: claims.JTI, ProjectID: claims.ProjectID, FencingToken: "token"}, nil
}

func (r *sessionRecords) end(count *int, claim durablesession.Claim, state durablesession.State) (durablesession.Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*count++
	return durablesession.Record{JTI: claim.JTI, ProjectID: claim.ProjectID, State: state}, nil
}

func (r *sessionRecords) FailPreConnect(_ context.Context, claim durablesession.Claim) (durablesession.Record, error) {
	return r.end(&r.past.released, claim, durablesession.StateFailed)
}

func (r *sessionRecords) FailAfterConnect(_ context.Context, claim durablesession.Claim, _ int64) (durablesession.Record, error) {
	return r.end(&r.past.failed, claim, durablesession.StateFailed)
}

func (r *sessionRecords) Complete(_ context.Context, claim durablesession.Claim, _ int64) (durablesession.Record, error) {
	return r.end(&r.past.completed, claim, durablesession.StateCompleted)
}

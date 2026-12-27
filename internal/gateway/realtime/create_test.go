package realtime

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

const (
	audioPath         = "/v1/realtime/sessions"
	transcriptionPath = "/v1/audio/transcriptions/stream"
	audioBody         = `{"model":"openai/realtime-test"}`
	transcriptionBody = `{"model":"bytedance/transcription-test"}`
)

func assertError(t *testing.T, err error, status int, code string) apierror.APIError {
	t.Helper()
	var failure *apierror.APIError
	if !errors.As(err, &failure) || failure == nil || failure.Status != status || failure.Code != code {
		t.Fatalf("error = %+v, want %d %s", err, status, code)
	}
	return *failure
}

func development(cfg *config.Config) { cfg.Auth.Mode = config.AuthModeStatic }

func TestCreate(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		session := g.mustCreate(audioPath, `{"model":"openai/realtime-test","instructions":"Be brief."}`)
		if !strings.HasPrefix(session.ID, "audsess_") || !strings.HasPrefix(session.ClientSecret, "audsec_") || session.Object != "audio.session" ||
			session.Model != audioModel || session.WebSocketURL != audioPath+"/"+session.ID+"/ws" || session.ExpiresAt != time.Now().Add(5*time.Minute).Unix() {
			t.Errorf("session = %+v", session)
		}
		claims := g.sessions.issued[0]
		want := durablesession.Claims{
			JTI: strings.TrimPrefix(session.ID, "audsess_"), Kind: durablesession.KindRealtimeAudio, OrganizationID: "organization", ProjectID: "project",
			PrincipalID: "principal", CredentialID: "key", Provider: "openai", Model: audioModel, ProviderRevision: provider.EvaluationConnectionDeploymentID,
			BudgetReservationID: claims.BudgetReservationID, BudgetReservationNanos: oneAnswer, ExpiresAt: time.Unix(session.ExpiresAt, 0).UTC(),
		}
		if claims != want || claims.BudgetReservationID == "" || len(claims.JTI) != 48 {
			t.Errorf("claims = %+v, want %+v", claims, want)
		}

		written := g.mustCreate(transcriptionPath, transcriptionBody)
		if !strings.HasPrefix(written.ID, "sttsess_") || !strings.HasPrefix(written.ClientSecret, "sttsec_") || written.Object != "audio.transcription.session" ||
			written.WebSocketURL != transcriptionPath+"/"+written.ID+"/ws" || written.ExpiresAt != time.Now().Add(config.DefaultRealtimeSessionTTL).Unix() {
			t.Errorf("session = %+v", written)
		}
		if claims := g.sessions.issued[1]; claims.Kind != durablesession.KindStreamingTranscription || claims.BudgetReservationNanos != 600 {
			t.Errorf("claims = %+v", claims)
		}
		if g.budget.released != 0 {
			t.Error("a reservation was given back before its session ended")
		}
	})
}

// The configuration that the provider gets has everything that the client left out.
func TestDefaults(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		_ = g.talk().conn.Close()
		cfg := g.audio.config.(modality.AudioSessionConfig)
		if cfg.Model != audioModel || cfg.Voice != "alloy" || cfg.InputAudioFormat != "pcm16" || cfg.OutputAudioFormat != "pcm16" || cfg.SampleRateHz != 16000 ||
			cfg.TurnDetection == nil || cfg.TurnDetection.Mode != "manual" {
			t.Errorf("configuration = %+v", cfg)
		}

		session := g.mustCreate(transcriptionPath, transcriptionBody)
		_ = join[modality.StreamingTranscriptionClientEvent, modality.StreamingTranscriptionServerEvent](g, session).conn.Close()
		written := g.transcription.config.(modality.StreamingTranscriptionSessionConfig)
		if written.Model != transcriptionModel || written.InputAudioFormat != "pcm16" || written.SampleRateHz != 16000 || !*written.InterimResults || !*written.ReturnUtterances {
			t.Errorf("configuration = %+v", written)
		}
	})
}

func TestCreateRefusals(t *testing.T) {
	for name, test := range map[string]struct {
		path, body  string
		status      int
		code, param string
	}{
		"no document":          {audioPath, ``, 400, "invalid_json", ""},
		"unknown field":        {audioPath, `{"model":"openai/realtime-test","mood":"good"}`, 400, "invalid_json", "mood"},
		"no model":             {audioPath, `{"model":" "}`, 400, "missing_model", "model"},
		"long instructions":    {audioPath, `{"model":"openai/realtime-test","instructions":"` + strings.Repeat("x", maxInputTextBytes+1) + `"}`, 400, "instructions_too_large", "instructions"},
		"large secret":         {audioPath, `{"model":"openai/realtime-test","instructions":"` + strings.Repeat("x", 800_000) + `"}`, 400, "session_capability_too_large", "instructions"},
		"input format":         {audioPath, `{"model":"openai/realtime-test","input_audio_format":"mp3"}`, 400, "unsupported_input_audio_format", "input_audio_format"},
		"output format":        {audioPath, `{"model":"openai/realtime-test","output_audio_format":"mp3"}`, 400, "unsupported_output_audio_format", "output_audio_format"},
		"sample rate":          {audioPath, `{"model":"openai/realtime-test","sample_rate_hz":8000}`, 400, "unsupported_sample_rate", "sample_rate_hz"},
		"voice":                {audioPath, `{"model":"openai/realtime-test","voice":"echo"}`, 400, "unknown_voice", "voice"},
		"server turns":         {audioPath, `{"model":"openai/realtime-test","turn_detection":{"mode":"server_vad"}}`, 400, "unbounded_turn_detection", "turn_detection.mode"},
		"unknown turns":        {audioPath, `{"model":"openai/realtime-test","turn_detection":{"mode":"telepathy"}}`, 400, "unsupported_turn_detection", "turn_detection.mode"},
		"unknown model":        {audioPath, `{"model":"openai/none"}`, 404, "unknown_model", "model"},
		"another kind":         {audioPath, `{"model":"bytedance/transcription-test"}`, 400, "modality_mismatch", "model"},
		"transcription model":  {transcriptionPath, `{}`, 400, "missing_model", "model"},
		"transcription format": {transcriptionPath, `{"model":"bytedance/transcription-test","input_audio_format":"wav"}`, 400, "unsupported_input_audio_format", "input_audio_format"},
		"transcription rate":   {transcriptionPath, `{"model":"bytedance/transcription-test","sample_rate_hz":1}`, 400, "unsupported_sample_rate", "sample_rate_hz"},
		"transcription kind":   {transcriptionPath, `{"model":"openai/realtime-test"}`, 400, "modality_mismatch", "model"},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				_, response := g.create(test.path, test.body)
				body := readError(t, json.NewDecoder(response.Body))
				g.assertRefusal(response.Code, body, test.status, test.code)
				if body.Param != test.param {
					t.Errorf("param = %q, want %q", body.Param, test.param)
				}
				if len(g.sessions.issued) != 0 || len(g.budget.held) != g.budget.released {
					t.Errorf("a refused session left something behind: %+v %+v", g.sessions, g.budget)
				}
			})
		})
	}
}

func TestCreateNeedsItsAuthorities(t *testing.T) {
	for name, test := range map[string]struct {
		breaks func(g *gateway)
		status int
		code   string
	}{
		"budget exhausted":   {func(g *gateway) { g.budget.reserveErr = durablebudget.ErrBudgetExceeded }, 429, "budget_exceeded"},
		"budget unreachable": {func(g *gateway) { g.budget.reserveErr = errors.New("down") }, 503, "budget_authority_unavailable"},
		"session not saved":  {func(g *gateway) { g.sessions.issueErr = errors.New("down") }, 503, "store_unavailable"},
		"nowhere to save it": {func(g *gateway) { g.handler.deps.Sessions = nil }, 503, "session_authority_unavailable"},
		"no signing key": {func(g *gateway) {
			cfg := *g.holder.Current().Config
			cfg.Security.TokenSigning.Keys = nil
			g.holder.Swap(&cfg, g.holder.Current().Registry)
		}, 503, "token_signing_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				test.breaks(g)
				_, response := g.create(audioPath, audioBody)
				g.assertRefusal(response.Code, readError(t, json.NewDecoder(response.Body)), test.status, test.code)
				if len(g.budget.held) != g.budget.released {
					t.Errorf("%d of %d reservations were given back", g.budget.released, len(g.budget.held))
				}
			})
		})
	}
}

// Other authentication modes know no project, so nothing is recorded or reserved,
// and the model may decide when it is its turn.
func TestSessionsWithoutProject(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, development)
		g.auth.Mode, g.auth.ProjectID = "static", ""
		session := g.mustCreate(audioPath, `{"model":"openai/realtime-test","turn_detection":{"mode":"server_vad"}}`)
		client := join[modality.AudioClientEvent, modality.AudioServerEvent](g, session)
		client.next()
		client.send(modality.AudioClientEvent{Type: "session.update", Session: &modality.AudioSessionConfig{TurnDetection: &modality.TurnDetectionConfig{Mode: "server_vad"}}})
		for range 2 { // Nobody pays, so nobody has to wait for the first answer.
			client.send(modality.AudioClientEvent{Type: "response.create"})
		}
		if got := g.audio.got(); len(got) != 3 {
			t.Errorf("the provider got %+v", got)
		}
		client.send(modality.AudioClientEvent{Type: "session.close"})
		client.ended(1000, "")
		g.finished()
		if len(g.sessions.issued) != 0 || len(g.budget.held) != 0 || len(g.budget.charges()) != 0 {
			t.Errorf("records = %+v, budget = %+v", g.sessions, g.budget)
		}
	})
}

func TestSecretsWorkOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		session := g.mustCreate(audioPath, audioBody)
		client := join[modality.AudioClientEvent, modality.AudioServerEvent](g, session)
		g.refused(session, 401, "session_not_found")
		client.send(modality.AudioClientEvent{Type: "session.close"})
		g.finished()
		g.refused(session, 401, "session_not_found")
		if state := g.sessions.state(); state != "completed, 0" {
			t.Errorf("session = %s", state)
		}
	})
}

func TestInvalidSecrets(t *testing.T) {
	type sessions struct {
		this, other, written modality.AudioSessionDescriptor
	}
	for name, secret := range map[string]func(sessions) string{
		"none":              func(sessions) string { return "" },
		"public ID":         func(s sessions) string { return s.this.ID },
		"made from the ID":  func(s sessions) string { return strings.Replace(s.this.ID, "audsess_", "audsec_", 1) },
		"another session":   func(s sessions) string { return s.other.ClientSecret },
		"another kind":      func(s sessions) string { return s.written.ClientSecret },
		"kind exchanged":    func(s sessions) string { return strings.Replace(s.written.ClientSecret, "sttsec_", "audsec_", 1) },
		"signature changed": func(s sessions) string { return s.this.ClientSecret[:len(s.this.ClientSecret)-4] + "AAAA" },
		"claims changed":    func(s sessions) string { return strings.Replace(s.this.ClientSecret, "e", "f", 1) },
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				session := g.mustCreate(audioPath, audioBody)
				forged := session
				forged.ClientSecret = secret(sessions{session, g.mustCreate(audioPath, audioBody), g.mustCreate(transcriptionPath, transcriptionBody)})
				g.refused(forged, 401, "session_not_found")
				g.refused(session, 401, "session_not_found", "Authorization", "Basic "+session.ClientSecret)
				join[modality.AudioClientEvent, modality.AudioServerEvent](g, session)
			})
		})
	}
}

func TestSecretsExpire(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		session := g.mustCreate(audioPath, audioBody)
		time.Sleep(5 * time.Minute)
		g.refused(session, 401, "session_not_found")
	})
}

func TestSecretsSurviveKeyRotation(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		rotate := func(active string, keys map[string]string) {
			cfg := *g.holder.Current().Config
			cfg.Security.TokenSigning = config.KeySetConfig{ActiveKeyID: active, Keys: keys}
			g.holder.Swap(&cfg, g.holder.Current().Registry)
		}
		first, second := strings.Repeat("k", 32), strings.Repeat("l", 32)
		before, late := g.mustCreate(audioPath, audioBody), g.mustCreate(audioPath, audioBody)
		rotate("second", map[string]string{"first": first, "second": second})
		join[modality.AudioClientEvent, modality.AudioServerEvent](g, before)
		rotate("second", map[string]string{"second": second})
		g.refused(late, 401, "session_not_found")
		join[modality.AudioClientEvent, modality.AudioServerEvent](g, g.mustCreate(audioPath, audioBody))
	})
}

// A request that cannot become a WebSocket must not use up the secret.
func TestSecretsSurviveFailedUpgrades(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		session := g.mustCreate(audioPath, audioBody)

		client := http.Client{Transport: &http.Transport{DialContext: g.network.dial}}
		defer client.CloseIdleConnections()
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://polaris"+session.WebSocketURL, nil)
		request.Header.Set("Authorization", "Bearer "+session.ClientSecret)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		g.assertRefusal(response.StatusCode, readError(t, json.NewDecoder(response.Body)), 426, "websocket_upgrade_required")
		if got := response.Header.Get("Upgrade"); got != "websocket" {
			t.Errorf("Upgrade = %q", got)
		}
		_ = response.Body.Close()

		g.refused(session, 403, "cors_origin_not_allowed", "Origin", "https://evil.example")
		conn, _, err := g.dial(session, "Origin", "https://app.example")
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		g.finished()
	})
}

func TestCheckUpgrade(t *testing.T) {
	for name, change := range map[string]func(http.Header){
		"no connection header": func(header http.Header) { header.Del("Connection") },
		"another protocol":     func(header http.Header) { header.Set("Upgrade", "h2c") },
		"old version":          func(header http.Header) { header.Set("Sec-WebSocket-Version", "8") },
		"no key":               func(header http.Header) { header.Del("Sec-WebSocket-Key") },
		"short key":            func(header http.Header) { header.Set("Sec-WebSocket-Key", "AAAA") },
		"no base64":            func(header http.Header) { header.Set("Sec-WebSocket-Key", "????????????????????????") },
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				session := g.mustCreate(audioPath, audioBody)
				client := http.Client{Transport: &http.Transport{DialContext: g.network.dial}}
				defer client.CloseIdleConnections()
				request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://polaris"+session.WebSocketURL, nil)
				request.Header = http.Header{
					"Authorization": {"Bearer " + session.ClientSecret}, "Connection": {"Upgrade"}, "Upgrade": {"websocket"},
					"Sec-Websocket-Version": {"13"}, "Sec-Websocket-Key": {"AAAAAAAAAAAAAAAAAAAAAA=="},
				}
				change(request.Header)
				response, err := client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = response.Body.Close() }()
				g.assertRefusal(response.StatusCode, readError(t, json.NewDecoder(response.Body)), 426, "websocket_upgrade_required")
				if got := response.Header; got.Get("Upgrade") != "websocket" || got.Get("Sec-WebSocket-Version") != "13" {
					t.Errorf("the client does not learn what is wanted: %v", got)
				}
				if g.sessions.state() != "issued" {
					t.Error("the secret was used up")
				}
			})
		})
	}
}

package media

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.ReleaseMode)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	unknownCost = 1_000_000_000 // what a request reserves whose cost nobody can compute

	prices = `
version: 1
models:
  openai/embedder: {pricing: {input_per_mtok: 1}}
  openai/painter: {pricing: {output_per_image: 0.04}}
  openai/gpt-image-test: {pricing: {input_per_mtok: 5, input_image_token_per_mtok: 8, output_image_token_per_mtok: 30, output_per_image: 0.04}}
  openai/token-painter: {pricing: {output_image_token_per_mtok: 30}}
  openai/captioned-image: {pricing: {input_per_mtok: 1, output_per_image: 0.04}}
  openai/speaker: {pricing: {input_per_character: 0.00001}}
  openai/whisper-test: {pricing: {input_per_audio_second: 0.0001}}
  openai/transcriber: {pricing: {input_per_mtok: 2.5, input_audio_token_per_mtok: 6, output_per_mtok: 10}}
`
)

// gateway serves the endpoints for a project, with an OpenAI that the test plays.
type gateway struct {
	t       *testing.T
	engine  http.Handler
	answer  http.HandlerFunc // of OpenAI
	sent    []sentRequest    // to OpenAI
	budget  *fakeBudget
	outcome middleware.RequestOutcome
}

type sentRequest struct {
	path, contentType string
	body              []byte
}

func newGateway(t *testing.T, answer http.HandlerFunc) *gateway {
	t.Helper()
	g := &gateway{t: t, answer: answer, budget: &fakeBudget{}}
	openai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.sent = append(g.sent, sentRequest{r.URL.Path, r.Header.Get("Content-Type"), body})
		g.answer(w, r)
	}))
	t.Cleanup(openai.Close)

	image := config.ModelConfig{Modality: modality.ModalityImage, Capabilities: []modality.Capability{
		modality.CapabilityGeneration, modality.CapabilityEditing, modality.CapabilityMultiReference,
	}}
	transcriber := config.ModelConfig{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilitySTT}, Formats: []string{"wav", "MP3", "webm"}}
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	cfg.ControlPlane.Admission.DefaultReservationNanos = unknownCost
	cfg.Cache.ResponseCache = config.ResponseCache{Enabled: true, TTL: time.Minute, MaxEntriesPerModel: 10}
	cfg.Providers = map[string]config.ProviderConfig{"openai": {APIKey: "key", BaseURL: openai.URL, Models: map[string]config.ModelConfig{
		"embedder":        {Modality: modality.ModalityEmbed, Dimensions: 4},
		"new-embedder":    {Modality: modality.ModalityEmbed},
		"painter":         image,
		"token-painter":   image,
		"gpt-image-test":  image,
		"captioned-image": image,
		"speaker":         {Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilityTTS}, Voices: []string{"nova"}},
		"whisper-test":    transcriber,
		"transcriber":     transcriber,
	}}}
	cfg.Routing.Aliases = map[string]string{"embeddings": "openai/embedder"}
	registry, warnings, err := provider.New(&cfg)
	if err != nil || len(warnings) > 0 {
		t.Fatalf("%v (%q)", err, warnings)
	}
	file := filepath.Join(t.TempDir(), "prices.yaml")
	if err := os.WriteFile(file, []byte(prices), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := pricing.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	holder := gwruntime.NewHolderWithPricing(&cfg, registry, catalog)
	memory := cache.NewMemory()
	t.Cleanup(func() { _ = memory.Close() })
	recorder := metrics.NewRecorder()
	handler := New(Deps{Runtime: holder, Metrics: recorder, Cache: memory})

	discard := slog.New(slog.DiscardHandler)
	engine := gin.New()
	engine.Use(
		middleware.Recovery(discard),
		func(c *gin.Context) {
			middleware.SetRequestID(c, "request")
			middleware.SetAuthContext(c, middleware.AuthContext{Mode: "project", OrganizationID: "organization", ProjectID: "project", KeyID: "key"})
			middleware.SetRuntimeSnapshot(c, holder.Current())
			defer func() { g.outcome, _ = middleware.GetRequestOutcome(c) }()
			c.Next()
		},
		middleware.ExecutionScope(reliability.NewManager(reliability.Config{}, recorder)),
		middleware.Budget(holder, nil, recorder, nil, discard, g.budget),
	)
	engine.POST("/v1/embeddings", httputil.Handle(handler.Embed))
	engine.POST("/v1/images/generations", httputil.Handle(handler.GenerateImages))
	engine.POST("/v1/images/edits", httputil.Handle(handler.EditImage))
	engine.POST("/v1/audio/speech", httputil.Handle(handler.Speak))
	engine.POST("/v1/audio/transcriptions", httputil.Handle(handler.Transcribe))
	g.engine = contracttest.Handler(t, engine)
	return g
}

func replies(contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
	}
}

func fails(status int, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"`+message+`","type":"invalid_request_error"}}`)
	}
}

func (g *gateway) send(path, contentType string, body io.Reader) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(g.t.Context(), http.MethodPost, path, body)
	request.Header.Set("Content-Type", contentType)
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, request)
	return response
}

func (g *gateway) post(path, body string) *httptest.ResponseRecorder {
	return g.send(path, "application/json", strings.NewReader(body))
}

// upload is a file in a form.
type upload struct{ field, name, contentType, content string }

func (g *gateway) form(path string, fields map[string]string, files ...upload) *httptest.ResponseRecorder {
	g.t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			g.t.Fatal(err)
		}
	}
	for _, file := range files {
		header := textproto.MIMEHeader{"Content-Disposition": {mime.FormatMediaType("form-data", map[string]string{"name": file.field, "filename": file.name})}}
		if file.contentType != "" {
			header.Set("Content-Type", file.contentType)
		}
		part, err := writer.CreatePart(header)
		if err != nil {
			g.t.Fatal(err)
		}
		_, _ = io.WriteString(part, file.content)
	}
	if err := writer.Close(); err != nil {
		g.t.Fatal(err)
	}
	return g.send(path, writer.FormDataContentType(), &body)
}

// last returns the form that OpenAI got last: its fields, and its files by field.
func (g *gateway) lastForm() (map[string]string, map[string]upload) {
	g.t.Helper()
	last := g.sent[len(g.sent)-1]
	_, params, err := mime.ParseMediaType(last.contentType)
	if err != nil {
		g.t.Fatal(err)
	}
	fields, files := map[string]string{}, map[string]upload{}
	reader := multipart.NewReader(bytes.NewReader(last.body), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err != nil {
			return fields, files
		}
		content, _ := io.ReadAll(part)
		if part.FileName() == "" {
			fields[part.FormName()] = string(content)
		} else {
			files[part.FormName()] = upload{part.FormName(), part.FileName(), part.Header.Get("Content-Type"), string(content)}
		}
	}
}

func (g *gateway) wantCost(name string, reserved, paid int64) {
	g.t.Helper()
	b := g.budget
	if len(b.reserved) == 0 || len(b.settled) == 0 {
		g.t.Errorf("%s: the budget reserved %v and paid %v", name, b.reserved, b.settled)
		return
	}
	if gotReserved, gotPaid := b.reserved[len(b.reserved)-1], b.settled[len(b.settled)-1]; gotReserved != reserved || gotPaid != paid {
		g.t.Errorf("%s: the budget reserved %d and paid %d, want %d and %d", name, gotReserved, gotPaid, reserved, paid)
	}
}

func wantBody(t *testing.T, response *httptest.ResponseRecorder, contentType, body string) {
	t.Helper()
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != contentType || response.Body.String() != body {
		t.Errorf("%d %s: %s\nwant 200 %s: %s", response.Code, response.Header().Get("Content-Type"), response.Body, contentType, body)
	}
}

func wantRefusal(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code, param string) {
	t.Helper()
	var answer struct {
		Error struct{ Code, Param string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != status || answer.Error.Code != code || answer.Error.Param != param {
		t.Errorf("%s: %d: %s\nwant %d %s for %q", name, response.Code, response.Body, status, code, param)
	}
}

type fakeBudget struct{ reserved, settled []int64 }

func (*fakeBudget) HasActivePolicy(context.Context, string, string) (bool, error) { return true, nil }

func (b *fakeBudget) Reserve(_ context.Context, command budget.ReserveCommand) (budget.Reservation, error) {
	b.reserved = append(b.reserved, command.AmountNanos)
	return budget.Reservation{ID: "hold"}, nil
}

func (*fakeBudget) MarkDispatched(context.Context, string, string) (budget.Reservation, error) {
	return budget.Reservation{ID: "hold"}, nil
}

func (b *fakeBudget) Settle(_ context.Context, _, _ string, nanos int64) (budget.Reservation, error) {
	b.settled = append(b.settled, nanos)
	return budget.Reservation{}, nil
}

func (*fakeBudget) Release(context.Context, string, string) (budget.Reservation, error) {
	return budget.Reservation{}, nil
}

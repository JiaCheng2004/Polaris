package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
	"github.com/JiaCheng2004/Polaris/pkg/client"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.ReleaseMode)
	os.Exit(m.Run())
}

func TestOptions(t *testing.T) {
	for arguments, want := range map[string]string{
		"":                                   "",
		"--config a.yaml --port 9 --migrate": "",
		"migrate":                            `unexpected argument "migrate"`,
		"--migrate --healthcheck":            "cannot be combined",
		"--verify-models --bootstrap-project-admin": "cannot be combined",
		"--verify-models --verify-models-json":      "",
	} {
		o, err := parseOptions(strings.Fields(arguments))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %+v, %v, want %q", arguments, o, err, want)
		}
	}
	o, err := parseOptions(strings.Fields("--config a.yaml --port 9 --log-level debug --config-lenient --console --console-addr :1 --project-slug x"))
	if err != nil || o.config != "a.yaml" || o.load != (config.LoadOptions{Lenient: true, Port: 9, LogLevel: "debug"}) ||
		!o.console || o.consoleAddress != ":1" || o.bootstrapNaming.ProjectSlug != "x" || o.bootstrapNaming.OrganizationSlug != "default" {
		t.Errorf("options = %+v, %v", o, err)
	}
}

// output collects what the process prints.
type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(data)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// installation is a configuration in a directory of its own, whose provider is a server
// of the test.
type installation struct {
	t        *testing.T
	path     string // of the configuration
	database string
	url      string
	port     int
	provider string
	output   output
	stop     context.CancelFunc
	ended    chan error
}

func install(t *testing.T, provider http.HandlerFunc, server string) *installation {
	t.Helper()
	upstream := httptest.NewServer(provider)
	t.Cleanup(upstream.Close)
	directory := t.TempDir()
	i := &installation{
		t: t, path: filepath.Join(directory, "polaris.yaml"), database: filepath.Join(directory, "polaris.db"),
		port: freePort(t), provider: upstream.URL,
	}
	i.url = fmt.Sprintf("http://127.0.0.1:%d", i.port)
	i.configure(server, "")
	return i
}

func freePort(t *testing.T) int {
	t.Helper()
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = socket.Close() }()
	return socket.Addr().(*net.TCPAddr).Port
}

func (i *installation) configure(server, more string) {
	i.t.Helper()
	content := fmt.Sprintf(`version: 3
runtime:
  server: {host: 127.0.0.1, port: %d, %s}
  store: {driver: sqlite, dsn: %q}
  cache: {driver: memory}
providers:
  openai:
    credentials: {api_key: test}
    transport: {base_url: %s/v1}
    models: {use: [gpt-6.2-sol]}
%s`, i.port, server, i.database, i.provider, more)
	if err := os.WriteFile(i.path, []byte(content), 0o600); err != nil {
		i.t.Fatal(err)
	}
}

// replace changes a part of the configuration file.
func (i *installation) replace(old, replacement string) {
	i.t.Helper()
	content, err := os.ReadFile(i.path)
	if err == nil && strings.Count(string(content), old) != 1 {
		err = fmt.Errorf("the configuration does not have %q once", old)
	}
	if err = errors.Join(err, os.WriteFile(i.path, []byte(strings.Replace(string(content), old, replacement, 1)), 0o600)); err != nil {
		i.t.Fatal(err)
	}
}

func (i *installation) run(arguments ...string) (string, error) {
	var printed output
	err := run(i.t.Context(), append([]string{"--config", i.path}, arguments...), &printed)
	return printed.String(), err
}

// start runs the gateway until the test ends or calls stop.
func (i *installation) start(arguments ...string) {
	i.t.Helper()
	i.launch(arguments...)
	i.eventually("the gateway is ready", func() bool {
		_, err := i.run("--healthcheck")
		return err == nil
	})
}

// launch is start for a gateway that does not become ready.
func (i *installation) launch(arguments ...string) {
	i.t.Helper()
	logger := slog.Default()
	ctx, stop := context.WithCancel(context.Background())
	i.stop, i.ended = stop, make(chan error, 1)
	go func() { i.ended <- run(ctx, append([]string{"--config", i.path}, arguments...), &i.output) }()
	i.t.Cleanup(func() {
		stop()
		_ = i.wait()
		slog.SetDefault(logger)
	})
}

// wait returns the result of the process.
func (i *installation) wait() error {
	i.t.Helper()
	select {
	case err := <-i.ended:
		i.ended <- err
		return err
	case <-time.After(20 * time.Second):
		i.t.Fatalf("the process does not end:\n%s", i.output.String())
		return nil
	}
}

func (i *installation) eventually(what string, happened func() bool) {
	i.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !happened(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			i.t.Fatalf("waited in vain until %s:\n%s", what, i.output.String())
		}
		select {
		case err := <-i.ended:
			i.ended <- err
			i.t.Fatalf("the process ended before %s: %v\n%s", what, err, i.output.String())
		default:
		}
	}
}

func (i *installation) logged(text string) func() bool {
	return func() bool { return strings.Contains(i.output.String(), text) }
}

func (i *installation) chat(model, more string) (*http.Response, error) {
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"ping"}]%s}`, model, more)
	return http.Post(i.url+"/v1/chat/completions", "application/json", strings.NewReader(body))
}

func (i *installation) answers(model string) {
	i.t.Helper()
	response, err := i.chat(model, "")
	if err != nil {
		i.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(body), "pong") {
		i.t.Fatalf("%s: %d %s, %v", model, response.StatusCode, body, err)
	}
}

// recorded returns the usage records that are in the database after the process has ended.
func (i *installation) recorded() store.UsageReport {
	i.t.Helper()
	tables, err := sqlite.New(config.StoreConfig{Driver: "sqlite", DSN: i.database, MaxConnections: 1})
	if err != nil {
		i.t.Fatal(err)
	}
	defer func() { _ = tables.Close() }()
	totals, err := tables.GetUsage(i.t.Context(), store.UsageFilter{})
	if err != nil {
		i.t.Fatal(err)
	}
	return totals
}

func pong(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"1","object":"chat.completion","created":1,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
}

// streams begins an answer and goes on when it is told to.
func streams(goOn <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(text, finish, usage string) {
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":%s}]%s}\n\n", text, finish, usage)
			_ = http.NewResponseController(w).Flush()
		}
		event("po", "null", "")
		select {
		case <-goOn:
			event("ng", `"stop"`, `,"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}`)
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case <-r.Context().Done():
		}
	}
}

func TestGatewayFinishesItsWorkBeforeItStops(t *testing.T) {
	goOn := make(chan struct{})
	i := install(t, streams(goOn), "drain_delay: 300ms, shutdown_timeout: 10s")
	i.start()
	response, err := i.chat("openai/gpt-6.2-sol", `,"stream":true`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	i.stop()
	i.eventually("load balancers can see that the gateway is about to stop", func() bool {
		_, err := i.run("--healthcheck")
		return err != nil && strings.Contains(err.Error(), "HTTP 503") && strings.Contains(err.Error(), "draining")
	})
	i.eventually("no new connections are accepted", func() bool {
		_, err := i.run("--healthcheck")
		return err != nil && strings.Contains(err.Error(), "refused")
	})
	close(goOn)
	answer, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(answer), `"ng"`) || !strings.HasSuffix(string(answer), "data: [DONE]\n\n") {
		t.Errorf("the answer that was being written = %q, %v", answer, err)
	}
	if err := i.wait(); err != nil {
		t.Errorf("run() = %v", err)
	}
	if usage := i.recorded(); usage.TotalRequests != 1 || usage.TotalTokens != 5 {
		t.Errorf("usage records after the end = %+v", usage)
	}
	if strings.Contains(i.output.String(), "cut off") || strings.Contains(i.output.String(), `"level":"ERROR"`) {
		t.Errorf("log:\n%s", i.output.String())
	}
}

func TestGatewayCutsOffWhatTakesTooLong(t *testing.T) {
	i := install(t, streams(nil), "drain_delay: 0s, shutdown_timeout: 200ms")
	i.start()
	response, err := i.chat("openai/gpt-6.2-sol", `,"stream":true`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	start := time.Now()
	i.stop()
	if answer, err := io.ReadAll(response.Body); err == nil {
		t.Errorf("the unfinished answer looks complete: %q", answer)
	}
	if err := i.wait(); err != nil {
		t.Errorf("run() = %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("stopping took %v", took)
	}
	if usage := i.recorded(); usage.TotalRequests != 1 {
		t.Errorf("the request that was cut off is not recorded: %+v", usage)
	}
	if !strings.Contains(i.output.String(), "requests are cut off") || strings.Contains(i.output.String(), "requests did not end") {
		t.Errorf("log:\n%s", i.output.String())
	}
}

// The server does not count a connection that has become a socket among its requests.
func TestGatewayEndsRealtimeSessionsBeforeItStops(t *testing.T) {
	i := install(t, pong, "drain_delay: 0s, shutdown_timeout: 15s")
	i.replace("use: [gpt-6.2-sol]", "use: [gpt-realtime-2.1], overrides: {gpt-realtime-2.1: {realtime_session: {transport: openai_realtime}}}")
	i.start()
	caller, err := client.New(i.url)
	if err != nil {
		t.Fatal(err)
	}
	session, err := caller.CreateAudioSession(t.Context(), &client.AudioSessionRequest{Model: "openai/gpt-realtime-2.1"})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := caller.DialAudioSession(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	start := time.Now()
	i.stop()
	for err == nil {
		_, err = connection.Receive()
	}
	if !websocket.IsCloseError(errors.Unwrap(err), websocket.CloseServiceRestart) {
		t.Errorf("the session ended with %v", err)
	}
	if err := i.wait(); err != nil {
		t.Errorf("run() = %v", err)
	}
	if took := time.Since(start); took > 10*time.Second || strings.Contains(i.output.String(), "cut off") {
		t.Errorf("stopping took %v; log:\n%s", took, i.output.String())
	}
}

func TestGatewaySparesAProviderThatFails(t *testing.T) {
	var calls atomic.Int64
	i := install(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}, "drain_delay: 0s")
	i.replace("  cache: {driver: memory}\n", "  cache: {driver: memory}\n  reliability: {breaker_defaults: {min_samples: 3, open_for: 1h}}\n")
	i.start()
	for range 10 {
		response, err := i.chat("openai/gpt-6.2-sol", "")
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode < 500 {
			t.Errorf("status = %d", response.StatusCode)
		}
	}
	if calls.Load() != 3 {
		t.Errorf("the provider was called %d times, want 3", calls.Load())
	}
}

func TestGatewayReloadsItsConfiguration(t *testing.T) {
	i := install(t, pong, "drain_delay: 0s")
	i.start("--log-level", "debug")
	i.answers("openai/gpt-6.2-sol")
	if response, err := i.chat("fresh", ""); err != nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown name = %v, %v", response, err)
	}

	i.configure("drain_delay: 0s", "routing: {aliases: {fresh: openai/gpt-6.2-sol}}\n")
	i.eventually("the new alias works", i.logged("configuration reloaded"))
	i.answers("fresh")
	i.configure("drain_delay: 0s", "routing: {aliases: {fresh: [}}\n")
	i.eventually("the mistake is reported", i.logged("the configuration was not reloaded"))
	i.answers("fresh")
	i.configure("drain_delay: 1s", "")
	i.eventually("the setting that needs a restart is reported", i.logged("runtime.server cannot change without a restart"))
	i.answers("fresh")
}

func TestGatewayDoesNotStart(t *testing.T) {
	i := install(t, pong, "drain_delay: 0s")
	socket, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", i.port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func(logger *slog.Logger) func() { return func() { slog.SetDefault(logger) } }(slog.Default()))
	if _, err := i.run(); err == nil || !strings.Contains(err.Error(), "api: listen tcp") {
		t.Errorf("with a port that is taken: %v", err)
	}
	_ = socket.Close()
	if _, err := i.run("--console"); err == nil || !strings.Contains(err.Error(), "make build-console") {
		t.Errorf("without a console to serve: %v", err)
	}
	if _, err := i.run("--port", "70000"); err == nil || !strings.Contains(err.Error(), "between 1 and 65535") {
		t.Errorf("with an impossible port: %v", err)
	}
	if _, err := i.run("--config", filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("started without a configuration")
	}
	i.configure("drain_delay: 0s", "pricing: {file: missing.yaml}\n")
	if _, err := i.run(); err == nil {
		t.Error("started without its prices")
	}
}

func TestCommands(t *testing.T) {
	t.Cleanup(func(logger *slog.Logger) func() { return func() { slog.SetDefault(logger) } }(slog.Default()))
	i := install(t, pong, "drain_delay: 0s")
	if printed, err := i.run("--version"); err != nil || !strings.HasPrefix(printed, "polaris dev (unknown") {
		t.Errorf("--version: %q, %v", printed, err)
	}
	if printed, err := i.run("--migrate"); err != nil || !strings.Contains(printed, "up to date") {
		t.Errorf("--migrate: %q, %v", printed, err)
	}
	if usage := i.recorded(); usage.TotalRequests != 0 {
		t.Errorf("a new database has records: %+v", usage)
	}
	printed, err := i.run("--verify-models-json")
	if !json.Valid([]byte(printed)) || !strings.Contains(printed, "openai/gpt-6.2-sol") {
		t.Errorf("--verify-models-json: %q, %v", printed, err)
	}
	if printed, err := i.run("--verify-models"); !strings.Contains(printed, "openai/gpt-6.2-sol") {
		t.Errorf("--verify-models: %q, %v", printed, err)
	}
	i.configure("drain_delay: 0s", "routing: {aliases: {lost: openai/gpt-9}}\n")
	for _, option := range []string{"--verify-models", "--verify-models-json"} {
		if printed, err := i.run(option); !strings.Contains(printed, "openai/gpt-9") || err == nil || !strings.Contains(err.Error(), "verification of the configured models failed") {
			t.Errorf("%s with a name that leads nowhere: %q, %v", option, printed, err)
		}
	}
	if _, err := i.run("--healthcheck"); err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("--healthcheck without a gateway: %v", err)
	}
	if _, err := i.run("--bootstrap-project-admin", "--bootstrap-output", "key.json"); err == nil || !strings.Contains(err.Error(), "deployment.profile: production") {
		t.Errorf("--bootstrap-project-admin without projects: %v", err)
	}
}

func TestHealthcheckFindsTheGateway(t *testing.T) {
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ready.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(ready.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "0.0.0.0", "[::]", "localhost", ""} {
		cfg := config.Default()
		cfg.Deployment.Profile = config.DeploymentProduction
		cfg.Observability.Metrics.ListenAddress = host + ":" + port
		if err := checkHealth(t.Context(), &cfg); err != nil {
			t.Errorf("%q: %v", host, err)
		}
	}
}

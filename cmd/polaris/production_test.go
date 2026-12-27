// The provider of these tests has a certificate that only they trust.
//go:debug x509usefallbackroots=1

package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/JiaCheng2004/Polaris/internal/servicetest"
)

var trustProvider = sync.OnceFunc(func() {
	server := httptest.NewUnstartedServer(nil)
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	x509.SetFallbackRoots(roots)
})

// wire passes connections on to a server until it is cut.
type wire struct {
	t       *testing.T
	target  string
	address string

	mu     sync.Mutex
	socket net.Listener
	ends   []net.Conn
}

// lay returns a wire to the server of a URL, and the URL with the address of the wire.
func lay(t *testing.T, location string) (*wire, string) {
	t.Helper()
	target, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	w := &wire{t: t, target: target.Host, address: "127.0.0.1:0"}
	w.mend()
	t.Cleanup(w.cut)
	target.Host = w.address
	return w, target.String()
}

func (w *wire) mend() {
	w.t.Helper()
	socket, err := net.Listen("tcp", w.address)
	if err != nil {
		w.t.Fatal(err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.socket, w.address = socket, socket.Addr().String()
	go func() {
		for {
			near, err := socket.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", w.target)
			if err != nil {
				_ = near.Close()
				continue
			}
			w.mu.Lock()
			if w.socket == socket {
				w.ends = append(w.ends, near, far)
			} else {
				_, _ = near.Close(), far.Close()
			}
			w.mu.Unlock()
			for _, way := range [][2]net.Conn{{near, far}, {far, near}} {
				go func() {
					_, _ = io.Copy(way[0], way[1])
					_, _ = near.Close(), far.Close()
				}()
			}
		}
	}()
}

func (w *wire) cut() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.socket != nil {
		_ = w.socket.Close()
	}
	for _, end := range w.ends {
		_ = end.Close()
	}
	w.socket, w.ends = nil, nil
}

// production is an installation of the shipped production configuration with real services.
type production struct {
	*installation
	private                  string // address of the listener for operators
	secrets                  string // file with the first API key
	key                      string
	database, cache, objects *wire
	calls                    atomic.Int64 // of the provider
}

func installProduction(t *testing.T) *production {
	t.Helper()
	trustProvider()
	p := new(production)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.calls.Add(1)
		pong(w, r)
	}))
	t.Cleanup(upstream.Close)
	shipped, err := filepath.Abs("../../config")
	if err != nil {
		t.Fatal(err)
	}
	directory, port, privatePort := t.TempDir(), freePort(t), freePort(t)
	p.installation = &installation{t: t, path: filepath.Join(directory, "polaris.yaml"), url: fmt.Sprintf("http://127.0.0.1:%d", port)}
	p.private, p.secrets = fmt.Sprintf("127.0.0.1:%d", privatePort), filepath.Join(directory, "secrets", "admin.json")

	environment := map[string]string{
		"POLARIS_API_KEY_PEPPER":             strings.Repeat("p", 32),
		"POLARIS_TOKEN_SIGNING_KEY":          strings.Repeat("s", 32),
		"POLARIS_FILE_LIFECYCLE_KEY":         strings.Repeat("l", 32),
		"POLARIS_FILES_S3_BUCKET":            "polaris",
		"POLARIS_FILES_S3_REGION":            "us-east-1",
		"POLARIS_FILES_S3_ACCESS_KEY_ID":     servicetest.S3AccessKeyID,
		"POLARIS_FILES_S3_SECRET_ACCESS_KEY": servicetest.S3SecretAccessKey,
		"OPENAI_API_KEY":                     "test",
	}
	p.database, environment["DATABASE_URL"] = lay(t, servicetest.Database(t))
	p.cache, environment["VALKEY_URL"] = lay(t, servicetest.Address(t, servicetest.Valkey))
	p.objects, environment["POLARIS_FILES_S3_ENDPOINT"] = lay(t, servicetest.Address(t, servicetest.S3))
	for name, value := range environment {
		t.Setenv(name, value)
	}
	content := fmt.Sprintf(`version: 3
imports: [%[1]q]
runtime:
  server: {host: 127.0.0.1, port: %[2]d, drain_delay: 0s, shutdown_timeout: 10s}
  security: {dangerously_allow_insecure_dependency_transport: true}
  provider_manifests: {directory: %[3]q, allow_quarantined: true, allow_preview: true}
  cache: {rate_limit: {default: 1000/min}}
  files: {storage: {s3: {use_ssl: false}}}
  observability: {metrics: {listen_address: %[4]q}}
providers:
  openai: {transport: {base_url: %[5]q}}
`, filepath.Join(shipped, "polaris.example.yaml"), port, filepath.Join(shipped, "provider-manifests"), p.private, upstream.URL+"/v1")
	if err := os.WriteFile(p.path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// command runs a command that must succeed.
func (p *production) command(arguments ...string) {
	p.t.Helper()
	if printed, err := p.run(arguments...); err != nil {
		p.t.Fatalf("%v: %v\n%s", arguments, err, printed)
	}
}

// bootstrap creates a project and returns the API key of its administrator, which it leaves
// in the file.
func (p *production) bootstrap(file string, names ...string) string {
	p.t.Helper()
	p.command(append([]string{"--bootstrap-project-admin", "--bootstrap-output", file}, names...)...)
	content, err := os.ReadFile(file)
	if err != nil {
		p.t.Fatal(err)
	}
	var written struct {
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(content, &written); err != nil || written.APIKey == "" {
		p.t.Fatalf("the file has no API key: %v", err)
	}
	return written.APIKey
}

type reply struct {
	status int
	header http.Header
	text   string
}

// member returns a member of the JSON object in the answer.
func (r reply) member(name string) string {
	var object map[string]any
	if err := json.Unmarshal([]byte(r.text), &object); err != nil || object[name] == nil {
		return ""
	}
	return fmt.Sprint(object[name])
}

func (p *production) ask(method, location, contentType, body, idempotencyKey string) reply {
	p.t.Helper()
	if strings.HasPrefix(location, "/") {
		location = p.url + location
	}
	request, err := http.NewRequestWithContext(p.t.Context(), method, location, strings.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+p.key)
	if body != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		p.t.Fatal(err)
	}
	return reply{response.StatusCode, response.Header, string(answer)}
}

// must is ask for an answer that must have the status.
func (p *production) must(status int, method, location, body, idempotencyKey string) reply {
	p.t.Helper()
	answer := p.ask(method, location, "application/json", body, idempotencyKey)
	if answer.status != status {
		p.t.Fatalf("%s %s = %d %s, want %d", method, location, answer.status, answer.text, status)
	}
	return answer
}

const ping = `{"model":"fast-chat","messages":[{"role":"user","content":"ping"}]}`

func (p *production) upload(status int, name string) reply {
	p.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", name+".txt")
	if err != nil {
		p.t.Fatal(err)
	}
	_, _ = io.WriteString(part, "content of "+name)
	_ = form.Close()
	answer := p.ask(http.MethodPost, "/v1/files", form.FormDataContentType(), body.String(), name)
	if answer.status != status {
		p.t.Fatalf("upload = %d %s, want %d", answer.status, answer.text, status)
	}
	return answer
}

func (p *production) contentURL(file reply) string {
	p.t.Helper()
	var document struct {
		Polaris struct {
			ContentURL string `json:"content_url"`
		} `json:"polaris"`
	}
	if err := json.Unmarshal([]byte(file.text), &document); err != nil || document.Polaris.ContentURL == "" {
		p.t.Fatalf("file = %s, %v", file.text, err)
	}
	return document.Polaris.ContentURL
}

func (p *production) restart() {
	p.t.Helper()
	p.stop()
	if err := p.wait(); err != nil {
		p.t.Fatalf("run() = %v", err)
	}
	p.start()
}

func (p *production) mustNotLogErrors() {
	p.t.Helper()
	for line := range strings.Lines(p.output.String()) {
		if strings.Contains(line, `"level":"ERROR"`) {
			p.t.Errorf("logged %s", line)
		}
	}
}

// From an empty database to requests of a project, with the shipped configuration.
func TestProduction(t *testing.T) {
	t.Cleanup(func(logger *slog.Logger) func() { return func() { slog.SetDefault(logger) } }(slog.Default()))
	p := installProduction(t)

	// Only --migrate changes the tables.
	bootstrap := []string{"--bootstrap-project-admin", "--bootstrap-output", p.secrets}
	for _, arguments := range [][]string{nil, bootstrap} {
		if _, err := p.run(arguments...); err == nil || !strings.Contains(err.Error(), "polaris --migrate") {
			t.Errorf("%v with an empty database: %v", arguments, err)
		}
	}
	p.command("--migrate")
	p.command("--migrate")
	p.key = p.bootstrap(p.secrets)
	if again := p.bootstrap(p.secrets); again != p.key {
		t.Error("the repeated command has created another key")
	}
	if _, err := p.run("--bootstrap-project-admin", "--bootstrap-output", p.secrets+".renamed", "--project-name", "Renamed"); err == nil ||
		!strings.Contains(err.Error(), `the project "default" exists already with another name`) {
		t.Errorf("a project with another name: %v", err)
	}
	if _, err := os.Stat(p.secrets + ".renamed"); !os.IsNotExist(err) {
		t.Errorf("the file with a useless key is still there: %v", err)
	}
	replacement := p.bootstrap(p.secrets + ".replacement") // for somebody who has lost the first key
	second := p.bootstrap(p.secrets+".second", "--project-slug", "second", "--project-name", "Second project")

	p.start()
	for path, status := range map[string]int{"/health": http.StatusOK, "/ready": http.StatusNotFound, "/metrics": http.StatusNotFound} {
		p.must(status, http.MethodGet, path, "", "")
	}
	p.must(http.StatusOK, http.MethodGet, "http://"+p.private+"/ready", "", "")

	const month = `{"name":"Month","limit_nanos":"900000000000","window":"monthly"}`
	budget := p.must(http.StatusCreated, http.MethodPost, "/v1/budgets", month, "budget")
	if answer := p.must(http.StatusOK, http.MethodPost, "/v1/chat/completions", ping, ""); !strings.Contains(answer.text, "pong") || answer.header.Get("X-RateLimit-Remaining") == "" {
		t.Errorf("answer = %v %s", answer.header, answer.text)
	}
	if metrics := p.must(http.StatusOK, http.MethodGet, "http://"+p.private+"/metrics", "", ""); !strings.Contains(metrics.text, "polaris_requests_total") {
		t.Errorf("metrics = %.2000s", metrics.text)
	}
	session := p.must(http.StatusOK, http.MethodPost, "/v1/realtime/sessions", `{"model":"default-realtime","voice":"marin"}`, "")
	if session.member("client_secret") == "" {
		t.Errorf("realtime session = %s", session.text)
	}
	kept, deleted := p.upload(http.StatusOK, "kept"), p.upload(http.StatusOK, "deleted")
	p.must(http.StatusNoContent, http.MethodDelete, "/v1/files/"+deleted.member("id"), "", "")

	p.restart()
	if content := p.must(http.StatusOK, http.MethodGet, p.contentURL(kept), "", ""); content.text != "content of kept" {
		t.Errorf("content = %q", content.text)
	}
	if again := p.must(http.StatusCreated, http.MethodPost, "/v1/budgets", month, "budget"); again.text != budget.text || again.header.Get("Idempotency-Replayed") != "true" {
		t.Errorf("the repeated request = %v %s, want %s", again.header, again.text, budget.text)
	}
	usage := p.must(http.StatusOK, http.MethodGet, "/v1/usage?group_by=model", "", "")
	if !strings.Contains(usage.text, `"openai/gpt-6-luna"`) || !strings.Contains(usage.text, `"total_tokens":5`) {
		t.Errorf("usage = %s", usage.text)
	}
	events := p.must(http.StatusOK, http.MethodGet, "/v1/admin/audit-events?limit=100", "", "")
	for kind, count := range map[string]int{"hard_budget.created": 1, "file.upload": 2, "file.delete": 1, "service_account.created": 2, "api_key.created": 2} {
		if found := strings.Count(events.text, `"`+kind+`"`); found != count {
			t.Errorf("%d audit events %s, want %d: %s", found, kind, count, events.text)
		}
	}

	project := func() string { return p.must(http.StatusOK, http.MethodGet, "/v1/project", "", "").text }
	file, first := "/v1/files/"+kept.member("id"), project()
	p.key = replacement
	p.must(http.StatusOK, http.MethodGet, file, "", "")
	if other := project(); other != first {
		t.Errorf("another administrator belongs to %s, want %s", other, first)
	}
	p.key = second
	p.must(http.StatusNotFound, http.MethodGet, file, "", "")
	if budgets := p.must(http.StatusOK, http.MethodGet, "/v1/budgets", "", ""); strings.Contains(budgets.text, "Month") || project() == first {
		t.Errorf("the second project sees the first: %s, %s", budgets.text, project())
	}

	closing := documentedStatement(t, "UPDATE projects")
	closing = strings.NewReplacer("'platform'", "'second'", "'acme'", "'default'").Replace(closing)
	reopening := strings.NewReplacer("'archived'", "'active'", "now()", "NULL").Replace(closing)
	p.change(closing)
	p.must(http.StatusUnauthorized, http.MethodGet, "/v1/project", "", "")
	p.must(http.StatusUnauthorized, http.MethodPost, "/v1/chat/completions", ping, "")
	p.key = replacement
	p.must(http.StatusOK, http.MethodPost, "/v1/chat/completions", ping, "")
	p.change(reopening)
	p.key = second
	p.must(http.StatusOK, http.MethodPost, "/v1/chat/completions", ping, "")
	p.mustNotLogErrors()
}

// documentedStatement returns the SQL statement of the documentation that begins like this.
func documentedStatement(t *testing.T, beginning string) string {
	t.Helper()
	page, err := os.ReadFile("../../docs/AUTHENTICATION.md")
	if err != nil {
		t.Fatal(err)
	}
	_, found, _ := strings.Cut(string(page), "```sql\n"+beginning)
	statement, _, complete := strings.Cut(found, "```")
	if !complete {
		t.Fatalf("the documentation has no statement %q", beginning)
	}
	return beginning + statement
}

// change runs a statement that must change one row.
func (p *production) change(statement string) {
	p.t.Helper()
	connection, err := pgx.Connect(p.t.Context(), os.Getenv("DATABASE_URL"))
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = connection.Close(context.Background()) }()
	if changed, err := connection.Exec(p.t.Context(), statement); err != nil || changed.RowsAffected() != 1 {
		p.t.Fatalf("%s\nchanged %d rows, %v", statement, changed.RowsAffected(), err)
	}
}

// A service that fails costs what needs it, and nothing has to be restarted afterwards.
func TestProductionOutages(t *testing.T) {
	t.Cleanup(func(logger *slog.Logger) func() { return func() { slog.SetDefault(logger) } }(slog.Default()))
	p := installProduction(t)
	p.command("--migrate")
	p.key = p.bootstrap(p.secrets)
	p.start()
	readiness := func(want string) func() bool {
		return func() bool {
			return strings.Contains(p.ask(http.MethodGet, "http://"+p.private+"/ready", "", "", "").text, want)
		}
	}
	chat := func(want int) reply {
		t.Helper()
		return p.must(want, http.MethodPost, "/v1/chat/completions", ping, "")
	}
	chat(http.StatusOK)
	file := p.upload(http.StatusOK, "first")

	for _, outage := range []struct {
		wire         *wire
		report, code string
	}{
		{p.database, `"store":"unavailable"`, "auth_lookup_failed"},
		{p.cache, `"cache":"unavailable"`, "rate_limiter_unavailable"}, // Production does not go on without its rate limits.
	} {
		outage.wire.cut()
		p.eventually("the outage is reported: "+outage.report, readiness(outage.report))
		if refused := chat(http.StatusServiceUnavailable); !strings.Contains(refused.text, outage.code) {
			t.Errorf("%s: %s", outage.report, refused.text)
		}
		p.must(http.StatusOK, http.MethodGet, "/health", "", "")
		outage.wire.mend()
		p.eventually("the outage is over: "+outage.report, readiness(`"status":"ready"`))
		chat(http.StatusOK)
	}
	if p.calls.Load() != 3 {
		t.Errorf("%d calls of the provider, want 3", p.calls.Load())
	}

	p.objects.cut()
	p.upload(http.StatusServiceUnavailable, "second")
	p.must(http.StatusServiceUnavailable, http.MethodGet, p.contentURL(file), "", "")
	chat(http.StatusOK)
	p.objects.mend()
	p.must(http.StatusOK, http.MethodGet, p.contentURL(file), "", "")
	p.upload(http.StatusOK, "second")

	p.stop()
	if err := p.wait(); err != nil {
		t.Errorf("run() = %v", err)
	}

	// Without the database, a process does not start. Without the cache it does, and waits.
	p.database.cut()
	if _, err := p.run(); err == nil || !strings.Contains(err.Error(), "reach the database") {
		t.Errorf("started without a database: %v", err)
	}
	p.database.mend()
	p.cache.cut()
	p.launch()
	p.eventually("the health check names the cache", func() bool {
		_, err := p.run("--healthcheck")
		return err != nil && strings.Contains(err.Error(), `"cache":"unavailable"`)
	})
	chat(http.StatusServiceUnavailable)
	p.cache.mend()
	p.eventually("the gateway is ready", readiness(`"status":"ready"`))
	chat(http.StatusOK)
}

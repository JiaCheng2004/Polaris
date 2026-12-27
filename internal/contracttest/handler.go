// Package contracttest holds the handlers that a test calls against the public contract,
// spec/openapi/polaris.v1.yaml and spec/asyncapi/polaris.v1.yaml. Whatever the gateway accepts
// and whatever it answers must be described there, so every test of a route also tests the
// contract.
package contracttest

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// maxBody is how much of a body is kept. A longer one is not compared with its schema.
const maxBody = 4 << 20

// Handler returns next. The test fails when an exchange does not agree with the contract.
func Handler(t testing.TB, next http.Handler) http.Handler {
	t.Helper()
	contract, err := load()
	if err != nil {
		t.Fatalf("read the contract: %v", err)
	}
	return watch(t, contract, next)
}

func watch(t testing.TB, contract *document, next http.Handler) http.Handler {
	// A server may still be busy with a request when the test has ended.
	var mu sync.Mutex
	ended := false
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		ended = true
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, answer := &recording{}, &answer{ResponseWriter: w}
		if r.Body != nil {
			r.Body = &body{r.Body, sent}
		}
		next.ServeHTTP(answer, r) // An aborted answer panics and is not checked.
		answer.status = cmp.Or(answer.status, http.StatusOK)
		problems := contract.compare(r, sent, answer)
		mu.Lock()
		defer mu.Unlock()
		if !ended && len(problems) > 0 {
			t.Errorf("%s %s = %d does not agree with the contract:\n%s", r.Method, r.URL.Path, answer.status, strings.Join(problems, "\n"))
		}
	})
}

// compare lists what the contract does not say about an exchange.
func (d *document) compare(r *http.Request, sent *recording, answer *answer) (problems []string) {
	operation, item := d.operation(r.Method, r.URL.Path)
	status := answer.status
	if operation.value == nil {
		if status != http.StatusNotFound && status != http.StatusMethodNotAllowed && r.Method != http.MethodOptions {
			problems = append(problems, "there is no such operation")
		}
		return problems
	}
	add := func(what string, err error) {
		if err != nil {
			problems = append(problems, what+": "+err.Error())
		}
	}
	add("answer", d.compareAnswer(operation, answer))
	if status < 300 {
		add("request", d.compareRequest(operation, item, r, sent))
	}
	// What the decoder cannot read, the contract must not permit.
	if status == http.StatusBadRequest && bytes.Contains(answer.sent.Bytes(), []byte(`"code":"invalid_json"`)) && sent.complete() &&
		jsonstrict.Check(sent.Bytes()) == nil && d.compareBody(operation, "application/json", sent) == nil {
		problems = append(problems, "request: the contract permits a body that is refused as invalid_json: "+sent.String())
	}
	return problems
}

func (d *document) compareRequest(operation, item node, r *http.Request, sent *recording) error {
	query := d.parameters(operation, item, "query")
	for name, values := range r.URL.Query() {
		parameter, ok := query[name]
		if !ok {
			return fmt.Errorf("the query parameter %s is not described", name)
		}
		schema := d.get(parameter, "schema")
		for _, value := range values {
			if err := d.check(parameter.pointer+"/schema", d.typed(schema, value)); err != nil {
				return fmt.Errorf("the query parameter %s: %w", name, err)
			}
		}
	}
	for name, parameter := range d.parameters(operation, item, "header") {
		if parameter.value["required"] == true && r.Header.Get(name) == "" {
			return fmt.Errorf("the header %s is described as required", name)
		}
	}
	description := d.get(operation, "requestBody")
	if description.value == nil {
		return nil
	}
	if sent.length == 0 {
		if description.value["required"] == true {
			return errors.New("the body is described as required")
		}
		return nil
	}
	return d.compareBody(operation, r.Header.Get("Content-Type"), sent)
}

func (d *document) compareBody(operation node, contentType string, sent *recording) error {
	content := d.get(operation, "requestBody", "content")
	name, parameters, _ := mime.ParseMediaType(contentType)
	if name == "" || name == "text/plain" {
		name = "application/json" // The gateway reads JSON whatever its type is called.
	}
	media := d.get(content, name)
	if media.value == nil {
		return fmt.Errorf("a body of the type %q is not described", contentType)
	}
	if !sent.complete() {
		return nil
	}
	if name == "multipart/form-data" {
		return d.compareForm(media, multipart.NewReader(bytes.NewReader(sent.Bytes()), parameters["boundary"]))
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(sent.Bytes()))
	if err != nil {
		return err
	}
	err = d.check(media.pointer+"/schema", value)
	if err != nil && d.check(media.pointer+"/schema", withoutNulls(value)) == nil {
		return nil
	}
	return err
}

// withoutNulls returns a request without its members that are null. The contract says once,
// for all requests, that they count as absent.
func withoutNulls(value any) any {
	switch value := value.(type) {
	case map[string]any:
		kept := make(map[string]any, len(value))
		for name, member := range value {
			if member != nil {
				kept[name] = withoutNulls(member)
			}
		}
		return kept
	case []any:
		kept := make([]any, len(value))
		for i, element := range value {
			kept[i] = withoutNulls(element)
		}
		return kept
	default:
		return value
	}
}

func (d *document) compareForm(media node, form *multipart.Reader) error {
	fields, properties := map[string]any{}, d.get(media, "schema", "properties")
	for {
		part, err := form.NextPart()
		if err == io.EOF {
			return d.check(media.pointer+"/schema", fields)
		}
		if err != nil {
			return err
		}
		content, err := io.ReadAll(part)
		if err != nil {
			return err
		}
		if len(content) > 0 { // Otherwise the field counts as absent, as the contract says.
			fields[part.FormName()] = d.typed(d.get(properties, part.FormName()), string(content))
		}
	}
}

func (d *document) compareAnswer(operation node, answer *answer) error {
	description := d.get(operation, "responses", strconv.Itoa(answer.status))
	if description.value == nil {
		description = d.get(operation, "responses", "default")
	}
	if description.value == nil {
		return errors.New("the status is not described")
	}
	return errors.Join(d.compareHeaders(description, answer), d.compareContent(description, answer))
}

func (d *document) compareHeaders(description node, answer *answer) error {
	described := map[string]bool{}
	for name := range d.get(description, "headers").value {
		described[http.CanonicalHeaderKey(name)] = true
	}
	var unknown []string
	for name := range answer.Header() {
		if !described[name] && !slices.Contains(ordinaryHeaders, name) && !strings.HasPrefix(name, "Access-Control-") {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return fmt.Errorf("the headers %s are not described", strings.Join(unknown, ", "))
	}
	return nil
}

func (d *document) compareContent(description node, answer *answer) error {
	content := d.get(description, "content")
	contentType, _, _ := mime.ParseMediaType(answer.Header().Get("Content-Type"))
	if contentType == "" && answer.sent.length == 0 {
		if content.value != nil {
			return errors.New("the answer has no body, but one is described")
		}
		return nil
	}
	kind, _, _ := strings.Cut(contentType, "/")
	media := node{}
	for _, name := range []string{contentType, kind + "/*", "*/*"} {
		if media.value == nil {
			media = d.get(content, name)
		}
	}
	if media.value == nil {
		return fmt.Errorf("a body of the type %q is not described: %.300s", contentType, answer.sent.Bytes())
	}
	if !answer.sent.complete() {
		return nil
	}
	switch contentType {
	case "application/json":
		return d.compareJSON(media, answer.sent.Bytes())
	case "text/event-stream":
		return d.compareEvents(media, answer.sent.String())
	}
	return nil
}

func (d *document) compareJSON(media node, text []byte) error {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(text))
	if err != nil {
		return err
	}
	if err := d.check(media.pointer+"/schema", value); err != nil {
		return fmt.Errorf("%w\n%s", err, text)
	}
	return nil
}

// compareEvents compares the data of every event with the schema, which describes one of them.
func (d *document) compareEvents(media node, stream string) error {
	for event := range strings.SplitSeq(stream, "\n\n") {
		var data []string
		for line := range strings.SplitSeq(event, "\n") {
			if value, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(value, " "))
			}
		}
		text := strings.Join(data, "\n")
		if text == "" || text == "[DONE]" {
			continue
		}
		if err := d.compareJSON(media, []byte(text)); err != nil {
			return err
		}
	}
	return nil
}

// ordinaryHeaders need no description, because they mean what HTTP says or stand on every answer.
var ordinaryHeaders = []string{
	"Allow", "Cache-Control", "Connection", "Content-Length", "Content-Type", "Date", "Pragma", "Vary",
	"X-Accel-Buffering", "X-Content-Type-Options", "X-Ratelimit-Remaining", "X-Request-Id", "X-Trace-Id",
}

// recording keeps the beginning of a body.
type recording struct {
	bytes.Buffer
	length int
}

func (r *recording) keep(data []byte) {
	r.length += len(data)
	if r.length <= maxBody {
		_, _ = r.Write(data)
	}
}

func (r *recording) complete() bool { return r.length == r.Len() }

// body keeps what the handler reads.
type body struct {
	io.ReadCloser
	read *recording
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.keep(p[:n])
	return n, err
}

// answer keeps what the handler writes.
type answer struct {
	http.ResponseWriter
	status int
	sent   recording
}

func (a *answer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *answer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	n, err := a.ResponseWriter.Write(p)
	a.sent.keep(p)
	return n, err
}

func (a *answer) Flush() { _ = http.NewResponseController(a.ResponseWriter).Flush() }

func (a *answer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	a.status = http.StatusSwitchingProtocols
	return http.NewResponseController(a.ResponseWriter).Hijack()
}

func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

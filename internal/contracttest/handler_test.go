package contracttest

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const small = `
paths:
  /things:
    get:
      parameters:
        - {name: limit, in: query, schema: {type: integer, minimum: 1}}
        - {name: kind, in: query, schema: {type: string}}
      responses:
        "200":
          description: Things.
          headers: {X-Count: {schema: {type: integer}}}
          content: {application/json: {schema: {$ref: "#/components/schemas/Thing"}}}
        "204": {description: Nothing.}
        default: {$ref: "#/components/responses/Error"}
    post:
      parameters:
        - {name: Idempotency-Key, in: header, required: true, schema: {type: string}}
      requestBody:
        required: true
        content:
          application/json: {schema: {$ref: "#/components/schemas/Thing"}}
          multipart/form-data:
            schema:
              type: object
              additionalProperties: false
              required: [name]
              properties: {name: {type: string}, count: {type: integer}}
      responses:
        "204": {description: Done.}
        "400":
          description: Refused.
          content: {application/json: {schema: {type: object}}}
  /things/{id}:
    parameters:
      - {name: id, in: path, required: true, schema: {type: string}}
    get:
      responses:
        "101": {description: A socket.}
        "200": {description: A picture., content: {image/*: {schema: {type: string}}}}
  /things/latest:
    get:
      responses:
        "200": {description: The latest., content: {text/event-stream: {schema: {$ref: "#/components/schemas/Thing"}}}}
  /rest/{id}/{path}:
    get:
      responses:
        "204": {description: Nothing.}
components:
  responses:
    Error:
      description: An error.
      content: {application/json: {schema: {type: object, required: [error]}}}
  schemas:
    Thing:
      type: object
      additionalProperties: false
      required: [name]
      properties: {name: {type: string}, next: {$ref: "#/components/schemas/Thing"}, tags: {type: array, items: {$ref: "#/components/schemas/Thing"}}}
`

// recorder is a test that is told about mistakes.
type recorder struct {
	testing.TB
	reports []string
	end     func()
}

func (r *recorder) Helper()          {}
func (r *recorder) Cleanup(f func()) { r.end = f }
func (r *recorder) Errorf(format string, values ...any) {
	r.reports = append(r.reports, fmt.Sprintf(format, values...))
}

func contract(t *testing.T) *document {
	t.Helper()
	d, err := parse([]byte(small))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func answers(status int, contentType, body string, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		for _, name := range headers {
			w.Header().Set(name, "1")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func form(t *testing.T, fields ...string) (string, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for i := 0; i < len(fields); i += 2 {
		if err := writer.WriteField(fields[i], fields[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.String(), writer.FormDataContentType()
}

func TestHandler(t *testing.T) {
	const thing = `{"name":"a"}`
	empty := answers(http.StatusNoContent, "", "")
	for name, test := range map[string]struct {
		request string // method, path, and body
		header  map[string]string
		next    http.HandlerFunc
		want    string // what the report says; empty if there must be none
	}{
		"as described":       {"GET /things?limit=3&kind=4", nil, answers(200, "application/json", thing, "X-Count", "X-Request-Id"), ""},
		"by default":         {"GET /things", nil, answers(500, "application/json", `{"error":{}}`), ""},
		"no body":            {"GET /things", nil, empty, ""},
		"unknown path":       {"GET /nothing", nil, answers(404, "text/plain", "?"), ""},
		"wrong method":       {"DELETE /things", nil, answers(405, "text/plain", "?"), ""},
		"preflight":          {"OPTIONS /things", nil, empty, ""},
		"unknown operation":  {"GET /nothing", nil, empty, "there is no such operation"},
		"unknown status":     {"GET /things/latest", nil, answers(500, "", ""), "answer: the status is not described"},
		"unknown header":     {"GET /things", nil, answers(204, "", "", "X-Secret", "Access-Control-Max-Age"), "answer: the headers X-Secret are not described"},
		"unknown type":       {"GET /things", nil, answers(200, "text/html", "<p>"), `a body of the type "text/html" is not described: <p>`},
		"body without need":  {"GET /things", nil, answers(204, "text/plain", ""), `a body of the type "text/plain" is not described`},
		"missing body":       {"GET /things", nil, answers(200, "", ""), "the answer has no body, but one is described"},
		"wrong body":         {"GET /things", nil, answers(200, "application/json", `{"name":1}`), "at '/name'"},
		"broken body":        {"GET /things", nil, answers(200, "application/json", `{"name"`), "unexpected EOF"},
		"wrong nested body":  {"GET /things", nil, answers(200, "application/json", `{"name":"a","tags":[{}]}`), "at '/tags/0': missing property 'name'"},
		"null in an answer":  {"GET /things", nil, answers(200, "application/json", `{"name":"a","next":null}`), "at '/next'"},
		"kind of types":      {"GET /things/7", nil, answers(200, "image/png", "PNG"), ""},
		"events":             {"GET /things/latest", nil, answers(200, "text/event-stream", ": wait\n\nevent: a\ndata: {\"name\":\ndata: \"a\"}\n\ndata: [DONE]\n\n"), ""},
		"wrong event":        {"GET /things/latest", nil, answers(200, "text/event-stream", "data: "+thing+"\n\ndata: {}\n\n"), "missing property 'name'"},
		"rest of a path":     {"GET /rest/1/a/b", nil, empty, ""},
		"no rest of a path":  {"GET /rest/1", nil, empty, "there is no such operation"},
		"unknown query":      {"GET /things?order=up", nil, empty, "request: the query parameter order is not described"},
		"wrong query":        {"GET /things?limit=0", nil, empty, "request: the query parameter limit"},
		"query of no number": {"GET /things?limit=many", nil, empty, "request: the query parameter limit"},
		"refused query":      {"GET /things?order=up", nil, answers(500, "application/json", `{"error":{}}`), ""},
		"request":            {"POST /things " + thing, nil, empty, ""},
		"request as text":    {"POST /things " + thing, map[string]string{"Content-Type": "text/plain"}, empty, ""},
		"null in a request":  {`POST /things {"name":"a","next":null,"tags":[{"name":"b","next":null}]}`, nil, empty, ""},
		"wrong request":      {`POST /things {"nme":"a"}`, nil, empty, "request: "},
		"no request":         {"POST /things", nil, empty, "request: the body is described as required"},
		"unknown request":    {"POST /things a", map[string]string{"Content-Type": "text/csv"}, empty, `request: a body of the type "text/csv" is not described`},
		"missing header":     {"POST /things " + thing, map[string]string{"Idempotency-Key": ""}, empty, "request: the header Idempotency-Key is described as required"},
		"refused rightly":    {`POST /things {"name":1}`, nil, answers(400, "application/json", `{"code":"invalid_json"}`), ""},
		"refused wrongly":    {"POST /things " + thing, nil, answers(400, "application/json", `{"code":"invalid_json"}`), "the contract permits a body that is refused as invalid_json"},
		"repeated member":    {`POST /things {"name":"a","name":"b"}`, nil, answers(400, "application/json", `{"code":"invalid_json"}`), ""},
		"long answer":        {"GET /things", nil, answers(200, "application/json", strings.Repeat(" ", maxBody)+"?"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			parts := strings.SplitN(test.request, " ", 3)
			request := httptest.NewRequest(parts[0], parts[1], strings.NewReader(strings.Join(parts[2:], "")))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", "key")
			for name, value := range test.header {
				request.Header.Set(name, value)
			}
			reports := &recorder{TB: t}
			watch(reports, contract(t), test.next).ServeHTTP(httptest.NewRecorder(), request)
			got := strings.Join(reports.reports, "\n")
			if (got == "") != (test.want == "") || !strings.Contains(got, test.want) {
				t.Errorf("reports = %q, want %q", got, test.want)
			}
		})
	}
}

func TestForms(t *testing.T) {
	for name, test := range map[string]struct {
		fields []string
		want   string
	}{
		"as described":  {[]string{"name", "a", "count", "3"}, ""},
		"empty field":   {[]string{"name", "a", "count", ""}, ""},
		"wrong field":   {[]string{"name", "a", "count", "many"}, "at '/count'"},
		"unknown field": {[]string{"name", "a", "color", "red"}, "color"},
		"missing field": {[]string{"count", "3"}, "missing property 'name'"},
	} {
		t.Run(name, func(t *testing.T) {
			body, contentType := form(t, test.fields...)
			request := httptest.NewRequest(http.MethodPost, "/things", strings.NewReader(body))
			request.Header.Set("Content-Type", contentType)
			request.Header.Set("Idempotency-Key", "key")
			reports := &recorder{TB: t}
			watch(reports, contract(t), answers(204, "", "")).ServeHTTP(httptest.NewRecorder(), request)
			got := strings.Join(reports.reports, "\n")
			if (got == "") != (test.want == "") || !strings.Contains(got, test.want) {
				t.Errorf("reports = %q, want %q", got, test.want)
			}
		})
	}
}

// What the handler does to the connection must not change because someone watches.
func TestHandlerPassesOn(t *testing.T) {
	reports := &recorder{TB: t}
	server := httptest.NewServer(watch(reports, contract(t), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/things": // breaks off
			_, _ = io.WriteString(w, "?")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		case "/things/socket":
			connection, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(connection, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
			_ = connection.Close()
		}
	})))
	defer server.Close()
	response, err := server.Client().Get(server.URL + "/things")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if body, err := io.ReadAll(response.Body); err == nil {
		t.Errorf("the answer %q did not break off", body)
	}
	response, err = server.Client().Get(server.URL + "/things/socket")
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("answer = %v, %v", response, err)
	}
	_ = response.Body.Close()
	server.Close()
	if len(reports.reports) > 0 {
		t.Errorf("reports = %q", reports.reports)
	}
}

func TestNoReportAfterTheTest(t *testing.T) {
	reports := &recorder{TB: t}
	handler := watch(reports, contract(t), answers(204, "", ""))
	reports.end()
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nothing", nil))
	if len(reports.reports) > 0 {
		t.Errorf("reports = %q", reports.reports)
	}
}

func TestParseRefusesOtherDocuments(t *testing.T) {
	for _, text := range []string{"[]", "a: [", "text"} {
		if _, err := parse([]byte(text)); err == nil {
			t.Errorf("parse(%q) succeeds", text)
		}
	}
}

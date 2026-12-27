package endpoint

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/gin-gonic/gin"
)

func post(body, contentType string) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/test", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", contentType)
	return c
}

func assertError(t *testing.T, err error, status int, code, param string) apierror.APIError {
	t.Helper()
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v, want a canonical error with code %q", err, code)
	}
	if apiErr.Status != status || apiErr.Code != code || apiErr.Param != param {
		t.Fatalf("error = %d %q param %q (%s), want %d %q param %q", apiErr.Status, apiErr.Code, apiErr.Param, apiErr.Message, status, code, param)
	}
	return *apiErr
}

func TestDecodeJSON(t *testing.T) {
	type options struct {
		Depth int `json:"depth"`
	}
	type Common struct {
		Limit int        `json:"limit"`
		Rules *[]options `json:"rules"`
	}
	type request struct {
		Common
		Model   string              `json:"model"`
		Count   int                 `json:"count"`
		Ratio   float64             `json:"ratio"`
		Stream  bool                `json:"stream"`
		Tags    []string            `json:"tags"`
		Options options             `json:"options"`
		Input   modality.EmbedInput `json:"input"`
		At      *time.Time          `json:"at"`
		Item    protocolv1.Item     `json:"item"`
	}
	const noTime = "Field 'at' must be a time in the format of RFC 3339, such as 2026-07-11T12:00:00Z."
	for body, want := range map[string]struct{ param, message string }{
		`{"model":"a","model":"b"}`:         {"model", "Field 'model' occurs more than once."},
		`{"options":{"depth":1,"depth":2}}`: {"options.depth", "Field 'options.depth' occurs more than once."},
		`{"modell":"a"}`:                    {"modell", "Field 'modell' is not supported."},
		`{"it's":"a"}`:                      {"it's", "Field 'it's' is not supported."},
		`{"Model":"a"}`:                     {"Model", "Field 'Model' is not supported."},
		`{"model":1}`:                       {"model", "Field 'model' must be a string."},
		`{"count":"1"}`:                     {"count", "Field 'count' must be an integer."},
		`{"count":1.5}`:                     {"count", "Field 'count' must be an integer."},
		`{"ratio":"1"}`:                     {"ratio", "Field 'ratio' must be a number."},
		`{"stream":"yes"}`:                  {"stream", "Field 'stream' must be a boolean."},
		`{"tags":"a"}`:                      {"tags", "Field 'tags' must be an array."},
		`{"options":[]}`:                    {"options", "Field 'options' must be an object."},
		`{"options":{"depth":true}}`:        {"options.depth", "Field 'options.depth' must be an integer."},
		`{"limit":"1"}`:                     {"limit", "Field 'limit' must be an integer."},
		`{"rules":[{"depth":"1"}]}`:         {"rules[0].depth", "Field 'rules[0].depth' must be an integer."},
		`{"input":{"text":"a"}}`:            {"input", "Field 'input' must be an array."},
		`{"at":"noon"}`:                     {"at", noTime},
		`{"at":"2026-07-11"}`:               {"at", noTime},
		`{"at":1783771200}`:                 {"at", noTime},
		`{"item":{"function_call":{"index":0,"colour":"red"}}}`: {"item.function_call.colour", "Field 'item.function_call.colour' is not supported."},
		`{"item":{"function_call":{"name":"f"}}}`:               {"item.function_call.index", "Field 'item.function_call.index' is required."},
		`{"item":{"function_call":{"index":null}}}`:             {"item.function_call.index", "Field 'item.function_call.index' is required."},
		`[{"model":"a"}]`:                      {"", "Request body must be a JSON object."},
		`null`:                                 {"", "Request body must be a JSON object."},
		`"model"`:                              {"", "Request body must be a JSON object."},
		``:                                     {"", "Request body must be valid JSON."},
		`   `:                                  {"", "Request body must be valid JSON."},
		`{`:                                    {"", "Request body must be valid JSON."},
		`model=a`:                              {"", "Request body must be valid JSON."},
		`{"model":"a"} {"model":"b"}`:          {"", "Request body must be valid JSON."},
		"{\"model\":\"\xff\"}{":                {"", "Request body must be valid JSON."},
		strings.Repeat(`{"options":`, 100_000): {"options.options", "Field 'options.options' is not supported."},
		strings.Repeat(`[`, 100_000):           {"", "Request body must be valid JSON."},
		`{"input":` + strings.Repeat(`[`, 20_000): {"", "Request body must be valid JSON."},
	} {
		var decoded request
		apiErr := assertError(t, DecodeJSON(post(body, "application/json"), &decoded), http.StatusBadRequest, "invalid_json", want.param)
		if apiErr.Message != want.message {
			t.Errorf("%.60s: message = %q, want %q", body, apiErr.Message, want.message)
		}
	}

	var decoded request
	if err := DecodeJSON(post(" {\"model\":\"a\",\"options\":{\"depth\":2}}\n", "application/json"), &decoded); err != nil || decoded.Model != "a" || decoded.Options.Depth != 2 {
		t.Fatalf("DecodeJSON() = %+v, %v", decoded, err)
	}
}

// limited applies a body limit like the gateway's middleware does.
func limited(c *gin.Context, bytes int64) *gin.Context {
	cfg := config.Default()
	cfg.Server.MaxBodyBytes = bytes
	c.Request.ContentLength = -1 // unknown, so the body has to be read to find out
	middleware.BodyLimit(gwruntime.NewHolder(&cfg, nil))(c)
	return c
}

func TestReadBodyReportsWhyItFailed(t *testing.T) {
	_, err := ReadBody(limited(post(`{"model":"too long"}`, "application/json"), 8))
	assertError(t, err, http.StatusRequestEntityTooLarge, "request_body_too_large", "")

	broken := post("", "application/json")
	broken.Request.Body = http.NoBody
	if body, err := ReadBody(broken); err != nil || len(body) != 0 {
		t.Fatalf("ReadBody() = %q, %v", body, err)
	}
	broken.Request.Body = brokenBody{}
	_, err = ReadBody(broken)
	assertError(t, err, http.StatusBadRequest, "invalid_json", "")
	broken.Request.Body = nil
	if body, err := ReadBody(broken); err != nil || body != nil {
		t.Fatalf("ReadBody() without a body = %q, %v", body, err)
	}
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (brokenBody) Close() error             { return nil }

type formPart struct{ name, filename, contentType, value string }

func form(t *testing.T, parts ...formPart) *gin.Context {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, part := range parts {
		header := map[string][]string{"Content-Disposition": {multipart.FileContentDisposition(part.name, part.filename)}}
		if part.filename == "" {
			header["Content-Disposition"] = []string{`form-data; name="` + part.name + `"`}
		}
		if part.contentType != "" {
			header["Content-Type"] = []string{part.contentType}
		}
		destination, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := destination.Write([]byte(part.value)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return post(body.String(), writer.FormDataContentType())
}

func TestReadForm(t *testing.T) {
	var image, mask File
	files := map[string]func(*multipart.Part) error{"image": image.Read, "mask": mask.Read}
	values, err := ReadForm(form(t,
		formPart{name: "mask", filename: "mask.png", value: "\x89PNG\r\n\x1a\n"},
		formPart{name: "prompt", value: "make it brighter"},
		formPart{name: "image", filename: "photo.jpg", contentType: "image/jpeg", value: "jpeg"},
		formPart{name: "size"},
	), []string{"model", "prompt", "size"}, files)
	if err != nil {
		t.Fatalf("ReadForm() error = %v", err)
	}
	if len(values) != 2 || values["prompt"] != "make it brighter" || values["size"] != "" {
		t.Errorf("fields = %q", values)
	}
	if image.Name != "photo.jpg" || image.ContentType != "image/jpeg" || string(image.Data) != "jpeg" {
		t.Errorf("image = %+v", image)
	}
	if mask.Name != "mask.png" || mask.ContentType != "image/png" {
		t.Errorf("mask = %+v, want its type to be recognized", mask)
	}
}

// The server watches for a caller who hangs up only once it has seen the end of the
// body, and what follows the last boundary is part of the body.
func TestReadFormReadsTheWholeBody(t *testing.T) {
	c := form(t, formPart{name: "model", value: "a"})
	whole, err := io.ReadAll(c.Request.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := &endingBody{Reader: strings.NewReader(string(whole) + strings.Repeat(" ", 1<<16))}
	c.Request.Body = body
	if values, err := ReadForm(c, []string{"model"}, nil); err != nil || values["model"] != "a" || !body.ended {
		t.Errorf("ReadForm() = %v, %v; read to the end: %t", values, err, body.ended)
	}
}

type endingBody struct {
	*strings.Reader
	ended bool
}

func (b *endingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.ended = b.ended || errors.Is(err, io.EOF)
	return n, err
}

// WriteTo hides the method of strings.Reader, which would not come by here.
func (b *endingBody) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, struct{ io.Reader }{b})
}

func (*endingBody) Close() error { return nil }

func TestReadFormRefusals(t *testing.T) {
	refused := apierror.InvalidRequest("unsupported_image", "image", "No.")
	files := map[string]func(*multipart.Part) error{
		"image": func(*multipart.Part) error { return refused },
		"file":  func(*multipart.Part) error { return errors.New("connection reset") },
	}
	cut := form(t, formPart{name: "model", value: "a"})
	whole := new(bytes.Buffer)
	_, _ = whole.ReadFrom(cut.Request.Body)
	cut.Request.Body = post(whole.String()[:whole.Len()-20], "").Request.Body

	for name, test := range map[string]struct {
		request     *gin.Context
		status      int
		code, param string
	}{
		"not a form":         {post(`{"model":"a"}`, "application/json"), 400, "invalid_multipart", ""},
		"no boundary":        {post("", "multipart/form-data"), 400, "invalid_multipart", ""},
		"unknown field":      {form(t, formPart{name: "modell", value: "a"}), 400, "unknown_multipart_field", "modell"},
		"nameless field":     {form(t, formPart{value: "a"}), 400, "unknown_multipart_field", ""},
		"repeated field":     {form(t, formPart{name: "model", value: "a"}, formPart{name: "model", value: "b"}), 400, "duplicate_multipart_field", "model"},
		"huge field":         {form(t, formPart{name: "prompt", value: strings.Repeat("a", maxFormFieldBytes+1)}), 413, "multipart_field_too_large", "prompt"},
		"refused file":       {form(t, formPart{name: "image", filename: "a.gif", value: "gif"}), 400, "unsupported_image", "image"},
		"file broke off":     {form(t, formPart{name: "file", filename: "a.wav", value: "wav"}), 400, "invalid_multipart", ""},
		"body over limit":    {limited(form(t, formPart{name: "model", value: "a"}, formPart{name: "prompt", value: "b"}), 100), 413, "request_body_too_large", ""},
		"body ends too soon": {cut, 400, "invalid_multipart", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadForm(test.request, []string{"model", "prompt"}, files)
			assertError(t, err, test.status, test.code, test.param)
		})
	}
}

func TestParseRouting(t *testing.T) {
	for _, value := range []string{"", "  "} {
		if routing, err := ParseRouting(value); routing != nil || err != nil {
			t.Errorf("ParseRouting(%q) = %+v, %v", value, routing, err)
		}
	}
	if routing, err := ParseRouting(`{"providers":["openai"]}`); err != nil || len(routing.Providers) != 1 {
		t.Errorf("ParseRouting() = %+v, %v", routing, err)
	}
	for value, message := range map[string]string{
		`{"provider":["openai"]}`:                    "Form field 'routing' is invalid. Field 'provider' is not supported.",
		`{"providers":"openai"}`:                     "Form field 'routing' is invalid. Field 'providers' must be an array.",
		`{"providers":["openai"],"providers":["x"]}`: "Form field 'routing' is invalid. Field 'providers' occurs more than once.",
		`openai`: "Form field 'routing' must be valid JSON.",
	} {
		_, err := ParseRouting(value)
		if apiErr := assertError(t, err, http.StatusBadRequest, "invalid_routing", "routing"); apiErr.Message != message {
			t.Errorf("ParseRouting(%s) = %q, want %q", value, apiErr.Message, message)
		}
	}
}

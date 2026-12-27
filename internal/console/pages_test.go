package console

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

var built = fstest.MapFS{
	"index.html":          {Data: []byte("<!doctype html><title>Console</title>")},
	"assets/app-1a2b.js":  {Data: []byte("start()")},
	"legal/LICENSE":       {Data: []byte("Apache")},
	"assets/fonts/a.woff": {Data: []byte("font")},
	".gitkeep":            {},
}

func TestPages(t *testing.T) {
	handler, ok := pages(built)
	if !ok {
		t.Fatal("the console was not found")
	}
	const entry, forever = "<!doctype html><title>Console</title>", "public, max-age=31536000, immutable"
	for _, test := range []struct {
		method, path string
		status       int
		body, cache  string
	}{
		{"GET", "/", 200, entry, "no-cache"},
		{"GET", "/index.html", 200, entry, "no-cache"},
		{"GET", "/budgets/42", 200, entry, "no-cache"},
		{"GET", "/legal", 200, entry, "no-cache"},
		{"GET", "/legal/LICENSE", 200, "Apache", "no-cache"},
		{"GET", "/../../etc/passwd", 200, entry, "no-cache"},
		{"GET", "/assets/app-1a2b.js", 200, "start()", forever},
		{"GET", "//assets//app-1a2b.js", 200, "start()", forever},
		{"GET", "/assets/app-old.js", 404, "404 page not found\n", ""},
		{"GET", "/assets/fonts", 404, "404 page not found\n", ""},
		{"HEAD", "/", 200, "", "no-cache"},
		{"POST", "/", 405, "Method Not Allowed\n", ""},
	} {
		t.Run(test.method+test.path, func(t *testing.T) {
			answer := httptest.NewRecorder()
			request := httptest.NewRequest(test.method, "/", nil)
			request.URL.Path = test.path
			handler.ServeHTTP(answer, request)
			if answer.Code != test.status || answer.Body.String() != test.body || answer.Header().Get("Cache-Control") != test.cache {
				t.Errorf("got %d %q, Cache-Control %q", answer.Code, answer.Body, answer.Header().Get("Cache-Control"))
			}
			for name, value := range headers {
				if answer.Header().Get(name) != value {
					t.Errorf("%s is %q", name, answer.Header().Get(name))
				}
			}
		})
	}
}

func TestPagesThatWereNotBuilt(t *testing.T) {
	if _, ok := pages(fstest.MapFS{".gitkeep": {}}); ok {
		t.Error("a console without pages was accepted")
	}
	if _, ok := pages(fstest.MapFS{"index.html/file": {}}); ok {
		t.Error("a directory was accepted as the entry page")
	}
}

// The separate image of the console protects the pages in the same way.
func TestNginxSendsTheSameHeaders(t *testing.T) {
	settings, err := os.ReadFile("../../web/console/nginx.conf")
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		if !strings.Contains(string(settings), "add_header "+name+` "`+value+`" always;`) {
			t.Errorf("nginx.conf does not send %s: %s", name, value)
		}
	}
	if count := strings.Count(string(settings), "add_header "); count != len(headers) {
		t.Errorf("nginx.conf sends %d headers instead of %d", count, len(headers))
	}
}

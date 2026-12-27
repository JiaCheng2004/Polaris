package console

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// contentPolicy lets the pages load only what belongs to them, and connect to whichever
// gateway the operator enters.
const contentPolicy = "default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; " +
	"script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self' http: https: ws: wss:"

// headers protect the keys that operators enter. web/console/nginx.conf sends the same.
var headers = map[string]string{
	"Content-Security-Policy":      contentPolicy,
	"X-Content-Type-Options":       "nosniff",
	"X-Frame-Options":              "DENY",
	"Referrer-Policy":              "no-referrer",
	"Permissions-Policy":           "camera=(), microphone=(), geolocation=(), payment=(), usb=()",
	"Cross-Origin-Opener-Policy":   "same-origin",
	"Cross-Origin-Resource-Policy": "same-origin",
}

// pages serves the files of the built console. Its routes exist only in the browser, so
// every path that is not a file gets the entry page.
func pages(files fs.FS) (http.Handler, bool) {
	if !isFile(files, "index.html") {
		return nil, false
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		asset := strings.HasPrefix(name, "assets/")
		switch {
		case asset && !isFile(files, name):
			// The entry page in place of a script would only hide that it is missing.
			http.NotFound(w, r)
			return
		case asset: // the names contain a digest of the contents
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		default:
			w.Header().Set("Cache-Control", "no-cache")
			if !isFile(files, name) || name == "index.html" {
				name = "index.html"
				r.URL.Path = "/" // ServeFileFS would redirect /index.html
			}
		}
		http.ServeFileFS(w, r, files, name) //nolint:gosec // no name leaves the embedded files
	}), true
}

func isFile(files fs.FS, name string) bool {
	info, err := fs.Stat(files, name)
	return err == nil && info.Mode().IsRegular()
}

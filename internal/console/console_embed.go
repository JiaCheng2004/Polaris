//go:build console

package console

import (
	"embed"
	"io/fs"
	"net/http"
)

// scripts/build-console.sh copies the built pages here. The .gitkeep file lets the
// package compile without them.
//
//go:embed all:dist
var embedded embed.FS

// Handler serves the console, or reports that it was not built before this binary was.
func Handler() (http.Handler, bool) {
	files, err := fs.Sub(embedded, "dist")
	if err != nil {
		return nil, false
	}
	return pages(files)
}

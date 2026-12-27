//go:build !console

package console

import "net/http"

// Handler reports that this binary does not contain the console.
func Handler() (http.Handler, bool) { return nil, false }

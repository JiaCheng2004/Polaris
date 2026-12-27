package audiohelper

import (
	"log/slog"
	"runtime/debug"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

// Contained runs fn and returns a panic as an error. Sessions run in goroutines
// of their own, where a panic would end the process and every other session.
func Contained(provider string, fn func() error) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			slog.Error("audio session panicked", "provider", provider, "panic", cause, "stack", string(debug.Stack()))
			err = apierror.InvalidResponse(provider + " returned data that could not be processed.")
		}
	}()
	return fn()
}

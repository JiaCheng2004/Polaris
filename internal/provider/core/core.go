// Package core holds helpers that every provider adapter needs.
package core

import (
	"cmp"
	"strings"
)

// FirstNonEmpty returns the first value that has more than whitespace in it.
func FirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// ProviderModelName returns the name under which the provider knows a model:
// the canonical "provider/model" ID without its first part. The rest can itself
// contain slashes. An adapter passes its own model as the fallback, for requests
// that do not carry a canonical ID.
func ProviderModelName(requestModel, fallbackModel string) string {
	for _, id := range []string{requestModel, fallbackModel} {
		if _, name, canonical := strings.Cut(id, "/"); canonical {
			return name
		}
	}
	return cmp.Or(requestModel, fallbackModel)
}

// Package verification reports how the configured models are covered by tests
// against their live providers.
package verification

import (
	"cmp"

	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// Class says when a model is tested live: always, on request, or never.
type Class string

const (
	ClassStrict  Class = "strict"
	ClassOptIn   Class = "opt_in"
	ClassSkipped Class = "skipped"
)

// ClassOf returns the class from the catalog. The live tests do not know a model that
// only the operator has described.
func ClassOf(model provider.Model) Class {
	return cmp.Or(Class(model.VerificationClass), ClassSkipped)
}

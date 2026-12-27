package chattools

import (
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// Efforts lists the levels of reasoning effort that the models of a provider know. The
// first entry that fits a model counts, so an entry without a name comes last.
type Efforts []ModelEfforts

// ModelEfforts holds the levels of the models whose names begin with Model.
type ModelEfforts struct {
	Model string
	// Levels are in ascending order. They begin with "none" if the models can be told
	// not to reason.
	Levels []string
}

// Translate returns the level to ask a model for: the strongest one it knows that is
// not above effort, or else its weakest. Providers differ in what they do with an
// unknown level: some refuse it, and others silently think as much as they do by
// default. A model without an entry gets effort as it is, and the provider decides.
func (e Efforts) Translate(providerName, model, effort string) (string, error) {
	index := slices.IndexFunc(e, func(entry ModelEfforts) bool { return strings.HasPrefix(model, entry.Model) })
	if index < 0 {
		return effort, nil
	}
	known := e[index].Levels
	if effort == modality.NoReasoning && !slices.Contains(known, effort) {
		return "", AlwaysReasons(providerName)
	}
	return modality.NearestEffort(effort, known), nil
}

// AlwaysReasons rejects a request not to reason, for a model that cannot be told so.
func AlwaysReasons(providerName string) error {
	return apierror.InvalidRequest("disabled_reasoning_not_supported", "reasoning", providerName+" cannot switch off the reasoning of this model.")
}

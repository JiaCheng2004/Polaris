// Package pricing computes what requests cost from a table of prices. The table is
// part of the program. Operators can add models and replace prices with a file of
// their own.
package pricing

import (
	"cmp"
	"slices"
	"strings"
)

// Estimator is what the gateway needs to know about prices.
type Estimator interface {
	Estimate(req EstimateRequest) EstimateResult
	Lookup(modelID string) (Entry, bool)
}

// Catalog is a table of prices. It never changes.
type Catalog struct {
	models   map[string]Entry // by "provider/model"
	prefixes []prefixEntry    // for models that are not listed themselves, the longest prefix first
}

type prefixEntry struct {
	prefix string
	entry  Entry
}

var _ Estimator = (*Catalog)(nil)

func newCatalog(entries map[string]Entry) *Catalog {
	catalog := &Catalog{models: make(map[string]Entry, len(entries))}
	for key, entry := range entries {
		if prefix, isPrefix := strings.CutSuffix(key, "*"); isPrefix {
			catalog.prefixes = append(catalog.prefixes, prefixEntry{prefix, entry})
		} else {
			catalog.models[key] = entry
		}
	}
	slices.SortFunc(catalog.prefixes, func(a, b prefixEntry) int {
		return cmp.Compare(len(b.prefix), len(a.prefix))
	})
	return catalog
}

// Lookup returns the entry for a model, given as "provider/model".
func (c *Catalog) Lookup(modelID string) (Entry, bool) {
	entry, status := c.lookup(modelID)
	return entry, status != LookupMiss
}

func (c *Catalog) lookup(modelID string) (Entry, string) {
	if entry, ok := c.models[modelID]; ok {
		return entry, LookupHit
	}
	for _, candidate := range c.prefixes {
		if strings.HasPrefix(modelID, candidate.prefix) {
			return candidate.entry, LookupGlobHit
		}
	}
	return Entry{}, LookupMiss
}

package middleware

import (
	"context"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/wildcard"
)

// AllowsModel reports whether both the key and the policies of its project
// permit the model. A list without entries permits all.
func (auth AuthContext) AllowsModel(id string) bool {
	return anyPatternMatches(auth.AllowedModels, id) && anyPatternMatches(auth.PolicyModels, id)
}

// AllowsModality is AllowsModel for a kind of model.
func (auth AuthContext) AllowsModality(kind modality.Modality) bool {
	allows := func(list []modality.Modality) bool { return len(list) == 0 || slices.Contains(list, kind) }
	return allows(auth.AllowedModalities) && allows(auth.PolicyModalities)
}

// AllowsToolset reports whether both the key and the policies of its project
// permit the toolset. The key has to name it or "*".
func (auth AuthContext) AllowsToolset(id string) bool {
	return listed(auth.AllowedToolsets, id) && (len(auth.PolicyToolsets) == 0 || listed(auth.PolicyToolsets, id))
}

// AllowsMCPBinding is AllowsToolset for a binding.
func (auth AuthContext) AllowsMCPBinding(id string) bool {
	return listed(auth.AllowedMCPBindings, id) && (len(auth.PolicyMCPBindings) == 0 || listed(auth.PolicyMCPBindings, id))
}

func anyPatternMatches(patterns []string, name string) bool {
	return len(patterns) == 0 || slices.ContainsFunc(patterns, func(pattern string) bool { return wildcard.Match(pattern, name) })
}

func listed(ids []string, id string) bool {
	id = strings.TrimSpace(id)
	return id != "" && slices.ContainsFunc(ids, func(allowed string) bool {
		return allowed == "*" || strings.EqualFold(strings.TrimSpace(allowed), id)
	})
}

// projectPolicies is what the policies of a project permit together.
type projectPolicies struct {
	models     []string
	modalities []modality.Modality
	toolsets   []string
	bindings   []string
}

type projectPolicyStore interface {
	ListPolicies(context.Context, string) ([]store.Policy, error)
}

func aggregateProjectPolicies(ctx context.Context, policies projectPolicyStore, projectID string, cache *store.TTLCache[projectPolicies]) (projectPolicies, error) {
	if projectID == "" {
		return projectPolicies{}, nil
	}
	return cache.Load(projectID, func() (projectPolicies, error) {
		list, err := policies.ListPolicies(ctx, projectID)
		if err != nil {
			return projectPolicies{}, err
		}
		var result projectPolicies
		for _, policy := range list {
			result.models = appendNames(result.models, policy.AllowedModels)
			result.toolsets = appendNames(result.toolsets, policy.AllowedToolsets)
			result.bindings = appendNames(result.bindings, policy.AllowedMCP)
			for _, kind := range policy.AllowedModalities {
				if kind.Valid() && !slices.Contains(result.modalities, kind) {
					result.modalities = append(result.modalities, kind)
				}
			}
		}
		return result, nil
	})
}

func appendNames(names, more []string) []string {
	for _, name := range more {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

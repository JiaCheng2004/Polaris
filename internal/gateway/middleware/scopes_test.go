package middleware

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestModelAccess(t *testing.T) {
	const model = "openai/gpt-6.2-sol"
	for name, test := range map[string]struct {
		key, policy []string
		want        bool
	}{
		"no lists":                    {nil, nil, true},
		"key names the model":         {[]string{"anthropic/*", model}, nil, true},
		"key names another model":     {[]string{"openai/gpt-6-luna"}, nil, false},
		"both match":                  {[]string{"openai/*"}, []string{"*-sol"}, true},
		"the policy narrows the key":  {[]string{"*"}, []string{"anthropic/*"}, false},
		"the policy does not add":     {[]string{"anthropic/*"}, []string{"*"}, false},
		"the policy alone restricts":  {nil, []string{"anthropic/*"}, false},
		"a list with an empty string": {[]string{""}, nil, false},
	} {
		if got := (AuthContext{AllowedModels: test.key, PolicyModels: test.policy}).AllowsModel(model); got != test.want {
			t.Errorf("%s: AllowsModel() = %t, want %t", name, got, test.want)
		}
	}
}

func TestModalityAccess(t *testing.T) {
	chat, embed := []modality.Modality{modality.ModalityChat}, []modality.Modality{modality.ModalityEmbed}
	for name, test := range map[string]struct {
		key, policy []modality.Modality
		want        bool
	}{
		"no lists":                   {nil, nil, true},
		"both match":                 {chat, append(embed, modality.ModalityChat), true},
		"the key lacks it":           {embed, chat, false},
		"the policy narrows the key": {chat, embed, false},
	} {
		if got := (AuthContext{AllowedModalities: test.key, PolicyModalities: test.policy}).AllowsModality(modality.ModalityChat); got != test.want {
			t.Errorf("%s: AllowsModality() = %t, want %t", name, got, test.want)
		}
	}
}

// Toolsets and bindings have to be named, unlike models.
func TestToolAccess(t *testing.T) {
	for name, test := range map[string]struct {
		key, policy []string
		want        bool
	}{
		"no lists":                    {nil, nil, false},
		"key names it":                {[]string{"other", " Search "}, nil, true},
		"key names another":           {[]string{"other"}, nil, false},
		"key permits all":             {[]string{"*"}, nil, true},
		"both name it":                {[]string{"search"}, []string{"search"}, true},
		"the policy narrows the key":  {[]string{"*"}, []string{"other"}, false},
		"the policy does not add":     {[]string{"other"}, []string{"search"}, false},
		"patterns are not understood": {[]string{"sea*"}, nil, false},
	} {
		toolsets := AuthContext{AllowedToolsets: test.key, PolicyToolsets: test.policy}
		if got := toolsets.AllowsToolset("search"); got != test.want {
			t.Errorf("%s: AllowsToolset() = %t, want %t", name, got, test.want)
		}
		bindings := AuthContext{AllowedMCPBindings: test.key, PolicyMCPBindings: test.policy}
		if got := bindings.AllowsMCPBinding("search"); got != test.want {
			t.Errorf("%s: AllowsMCPBinding() = %t, want %t", name, got, test.want)
		}
	}
}

type policyList struct {
	policies []store.Policy
	err      error
}

func (l policyList) ListPolicies(context.Context, string) ([]store.Policy, error) {
	return l.policies, l.err
}

// What one of the policies of a project permits is permitted.
func TestPoliciesOfAProjectAddUp(t *testing.T) {
	policies := policyList{policies: []store.Policy{
		{
			AllowedModels: []string{"openai/*", " "}, AllowedModalities: []modality.Modality{modality.ModalityChat, "smell"},
			AllowedToolsets: []string{"search"}, AllowedMCP: []string{"files"},
		},
		{
			AllowedModels: []string{" openai/* ", "xai/*"}, AllowedModalities: []modality.Modality{modality.ModalityEmbed, modality.ModalityChat},
			AllowedToolsets: []string{"mail"}, AllowedMCP: []string{"calendar", "files"},
		},
	}}
	got, err := aggregateProjectPolicies(t.Context(), policies, "project", store.NewTTLCache[projectPolicies](time.Minute))
	want := projectPolicies{
		models:     []string{"openai/*", "xai/*"},
		modalities: []modality.Modality{modality.ModalityChat, modality.ModalityEmbed},
		toolsets:   []string{"search", "mail"},
		bindings:   []string{"files", "calendar"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("policies = %+v, %v, want %+v", got, err, want)
	}
	// Without its policies nobody knows what a project may do.
	down := errors.New("database is down")
	if _, err := aggregateProjectPolicies(t.Context(), policyList{err: down}, "project", store.NewTTLCache[projectPolicies](time.Minute)); !errors.Is(err, down) {
		t.Errorf("error = %v", err)
	}
}

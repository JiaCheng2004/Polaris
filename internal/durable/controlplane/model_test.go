package controlplane

import (
	"reflect"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/identity"
)

func TestNormalizeGrants(t *testing.T) {
	t.Parallel()

	roles, err := normalizeRoles([]string{"developer", " admin ", "developer"})
	if err != nil {
		t.Fatalf("normalizeRoles() error = %v", err)
	}
	if !reflect.DeepEqual(roles, []string{"admin", "developer"}) {
		t.Fatalf("roles = %#v", roles)
	}
	actions, err := normalizeActions([]identity.Action{identity.ActionFileRead, identity.ActionInteract, identity.ActionFileRead})
	if err != nil {
		t.Fatalf("normalizeActions() error = %v", err)
	}
	if !reflect.DeepEqual(actions, []string{string(identity.ActionFileRead), string(identity.ActionInteract)}) {
		t.Fatalf("actions = %#v", actions)
	}
}

func TestControlPlaneModelBounds(t *testing.T) {
	t.Parallel()
	principal := PrincipalRecord{
		ID: "principal", OrganizationID: "organization",
		Kind: identity.PrincipalServiceAccount, DisplayName: strings.Repeat("x", MaxNameChars+1),
	}
	if err := principal.validateNew(); err == nil {
		t.Fatal("principal validation accepted an oversized display name")
	}
	roles := make([]string, MaxGrantItems+1)
	for index := range roles {
		roles[index] = "role"
	}
	if _, err := normalizeRoles(roles); err == nil {
		t.Fatal("role normalization accepted too many values")
	}
}

func TestValidNamesAndRoles(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"worker": true, "Zürich 1": true, strings.Repeat("ü", MaxNameChars): true,
		"": false, "  ": false, strings.Repeat("ü", MaxNameChars+1): false, "a\x00b": false, "a\nb": false, "a\xffb": false,
	} {
		if ValidName(name) != want {
			t.Errorf("ValidName(%q) = %t", name, !want)
		}
	}
	for role, want := range map[string]bool{
		"admin": true, "team/a:b.c_d-e": true, strings.Repeat("r", MaxRoleChars): true,
		"": false, "-admin": false, "team a": false, "rôle": false, "admin\n": false, strings.Repeat("r", MaxRoleChars+1): false,
	} {
		if ValidRole(role) != want {
			t.Errorf("ValidRole(%q) = %t", role, !want)
		}
	}
}

func TestGrantSubsetAndIntersection(t *testing.T) {
	t.Parallel()

	allowed := []string{"a", "b", "c"}
	if !stringsSubset([]string{"a", "c"}, allowed) {
		t.Fatal("expected grant subset")
	}
	if stringsSubset([]string{"a", "d"}, allowed) {
		t.Fatal("unexpected grant subset")
	}
	if got := stringsIntersection([]string{"c", "a", "d"}, allowed); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Fatalf("intersection = %#v", got)
	}
}

func TestControlPlaneValidation(t *testing.T) {
	t.Parallel()

	if !validSlug("project-1") || validSlug("Project") || validSlug("-project") {
		t.Fatal("slug validation mismatch")
	}
	principal := PrincipalRecord{
		ID:             "principal",
		OrganizationID: "organization",
		Kind:           identity.PrincipalServiceAccount,
		DisplayName:    "worker",
	}
	if err := principal.validateNew(); err != nil {
		t.Fatalf("validateNew() error = %v", err)
	}
	principal.Kind = "robot"
	if err := principal.validateNew(); err == nil {
		t.Fatal("expected invalid principal kind to fail")
	}
}

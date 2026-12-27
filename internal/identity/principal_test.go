package identity

import (
	"errors"
	"testing"
)

func TestAuthorize(t *testing.T) {
	service := Principal{ID: "service", ProjectID: "project", Kind: PrincipalServiceAccount, Actions: []Action{ActionInteract, ActionFileRead}}
	with := func(change func(*Principal)) Principal {
		changed := service
		change(&changed)
		return changed
	}
	admin := with(func(p *Principal) { p.Kind, p.Actions = PrincipalUser, []Action{ActionProjectAdmin} })
	for name, test := range map[string]struct {
		principal Principal
		project   string
		action    Action
		want      error
	}{
		"its action":            {service, "project", ActionInteract, nil},
		"another of its own":    {service, "project", ActionFileRead, nil},
		"an action it lacks":    {service, "project", ActionFileWrite, ErrForbidden},
		"administration":        {service, "project", ActionProjectAdmin, ErrForbidden},
		"another project":       {service, "other", ActionInteract, ErrWrongProject},
		"no project":            {service, "", ActionInteract, ErrWrongProject},
		"admin elsewhere":       {admin, "other", ActionInteract, ErrWrongProject},
		"without actions":       {with(func(p *Principal) { p.Actions = nil }), "project", ActionInteract, ErrForbidden},
		"without an ID":         {with(func(p *Principal) { p.ID = " " }), "project", ActionInteract, ErrUnauthenticated},
		"belongs to no project": {with(func(p *Principal) { p.ProjectID = "" }), "", ActionInteract, ErrUnauthenticated},
		"of an unknown kind":    {with(func(p *Principal) { p.Kind = "robot" }), "project", ActionInteract, ErrUnauthenticated},
		"nobody":                {Principal{}, "", ActionInteract, ErrUnauthenticated},
	} {
		if err := test.principal.Authorize(test.project, test.action); !errors.Is(err, test.want) {
			t.Errorf("%s: error = %v, want %v", name, err, test.want)
		}
	}
	for _, action := range AllActions() {
		if err := admin.Authorize("project", action); err != nil || !action.Valid() {
			t.Errorf("an administrator may not %s: %v (valid = %t)", action, err, action.Valid())
		}
	}
	if Action("project:destroy").Valid() {
		t.Error("an unknown action is valid")
	}
}

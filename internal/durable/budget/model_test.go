package budget

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestReserveCommandValidation(t *testing.T) {
	t.Parallel()
	valid := ReserveCommand{
		ID: "reservation", OrganizationID: "organization", ProjectID: "project",
		AmountNanos: 1, HoldDuration: time.Second,
	}
	for name, test := range map[string]struct {
		change func(*ReserveCommand)
		valid  bool
	}{
		"shortest hold":      {func(*ReserveCommand) {}, true},
		"longest hold":       {func(command *ReserveCommand) { command.HoldDuration = 24 * time.Hour }, true},
		"no id":              {func(command *ReserveCommand) { command.ID = "" }, false},
		"no organization":    {func(command *ReserveCommand) { command.OrganizationID = "" }, false},
		"no project":         {func(command *ReserveCommand) { command.ProjectID = "" }, false},
		"zero amount":        {func(command *ReserveCommand) { command.AmountNanos = 0 }, false},
		"hold below minimum": {func(command *ReserveCommand) { command.HoldDuration = time.Second - 1 }, false},
		"hold above maximum": {func(command *ReserveCommand) { command.HoldDuration = 24*time.Hour + 1 }, false},
	} {
		command := valid
		test.change(&command)
		if err := command.validate(); (err == nil) != test.valid {
			t.Errorf("%s: validate() error = %v, want valid = %t", name, err, test.valid)
		}
	}
}

func TestPolicyValidation(t *testing.T) {
	t.Parallel()
	valid := Policy{
		ID: "budget", OrganizationID: "organization", ProjectID: "project",
		Name: strings.Repeat("ü", MaxPolicyNameChars), LimitNanos: 1, WindowKind: WindowDaily,
	}
	if err := valid.validate(); err != nil {
		t.Fatalf("validate(longest name) error = %v", err)
	}
	for name, change := range map[string]func(*Policy){
		"long name":      func(policy *Policy) { policy.Name += "x" },
		"blank name":     func(policy *Policy) { policy.Name = " \t" },
		"zero limit":     func(policy *Policy) { policy.LimitNanos = 0 },
		"unknown window": func(policy *Policy) { policy.WindowKind = "weekly" },
		"no id":          func(policy *Policy) { policy.ID = "" },
	} {
		policy := valid
		change(&policy)
		if err := policy.validate(); err == nil {
			t.Errorf("%s: validate() accepted the policy", name)
		}
	}
}

func TestWindowChangeIsAConflict(t *testing.T) {
	t.Parallel()
	if !errors.Is(ErrWindowChange, ErrConflict) {
		t.Fatal("ErrWindowChange must be handled wherever ErrConflict is")
	}
}

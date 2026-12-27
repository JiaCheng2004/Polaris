package migrate

import (
	"testing"
)

func TestValidate(t *testing.T) {
	t.Parallel()

	valid := []Migration{
		{Version: 1, Name: "one", Up: "SELECT 1"},
		{Version: 2, Name: "two", Up: "SELECT 2"},
	}
	if err := Validate(valid); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	tests := map[string][]Migration{
		"zero version": {{Version: 0, Name: "zero", Up: "SELECT 1"}},
		"duplicate": {
			{Version: 1, Name: "one", Up: "SELECT 1"},
			{Version: 1, Name: "again", Up: "SELECT 2"},
		},
		"out of order": {
			{Version: 2, Name: "two", Up: "SELECT 2"},
			{Version: 1, Name: "one", Up: "SELECT 1"},
		},
		"empty name": {{Version: 1, Up: "SELECT 1"}},
		"empty SQL":  {{Version: 1, Name: "one"}},
	}
	for name, migrations := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := Validate(migrations); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestChecksum(t *testing.T) {
	t.Parallel()

	first := Migration{Version: 1, Name: "one", Up: "SELECT 1"}
	sameSQL := Migration{Version: 99, Name: "renamed", Up: "SELECT 1"}
	changedSQL := Migration{Version: 1, Name: "one", Up: "SELECT 2"}
	if first.Checksum() != sameSQL.Checksum() {
		t.Fatal("checksum must describe exact migration SQL")
	}
	if first.Checksum() == changedSQL.Checksum() {
		t.Fatal("changed SQL must change the checksum")
	}
}

func TestValidateAppliedRequiresPrefix(t *testing.T) {
	t.Parallel()

	migrations := []Migration{
		{Version: 1, Name: "one", Up: "SELECT 1"},
		{Version: 2, Name: "two", Up: "SELECT 2"},
	}
	secondChecksum := migrations[1].Checksum()
	applied := map[int64]appliedMigration{
		2: {name: "two", checksum: secondChecksum[:]},
	}
	if err := validateApplied(migrations, applied); err == nil {
		t.Fatal("expected a migration ledger gap to be rejected")
	}

	firstChecksum := migrations[0].Checksum()
	applied = map[int64]appliedMigration{
		1: {name: "one", checksum: firstChecksum[:]},
	}
	if err := validateApplied(migrations, applied); err != nil {
		t.Fatalf("validateApplied(prefix) error = %v", err)
	}
}

func TestValidateCurrentAppliedRequiresLatestVersion(t *testing.T) {
	t.Parallel()
	migrations := []Migration{
		{Version: 1, Name: "one", Up: "SELECT 1"},
		{Version: 2, Name: "two", Up: "SELECT 2"},
	}
	firstChecksum := migrations[0].Checksum()
	applied := map[int64]appliedMigration{1: {name: "one", checksum: firstChecksum[:]}}
	if err := validateCurrentApplied(migrations, applied); err == nil {
		t.Fatal("runtime schema validation accepted a pending migration")
	}
	secondChecksum := migrations[1].Checksum()
	applied[2] = appliedMigration{name: "two", checksum: secondChecksum[:]}
	if err := validateCurrentApplied(migrations, applied); err != nil {
		t.Fatalf("current schema was rejected: %v", err)
	}
}

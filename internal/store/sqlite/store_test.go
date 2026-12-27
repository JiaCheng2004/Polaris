package sqlite

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/storetest"
)

func TestStore(t *testing.T) {
	storetest.Run(t, newFixture)
	storetest.RunEvaluation(t, newFixture)
}

func newFixture(t *testing.T) storetest.Fixture {
	t.Helper()
	database := openStore(t)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"project", "other"} {
		if err := database.CreateProject(t.Context(), store.Project{ID: project, Name: project}); err != nil {
			t.Fatal(err)
		}
	}
	return storetest.Fixture{Store: database, DB: database.db, ProjectID: "project", OtherProjectID: "other"}
}

const connections = 4

func openStore(t *testing.T) *Store {
	t.Helper()
	database, err := New(config.StoreConfig{DSN: filepath.Join(t.TempDir(), "polaris.db"), MaxConnections: connections})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func TestUpgrade(t *testing.T) {
	database := openStore(t)
	schema := strings.NewReplacer("BYTEA", "BLOB", "JSONB", "TEXT", "TIMESTAMPTZ", "TIMESTAMP").Replace(storetest.OldSchema)
	if _, err := database.db.ExecContext(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
	storetest.CheckUpgrade(t, database, database.db)
}

func TestMigrateChangesNothingWhenItFails(t *testing.T) {
	database := openStore(t)
	if _, err := database.db.ExecContext(t.Context(), `CREATE TABLE files (name TEXT); CREATE TABLE budgets (name TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(t.Context()); err == nil {
		t.Fatal("Migrate() accepted a table with other columns")
	}
	var columns, tables int
	if err := database.db.QueryRowContext(t.Context(), `
		SELECT (SELECT COUNT(*) FROM pragma_table_info('budgets')), (SELECT COUNT(*) FROM sqlite_master WHERE type = 'table')
	`).Scan(&columns, &tables); err != nil {
		t.Fatal(err)
	}
	if columns != 1 || tables != 2 {
		t.Fatalf("the database has %d columns and %d tables, want 1 and 2", columns, tables)
	}
}

// SQLite keeps these settings for each connection, not for the database.
func TestEveryConnectionHasTheSettings(t *testing.T) {
	database := openStore(t)
	for range connections {
		connection, err := database.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = connection.Close() }()
		var foreignKeys, busyTimeout int
		var journal string
		if err := connection.QueryRowContext(t.Context(), `
			SELECT foreign_keys, timeout, journal_mode FROM pragma_foreign_keys, pragma_busy_timeout, pragma_journal_mode
		`).Scan(&foreignKeys, &busyTimeout, &journal); err != nil {
			t.Fatal(err)
		}
		if foreignKeys != 1 || busyTimeout != 5000 || journal != "wal" {
			t.Fatalf("foreign_keys = %d, busy_timeout = %d, journal_mode = %s", foreignKeys, busyTimeout, journal)
		}
	}
}

func TestConnectionStringKeepsOptions(t *testing.T) {
	plain, custom := connectionString("dir/a.db"), connectionString("dir/a.db?_pragma=cache_size(1)")
	if !strings.HasPrefix(plain, "dir/a.db?_txlock=immediate&") || custom != plain+"&_pragma=cache_size(1)" {
		t.Fatalf("connection strings = %q and %q", plain, custom)
	}
}

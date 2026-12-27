// Package servicetest finds the servers for the tests that need real ones. The command
// "make integration" starts them and sets the variables.
package servicetest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
)

const (
	Postgres = "POLARIS_TEST_POSTGRES_DSN"
	Valkey   = "POLARIS_TEST_REDIS_URL"
	S3       = "POLARIS_TEST_S3_ENDPOINT" // has the bucket "polaris"
)

// The credentials of the S3 server in deployments/docker-compose.integration.yml.
const (
	S3AccessKeyID     = "polaris-integration"
	S3SecretAccessKey = "polaris-integration-secret-00000000"
)

// Address returns the value of one of the variables. A test without its server is skipped,
// or fails if POLARIS_TEST_REQUIRE_SERVICES is set, so that a wrong setup is noticed.
func Address(t testing.TB, server string) string {
	t.Helper()
	address := os.Getenv(server)
	switch {
	case address != "":
	case os.Getenv("POLARIS_TEST_REQUIRE_SERVICES") != "":
		t.Fatalf("%s is not set", server)
	default:
		t.Skipf("%s is not set", server)
	}
	return address
}

// Database returns the DSN of an empty schema in PostgreSQL, which is dropped when the test
// ends.
func Database(t testing.TB) string {
	t.Helper()
	dsn, err := url.Parse(Address(t, Postgres))
	if err != nil {
		t.Fatalf("%s is not a URL", Postgres)
	}
	schema := "polaris_test_" + strings.ReplaceAll(uuid.New().String(), "-", "")
	execute := func(statement string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		connection, err := pgx.Connect(ctx, dsn.String())
		if err != nil {
			return err
		}
		_, err = connection.Exec(ctx, statement)
		_ = connection.Close(ctx)
		return err
	}
	if err := execute(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatalf("create a schema in PostgreSQL: %v", err)
	}
	t.Cleanup(func() {
		if err := execute(`DROP SCHEMA ` + schema + ` CASCADE`); err != nil {
			t.Errorf("drop the schema of the test: %v", err)
		}
	})
	own := *dsn
	query := own.Query()
	query.Set("search_path", schema)
	own.RawQuery = query.Encode()
	return own.String()
}

package schema

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/durable/migrate"
)

func TestMigrations(t *testing.T) {
	t.Parallel()

	migrations := Migrations()
	if err := migrate.Validate(migrations); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	files, err := filepath.Glob("migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != len(files) {
		t.Fatalf("%d migrations are registered, but the folder holds %d", len(migrations), len(files))
	}
	for index, migration := range migrations {
		if want := fmt.Sprintf("migrations/%03d_%s.sql", migration.Version, migration.Name); files[index] != want {
			t.Fatalf("migration %d is stored as %s, want %s", migration.Version, files[index], want)
		}
	}
	for _, table := range []string{"jobs", "job_tasks"} {
		if !strings.Contains(migrations[0].Up, "CREATE TABLE "+table) {
			t.Fatalf("foundation migration does not create %s", table)
		}
	}
	for _, table := range []string{"organizations", "projects", "principals", "project_memberships", "api_key_credentials", "hard_budget_policies", "hard_budget_reservations", "idempotency_records"} {
		if !strings.Contains(migrations[1].Up, "CREATE TABLE "+table) {
			t.Fatalf("production control-plane migration does not create %s", table)
		}
	}
	for _, table := range []string{"request_logs", "files", "file_provider_handles", "audit_events"} {
		if !strings.Contains(migrations[2].Up, "CREATE TABLE "+table) {
			t.Fatalf("gateway runtime migration does not create %s", table)
		}
	}
	if !strings.Contains(migrations[3].Up, "CREATE TABLE realtime_session_claims") {
		t.Fatal("realtime session migration does not create realtime_session_claims")
	}
	if !strings.Contains(migrations[3].Up, "ADD COLUMN request_id") ||
		!strings.Contains(migrations[3].Up, "(project_id, created_at DESC, id DESC)") {
		t.Fatal("realtime session migration does not upgrade the audit pagination schema")
	}
	if !strings.Contains(migrations[4].Up, "CREATE TABLE file_cleanup_tasks") ||
		!strings.Contains(migrations[4].Up, "FOR UPDATE") && !strings.Contains(migrations[4].Up, "lease_token") {
		t.Fatal("file lifecycle migration does not create fenced cleanup tasks")
	}
	if !strings.Contains(migrations[5].Up, "CREATE TABLE file_provider_materialization_claims") ||
		!strings.Contains(migrations[5].Up, "ON DELETE RESTRICT") {
		t.Fatal("provider materialization migration does not create deletion-fenced claims")
	}
	if !strings.Contains(migrations[7].Up, "request_logs_created_idx") ||
		!strings.Contains(migrations[7].Up, "audit_events_created_idx") ||
		!strings.Contains(migrations[7].Up, "created_at DESC, id DESC") {
		t.Fatal("telemetry retention migration does not create total-order retention indexes")
	}
	if !strings.Contains(migrations[8].Up, "ADD COLUMN provider_revision") ||
		!strings.Contains(migrations[8].Up, "provider_revision IS NULL") {
		t.Fatal("realtime provider revision migration does not add the rolling-upgrade-safe authority fence")
	}
	if !strings.Contains(migrations[9].Up, "audit_events_metadata_size_check") ||
		!strings.Contains(migrations[9].Up, "request_logs_model_length_check") ||
		!strings.Contains(migrations[9].Up, "idempotency_records_response_headers_size_check") ||
		!strings.Contains(migrations[9].Up, "response_body_encoding") ||
		!strings.Contains(migrations[9].Up, "project_memberships_service_accounts_page_idx") {
		t.Fatal("control-plane hardening migration is incomplete")
	}
	if !strings.Contains(migrations[10].Up, "CREATE TABLE file_upload_claims") ||
		!strings.Contains(migrations[10].Up, "files_project_admission_idx") {
		t.Fatal("file upload admission migration is incomplete")
	}
}

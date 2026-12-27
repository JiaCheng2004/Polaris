package storetest

import (
	"database/sql"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

// OldSchema holds the tables of an earlier version that have changed since, with
// a row in each. The column types are those of PostgreSQL.
const OldSchema = `
CREATE TABLE projects (
    id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP, archived_at TIMESTAMPTZ
);
INSERT INTO projects (id, name) VALUES ('project', 'Project');

CREATE TABLE budgets (
    id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id), name TEXT NOT NULL, mode TEXT NOT NULL,
    limit_usd DOUBLE PRECISION NOT NULL DEFAULT 0, limit_requests BIGINT NOT NULL DEFAULT 0,
    "window" TEXT NOT NULL DEFAULT 'monthly', created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO budgets (id, project_id, name, mode, limit_usd) VALUES ('budget', 'project', 'Budget', 'hard', 1.5);

CREATE TABLE request_logs (
    id TEXT PRIMARY KEY, request_id TEXT NOT NULL, key_id TEXT NOT NULL, project_id TEXT, model TEXT NOT NULL,
    modality TEXT NOT NULL, provider_latency_ms INTEGER, total_latency_ms INTEGER, input_tokens INTEGER,
    output_tokens INTEGER, total_tokens INTEGER, estimated_cost DOUBLE PRECISION, status_code INTEGER NOT NULL,
    error_type TEXT, created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO request_logs (id, request_id, key_id, model, modality, total_tokens, estimated_cost, status_code)
VALUES ('log', 'request', 'key', 'openai/model', 'chat', 42, 0.123456789, 200), ('free', 'request', 'key', 'openai/model', 'chat', 1, NULL, 200);

CREATE TABLE audit_events (
    id TEXT PRIMARY KEY, project_id TEXT, actor_key_id TEXT, kind TEXT NOT NULL, resource_type TEXT NOT NULL,
    resource_id TEXT NOT NULL, metadata_json JSONB NOT NULL DEFAULT '{}', created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO audit_events (id, kind, resource_type, resource_id) VALUES ('event', 'file.created', 'file', 'pl_file_a');

CREATE TABLE files (
    polaris_id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id), key_id TEXT NOT NULL, sha256 TEXT NOT NULL,
    size BIGINT NOT NULL, mime_type TEXT NOT NULL, original_filename TEXT NOT NULL, purpose TEXT NOT NULL, origin_url TEXT,
    inline_bytes BYTEA, blob_key TEXT, metadata_json JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP, expires_at TIMESTAMPTZ, deleted_at TIMESTAMPTZ
);
INSERT INTO files (polaris_id, project_id, key_id, sha256, size, mime_type, original_filename, purpose, origin_url, inline_bytes)
VALUES ('pl_file_a', 'project', 'key', 'hash', 5, 'text/plain', 'a.txt', 'user_data', 'https://example.test/a.txt?signature=secret', 'hello');

CREATE TABLE file_provider_handles (
    polaris_id TEXT NOT NULL REFERENCES files(polaris_id) ON DELETE CASCADE, provider TEXT NOT NULL, provider_file_id TEXT NOT NULL,
    purpose TEXT NOT NULL, size_bytes BIGINT NOT NULL, mime_type TEXT NOT NULL, expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY (polaris_id, provider)
);
INSERT INTO file_provider_handles (polaris_id, provider, provider_file_id, purpose, size_bytes, mime_type)
VALUES ('pl_file_a', 'openai', 'remote', 'user_data', 5, 'text/plain');
`

// CheckUpgrade migrates a database that holds OldSchema and looks for its rows.
func CheckUpgrade(t *testing.T, database store.Store, db *sql.DB) {
	t.Helper()
	for range 2 {
		must(t, "migrate", database.Migrate(t.Context()))
	}
	f := Fixture{Store: database, DB: db, ProjectID: "project"}

	budgets, err := database.ListBudgets(t.Context(), "project")
	must(t, "list budgets", err)
	if len(budgets) != 1 || budgets[0].LimitUSD != 1.5 || budgets[0].LimitFileCount != 0 {
		t.Fatalf("budgets = %+v", budgets)
	}
	f.log(t, store.RequestLog{RequestID: "new", TotalTokens: 1, CostNanos: 1})
	total := f.summarize(t, store.UsageFilter{}, "")[0]
	equal(t, "requests", total.Requests, 3)
	equal(t, "tokens", total.TotalTokens, 44)
	equal(t, "cost", total.CostUSD, 0.12345679)
	events, err := database.ListAuditEvents(t.Context(), store.AuditFilter{})
	must(t, "list audit events", err)
	equal(t, "audit events", len(events), 1)

	file := f.inlineFile("a", "hello")
	stored, err := database.GetFileForProject(t.Context(), file.PolarisID, "project")
	must(t, "get file", err)
	equal(t, "content", string(stored.InlineBytes), "hello")
	if _, err := db.ExecContext(t.Context(), "SELECT origin_url FROM files"); err == nil {
		t.Error("the address of the file is still there")
	}
	equal(t, "provider files without an account", f.count(t, "file_provider_handles_unscoped"), 1)
	scopes, err := database.ListFileCleanupScopes(t.Context(), start)
	must(t, "list scopes", err)
	equal(t, "scopes", len(scopes), 0)

	f.publish(t, f.handle(file, "main", "remote_new"))
	equal(t, "live files", f.liveFiles(t, file, start), []string{"remote_new"})
	f.tombstone(t, file)
	equal(t, "file is gone", f.complete(t, f.claimTask(t, after(time.Minute))), true)
}

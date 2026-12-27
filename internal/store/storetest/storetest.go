// Package storetest describes how every store behaves. Each store runs these
// tests against its own database.
package storetest

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

// Fixture is a store without records, except for two projects.
type Fixture struct {
	Store store.Store
	// DB arranges what only a crash can leave behind, and counts rows.
	DB *sql.DB

	// OrganizationID and PrincipalID are empty where the schema has no tenants.
	// The principal is a member of the first project.
	OrganizationID string
	ProjectID      string
	OtherProjectID string
	PrincipalID    string
}

type test struct {
	name string
	run  func(*testing.T, Fixture)
}

// Run checks files, provider uploads, and telemetry. It opens a new database for
// every test.
func Run(t *testing.T, open func(*testing.T) Fixture) {
	runAll(t, open, fileTests)
	runAll(t, open, uploadClaimTests)
	runAll(t, open, providerTests)
	runAll(t, open, telemetryTests)
}

// RunEvaluation checks the records that only evaluation mode keeps in the store.
func RunEvaluation(t *testing.T, open func(*testing.T) Fixture) {
	runAll(t, open, evaluationTests)
}

func runAll(t *testing.T, open func(*testing.T) Fixture, tests []test) {
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			test.run(t, open(t))
		})
	}
}

// start is the time at which every test begins. The stores never look at their
// own clock when they decide about leases and deadlines.
var start = time.Date(2026, time.March, 4, 5, 6, 7, 8000, time.UTC)

func after(d time.Duration) time.Time { return start.Add(d) }

func must(t *testing.T, action string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
}

func wantError(t *testing.T, action string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: error = %v, want %v", action, err, want)
	}
}

func equal[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

// together runs work in parallel and returns the errors.
func together(workers int, work func(worker int) error) []error {
	results := make([]error, workers)
	begin := make(chan struct{})
	var running sync.WaitGroup
	for worker := range workers {
		running.Go(func() {
			<-begin
			results[worker] = work(worker)
		})
	}
	close(begin)
	running.Wait()
	return results
}

func (f Fixture) count(t *testing.T, table string) int {
	t.Helper()
	var rows int
	must(t, "count "+table, f.DB.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM `+table).Scan(&rows))
	return rows
}

func fileID(name string) string { return "pl_file_" + name }

func digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// inlineFile is a file whose content is in the database.
func (f Fixture) inlineFile(name, content string) store.File {
	return store.File{
		PolarisID: fileID(name), OrganizationID: f.OrganizationID, ProjectID: f.ProjectID, KeyID: "key",
		Sha256: digest(content), Size: int64(len(content)), MimeType: "text/plain", OriginalFilename: name + ".txt",
		Purpose: modality.FilePurposeUserData, InlineBytes: []byte(content), CreatedAt: start,
	}
}

// blobFile is a file whose content is in the object store.
func (f Fixture) blobFile(name string, size int64) store.File {
	file := f.inlineFile(name, name)
	file.InlineBytes = nil
	file.Size = size
	file.BlobKey, file.BlobNamespace = "blobs/"+name, "bucket"
	return file
}

func (f Fixture) create(t *testing.T, files ...store.File) {
	t.Helper()
	for _, file := range files {
		must(t, "create "+file.PolarisID, f.Store.CreateFile(t.Context(), file))
	}
}

func (f Fixture) upload(t *testing.T, file store.File) {
	t.Helper()
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), file, after(time.Hour)))
	must(t, "commit upload", f.Store.CommitFileBlobUpload(t.Context(), file.PolarisID, start))
}

func (f Fixture) tombstone(t *testing.T, file store.File) {
	t.Helper()
	must(t, "tombstone "+file.PolarisID, f.Store.TombstoneFile(t.Context(), file.PolarisID, start))
}

// claimTask leases the next cleanup task for a minute.
func (f Fixture) claimTask(t *testing.T, now time.Time) *store.FileCleanupTask {
	t.Helper()
	task, err := f.Store.ClaimFileCleanupTask(t.Context(), now, time.Minute)
	must(t, "claim cleanup task", err)
	if task == nil {
		t.Fatal("no cleanup task is due")
	}
	return task
}

func (f Fixture) wantNoTask(t *testing.T, now time.Time) {
	t.Helper()
	task, err := f.Store.ClaimFileCleanupTask(t.Context(), now, time.Minute)
	must(t, "claim cleanup task", err)
	if task != nil {
		t.Fatalf("cleanup task is due: %+v", task)
	}
}

// complete finishes a task and reports whether the file is gone.
func (f Fixture) complete(t *testing.T, task *store.FileCleanupTask) bool {
	t.Helper()
	purged, err := f.Store.CompleteFileCleanupTask(t.Context(), task.ID, task.LeaseToken, start)
	must(t, "complete cleanup task", err)
	return purged
}

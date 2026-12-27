package jobs

import (
	"testing"
	"time"
)

func TestCanTransition(t *testing.T) {
	t.Parallel()

	states := []JobState{
		JobQueued,
		JobRunning,
		JobSucceeded,
		JobFailed,
		JobCanceled,
		JobIndeterminate,
	}
	allowed := map[[2]JobState]bool{
		{JobQueued, JobRunning}:          true,
		{JobQueued, JobFailed}:           true,
		{JobQueued, JobCanceled}:         true,
		{JobRunning, JobSucceeded}:       true,
		{JobRunning, JobFailed}:          true,
		{JobRunning, JobCanceled}:        true,
		{JobRunning, JobIndeterminate}:   true,
		{JobIndeterminate, JobSucceeded}: true,
		{JobIndeterminate, JobFailed}:    true,
		{JobIndeterminate, JobCanceled}:  true,
	}
	for _, from := range states {
		for _, to := range states {
			if got := CanTransition(from, to); got != allowed[[2]JobState{from, to}] {
				t.Fatalf("CanTransition(%q, %q) = %t", from, to, got)
			}
		}
	}
}

func TestStateClassification(t *testing.T) {
	t.Parallel()

	for _, state := range []JobState{JobQueued, JobRunning, JobSucceeded, JobFailed, JobCanceled, JobIndeterminate} {
		if !state.Valid() {
			t.Fatalf("expected %q to be a valid job state", state)
		}
	}
	for _, state := range []JobState{JobSucceeded, JobFailed, JobCanceled} {
		if !state.Terminal() {
			t.Fatalf("expected %q to be terminal", state)
		}
	}
	if JobIndeterminate.Terminal() {
		t.Fatal("indeterminate must remain resolvable")
	}
	if JobState("unknown").Valid() {
		t.Fatal("unknown job state must be rejected")
	}
}

func TestNewJobAndTaskValidation(t *testing.T) {
	t.Parallel()

	job := Job{
		ID:             "job-id",
		TenantID:       "tenant-id",
		Kind:           "image.generate",
		PayloadVersion: 1,
		RequestPayload: []byte(`{"prompt":"test"}`),
	}
	if err := job.validateNew(); err != nil {
		t.Fatalf("validateNew(job) error = %v", err)
	}
	task := Task{
		ID:             "task-id",
		TenantID:       job.TenantID,
		JobID:          job.ID,
		Kind:           "provider.submit",
		DedupeKey:      "submit:0",
		RecoveryPolicy: RecoveryIndeterminate,
		MaxAttempts:    2,
		Payload:        []byte(`{"attempt":1}`),
	}
	if err := task.validateNew(job); err != nil {
		t.Fatalf("validateNew(task) error = %v", err)
	}

	task.TenantID = "other-tenant"
	if err := task.validateNew(job); err == nil {
		t.Fatal("expected a cross-tenant task to be rejected")
	}
	job.RequestPayload = []byte(`{`)
	if err := job.validateNew(); err == nil {
		t.Fatal("expected invalid job JSON to be rejected")
	}
}

func TestLeaseOptionsValidation(t *testing.T) {
	t.Parallel()

	valid := LeaseOptions{
		WorkerID:      "worker-a",
		Kinds:         []string{"provider.submit"},
		Limit:         10,
		LeaseDuration: time.Minute,
	}
	if err := valid.validate(); err != nil {
		t.Fatalf("validate() error = %v", err)
	}

	invalid := valid
	invalid.LeaseDuration = time.Millisecond
	if err := invalid.validate(); err == nil {
		t.Fatal("expected a sub-second lease to be rejected")
	}
}

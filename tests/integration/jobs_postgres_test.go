package integration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type jobFixture struct {
	tenant
	pool *pgxpool.Pool
	jobs *jobs.Repository
}

func newJobFixture(t *testing.T) *jobFixture {
	t.Helper()
	pool := productionPool(t)
	repository, err := jobs.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &jobFixture{tenant: seedTenant(t, pool), pool: pool, jobs: repository}
}

func (fixture *jobFixture) describe(kind string, policy jobs.RecoveryPolicy, maxAttempts int) (jobs.Job, jobs.Task) {
	job := jobs.Job{
		ID: uuid.New().String(), TenantID: fixture.projectID, Kind: kind, PayloadVersion: 1, RequestPayload: []byte(`{"test":true}`),
	}
	return job, jobs.Task{
		ID: uuid.New().String(), TenantID: job.TenantID, JobID: job.ID, Kind: kind, DedupeKey: "submit:0",
		RecoveryPolicy: policy, MaxAttempts: maxAttempts,
	}
}

func (fixture *jobFixture) queue(t *testing.T, kind string, policy jobs.RecoveryPolicy, maxAttempts int) jobs.Job {
	t.Helper()
	job, task := fixture.describe(kind, policy, maxAttempts)
	if err := fixture.jobs.Create(context.Background(), job, task); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return job
}

// begin creates a job and runs its task in the calling process.
func (fixture *jobFixture) begin(t *testing.T, policy jobs.RecoveryPolicy, maxAttempts int) jobs.Lease {
	t.Helper()
	job, task := fixture.describe("inline", policy, maxAttempts)
	lease, running, err := fixture.jobs.BeginInline(context.Background(), job, task, "gateway", time.Minute)
	if err != nil || running.State != jobs.JobRunning || running.StartedAt == nil || lease.Attempts != 1 {
		t.Fatalf("BeginInline() = %+v, %+v, %v", lease, running, err)
	}
	return lease
}

func (fixture *jobFixture) lease(t *testing.T, worker, kind string) []jobs.Lease {
	t.Helper()
	leases, err := fixture.jobs.Lease(context.Background(), jobs.LeaseOptions{
		WorkerID: worker, Kinds: []string{kind}, Limit: 100, LeaseDuration: time.Minute,
	})
	if err != nil {
		t.Errorf("Lease() error = %v", err)
	}
	return leases
}

func (fixture *jobFixture) dispatch(t *testing.T, lease jobs.Lease) jobs.Lease {
	t.Helper()
	if err := fixture.jobs.MarkDispatched(context.Background(), lease); err != nil {
		t.Fatalf("MarkDispatched() error = %v", err)
	}
	return lease
}

func (fixture *jobFixture) expireLease(t *testing.T, lease jobs.Lease) {
	t.Helper()
	execute(t, fixture.pool, `UPDATE job_tasks SET lease_expires_at = clock_timestamp() - interval '1 second' WHERE id = $1::uuid`, lease.ID)
}

func (fixture *jobFixture) assertJob(t *testing.T, jobID string, want jobs.JobState, wantError string) {
	t.Helper()
	job, err := fixture.jobs.Get(context.Background(), fixture.projectID, jobID)
	if err != nil || job.State != want || job.ErrorCode != wantError {
		t.Fatalf("job = %s with error %q, %v, want %s with error %q", job.State, job.ErrorCode, err, want, wantError)
	}
}

func TestJobIsCreatedInTheCallersTransaction(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	for _, commit := range []bool{true, false} {
		job, task := fixture.describe("submit", jobs.RecoverySafeRetry, 1)
		tx, err := fixture.pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.jobs.CreateTx(ctx, tx, job, task); err != nil {
			t.Fatalf("CreateTx() error = %v", err)
		}
		end, want := tx.Rollback, jobs.ErrNotFound
		if commit {
			end, want = tx.Commit, nil
		}
		if err := end(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.jobs.Get(ctx, fixture.projectID, job.ID); !errors.Is(err, want) {
			t.Errorf("Get(commit %t) error = %v, want %v", commit, err, want)
		}
		if _, err := fixture.jobs.Get(ctx, fixture.otherProjectID, job.ID); !errors.Is(err, jobs.ErrNotFound) {
			t.Errorf("Get(other project) error = %v, want ErrNotFound", err)
		}
	}
}

func TestJobTaskHasOneWorker(t *testing.T) {
	fixture := newJobFixture(t)
	const tasks = 8
	first := fixture.queue(t, "submit", jobs.RecoverySafeRetry, 3)
	for range tasks - 1 {
		fixture.queue(t, "submit", jobs.RecoverySafeRetry, 3)
	}
	// Every worker skips what another one is looking at, so nobody waits for this one.
	ctx := context.Background()
	other, err := fixture.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	if _, err := other.Exec(ctx, `SELECT FROM job_tasks WHERE job_id = $1::uuid FOR UPDATE`, first.ID); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	take := func(want int) {
		t.Helper()
		results := make([][]jobs.Lease, 3)
		var workers sync.WaitGroup
		for index := range results {
			workers.Go(func() { results[index] = fixture.lease(t, "worker", "submit") })
		}
		workers.Wait()
		for _, leases := range results {
			for _, lease := range leases {
				if seen[lease.ID] {
					t.Errorf("task %s has two workers", lease.ID)
				}
				seen[lease.ID] = true
			}
		}
		if len(seen) != want {
			t.Fatalf("leased %d tasks, want %d", len(seen), want)
		}
	}
	take(tasks - 1)
	_ = other.Rollback(ctx)
	take(tasks)
}

func TestJobWorkerTakesOnlyWhatCanRun(t *testing.T) {
	fixture := newJobFixture(t)
	names := map[string]string{} // of the tasks, by their jobs
	add := func(name string, change func(*jobs.Task), statements ...string) {
		t.Helper()
		job, task := fixture.describe("work", jobs.RecoverySafeRetry, 2)
		if change != nil {
			change(&task)
		}
		if err := fixture.jobs.Create(context.Background(), job, task); err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			execute(t, fixture.pool, statement, job.ID)
		}
		names[job.ID] = name
	}
	const cancel = `UPDATE jobs SET cancel_requested_at = clock_timestamp() WHERE id = $1::uuid`
	add("later", nil)
	add("earlier", func(task *jobs.Task) { task.AvailableAt = time.Now().Add(-time.Hour) })
	add("urgent", func(task *jobs.Task) { task.Priority = 1 })
	add("cleanup of a job that is canceled", func(task *jobs.Task) { task.RunAfterCancel, task.Priority = true, 2 }, cancel)
	add("canceled", nil, cancel)
	add("not yet", func(task *jobs.Task) { task.AvailableAt = time.Now().Add(time.Hour) })
	add("other kind", func(task *jobs.Task) { task.Kind = "other" })
	add("no attempt left", nil, `UPDATE job_tasks SET attempts = max_attempts WHERE job_id = $1::uuid`)
	add("job has ended", nil, `UPDATE jobs SET state = 'failed', completed_at = clock_timestamp() WHERE id = $1::uuid`)
	add("done", nil, `UPDATE job_tasks SET state = 'done', completed_at = clock_timestamp() WHERE job_id = $1::uuid`)

	taken := func(limit int) []string {
		t.Helper()
		leases, err := fixture.jobs.Lease(context.Background(), jobs.LeaseOptions{
			WorkerID: "worker", Kinds: []string{"work", "nothing"}, Limit: limit, LeaseDuration: time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, lease := range leases {
			found = append(found, names[lease.JobID])
		}
		return found
	}
	if got := taken(3); !slices.Equal(got, []string{"cleanup of a job that is canceled", "urgent", "earlier"}) {
		t.Errorf("the first tasks are %q", got)
	}
	if got := taken(100); !slices.Equal(got, []string{"later"}) {
		t.Errorf("the other tasks are %q", got)
	}
}

func TestJobCompletionNeedsTheCurrentLease(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	lease := fixture.dispatch(t, fixture.begin(t, jobs.RecoveryIndeterminate, 1))
	if err := fixture.jobs.Heartbeat(ctx, lease, time.Minute); err != nil {
		t.Fatalf("Heartbeat() error = %v", err)
	}
	stranger := lease
	stranger.LeaseToken = "other token"
	command := jobs.CompleteCommand{Lease: stranger, JobTarget: jobs.JobSucceeded, ResultPayload: []byte(`{"result": "ok"}`)}
	if _, err := fixture.jobs.Complete(ctx, command); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("Complete(other token) error = %v, want ErrLeaseLost", err)
	}
	command.Lease = lease
	job, err := fixture.jobs.Complete(ctx, command)
	if err != nil || job.State != jobs.JobSucceeded || string(job.ResultPayload) != `{"result": "ok"}` || job.CompletedAt == nil {
		t.Fatalf("Complete() = %+v, %v", job, err)
	}
	for name, err := range map[string]error{
		"complete":  second(fixture.jobs.Complete(ctx, command)),
		"heartbeat": fixture.jobs.Heartbeat(ctx, lease, time.Minute),
		"dispatch":  fixture.jobs.MarkDispatched(ctx, lease),
		"retry":     second(fixture.jobs.Retry(ctx, lease, time.Time{}, "late")),
	} {
		if !errors.Is(err, jobs.ErrLeaseLost) {
			t.Errorf("%s after completion: %v, want ErrLeaseLost", name, err)
		}
	}
}

// The provider call of a slow worker is already paid for. Its result counts as
// long as nobody else took the task.
func TestJobWorkerFinishesAfterItsLease(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	late := fixture.begin(t, jobs.RecoveryIndeterminate, 1)
	fixture.expireLease(t, late)
	fixture.dispatch(t, late)
	if _, err := fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: late, JobTarget: jobs.JobSucceeded}); err != nil {
		t.Fatalf("Complete(expired lease) error = %v", err)
	}
	fixture.assertJob(t, late.JobID, jobs.JobSucceeded, "")

	replaced := fixture.begin(t, jobs.RecoverySafeRetry, 2)
	fixture.expireLease(t, replaced)
	if _, err := fixture.jobs.ReapExpired(ctx, 10); err != nil {
		t.Fatal(err)
	}
	successors := fixture.lease(t, "successor", "inline")
	if len(successors) != 1 || successors[0].LeaseToken == replaced.LeaseToken || successors[0].Attempts != 2 {
		t.Fatalf("leases after recovery = %+v", successors)
	}
	if _, err := fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: replaced, JobTarget: jobs.JobSucceeded}); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("Complete(replaced worker) error = %v, want ErrLeaseLost", err)
	}
}

func TestJobCancellation(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	queued := fixture.queue(t, "queued", jobs.RecoverySafeRetry, 2)
	for range 2 {
		if job, err := fixture.jobs.RequestCancellation(ctx, fixture.projectID, queued.ID); err != nil || job.State != jobs.JobCanceled {
			t.Fatalf("RequestCancellation(queued) = %+v, %v", job, err)
		}
	}
	if leases := fixture.lease(t, "worker", "queued"); len(leases) != 0 {
		t.Fatalf("a canceled job was leased: %+v", leases)
	}

	running := fixture.begin(t, jobs.RecoverySafeRetry, 2)
	job, err := fixture.jobs.RequestCancellation(ctx, fixture.projectID, running.JobID)
	if err != nil || job.State != jobs.JobRunning || job.CancelRequestedAt == nil {
		t.Fatalf("RequestCancellation(running) = %+v, %v", job, err)
	}
	if state, err := fixture.jobs.Retry(ctx, running, time.Time{}, "cancellation observed"); err != nil || state != jobs.TaskDead {
		t.Fatalf("Retry(canceled) = %s, %v, want dead", state, err)
	}
	fixture.assertJob(t, running.JobID, jobs.JobCanceled, "canceled")
}

func TestJobEndsOnce(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	lease := fixture.begin(t, jobs.RecoveryIndeterminate, 1)
	if _, err := fixture.jobs.Finish(ctx, fixture.otherProjectID, lease.JobID, jobs.Outcome{State: jobs.JobSucceeded}); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("Finish(other project) error = %v, want ErrNotFound", err)
	}
	for _, state := range []jobs.JobState{jobs.JobQueued, jobs.JobRunning, jobs.JobIndeterminate, ""} {
		if _, err := fixture.jobs.Finish(ctx, fixture.projectID, lease.JobID, jobs.Outcome{State: state}); !errors.Is(err, jobs.ErrInvalidTransition) {
			t.Errorf("Finish(%q) error = %v, want ErrInvalidTransition", state, err)
		}
	}

	// Several callers can learn at the same time how a job ended, and not all the same.
	outcomes := []jobs.Outcome{{State: jobs.JobSucceeded}, {State: jobs.JobFailed, ErrorCode: "blocked", ErrorMessage: "No\x00."}, {State: jobs.JobCanceled}}
	results := make([]jobs.Job, 9)
	var callers []func() error
	for i := range results {
		callers = append(callers, func() (err error) {
			results[i], err = fixture.jobs.Finish(ctx, fixture.projectID, lease.JobID, outcomes[i%len(outcomes)])
			return err
		})
	}
	if err := errors.Join(collide(t, fixture.pool, "jobs WHERE id = '"+lease.JobID+"'", callers...)...); err != nil {
		t.Errorf("Finish() error = %v", err)
	}
	first := results[0]
	for _, job := range results {
		if job.State != first.State || job.Version != first.Version || job.ErrorCode != first.ErrorCode || job.CompletedAt == nil {
			t.Fatalf("two callers learned different outcomes: %+v and %+v", first, job)
		}
	}
	if (first.State == jobs.JobFailed) != (first.ErrorCode == "blocked" && first.ErrorMessage == "No.") {
		t.Fatalf("job = %+v", first)
	}

	unknown := fixture.begin(t, jobs.RecoveryIndeterminate, 1)
	if _, err := fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: unknown, JobTarget: jobs.JobIndeterminate}); err != nil {
		t.Fatal(err)
	}
	if job, err := fixture.jobs.Finish(ctx, fixture.projectID, unknown.JobID, jobs.Outcome{State: jobs.JobSucceeded}); err != nil || job.State != jobs.JobSucceeded {
		t.Fatalf("Finish(indeterminate) = %+v, %v", job, err)
	}

	// What the task has found out stays, because the job can still be asked for its content.
	accepted := fixture.begin(t, jobs.RecoveryIndeterminate, 1)
	if _, err := fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: accepted, ResultPayload: []byte(`{"id": "theirs"}`)}); err != nil {
		t.Fatal(err)
	}
	if job, err := fixture.jobs.Finish(ctx, fixture.projectID, accepted.JobID, jobs.Outcome{State: jobs.JobSucceeded}); err != nil ||
		string(job.ResultPayload) != `{"id": "theirs"}` || job.StartedAt == nil {
		t.Fatalf("Finish(accepted job) = %+v, %v", job, err)
	}
	if job, err := fixture.jobs.Finish(ctx, fixture.projectID, fixture.queue(t, "queued", jobs.RecoverySafeRetry, 1).ID, jobs.Outcome{State: jobs.JobFailed}); err != nil ||
		job.StartedAt != nil || job.CompletedAt == nil {
		t.Fatalf("Finish(queued job) = %+v, %v", job, err)
	}
}

// A gateway may still report the end of its task while another one recovers it, and callers
// may ask for the job meanwhile.
func TestJobEndsOnceWhileItIsRecovered(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	for _, held := range []string{"jobs WHERE id = '%s'", "job_tasks WHERE job_id = '%s'"} {
		lease := fixture.dispatch(t, fixture.begin(t, jobs.RecoveryIndeterminate, 2))
		fixture.expireLease(t, lease)
		results := collide(t, fixture.pool, fmt.Sprintf(held, lease.JobID),
			func() error {
				return second(fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: lease, JobTarget: jobs.JobSucceeded}))
			},
			func() error { return second(fixture.jobs.Retry(ctx, lease, time.Time{}, "again")) },
			func() error { return second(fixture.jobs.ReapExpired(ctx, 1)) },
		)
		if results[2] != nil {
			t.Errorf("ReapExpired() error = %v", results[2])
		}
		var end struct {
			job  jobs.JobState
			task jobs.TaskState
		}
		if err := fixture.pool.QueryRow(ctx, `
			SELECT job.state, task.state FROM jobs AS job JOIN job_tasks AS task ON task.job_id = job.id WHERE job.id = $1::uuid
		`, lease.JobID).Scan(&end.job, &end.task); err != nil {
			t.Fatal(err)
		}
		completed, retried := results[0] == nil, results[1] == nil
		switch {
		case completed && !retried && end.job == jobs.JobSucceeded && end.task == jobs.TaskDone:
		case retried && !completed && end.job == jobs.JobRunning && end.task == jobs.TaskReady:
		case !completed && !retried && end.job == jobs.JobIndeterminate && end.task == jobs.TaskDead:
		default:
			t.Errorf("Complete() = %v, Retry() = %v, but the job is %s and its task %s", results[0], results[1], end.job, end.task)
		}
		for _, err := range results[:2] {
			if err != nil && !errors.Is(err, jobs.ErrLeaseLost) {
				t.Errorf("error = %v, want ErrLeaseLost", err)
			}
		}
	}
}

func TestJobChangesNoOtherJob(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	neighbour := *fixture
	neighbour.projectID, neighbour.otherProjectID = fixture.otherProjectID, fixture.projectID
	var others []string
	for _, owner := range []*jobFixture{fixture, &neighbour} {
		others = append(others,
			owner.queue(t, "queued", jobs.RecoverySafeRetry, 2).ID,
			owner.begin(t, jobs.RecoveryIndeterminate, 2).JobID,
			owner.dispatch(t, owner.begin(t, jobs.RecoveryIndeterminate, 2)).JobID)
	}
	jobsUnchanged := bystanders(t, fixture.pool, "jobs", "id = ANY($1::uuid[])", others)
	tasksUnchanged := bystanders(t, fixture.pool, "job_tasks", "job_id = ANY($1::uuid[])", others)

	for _, step := range []struct {
		name string
		work func(jobs.Lease) error
	}{
		{"complete", func(lease jobs.Lease) error {
			return second(fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: lease, JobTarget: jobs.JobSucceeded}))
		}},
		{"record a result", func(lease jobs.Lease) error {
			return second(fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: lease, ResultPayload: []byte(`{}`)}))
		}},
		{"finish", func(lease jobs.Lease) error {
			return second(fixture.jobs.Finish(ctx, fixture.projectID, lease.JobID, jobs.Outcome{State: jobs.JobFailed}))
		}},
		{"cancel", func(lease jobs.Lease) error {
			return second(fixture.jobs.RequestCancellation(ctx, fixture.projectID, lease.JobID))
		}},
		{"retry", func(lease jobs.Lease) error {
			return second(fixture.jobs.Retry(ctx, lease, time.Now().Add(time.Hour), "again"))
		}},
		{"extend the lease", func(lease jobs.Lease) error { return fixture.jobs.Heartbeat(ctx, lease, time.Hour) }},
		{"recover", func(lease jobs.Lease) error {
			fixture.expireLease(t, lease)
			unsent := fixture.begin(t, jobs.RecoverySafeRetry, 2)
			fixture.expireLease(t, unsent)
			return second(fixture.jobs.ReapExpired(ctx, 10))
		}},
	} {
		lease := fixture.begin(t, jobs.RecoveryIndeterminate, 2)
		stranger := lease
		stranger.TenantID = fixture.otherProjectID
		for name, err := range map[string]error{
			"dispatch":  fixture.jobs.MarkDispatched(ctx, stranger),
			"heartbeat": fixture.jobs.Heartbeat(ctx, stranger, time.Minute),
			"complete":  second(fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: stranger, JobTarget: jobs.JobSucceeded})),
		} {
			if !errors.Is(err, jobs.ErrLeaseLost) {
				t.Fatalf("%s from another project: %v, want ErrLeaseLost", name, err)
			}
		}
		if _, err := fixture.jobs.RequestCancellation(ctx, fixture.otherProjectID, lease.JobID); !errors.Is(err, jobs.ErrNotFound) {
			t.Fatalf("cancel from another project: %v, want ErrNotFound", err)
		}
		if err := step.work(fixture.dispatch(t, lease)); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		jobsUnchanged(step.name)
		tasksUnchanged(step.name)
	}
}

func TestJobRecovery(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	live := fixture.begin(t, jobs.RecoverySafeRetry, 2)
	unknown := fixture.dispatch(t, fixture.begin(t, jobs.RecoveryIndeterminate, 2))
	unsent := fixture.begin(t, jobs.RecoveryIndeterminate, 2)
	repeatable := fixture.dispatch(t, fixture.begin(t, jobs.RecoverySafeRetry, 2))
	exhausted := fixture.begin(t, jobs.RecoverySafeRetry, 1)
	canceled := fixture.begin(t, jobs.RecoverySafeRetry, 2)
	if _, err := fixture.jobs.RequestCancellation(ctx, fixture.projectID, canceled.JobID); err != nil {
		t.Fatal(err)
	}
	for _, lease := range []jobs.Lease{unknown, unsent, repeatable, exhausted, canceled} {
		fixture.expireLease(t, lease)
	}

	result, err := fixture.jobs.ReapExpired(ctx, 1)
	if err != nil || result != (jobs.ReapResult{Requeued: 2, Dead: 3, Indeterminate: 1}) {
		t.Fatalf("ReapExpired(batches of 1) = %+v, %v", result, err)
	}
	fixture.assertJob(t, live.JobID, jobs.JobRunning, "")
	fixture.assertJob(t, unknown.JobID, jobs.JobIndeterminate, "provider_outcome_unknown")
	fixture.assertJob(t, unsent.JobID, jobs.JobRunning, "")
	fixture.assertJob(t, repeatable.JobID, jobs.JobRunning, "")
	fixture.assertJob(t, exhausted.JobID, jobs.JobFailed, "task_lease_expired")
	fixture.assertJob(t, canceled.JobID, jobs.JobCanceled, "canceled")
	if leases := fixture.lease(t, "worker", "inline"); len(leases) != 2 {
		t.Fatalf("%d tasks can run again, want 2", len(leases))
	}
}

func TestJobRecoverySkipsATaskThatCannotBeRecovered(t *testing.T) {
	fixture := newJobFixture(t)
	damaged := fixture.dispatch(t, fixture.begin(t, jobs.RecoveryIndeterminate, 1))
	execute(t, fixture.pool, `ALTER TABLE jobs ADD CONSTRAINT damaged CHECK (id <> '`+damaged.JobID+`' OR state = 'running')`)
	healthy := fixture.dispatch(t, fixture.begin(t, jobs.RecoveryIndeterminate, 1))
	for _, lease := range []jobs.Lease{damaged, healthy} {
		fixture.expireLease(t, lease)
	}
	result, err := fixture.jobs.ReapExpired(context.Background(), 1)
	if result != (jobs.ReapResult{Dead: 1, Indeterminate: 1}) || err == nil || strings.Count(err.Error(), damaged.ID) != 1 {
		t.Errorf("ReapExpired() = %+v, %v, want one error for the task %s", result, err, damaged.ID)
	}
	fixture.assertJob(t, healthy.JobID, jobs.JobIndeterminate, "provider_outcome_unknown")
	fixture.assertJob(t, damaged.JobID, jobs.JobRunning, "")
}

func TestJobPurgeKeepsWorkThatCanStillRun(t *testing.T) {
	fixture := newJobFixture(t)
	ctx := context.Background()
	complete := func(target jobs.JobState) string {
		lease := fixture.begin(t, jobs.RecoveryIndeterminate, 1)
		if _, err := fixture.jobs.Complete(ctx, jobs.CompleteCommand{Lease: lease, JobTarget: target}); err != nil {
			t.Fatal(err)
		}
		return lease.JobID
	}
	// The provider accepted the second one, and nobody asked for its outcome.
	for _, target := range []jobs.JobState{jobs.JobSucceeded, "", jobs.JobFailed} {
		complete(target)
	}
	canceled := fixture.queue(t, "queued", jobs.RecoverySafeRetry, 1)
	if _, err := fixture.jobs.RequestCancellation(ctx, fixture.projectID, canceled.ID); err != nil {
		t.Fatal(err)
	}
	waiting := fixture.queue(t, "queued", jobs.RecoverySafeRetry, 1)
	running := fixture.begin(t, jobs.RecoveryIndeterminate, 1)
	execute(t, fixture.pool, `UPDATE jobs SET created_at = created_at - interval '9 days'`)
	recent := complete(jobs.JobSucceeded)

	purged, err := fixture.jobs.PurgeFinished(ctx, time.Now().Add(-8*24*time.Hour), 2)
	if err != nil || purged != 4 {
		t.Fatalf("PurgeFinished(batches of 2) = %d, %v, want 4", purged, err)
	}
	for _, id := range []string{waiting.ID, running.JobID, recent} {
		if _, err := fixture.jobs.Get(ctx, fixture.projectID, id); err != nil {
			t.Errorf("Get(kept job) error = %v", err)
		}
	}
	if tasks := queryValue[int](t, fixture.pool, `SELECT count(*) FROM job_tasks`); tasks != 3 {
		t.Fatalf("%d tasks remain, want 3", tasks)
	}
}

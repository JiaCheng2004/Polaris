package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotFound          = errors.New("durable job not found")
	ErrConflict          = errors.New("durable job state conflict")
	ErrLeaseLost         = errors.New("durable task lease lost")
	ErrInvalidTransition = errors.New("invalid durable job transition")
)

type JobState string

const (
	JobQueued        JobState = "queued"
	JobRunning       JobState = "running"
	JobSucceeded     JobState = "succeeded"
	JobFailed        JobState = "failed"
	JobCanceled      JobState = "canceled"
	JobIndeterminate JobState = "indeterminate"
)

func (state JobState) Valid() bool {
	switch state {
	case JobQueued, JobRunning, JobSucceeded, JobFailed, JobCanceled, JobIndeterminate:
		return true
	default:
		return false
	}
}

func (state JobState) Terminal() bool {
	switch state {
	case JobSucceeded, JobFailed, JobCanceled:
		return true
	default:
		return false
	}
}

func CanTransition(from, to JobState) bool {
	switch from {
	case JobQueued:
		return to == JobRunning || to == JobFailed || to == JobCanceled
	case JobRunning:
		return to == JobSucceeded || to == JobFailed || to == JobCanceled || to == JobIndeterminate
	case JobIndeterminate:
		return to == JobSucceeded || to == JobFailed || to == JobCanceled
	default:
		return false
	}
}

type TaskState string

const (
	TaskReady  TaskState = "ready"
	TaskLeased TaskState = "leased"
	TaskDone   TaskState = "done"
	TaskDead   TaskState = "dead"
)

func (state TaskState) Valid() bool {
	switch state {
	case TaskReady, TaskLeased, TaskDone, TaskDead:
		return true
	default:
		return false
	}
}

type RecoveryPolicy string

const (
	RecoverySafeRetry     RecoveryPolicy = "safe_retry"
	RecoveryIndeterminate RecoveryPolicy = "indeterminate"
)

func (policy RecoveryPolicy) Valid() bool {
	return policy == RecoverySafeRetry || policy == RecoveryIndeterminate
}

type Job struct {
	ID                string
	TenantID          string
	Kind              string
	PayloadVersion    int
	State             JobState
	RequestPayload    json.RawMessage
	ResultPayload     json.RawMessage
	ErrorCode         string
	ErrorMessage      string
	CancelRequestedAt *time.Time
	Version           int64
	CreatedAt         time.Time
	StartedAt         *time.Time
	CompletedAt       *time.Time
}

func (job Job) validateNew() error {
	if job.ID == "" || job.TenantID == "" || job.Kind == "" {
		return errors.New("job id, tenant id, and kind are required")
	}
	if job.PayloadVersion <= 0 {
		return errors.New("job payload version must be positive")
	}
	if job.State != "" && job.State != JobQueued {
		return fmt.Errorf("new job state must be %q", JobQueued)
	}
	if len(job.RequestPayload) > 0 && !json.Valid(job.RequestPayload) {
		return errors.New("job request payload must be valid JSON")
	}
	return nil
}

type Task struct {
	ID             string
	TenantID       string
	JobID          string
	Kind           string
	DedupeKey      string
	State          TaskState
	RecoveryPolicy RecoveryPolicy
	RunAfterCancel bool
	Priority       int16
	Payload        json.RawMessage
	AvailableAt    time.Time
	Attempts       int
	MaxAttempts    int
	LeaseOwner     string
	LeaseToken     string
	LeaseExpiresAt *time.Time
	DispatchedAt   *time.Time
	LastError      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	CompletedAt    *time.Time
}

func (task Task) validateNew(job Job) error {
	if task.ID == "" || task.TenantID == "" || task.JobID == "" || task.Kind == "" || task.DedupeKey == "" {
		return errors.New("task id, tenant id, job id, kind, and dedupe key are required")
	}
	if task.TenantID != job.TenantID || task.JobID != job.ID {
		return errors.New("task tenant and job must match the parent job")
	}
	if task.State != "" && task.State != TaskReady {
		return fmt.Errorf("new task state must be %q", TaskReady)
	}
	if task.RecoveryPolicy != "" && !task.RecoveryPolicy.Valid() {
		return errors.New("task recovery policy is invalid")
	}
	if task.MaxAttempts < 0 {
		return errors.New("task max attempts cannot be negative")
	}
	if len(task.Payload) > 0 && !json.Valid(task.Payload) {
		return errors.New("task payload must be valid JSON")
	}
	return nil
}

type Lease struct {
	Task
}

type LeaseOptions struct {
	WorkerID      string
	Kinds         []string
	Limit         int
	LeaseDuration time.Duration
}

func (options LeaseOptions) validate() error {
	if options.WorkerID == "" {
		return errors.New("worker id is required")
	}
	if len(options.Kinds) == 0 {
		return errors.New("at least one task kind is required")
	}
	if options.Limit <= 0 || options.Limit > 100 {
		return errors.New("lease limit must be between 1 and 100")
	}
	if options.LeaseDuration < time.Second {
		return errors.New("lease duration must be at least one second")
	}
	return nil
}

type CompleteCommand struct {
	Lease         Lease
	JobTarget     JobState
	ResultPayload json.RawMessage
	ErrorCode     string
	ErrorMessage  string
}

func (command CompleteCommand) validate() error {
	if command.Lease.ID == "" || command.Lease.LeaseToken == "" {
		return errors.New("task id and lease token are required")
	}
	if command.JobTarget != "" && !command.JobTarget.Valid() {
		return errors.New("job target state is invalid")
	}
	if len(command.ResultPayload) > 0 && !json.Valid(command.ResultPayload) {
		return errors.New("job result payload must be valid JSON")
	}
	return nil
}

// Outcome is how the work on a job ended.
type Outcome struct {
	State        JobState // a terminal one
	ErrorCode    string
	ErrorMessage string
}

type ReapResult struct {
	Requeued      int
	Dead          int
	Indeterminate int
}

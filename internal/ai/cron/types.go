package cron

import (
	"context"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"time"
)

var (
	ErrNotFound         = msg.New("The scheduled task does not exist; it may have been deleted. Refresh and try again")
	ErrConflict         = msg.New("The scheduled task was modified by another operation; refresh and try again")
	ErrJobLimit         = msg.New("The current session has reached its scheduled task limit; delete tasks you no longer need before creating more")
	ErrJobRunning       = msg.New("The task is running; wait for it to finish before continuing")
	ErrAlreadyRunning   = msg.New("The scheduled task scheduler is already running")
	ErrInvalidSchedule  = msg.New("The schedule expression is invalid; check the format (minute hour day month weekday, such as 0 9 * * *)")
	ErrStorage          = msg.New("Failed to store the scheduled task; try again")
	ErrExecutionTimeout = msg.New("The scheduled task timed out")
	ErrLeaseLost        = msg.New("The scheduled task lease was lost; this run was interrupted")
	ErrInvalidOwner     = msg.New("The scheduled task owner information is invalid")
	ErrForeignScope     = msg.New("The scheduled task session does not belong to the task owner")
	ErrNoConversation   = msg.New("The conversation of this scheduled task is not on this device. Choose the host it works on")
	// ErrAdoptionDropped is recorded on a job that StopAdopted disabled.
	ErrAdoptionDropped = msg.New("This task was turned off: sync stopped before the account confirmed that the task moved to this device, so the other device may still run it. Turn the task on to run it here.")
	ErrForeignDevice   = msg.New("This scheduled task is bound to another device and can be changed only on that device; you can delete it in sync settings")
	// ErrRunSkipped marks a run that did not start because its conversation
	// still had a task running or waiting for confirmation. It is recorded
	// and reported but does not count as a failure.
	ErrRunSkipped = msg.New("The conversation still has a task running or awaiting confirmation; this scheduled run was skipped")
	// ErrOwnerStopped ends a run because StopOwner closed its account. Like a skip it is not a failure.
	ErrOwnerStopped = msg.New("Stopped because this server no longer runs tasks for the account")
)

// ErrOpenJobUnattributed marks Open-mode jobs disabled after switching to
// account mode because their conversation no longer exists.
var ErrOpenJobUnattributed = msg.New("A scheduled task created in open mode could not find its session and was disabled after switching to account mode; create it again")

type StorageError struct {
	Op    string
	JobID string
	Err   error
}

func (e *StorageError) Error() string {
	if e.JobID == "" {
		return fmt.Sprintf("%s: %s: %v", ErrStorage, e.Op, e.Err)
	}
	return fmt.Sprintf("%s: %s job %s: %v", ErrStorage, e.Op, e.JobID, e.Err)
}

func (e *StorageError) Unwrap() error { return e.Err }

func (e *StorageError) Is(target error) bool { return target == ErrStorage }

func storageError(op, jobID string, err error) error {
	if err == nil {
		return nil
	}
	return &StorageError{Op: op, JobID: jobID, Err: err}
}

type Store interface {
	List(ctx context.Context) ([]Job, error)
	// ListDueIdle returns at most limit enabled, non-running jobs whose next
	// occurrence is due at now, ordered by (next_run_at, id) so batches are
	// stable. A limit <= 0 yields no rows.
	ListDueIdle(ctx context.Context, now time.Time, limit int, excludedIDs ...string) ([]Job, error)
	// ListRecoveryCandidates returns at most limit running jobs whose lease and
	// run deadline have both expired at now, ordered by (run_deadline, id) so
	// batches are stable. Excluded IDs let scans pass locally active cleanups.
	// A limit <= 0 yields no rows.
	ListRecoveryCandidates(ctx context.Context, now time.Time, limit int, excludedIDs ...string) ([]Job, error)
	Create(ctx context.Context, job Job, maxPerSession int) (Job, error)
	CompareAndSwap(ctx context.Context, job Job, expectedRevision uint64) (Job, error)
	Delete(ctx context.Context, sessionID, jobID string, expectedRevision uint64) error
}

type Registration struct {
	ID             string        `json:"id,omitempty"`
	SessionID      string        `json:"sessionId"`
	Name           string        `json:"name,omitempty"`
	Prompt         string        `json:"prompt"`
	Schedule       string        `json:"schedule"`
	Timezone       string        `json:"timezone,omitempty"`
	Disabled       bool          `json:"disabled,omitempty"`
	Timeout        time.Duration `json:"timeout,omitempty"`
	ModelProfileID string        `json:"modelProfileId,omitempty"`
}

type Lease struct {
	Owner     string    `json:"owner,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
}

type RunState struct {
	ID           string    `json:"id"`
	ScheduledFor time.Time `json:"scheduledFor"`
	StartedAt    time.Time `json:"startedAt"`
	Deadline     time.Time `json:"deadline"`
	Coalesced    bool      `json:"coalesced,omitempty"`
}

type Job struct {
	ID                  string        `json:"id"`
	SessionID           string        `json:"sessionId"`
	Name                string        `json:"name,omitempty"`
	Prompt              string        `json:"prompt"`
	Schedule            string        `json:"schedule"`
	Timezone            string        `json:"timezone"`
	Enabled             bool          `json:"enabled"`
	Timeout             time.Duration `json:"timeout"`
	ModelProfileID      string        `json:"modelProfileId,omitempty"`
	CreatedAt           time.Time     `json:"createdAt"`
	UpdatedAt           time.Time     `json:"updatedAt"`
	Revision            uint64        `json:"revision"`
	NextRunAt           time.Time     `json:"nextRunAt"`
	RetryAt             time.Time     `json:"retryAt,omitzero"`
	CircuitOpenUntil    time.Time     `json:"circuitOpenUntil,omitzero"`
	ConsecutiveFailures int           `json:"consecutiveFailures,omitempty"`
	LastRunAt           time.Time     `json:"lastRunAt,omitzero"`
	LastScheduledFor    time.Time     `json:"lastScheduledFor,omitzero"`
	LastCoalesced       bool          `json:"lastCoalesced,omitempty"`
	LastError           string        `json:"lastError,omitempty"`
	Lease               Lease         `json:"lease"`
	Run                 RunState      `json:"run"`
	OwnerID             string        `json:"ownerId"`
	OwnerKind           OwnerKind     `json:"ownerKind"`
	// DeviceID and DeviceName name the device that runs the job; empty for a job created before binding existed.
	DeviceID   string `json:"deviceId,omitempty"`
	DeviceName string `json:"deviceName,omitempty"`
	// ForeignDevice marks a job synced from another device: it is shown here but runs only on its device.
	ForeignDevice bool `json:"foreignDevice,omitempty"`
	// WaitingForSync marks a job that does not run until the account has confirmed that it still belongs to this device.
	WaitingForSync bool `json:"waitingForSync,omitempty"`
	// ClosedReason says why the server does not run the jobs of this account at all; empty when it does.
	ClosedReason string `json:"closedReason,omitempty"`
	// ConfigUpdatedAt moves when the configuration changes; run bookkeeping leaves it alone.
	ConfigUpdatedAt time.Time `json:"configUpdatedAt,omitzero"`
}

func (j Job) Running() bool { return j.Run.ID != "" }

type Trigger struct {
	RunID          string    `json:"runId"`
	JobID          string    `json:"jobId"`
	SessionID      string    `json:"sessionId"`
	Name           string    `json:"name,omitempty"`
	Prompt         string    `json:"prompt"`
	ScheduledFor   time.Time `json:"scheduledFor"`
	Coalesced      bool      `json:"coalesced"`
	ModelProfileID string    `json:"modelProfileId,omitempty"`
	OwnerID        string    `json:"ownerId"`
	OwnerKind      OwnerKind `json:"ownerKind"`
	// Source names what started the run; empty is a scheduled job ("cron").
	Source string `json:"source,omitempty"`
}

// Execute must return after ctx cancellation; the scheduler renews the durable lease while cancellation cleanup is in progress.
type Executor interface {
	Execute(ctx context.Context, trigger Trigger) error
}

const (
	DefaultMaxJobsPerSession       = 32
	DefaultMaxConcurrentExecutions = 4
	DefaultExecutionTimeout        = time.Minute
	DefaultLeaseDuration           = 20 * time.Second
	DefaultPollInterval            = time.Second
	DefaultFailureBackoff          = time.Second
	DefaultMaxFailureBackoff       = time.Minute
	DefaultCircuitThreshold        = 5
	DefaultCircuitCooldown         = 5 * time.Minute
	DefaultDueScanBatchSize        = 64
	DefaultRecoveryBatchSize       = 64
)

type Options struct {
	MaxJobsPerSession       int
	MaxConcurrentExecutions int
	ExecutionTimeout        time.Duration
	LeaseDuration           time.Duration
	PollInterval            time.Duration
	FailureBackoff          time.Duration
	MaxFailureBackoff       time.Duration
	CircuitThreshold        int
	CircuitCooldown         time.Duration
	DueScanBatchSize        int
	RecoveryBatchSize       int
	OwnerID                 string
	Now                     func() time.Time
	OnError                 func(error)
	// MayRun reports whether this device may run the job's occurrence due at dueAt; nil allows every job. A refused
	// job stays due and is asked about again at the next poll. It must return at once.
	MayRun func(ctx context.Context, job Job, dueAt time.Time) bool
	// OwnerClosed reports whether the job's account is closed on this server. Its jobs neither run nor change, not
	// even an abandoned run is settled, until the account is open again; nil means no account is ever closed.
	OwnerClosed func(ctx context.Context, ownerID string) bool
}

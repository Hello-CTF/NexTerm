package cron

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	cronIdleBackoffThreshold = 5
	cronMaxIdleInterval      = 30 * time.Second
)

type Scheduler struct {
	store          Store
	executor       Executor
	options        Options
	ownerID        string
	errCh          chan error
	wake           chan struct{}
	executionSlots chan struct{}

	mu      sync.Mutex
	running bool
	local   map[string]string
	active  map[string]runningJob
	wg      sync.WaitGroup
}

func NewScheduler(store Store, executor Executor, options Options) (*Scheduler, error) {
	if store == nil {
		return nil, errors.New("cron store is nil")
	}
	if executor == nil {
		return nil, errors.New("cron executor is nil")
	}
	if options.MaxJobsPerSession <= 0 {
		options.MaxJobsPerSession = DefaultMaxJobsPerSession
	}
	if options.MaxConcurrentExecutions <= 0 {
		options.MaxConcurrentExecutions = DefaultMaxConcurrentExecutions
	}
	if options.ExecutionTimeout <= 0 {
		options.ExecutionTimeout = DefaultExecutionTimeout
	}
	if options.LeaseDuration <= 0 {
		options.LeaseDuration = DefaultLeaseDuration
	}
	if options.PollInterval <= 0 {
		options.PollInterval = DefaultPollInterval
	}
	if options.FailureBackoff <= 0 {
		options.FailureBackoff = DefaultFailureBackoff
	}
	if options.MaxFailureBackoff <= 0 {
		options.MaxFailureBackoff = DefaultMaxFailureBackoff
	}
	if options.MaxFailureBackoff < options.FailureBackoff {
		options.MaxFailureBackoff = options.FailureBackoff
	}
	if options.CircuitThreshold <= 0 {
		options.CircuitThreshold = DefaultCircuitThreshold
	}
	if options.CircuitCooldown <= 0 {
		options.CircuitCooldown = DefaultCircuitCooldown
	}
	if options.DueScanBatchSize <= 0 {
		options.DueScanBatchSize = DefaultDueScanBatchSize
	}
	if options.RecoveryBatchSize <= 0 {
		options.RecoveryBatchSize = DefaultRecoveryBatchSize
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	options.OwnerID = strings.TrimSpace(options.OwnerID)
	if options.OwnerID == "" {
		options.OwnerID = "scheduler-" + ids.New()
	}
	return &Scheduler{
		store: store, executor: executor, options: options, ownerID: options.OwnerID,
		errCh: make(chan error, 1), wake: make(chan struct{}, 1), local: make(map[string]string), active: make(map[string]runningJob),
		executionSlots: make(chan struct{}, options.MaxConcurrentExecutions),
	}, nil
}

// Wake resets idle poll backoff so the scheduler returns to its base PollInterval.
func (s *Scheduler) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) Register(ctx context.Context, registration Registration) (Job, error) {
	registration.SessionID = strings.TrimSpace(registration.SessionID)
	if registration.SessionID == "" {
		return Job{}, msg.New("A scheduled task must be linked to a session")
	}
	if strings.TrimSpace(registration.Prompt) == "" {
		return Job{}, msg.New("The scheduled task prompt cannot be empty")
	}
	if registration.Timeout < 0 {
		return Job{}, msg.New("The timeout cannot be negative")
	}
	if registration.Timeout == 0 {
		registration.Timeout = s.options.ExecutionTimeout
	}
	registration.ID = strings.TrimSpace(registration.ID)
	if registration.ID == "" {
		registration.ID = ids.New()
	}
	if registration.ID == "" {
		return Job{}, errors.New("cron generated an empty job ID")
	}
	registration.Timezone = strings.TrimSpace(registration.Timezone)
	if registration.Timezone == "" {
		registration.Timezone = "UTC"
	}
	schedule, err := loadSchedule(registration.Schedule, registration.Timezone)
	if err != nil {
		return Job{}, err
	}
	now := s.now()
	next, ok := schedule.Next(now)
	if !ok {
		return Job{}, fmt.Errorf("%w: no occurrence within ten years", ErrInvalidSchedule)
	}
	job := Job{
		ID: registration.ID, SessionID: registration.SessionID,
		Name: strings.TrimSpace(registration.Name), Prompt: strings.TrimSpace(registration.Prompt),
		Schedule: strings.TrimSpace(registration.Schedule), Timezone: registration.Timezone,
		Enabled: !registration.Disabled, Timeout: registration.Timeout,
		ModelProfileID: strings.TrimSpace(registration.ModelProfileID),
		CreatedAt:      now, UpdatedAt: now, NextRunAt: next, ConfigUpdatedAt: now,
	}
	stored, err := s.store.Create(ctx, job, s.options.MaxJobsPerSession)
	if err != nil {
		return Job{}, storageError("create", job.ID, err)
	}
	if stored.Enabled {
		s.Wake()
	}
	return stored, nil
}

func (s *Scheduler) List(ctx context.Context, sessionID string) ([]Job, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, msg.New("A scheduled task must be linked to a session")
	}
	jobs, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]Job, 0)
	for _, job := range jobs {
		if job.SessionID == sessionID {
			result = append(result, job)
		}
	}
	return result, nil
}

func (s *Scheduler) Get(ctx context.Context, sessionID, jobID string) (Job, error) {
	job, err := s.lookup(ctx, strings.TrimSpace(sessionID), strings.TrimSpace(jobID))
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s *Scheduler) SetEnabled(ctx context.Context, sessionID, jobID string, enabled bool) (Job, error) {
	job, err := s.lookup(ctx, strings.TrimSpace(sessionID), strings.TrimSpace(jobID))
	if err != nil {
		return Job{}, err
	}
	if job.ForeignDevice {
		return Job{}, ErrForeignDevice
	}
	if job.Running() {
		return Job{}, ErrJobRunning
	}
	if job.Enabled == enabled {
		return job, nil
	}
	now := s.now()
	if enabled {
		schedule, err := loadSchedule(job.Schedule, job.Timezone)
		if err != nil {
			return Job{}, err
		}
		next, ok := schedule.Next(now)
		if !ok {
			return Job{}, fmt.Errorf("%w: no occurrence within ten years", ErrInvalidSchedule)
		}
		job.NextRunAt = next
		if job.LastError == ErrAdoptionDropped.Error() {
			job.LastError = ""
		}
	}
	job.Enabled = enabled
	job.UpdatedAt = now
	job.ConfigUpdatedAt = laterConfigRevision(job.ConfigUpdatedAt, now)
	stored, err := s.store.CompareAndSwap(ctx, job, job.Revision)
	if err != nil {
		return Job{}, storageError("set enabled", job.ID, err)
	}
	if stored.Enabled {
		s.Wake()
	}
	return stored, nil
}

func (s *Scheduler) Unregister(ctx context.Context, sessionID, jobID string) error {
	job, err := s.lookup(ctx, strings.TrimSpace(sessionID), strings.TrimSpace(jobID))
	if err != nil {
		return err
	}
	if job.Running() {
		return ErrJobRunning
	}
	return storageError("delete", job.ID, s.store.Delete(ctx, job.SessionID, job.ID, job.Revision))
}

func (s *Scheduler) lookup(ctx context.Context, sessionID, jobID string) (Job, error) {
	if sessionID == "" || jobID == "" {
		return Job{}, ErrNotFound
	}
	jobs, err := s.load(ctx)
	if err != nil {
		return Job{}, err
	}
	for _, job := range jobs {
		if job.ID == jobID && job.SessionID == sessionID {
			return job, nil
		}
	}
	return Job{}, ErrNotFound
}

func (s *Scheduler) load(ctx context.Context) ([]Job, error) {
	jobs, err := s.store.List(ctx)
	if err != nil {
		return nil, storageError("list", "", err)
	}
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].CreatedAt.Equal(jobs[j].CreatedAt) {
			return jobs[i].ID < jobs[j].ID
		}
		return jobs[i].CreatedAt.Before(jobs[j].CreatedAt)
	})
	return jobs, nil
}

func (s *Scheduler) Run(ctx context.Context) error {
	ctx = WithInternalAccess(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return ErrAlreadyRunning
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	runContext, cancel := context.WithCancel(ctx)
	defer cancel()
	base := s.options.PollInterval
	interval := base
	idleTicks := 0
	backoffEnabled := base >= time.Second
	timer := time.NewTimer(interval)
	defer timer.Stop()
	var result error
	if started, err := s.runOnce(runContext, s.now()); err != nil {
		s.notify(err)
		result = err
		cancel()
	} else if started == 0 && backoffEnabled {
		idleTicks++
	}
loop:
	for result == nil {
		select {
		case <-ctx.Done():
			result = ctx.Err()
			cancel()
		case err := <-s.errCh:
			result = err
			cancel()
		case <-s.wake:
			idleTicks = 0
			if interval > base {
				interval = base
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(interval)
			}
		case <-timer.C:
			started, err := s.runOnce(runContext, s.now())
			if err != nil {
				s.notify(err)
				result = err
				cancel()
				break loop
			}
			if started > 0 {
				idleTicks = 0
				interval = base
			} else if backoffEnabled {
				idleTicks++
				if idleTicks >= cronIdleBackoffThreshold {
					interval = min(interval*2, cronMaxIdleInterval)
				}
			}
			timer.Reset(interval)
		}
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	for {
		select {
		case err := <-s.errCh:
			result = errors.Join(result, err)
		case <-done:
			for {
				select {
				case err := <-s.errCh:
					result = errors.Join(result, err)
				default:
					return result
				}
			}
		}
	}
}

func (s *Scheduler) runOnce(ctx context.Context, now time.Time) (int, error) {
	ctx = WithInternalAccess(ctx)
	if err := s.recoverAbandonedRuns(ctx, now); err != nil {
		return 0, err
	}
	return s.startDueJobs(ctx, now)
}

// recoverAbandonedRuns reconciles expired runs in stable batches, passing
// locally active cleanups without treating them as abandoned.
func (s *Scheduler) recoverAbandonedRuns(ctx context.Context, now time.Time) error {
	var excludedIDs []string
	for {
		candidates, err := s.store.ListRecoveryCandidates(ctx, now, s.options.RecoveryBatchSize, excludedIDs...)
		if err != nil {
			return storageError("list recovery", "", err)
		}
		if len(candidates) == 0 {
			return nil
		}
		for _, job := range candidates {
			recovered, err := s.recoverIfAbandoned(ctx, job, now)
			if err != nil {
				return err
			}
			if !recovered {
				excludedIDs = append(excludedIDs, job.ID)
			}
		}
	}
}

// startDueJobs claims due jobs in batches bounded by the free execution
// slots, so a full slot pool stops the scan instead of prefetching every due
// row. Claimed and disabled rows leave the due set, which bounds the loop.
func (s *Scheduler) startDueJobs(ctx context.Context, now time.Time) (int, error) {
	started := 0
	var refused []string
	for {
		free := cap(s.executionSlots) - len(s.executionSlots)
		if free == 0 {
			return started, nil
		}
		if free > s.options.DueScanBatchSize {
			free = s.options.DueScanBatchSize
		}
		jobs, err := s.store.ListDueIdle(ctx, now, free, refused...)
		if err != nil {
			return started, storageError("list due", "", err)
		}
		if len(jobs) == 0 {
			return started, nil
		}
		progressed := false
		for _, job := range jobs {
			if !job.Enabled || !due(job, now) {
				continue
			}
			if err := ownerExecutionError(job.OwnerID, job.OwnerKind); err != nil {
				if err := s.disableUnexecutable(ctx, job, now, err); err != nil {
					return started, err
				}
				progressed = true
				continue
			}
			if s.ownerClosed(ctx, job.OwnerID) || s.options.MayRun != nil && !s.options.MayRun(ctx, job, DueAt(job)) {
				refused = append(refused, job.ID)
				progressed = true
				continue
			}
			claimed, disabled, err := s.claim(ctx, job, now)
			if err != nil {
				return started, err
			}
			if claimed {
				started++
			}
			if claimed || disabled {
				progressed = true
			}
		}
		if !progressed {
			return started, nil
		}
	}
}

func due(job Job, now time.Time) bool { return !now.Before(DueAt(job)) }

// DueAt is when the job runs next; zero is at once.
func DueAt(job Job) time.Time {
	dueAt := job.NextRunAt
	if job.RetryAt.After(dueAt) {
		dueAt = job.RetryAt
	}
	if job.CircuitOpenUntil.After(dueAt) {
		dueAt = job.CircuitOpenUntil
	}
	return dueAt
}

func (s *Scheduler) disableUnexecutable(ctx context.Context, job Job, now time.Time, cause error) error {
	job.Enabled = false
	job.LastError = boundedError(cause)
	job.RetryAt = time.Time{}
	job.CircuitOpenUntil = time.Time{}
	job.UpdatedAt = now
	// Disabling is a configuration change the owner's other devices should see.
	job.ConfigUpdatedAt = laterConfigRevision(job.ConfigUpdatedAt, now)
	if _, err := s.store.CompareAndSwap(ctx, job, job.Revision); err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
			return nil
		}
		return storageError("disable unexecutable", job.ID, err)
	}
	// Surface the single-job failure; the job's LastError alone is invisible until the list is opened.
	s.notify(fmt.Errorf("cron job %s disabled: %w", job.ID, cause))
	return nil
}

// claim reports whether the job started and whether it was disabled instead.
// A job whose schedule cannot be evaluated is disabled with a visible
// LastError so one bad row never stops the scheduler; only storage failures
// are returned.
func (s *Scheduler) claim(ctx context.Context, job Job, now time.Time) (claimed, disabled bool, err error) {
	if s.locallyRunning(job.ID, "") || leaseHeldByAnother(job.Lease, s.ownerID, now) {
		return false, false, nil
	}
	schedule, err := loadSchedule(job.Schedule, job.Timezone)
	if err != nil {
		cause := fmt.Errorf("load schedule for cron job %s: %w", job.ID, err)
		return false, true, s.disableUnexecutable(ctx, job, now, cause)
	}
	scheduledFor := job.NextRunAt
	if scheduledFor.IsZero() {
		scheduledFor = now
	}
	next, ok := schedule.Next(now)
	if !ok && schedule.oneShot {
		next = time.Time{}
	} else if !ok {
		cause := fmt.Errorf("%w: no occurrence within ten years for job %s", ErrInvalidSchedule, job.ID)
		return false, true, s.disableUnexecutable(ctx, job, now, cause)
	}
	following, ok := schedule.Next(scheduledFor)
	coalesced := ok && !following.After(now)
	runID := ids.New()
	if runID == "" {
		return false, false, errors.New("cron generated an empty run ID")
	}
	if !s.tryAcquireExecutionSlot() {
		return false, false, nil
	}
	job.Lease = Lease{Owner: s.ownerID, ExpiresAt: now.Add(s.options.LeaseDuration)}
	job.Run = RunState{
		ID: runID, ScheduledFor: scheduledFor, StartedAt: now,
		Deadline: now.Add(job.Timeout), Coalesced: coalesced,
	}
	job.NextRunAt = next
	job.UpdatedAt = now
	stored, err := s.store.CompareAndSwap(ctx, job, job.Revision)
	if err != nil {
		s.releaseExecutionSlot()
		wrapped := storageError("claim", job.ID, err)
		if errors.Is(wrapped, ErrConflict) || errors.Is(wrapped, ErrNotFound) {
			return false, false, nil
		}
		return false, false, wrapped
	}
	s.mu.Lock()
	s.local[stored.ID] = stored.Run.ID
	s.wg.Add(1)
	runCtx, stop := context.WithCancelCause(ctx)
	s.active[stored.ID] = runningJob{ownerID: stored.OwnerID, stop: stop}
	s.mu.Unlock()
	// Registered first and asked again after: a StopOwner in between found nothing to stop.
	if s.ownerClosed(ctx, stored.OwnerID) {
		stop(ErrOwnerStopped)
	}
	go s.execute(ctx, runCtx, stored)
	return true, false, nil
}

func (s *Scheduler) tryAcquireExecutionSlot() bool {
	select {
	case s.executionSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Scheduler) releaseExecutionSlot() { <-s.executionSlots }

func (s *Scheduler) recoverIfAbandoned(ctx context.Context, job Job, now time.Time) (bool, error) {
	if s.ownerClosed(ctx, job.OwnerID) || s.locallyRunning(job.ID, job.Run.ID) || leaseHeldByAnyone(job.Lease, now) || now.Before(job.Run.Deadline) {
		return false, nil
	}
	job.Lease = Lease{Owner: s.ownerID, ExpiresAt: now.Add(s.options.LeaseDuration)}
	_, err := s.finish(ctx, job, errors.New("execution interrupted before completion"), now)
	if err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func leaseHeldByAnother(lease Lease, owner string, now time.Time) bool {
	return lease.Owner != "" && lease.Owner != owner && now.Before(lease.ExpiresAt)
}

func leaseHeldByAnyone(lease Lease, now time.Time) bool {
	return lease.Owner != "" && now.Before(lease.ExpiresAt)
}

func (s *Scheduler) locallyRunning(jobID, runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.local[jobID]
	return ok && (runID == "" || current == runID)
}

func (s *Scheduler) ownerClosed(ctx context.Context, ownerID string) bool {
	return s.options.OwnerClosed != nil && ownerID != "" && s.options.OwnerClosed(ctx, ownerID)
}

// runningJob is a run of this process that StopOwner can end.
type runningJob struct {
	ownerID string
	stop    context.CancelCauseFunc
}

// StopOwner ends the account's running jobs and waits for them until ctx ends. The jobs stay enabled and keep their
// failure count. It returns how many are still running.
func (s *Scheduler) StopOwner(ctx context.Context, ownerID string) int {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		running := 0
		s.mu.Lock()
		for _, job := range s.active {
			if job.ownerID == ownerID {
				job.stop(ErrOwnerStopped)
				running++
			}
		}
		s.mu.Unlock()
		if running == 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			return running
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) now() time.Time { return s.options.Now() }

func (s *Scheduler) notify(err error) {
	if err != nil && s.options.OnError != nil {
		s.options.OnError(err)
	}
}

func (s *Scheduler) emit(err error) {
	if err == nil {
		return
	}
	s.notify(err)
	select {
	case s.errCh <- err:
	default:
	}
}

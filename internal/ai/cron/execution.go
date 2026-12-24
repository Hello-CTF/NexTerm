package cron

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// execute runs a claimed job. stopCtx is a child of ctx that StopOwner cancels.
func (s *Scheduler) execute(ctx, stopCtx context.Context, job Job) {
	defer s.wg.Done()
	defer s.releaseExecutionSlot()
	defer func() {
		s.mu.Lock()
		if s.local[job.ID] == job.Run.ID {
			delete(s.local, job.ID)
			s.active[job.ID].stop(nil)
			delete(s.active, job.ID)
		}
		s.mu.Unlock()
	}()

	runContext, cancel := context.WithTimeout(contextWithOwner(stopCtx, job.OwnerID, job.OwnerKind), job.Timeout)
	defer cancel()
	results := make(chan error, 1)
	trigger := Trigger{
		RunID: job.Run.ID, JobID: job.ID, SessionID: job.SessionID,
		Name: job.Name, Prompt: job.Prompt, ScheduledFor: job.Run.ScheduledFor,
		Coalesced: job.Run.Coalesced, ModelProfileID: job.ModelProfileID,
		OwnerID: job.OwnerID, OwnerKind: job.OwnerKind,
	}
	go func() {
		results <- s.callExecutor(runContext, trigger)
	}()

	renewInterval := s.options.LeaseDuration / 3
	if renewInterval <= 0 {
		renewInterval = s.options.LeaseDuration
	}
	ticker := time.NewTicker(renewInterval)
	defer ticker.Stop()
	renewContext := ctx
	done := runContext.Done()
	var terminalErr error
	for {
		select {
		case err := <-results:
			if terminalErr == nil {
				terminalErr = executionError(runContext, stopCtx, job.Timeout, err)
			}
			s.finishExecution(ctx, job, terminalErr)
			return
		case <-done:
			terminalErr = executionError(runContext, stopCtx, job.Timeout, nil)
			renewContext = context.WithoutCancel(ctx)
			done = nil
		case <-ticker.C:
			renewed, err := s.renew(renewContext, job)
			if err != nil {
				cancel()
				if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
					<-results
					s.reportOwnershipOrStorage(job.ID, err)
					return
				}
				// Keep renewing while the canceled executor cleans up; a later successful renew prevents recovery overlap.
				s.notify(err)
				continue
			}
			job = renewed
		}
	}
}

func (s *Scheduler) callExecutor(ctx context.Context, trigger Trigger) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("cron executor panic: %v", recovered)
		}
	}()
	return s.executor.Execute(ctx, trigger)
}

// executionError explains the end of a run. stopCtx tells a stop apart, because the run's own context hides the values
// of its parents, the cause included.
func executionError(ctx, stopCtx context.Context, timeout time.Duration, err error) error {
	if err != nil || ctx.Err() != nil {
		if errors.Is(context.Cause(stopCtx), ErrOwnerStopped) {
			return ErrOwnerStopped
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w after %s", ErrExecutionTimeout, timeout)
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Scheduler) renew(ctx context.Context, job Job) (Job, error) {
	job.Lease = Lease{Owner: s.ownerID, ExpiresAt: s.now().Add(s.options.LeaseDuration)}
	job.UpdatedAt = s.now()
	stored, err := s.store.CompareAndSwap(ctx, job, job.Revision)
	if err != nil {
		return Job{}, storageError("renew lease", job.ID, err)
	}
	return stored, nil
}

func (s *Scheduler) finishExecution(ctx context.Context, job Job, executionErr error) {
	finishContext := context.WithoutCancel(ctx)
	if _, err := s.finish(finishContext, job, executionErr, s.now()); err != nil {
		s.reportOwnershipOrStorage(job.ID, err)
		return
	}
	if errors.Is(executionErr, ErrRunSkipped) {
		// A skipped run leaves no conversation output; report it so the
		// skip is not only visible in the job list.
		s.notify(fmt.Errorf("cron job %s: %w", job.ID, executionErr))
	}
}

func (s *Scheduler) reportOwnershipOrStorage(jobID string, err error) {
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) {
		s.notify(fmt.Errorf("%w: job %s", ErrLeaseLost, jobID))
		return
	}
	s.emit(err)
}

func (s *Scheduler) finish(ctx context.Context, job Job, executionErr error, now time.Time) (Job, error) {
	run := job.Run
	job.Run = RunState{}
	job.Lease = Lease{}
	job.LastRunAt = now
	job.LastScheduledFor = run.ScheduledFor
	job.LastCoalesced = run.Coalesced
	job.UpdatedAt = now
	switch {
	case errors.Is(executionErr, ErrRunSkipped), errors.Is(executionErr, ErrOwnerStopped):
		// A skip is not a failure: the job keeps its failure count and the
		// next occurrence runs on schedule. A one-shot job has no next
		// occurrence, so it tries again after the failure backoff.
		job.LastError = boundedError(executionErr)
		job.RetryAt = time.Time{}
		if OneShot(job.Schedule) {
			job.RetryAt = now.Add(s.options.FailureBackoff)
		}
	case executionErr == nil:
		job.LastError = ""
		job.ConsecutiveFailures = 0
		job.RetryAt = time.Time{}
		job.CircuitOpenUntil = time.Time{}
		if OneShot(job.Schedule) {
			job.Enabled = false
			job.NextRunAt = time.Time{}
			// Being done is a configuration change: without a newer revision another device's copy could enable it again.
			job.ConfigUpdatedAt = laterConfigRevision(job.ConfigUpdatedAt, now)
		}
	default:
		job.LastError = boundedError(executionErr)
		job.ConsecutiveFailures++
		delay := s.failureDelay(job.ConsecutiveFailures)
		job.RetryAt = now.Add(delay)
		job.CircuitOpenUntil = time.Time{}
		if job.ConsecutiveFailures >= s.options.CircuitThreshold {
			job.CircuitOpenUntil = now.Add(s.options.CircuitCooldown)
			if job.CircuitOpenUntil.After(job.RetryAt) {
				job.RetryAt = job.CircuitOpenUntil
			}
		}
	}
	stored, err := s.store.CompareAndSwap(ctx, job, job.Revision)
	if err != nil {
		return Job{}, storageError("finish", job.ID, err)
	}
	return stored, nil
}

func (s *Scheduler) failureDelay(failures int) time.Duration {
	delay := s.options.FailureBackoff
	maximum := s.options.MaxFailureBackoff
	for failure := 1; failure < failures && delay < maximum; failure++ {
		if delay > maximum/2 {
			delay = maximum
		} else {
			delay *= 2
		}
	}
	if delay > maximum {
		return maximum
	}
	return delay
}

func boundedError(err error) string {
	const maximumRunes = 2048
	text := err.Error()
	runes := []rune(text)
	if len(runes) > maximumRunes {
		return string(runes[:maximumRunes])
	}
	return text
}

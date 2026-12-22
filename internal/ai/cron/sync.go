package cron

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
)

// SyncTombstoneKind marks a deleted job in the sync tombstone table.
const SyncTombstoneKind = "cron"

// ErrSyncConflict reports that a job changed after the caller read it; the
// synced write was not applied.
var ErrSyncConflict = msg.New("The scheduled task was modified during sync")

// SyncedJob is the configuration of a job as it travels between devices.
// Run bookkeeping (next run, leases, failures) stays on each device.
type SyncedJob struct {
	ID              string
	SessionID       string
	Name            string
	Prompt          string
	Schedule        string
	Timezone        string
	Enabled         bool
	Timeout         time.Duration
	ModelProfileID  string
	DeviceID        string
	DeviceName      string
	CreatedAt       time.Time
	ConfigUpdatedAt time.Time
}

func validateSyncedJob(job SyncedJob) error {
	if strings.TrimSpace(job.ID) == "" || job.ID != strings.TrimSpace(job.ID) || len(job.ID) > 128 {
		return msg.New("The scheduled task ID is invalid")
	}
	if strings.TrimSpace(job.SessionID) == "" {
		return msg.New("A scheduled task must be linked to a session")
	}
	if strings.TrimSpace(job.Prompt) == "" {
		return msg.New("The scheduled task prompt cannot be empty")
	}
	if job.Timeout <= 0 {
		return msg.New("The scheduled task timeout must be positive")
	}
	if strings.TrimSpace(job.DeviceID) == "" {
		return msg.New("The scheduled task has no bound device")
	}
	if _, err := loadSchedule(job.Schedule, job.Timezone); err != nil {
		return err
	}
	return nil
}

// laterConfigRevision keeps a job's configuration revision strictly
// increasing at millisecond precision, so a newer change always wins a sync.
func laterConfigRevision(previous, now time.Time) time.Time {
	if floor := previous.Truncate(time.Millisecond).Add(time.Millisecond); now.Before(floor) {
		return floor
	}
	return now
}

// nextRun is the next occurrence of the schedule after now; ok is false when it has none, like a one-time task whose
// time has passed.
func nextRun(expression, timezone string, now time.Time) (next time.Time, ok bool, err error) {
	schedule, err := loadSchedule(expression, timezone)
	if err != nil {
		return time.Time{}, false, err
	}
	next, ok = schedule.Next(now)
	return next, ok, nil
}

// PutSynced writes a job received through sync when the caller's job still
// equals expected (nil: no job). It keeps the local run bookkeeping, refuses
// a job that is running here, and reschedules from now when the schedule or
// the enabled state changed.
//
// A job bound to this device that another device created, or whose executed
// content another device changed, is stored disabled until the local user
// enables it, and held reports that. The revision then moves past the received
// one so the disabled state syncs back instead of flapping against the peer.
// That also covers a job without a later occurrence, which is stored without
// a next run.
func (s *SQLStore) PutSynced(ctx context.Context, job SyncedJob, expected *Job, now time.Time) (held bool, err error) {
	if err := s.validateAccess(ctx); err != nil {
		return false, err
	}
	if err := validateSyncedJob(job); err != nil {
		return false, err
	}
	next, _, err := nextRun(job.Schedule, job.Timezone, now)
	if err != nil {
		return false, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		held = false
		cronJob := query.Use(tx).CronJob
		current, err := cronJob.WithContext(ctx).
			Where(cronJob.ID.Eq(job.ID)).
			Where(s.ownerConditions(ctx, cronJob.TableName())...).
			First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			current = nil
		} else if err != nil {
			return err
		}
		if (current == nil) != (expected == nil) || current != nil && current.Revision != expected.Revision {
			return ErrSyncConflict
		}
		synced := job
		if job.DeviceID == s.device.ID && job.Enabled &&
			(current == nil || current.DeviceID != s.device.ID || !current.Enabled || syncedContentChanged(*current, job)) {
			held = true
			synced.Enabled = false
			synced.ConfigUpdatedAt = laterConfigRevision(job.ConfigUpdatedAt, now)
		}
		job := synced
		if current == nil {
			ownerID, ownerKind := ownerFromContext(ctx)
			row := store.CronJob{
				ID: job.ID, SessionID: job.SessionID, Name: job.Name, Prompt: job.Prompt, Schedule: job.Schedule,
				Timezone: job.Timezone, Enabled: job.Enabled, TimeoutMS: job.Timeout.Milliseconds(),
				ModelProfileID: job.ModelProfileID, CreatedAt: timeMS(job.CreatedAt), UpdatedAt: timeMS(job.ConfigUpdatedAt),
				Revision: 1, NextRunAt: timeMS(next), OwnerID: ownerID, OwnerKind: string(ownerKind),
				DeviceID: job.DeviceID, DeviceName: job.DeviceName, ConfigUpdatedAt: timeMS(job.ConfigUpdatedAt),
			}
			if err := cronJob.WithContext(ctx).Create(&row); err != nil {
				if store.IsUniqueErr(err) {
					return ErrConflict
				}
				return err
			}
			return nil
		}
		if current.RunID != "" {
			return ErrJobRunning
		}
		assignments := map[string]any{
			"session_id": job.SessionID, "name": job.Name, "prompt": job.Prompt, "schedule": job.Schedule,
			"timezone": job.Timezone, "enabled": job.Enabled, "timeout_ms": job.Timeout.Milliseconds(),
			"model_profile_id": job.ModelProfileID, "created_at": timeMS(job.CreatedAt),
			"updated_at": max(current.UpdatedAt, timeMS(job.ConfigUpdatedAt)), "revision": current.Revision + 1,
			"device_id": job.DeviceID, "device_name": job.DeviceName, "config_updated_at": timeMS(job.ConfigUpdatedAt),
		}
		if current.LastError == ErrAdoptionDropped.Error() {
			assignments["last_error"] = ""
		}
		if current.Schedule != job.Schedule || current.Timezone != job.Timezone || current.Enabled != job.Enabled {
			assignments["next_run_at"] = timeMS(next)
			assignments["retry_at"] = nil
			assignments["circuit_open_until"] = nil
		}
		info, err := cronJob.WithContext(ctx).
			Where(cronJob.ID.Eq(job.ID), cronJob.Revision.Eq(current.Revision), cronJob.RunID.Eq("")).
			Where(s.ownerConditions(ctx, cronJob.TableName())...).
			UpdateColumns(assignments)
		if err != nil {
			return err
		}
		if info.RowsAffected != 1 {
			return ErrSyncConflict
		}
		return nil
	})
	return held && err == nil, err
}

// syncedContentChanged reports whether job changes what the stored job runs.
func syncedContentChanged(current store.CronJob, job SyncedJob) bool {
	return current.SessionID != job.SessionID || current.Prompt != job.Prompt || current.Schedule != job.Schedule ||
		current.Timezone != job.Timezone || current.ModelProfileID != job.ModelProfileID || current.TimeoutMS != job.Timeout.Milliseconds()
}

// Adopt binds a job of another device to this device, for example after
// moving to a new installation; the job then runs here and, once synced,
// nowhere else. It is rescheduled from now.
//
// Conversations do not sync, and a conversation keeps the target it was created
// with. A job whose conversation is not here gets a new one with scope, the
// target the user chose; without one the job is refused (ErrNoConversation).
func (s *SQLStore) Adopt(ctx context.Context, id, scope string, now time.Time) (Job, error) {
	if err := s.validateAccess(ctx); err != nil {
		return Job{}, err
	}
	var adopted Job
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := s.idleJob(ctx, tx, id)
		if err != nil {
			return err
		}
		next, ok, err := nextRun(current.Schedule, current.Timezone, now)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: no occurrence within ten years", ErrInvalidSchedule)
		}
		sessionID, err := localConversation(ctx, tx, current, scope, now)
		if err != nil {
			return err
		}
		stamp := max(timeMS(now), current.ConfigUpdatedAt+1, current.UpdatedAt+1)
		if err := s.updateIdleJob(ctx, tx, current, map[string]any{
			"session_id": sessionID,
			"device_id":  s.device.ID, "device_name": s.device.Name, "config_updated_at": stamp, "updated_at": stamp,
			"revision": current.Revision + 1, "next_run_at": timeMS(next), "retry_at": nil, "circuit_open_until": nil,
		}); err != nil {
			return err
		}
		current.SessionID = sessionID
		current.DeviceID, current.DeviceName, current.ConfigUpdatedAt, current.UpdatedAt = s.device.ID, s.device.Name, stamp, stamp
		current.Revision++
		current.NextRunAt = timeMS(next)
		current.RetryAt, current.CircuitOpenUntil = nil, nil
		adopted = jobFromModel(current)
		return nil
	})
	return adopted, err
}

// StartAdopted schedules an adopted job from now, once the account has confirmed the adoption: an occurrence that was
// due before belongs to the previous device. A job without a later occurrence is disabled.
func (s *SQLStore) StartAdopted(ctx context.Context, id string, now time.Time) error {
	if err := s.validateAccess(ctx); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := s.idleJob(ctx, tx, id)
		if err != nil {
			return err
		}
		next, ok, err := nextRun(current.Schedule, current.Timezone, now)
		switch {
		case err != nil:
			return err
		case ok:
			return s.updateIdleJob(store.Bookkeeping(ctx), tx, current, map[string]any{"revision": current.Revision + 1, "next_run_at": timeMS(next)})
		case current.Enabled:
			return s.updateIdleJob(ctx, tx, current, disabledAt(current, now))
		}
		return nil
	})
}

// StopAdopted disables a job whose adoption no account will confirm any more and records why (ErrAdoptionDropped). The
// disabled copy counts as the oldest one: when this device syncs with the account again, the copy of the device that
// still runs the job replaces it. Turning the job on by hand makes it the newest again.
func (s *SQLStore) StopAdopted(ctx context.Context, id string, now time.Time) error {
	if err := s.validateAccess(ctx); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := s.idleJob(ctx, tx, id)
		if err != nil {
			return err
		}
		if !current.Enabled || current.DeviceID != s.device.ID {
			return nil
		}
		assignments := disabledAt(current, now)
		assignments["config_updated_at"] = droppedAdoptionRevision
		assignments["last_error"] = ErrAdoptionDropped.Error()
		return s.updateIdleJob(ctx, tx, current, assignments)
	})
}

const droppedAdoptionRevision = 1

func disabledAt(current *store.CronJob, now time.Time) map[string]any {
	stamp := max(timeMS(now), current.ConfigUpdatedAt+1, current.UpdatedAt+1)
	return map[string]any{"revision": current.Revision + 1, "enabled": false, "config_updated_at": stamp, "updated_at": stamp}
}

func (s *SQLStore) idleJob(ctx context.Context, tx *gorm.DB, id string) (*store.CronJob, error) {
	cronJob := query.Use(tx).CronJob
	current, err := cronJob.WithContext(ctx).
		Where(cronJob.ID.Eq(id)).
		Where(s.ownerConditions(ctx, cronJob.TableName())...).
		First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if current.RunID != "" {
		return nil, ErrJobRunning
	}
	return current, nil
}

func (s *SQLStore) updateIdleJob(ctx context.Context, tx *gorm.DB, current *store.CronJob, assignments map[string]any) error {
	cronJob := query.Use(tx).CronJob
	info, err := cronJob.WithContext(ctx).
		Where(cronJob.ID.Eq(current.ID), cronJob.Revision.Eq(current.Revision), cronJob.RunID.Eq("")).
		Where(s.ownerConditions(ctx, cronJob.TableName())...).
		UpdateColumns(assignments)
	if err != nil {
		return err
	}
	if info.RowsAffected != 1 {
		return ErrConflict
	}
	return nil
}

func conversationHere(ctx context.Context, tx *gorm.DB, job *store.CronJob) (ownerID string, found bool, err error) {
	if OwnerKind(job.OwnerKind) == OwnerKindAccount {
		ownerID = job.OwnerID
	}
	conversation := query.Use(tx).ConversationRow
	count, err := conversation.WithContext(ctx).Where(conversation.ID.Eq(job.SessionID), conversation.OwnerID.Eq(ownerID)).Count()
	return ownerID, count > 0, err
}

// HasConversation reports whether the job's conversation is on this device.
func (s *SQLStore) HasConversation(ctx context.Context, job Job) (bool, error) {
	_, found, err := conversationHere(ctx, s.db, &store.CronJob{SessionID: job.SessionID, OwnerID: job.OwnerID, OwnerKind: string(job.OwnerKind)})
	return found, err
}

// localConversation returns the job's conversation if its owner has it here, or creates one named after the job.
func localConversation(ctx context.Context, tx *gorm.DB, job *store.CronJob, scope string, now time.Time) (string, error) {
	ownerID, found, err := conversationHere(ctx, tx, job)
	if err != nil || found {
		return job.SessionID, err
	}
	if scope == "" {
		return "", ErrNoConversation
	}
	title := []rune(strings.TrimSpace(job.Name))
	if len(title) == 0 {
		title = []rune(strings.Join(strings.Fields(job.Prompt), " "))
	}
	if len(title) > 60 {
		title = title[:60]
	}
	row := store.ConversationRow{ID: ids.New(), Title: string(title), ScopeJSON: scope, CreatedAt: timeMS(now), UpdatedAt: timeMS(now), OwnerID: ownerID}
	return row.ID, query.Use(tx).ConversationRow.WithContext(ctx).Create(&row)
}

// DeleteSynced applies a synced deletion: the caller's job is removed unless
// its configuration changed after deletedAt. A job running here is kept
// until its run ends (ErrJobRunning). It reports whether the deletion took
// effect (an absent job counts as removed).
func (s *SQLStore) DeleteSynced(ctx context.Context, id string, deletedAt time.Time) (bool, error) {
	if err := s.validateAccess(ctx); err != nil {
		return false, err
	}
	applied := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cronJob := query.Use(tx).CronJob
		current, err := cronJob.WithContext(ctx).
			Where(cronJob.ID.Eq(id)).
			Where(s.ownerConditions(ctx, cronJob.TableName())...).
			First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			applied = true
			return nil
		}
		if err != nil {
			return err
		}
		if configUpdatedAt(current).After(deletedAt) {
			return nil
		}
		if current.RunID != "" {
			return ErrJobRunning
		}
		info, err := cronJob.WithContext(ctx).
			Where(cronJob.ID.Eq(id), cronJob.Revision.Eq(current.Revision), cronJob.RunID.Eq("")).
			Where(s.ownerConditions(ctx, cronJob.TableName())...).
			Delete()
		if err != nil {
			return err
		}
		if info.RowsAffected != 1 {
			return ErrSyncConflict
		}
		applied = true
		return nil
	})
	return applied, err
}

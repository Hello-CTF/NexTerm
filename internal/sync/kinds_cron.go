package sync

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	CommandCronForeignList   = "sync_cron_foreign_list"
	CommandCronForeignRemove = "sync_cron_foreign_remove"
	CommandCronForeignAdopt  = "sync_cron_foreign_adopt"
	CommandCronBoundJobs     = "sync_cron_bound_jobs"
)

// cronObject is a scheduled AI job's configuration. DeviceID binds it to
// the device that runs it: every other device keeps a copy that never runs.
// Run bookkeeping stays on each device. UpdatedAt is the configuration
// revision, which run bookkeeping does not move.
type cronObject struct {
	ID             string `json:"id"`
	SessionID      string `json:"sessionId"`
	Name           string `json:"name,omitempty"`
	Prompt         string `json:"prompt"`
	Schedule       string `json:"schedule"`
	Timezone       string `json:"timezone"`
	Enabled        bool   `json:"enabled"`
	TimeoutMS      int64  `json:"timeoutMs"`
	ModelProfileID string `json:"modelProfileId,omitempty"`
	DeviceID       string `json:"deviceId"`
	DeviceName     string `json:"deviceName,omitempty"`
	CreatedAt      int64  `json:"createdAt"`
	UpdatedAt      int64  `json:"updatedAt"`
}

func (p *cronObject) payloadID() string { return p.ID }

// cronJobs returns the cron store over the application database, bound to
// this database's device.
func (e *Engine) cronJobs(ctx context.Context) (*cron.SQLStore, error) {
	e.cronMu.Lock()
	defer e.cronMu.Unlock()
	if e.cron != nil {
		return e.cron, nil
	}
	jobs, err := cron.NewSQLStore(ctx, e.store.GORM(), cron.WithShared(e.aiShared), cron.WithInstall(e.deviceInstall))
	if err != nil {
		return nil, err
	}
	e.cron = jobs
	return jobs, nil
}

// cronPayload is the synced form of a job; a job created before binding
// existed belongs to the device that holds it.
func cronPayload(job cron.Job, localDevice string, localName string) cronObject {
	deviceID, deviceName := job.DeviceID, job.DeviceName
	if deviceID == "" {
		deviceID, deviceName = localDevice, localName
	}
	return cronObject{
		ID: job.ID, SessionID: job.SessionID, Name: job.Name, Prompt: job.Prompt, Schedule: job.Schedule,
		Timezone: job.Timezone, Enabled: job.Enabled, TimeoutMS: job.Timeout.Milliseconds(),
		ModelProfileID: job.ModelProfileID, DeviceID: deviceID, DeviceName: deviceName,
		CreatedAt: job.CreatedAt.UnixMilli(), UpdatedAt: job.ConfigUpdatedAt.UnixMilli(),
	}
}

// syncableCronJobs lists the caller's jobs that carry an owner; jobs written
// before owners existed never run and do not sync.
func (e *Engine) syncableCronJobs(ctx context.Context) (*cron.SQLStore, []cron.Job, error) {
	jobs, err := e.cronJobs(ctx)
	if err != nil {
		return nil, nil, err
	}
	list, err := jobs.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	result := list[:0]
	for _, job := range list {
		if job.OwnerKind != "" {
			result = append(result, job)
		}
	}
	return jobs, result, nil
}

func (e *Engine) collectCronObjects(ctx context.Context, c *localCollection) error {
	if !e.aiSharedAccess(ctx) {
		return nil
	}
	jobs, list, err := e.syncableCronJobs(ctx)
	if err != nil {
		return err
	}
	device := jobs.Device()
	for _, job := range list {
		payload, err := marshalObject(cronPayload(job, device.ID, device.Name))
		if err != nil {
			return err
		}
		c.objects[job.ID] = localObject{KindCron, payload}
	}
	return nil
}

func (e *Engine) applyCronObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload cronObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Scheduled task data is corrupted: %v"), err)
		return false, false
	}
	// Every failure marks the job, so this round does not confirm that it still belongs to this device.
	jobs, list, err := e.syncableCronJobs(ctx)
	if err != nil {
		report.markUnresolvedRef(payload.ID)
		report.warnf(msg.T("Scheduled task %s cannot be applied: %v"), payload.ID, err)
		return false, false
	}
	if deleted, ok := e.tombstoneWins(ctx, payload.ID, payload.UpdatedAt, report, msg.T("Scheduled tasks")); !ok || deleted {
		if !ok {
			report.markUnresolvedRef(payload.ID)
		}
		return false, false
	}
	device := jobs.Device()
	var expected *cron.Job
	for index := range list {
		if list[index].ID != payload.ID {
			continue
		}
		local := list[index]
		localPayload, err := marshalObject(cronPayload(local, device.ID, device.Name))
		if err != nil {
			report.markUnresolvedRef(payload.ID)
			report.warnf(msg.T("Failed to encode local data for scheduled task %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.ConfigUpdatedAt.UnixMilli(), plaintext, localPayload) {
			return false, false
		}
		expected = &local
	}
	held, err := jobs.PutSynced(ctx, cron.SyncedJob{
		ID: payload.ID, SessionID: payload.SessionID, Name: payload.Name, Prompt: payload.Prompt,
		Schedule: payload.Schedule, Timezone: payload.Timezone, Enabled: payload.Enabled,
		Timeout: time.Duration(payload.TimeoutMS) * time.Millisecond, ModelProfileID: payload.ModelProfileID,
		DeviceID: payload.DeviceID, DeviceName: payload.DeviceName,
		CreatedAt: time.UnixMilli(payload.CreatedAt), ConfigUpdatedAt: time.UnixMilli(payload.UpdatedAt),
	}, expected, time.Now())
	switch {
	case err == nil:
		if err := e.clearTombstone(ctx, payload.ID); err != nil {
			report.warnf(msg.T("Failed to clear the deletion marker for scheduled task %s: %v"), payload.ID, err)
		}
		if held {
			report.warnf(msg.T("Scheduled task %q came from another device and is bound to this machine; it is disabled by default. Confirm it in the scheduled tasks panel before enabling it"), payload.Name)
		}
		return true, false
	case errors.Is(err, cron.ErrJobRunning):
		report.markUnresolvedRef(payload.ID)
		report.warnf(msg.T("Scheduled task %s is running; the synced changes will be applied after it finishes"), payload.ID)
	case errors.Is(err, cron.ErrSyncConflict):
		report.markUnresolvedRef(payload.ID)
	default:
		report.markUnresolvedRef(payload.ID)
		report.warnf(msg.T("Failed to apply scheduled task %s: %v"), payload.ID, err)
	}
	return false, false
}

func (e *Engine) applyCronTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	jobs, err := e.cronJobs(ctx)
	if err != nil {
		report.markUnresolvedRef(objectID)
		report.warnf(msg.T("Failed to apply the deletion marker for scheduled task %s: %v"), objectID, err)
		return false, false
	}
	removed, err := jobs.DeleteSynced(ctx, objectID, time.UnixMilli(deletedAt))
	switch {
	case errors.Is(err, cron.ErrJobRunning), errors.Is(err, cron.ErrSyncConflict):
		report.markUnresolvedRef(objectID)
		return false, false
	case err != nil:
		report.markUnresolvedRef(objectID)
		report.warnf(msg.T("Failed to apply the deletion marker for scheduled task %s: %v"), objectID, err)
		return false, false
	case !removed:
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindCron, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for scheduled task %s: %v"), objectID, err)
		return false, false
	}
	return true, false
}

// ForeignCronJob is a synced job bound to another device: shown here, run there.
type ForeignCronJob struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prompt     string `json:"prompt"`
	Schedule   string `json:"schedule"`
	Timezone   string `json:"timezone"`
	Enabled    bool   `json:"enabled"`
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	// NeedsTarget is set when the job's conversation is not here: adopting the job then takes a target.
	NeedsTarget bool `json:"needsTarget"`
}

type ForeignCronRemoveRequest struct {
	ID string `json:"id"`
}

type ForeignCronAdoptRequest struct {
	ID string `json:"id"`
	// AssetID is the host the job works on here, or empty with Console set for a job that is bound to no host. Both
	// count only when the job's conversation is not on this device.
	AssetID string `json:"assetId,omitempty"`
	Console bool   `json:"console,omitempty"`
}

// ForeignCronJobs lists the caller's jobs that run on other devices.
func (s *Service) ForeignCronJobs(ctx context.Context) ([]ForeignCronJob, error) {
	jobs, list, err := s.engine.syncableCronJobs(ctx)
	if err != nil {
		return nil, err
	}
	result := []ForeignCronJob{}
	for _, job := range list {
		if !job.ForeignDevice {
			continue
		}
		here, err := jobs.HasConversation(ctx, job)
		if err != nil {
			return nil, err
		}
		result = append(result, ForeignCronJob{
			ID: job.ID, Name: job.Name, Prompt: job.Prompt, Schedule: job.Schedule, Timezone: job.Timezone,
			Enabled: job.Enabled, DeviceID: job.DeviceID, DeviceName: job.DeviceName, NeedsTarget: !here,
		})
	}
	return result, nil
}

// ForeignCronRemove deletes a job bound to another device, for example one
// whose device is gone; the deletion syncs to every device of the owner.
func (s *Service) ForeignCronRemove(ctx context.Context, request ForeignCronRemoveRequest) error {
	jobs, list, err := s.engine.syncableCronJobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range list {
		if job.ID != request.ID {
			continue
		}
		if !job.ForeignDevice {
			return ipc.NewError(ipc.CodeBadParam, msg.T("This scheduled task runs on this device. Delete it from the conversation that owns it."))
		}
		if err := jobs.Delete(ctx, job.SessionID, job.ID, job.Revision); err != nil {
			if errors.Is(err, cron.ErrConflict) || errors.Is(err, cron.ErrNotFound) {
				return ipc.WrapError(ipc.CodeBadParam, cron.ErrConflict.Error(), err)
			}
			return err
		}
		s.wake()
		return nil
	}
	return ipc.NewError(ipc.CodeNotFound, msg.T("The scheduled task does not exist"))
}

// ForeignCronAdopt binds a job of another device to this device, for example
// when this installation replaces that device or runs a copied database. The
// change syncs, so the other device stops running the job if it still syncs
// scheduled jobs (cron_handover.go).
func (s *Service) ForeignCronAdopt(ctx context.Context, request ForeignCronAdoptRequest) error {
	if err := lockContext(ctx, &s.engine.opMu); err != nil {
		return err
	}
	defer s.engine.opMu.Unlock()
	scope, err := s.adoptionScope(ctx, request)
	if err != nil {
		return err
	}
	jobs, list, err := s.engine.syncableCronJobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range list {
		if job.ID != request.ID {
			continue
		}
		if !job.ForeignDevice {
			return ipc.NewError(ipc.CodeBadParam, msg.T("This scheduled task is already running on this device"))
		}
		if err := s.adoptCronJob(ctx, jobs, job.ID, scope); err != nil {
			switch {
			case errors.Is(err, cron.ErrJobRunning):
				return ipc.WrapError(ipc.CodeBadParam, cron.ErrJobRunning.Error(), err)
			case errors.Is(err, cron.ErrNoConversation):
				return ipc.WrapError(ipc.CodeBadParam, cron.ErrNoConversation.Error(), err)
			case errors.Is(err, cron.ErrConflict), errors.Is(err, cron.ErrNotFound):
				return ipc.WrapError(ipc.CodeBadParam, cron.ErrConflict.Error(), err)
			}
			return err
		}
		s.wake()
		return nil
	}
	return ipc.NewError(ipc.CodeNotFound, msg.T("The scheduled task does not exist"))
}

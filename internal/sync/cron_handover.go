package sync

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// A synced scheduled job runs only on the device it is bound to. While both devices sync scheduled jobs, moving a job
// leaves one of them running it, because each side asks the account first:
//   - the bound device runs an occurrence only after a sync round that began once the occurrence was due, so it has
//     seen every adoption the server holds;
//   - the adopting device holds the job until a round has confirmed the adoption, and then schedules it from that
//     moment, so it never runs an occurrence that was due before.
//
// While the server cannot be reached a synced job therefore waits.
//
// A device that no longer syncs scheduled jobs (the switch was turned off, it signed out, or its version predates this
// check) keeps running the jobs bound to it and never learns of an adoption: if another device then adopts such a job
// from the account, both run it. The interface says so where job sync is turned off, on sign-out and on adoption.

// settingCronAdoptions holds the jobs adopted here that no sync round has confirmed yet, by job ID with the time.
const settingCronAdoptions = "sync.cron_adoptions"

const (
	// cronAskInterval limits how often a job asks for a sync round about the same occurrence, for example offline.
	cronAskInterval = 30 * time.Second
	// cronAskFloor keeps the occurrences of all jobs together from asking in a tight loop.
	cronAskFloor = time.Second
)

type cronAsk struct{ dueAt, at time.Time }

type cronConfirmation struct {
	// from is when the latest successful round began.
	from time.Time
	// unsettled holds the objects that round could not apply.
	unsettled map[string]bool
	// asked holds the last request of each waiting job, askedAt the last one of any job.
	asked   map[string]cronAsk
	askedAt time.Time
}

// ask reports whether the job may ask for a round now and records it.
func (c *cronConfirmation) ask(id string, dueAt, now time.Time) bool {
	if now.Sub(c.askedAt) < cronAskFloor {
		return false
	}
	for other, ask := range c.asked {
		if now.Sub(ask.at) >= cronAskInterval {
			delete(c.asked, other)
		}
	}
	if last, asked := c.asked[id]; asked && last.dueAt.Equal(dueAt) {
		return false
	}
	if c.asked == nil {
		c.asked = map[string]cronAsk{}
	}
	c.asked[id], c.askedAt = cronAsk{dueAt: dueAt, at: now}, now
	return true
}

func decodeCronAdoptions(value string) map[string]int64 {
	adoptions := map[string]int64{}
	if value != "" {
		_ = json.Unmarshal([]byte(value), &adoptions)
	}
	return adoptions
}

func (s *Service) cronAdoptions(ctx context.Context) (map[string]int64, error) {
	value, _, err := s.store.SettingGet(ctx, settingCronAdoptions)
	if err != nil {
		return nil, err
	}
	return decodeCronAdoptions(value), nil
}

func (s *Service) changeCronAdoptions(ctx context.Context, change func(map[string]int64)) error {
	return s.store.SettingUpdate(ctx, settingCronAdoptions, func(value string, _ int64, _ bool) (string, int64, bool, error) {
		adoptions := decodeCronAdoptions(value)
		change(adoptions)
		encoded, err := json.Marshal(adoptions)
		return string(encoded), time.Now().UnixMilli(), err == nil && string(encoded) != value, err
	})
}

// linked reports whether this device is signed in to an account. Signing out keeps the server address in the saved
// link, and a link that the locked vault cannot open counts as signed in.
// The scheduler asks this every second while a job waits, which must not count as use of the vault.
func (s *Service) linked(ctx context.Context) (bool, error) {
	value, found, err := s.store.SettingGet(ctx, settingLink)
	if err != nil || !found || strings.TrimSpace(value) == "" {
		return false, err
	}
	link, err := s.LinkGet(vault.WithBackground(ctx))
	return err != nil || link.IsConfigured(), nil
}

// cronFollowsAccount reports whether this device's jobs sync with an account. Before the first sign-in of this run the
// account is not known, so any account with the switch on counts.
func (s *Service) cronFollowsAccount(ctx context.Context) (bool, error) {
	if linked, err := s.linked(ctx); err != nil || !linked {
		return false, err
	}
	if userID, ok := s.kindOptInUserID(ctx); ok {
		return s.store.CronSyncOptIn(ctx, userID)
	}
	return s.store.AnyCronSyncOptIn(ctx)
}

// MayRunCronJob reports whether this device may run the job's occurrence that became due at dueAt; when not, it asks
// for a sync round and the scheduler asks again. A server runs the jobs bound to it without asking: the account data
// is encrypted for it, so it learns of an adoption only from a browser of that account.
func (s *Service) MayRunCronJob(ctx context.Context, job cron.Job, dueAt time.Time) bool {
	allowed, adopting, err := s.cronJobAllowed(ctx, job, dueAt)
	if err != nil {
		s.engine.logger.Warn("read cron sync state failed", "error", err)
		return false
	}
	if allowed {
		return true
	}
	if adopting {
		// Normally the switch or the sign-out released it already; this covers one that was interrupted.
		if follows, err := s.cronFollowsAccount(ctx); err == nil && !follows {
			s.dropCronAdoptions(ctx)
			return false
		}
	}
	s.roundMu.Lock()
	ask := s.cronConfirmed.ask(job.ID, dueAt, time.Now())
	s.roundMu.Unlock()
	if ask {
		s.wake()
	}
	return false
}

// CronJobWaiting reports whether the job is held here until a sync round confirms that it belongs to this device.
func (s *Service) CronJobWaiting(ctx context.Context, job cron.Job) bool {
	if !job.Enabled || job.ForeignDevice || job.Running() {
		return false
	}
	dueAt := cron.DueAt(job)
	allowed, adopting, err := s.cronJobAllowed(ctx, job, dueAt)
	return err == nil && !allowed && (adopting || !dueAt.After(time.Now()))
}

func (s *Service) cronJobAllowed(ctx context.Context, job cron.Job, dueAt time.Time) (allowed, adopting bool, err error) {
	if !s.desktop {
		return true, false, nil
	}
	adoptions, err := s.cronAdoptions(ctx)
	if err != nil {
		return false, false, err
	}
	if _, adopting := adoptions[job.ID]; adopting {
		return false, true, nil
	}
	follows, err := s.cronFollowsAccount(ctx)
	if err != nil || !follows {
		return err == nil, false, err
	}
	s.roundMu.RLock()
	defer s.roundMu.RUnlock()
	confirmed := s.cronConfirmed
	return !confirmed.from.IsZero() && !confirmed.from.Before(dueAt) && !confirmed.unsettled[job.ID], false, nil
}

// settleCronAdoptions records a successful round that began at from and starts the jobs whose adoption it confirmed.
func (s *Service) settleCronAdoptions(ctx context.Context, from time.Time, report SyncReport) {
	if !s.desktop {
		return
	}
	s.roundMu.Lock()
	s.cronConfirmed.from, s.cronConfirmed.unsettled = from, report.unresolvedRefs
	s.roundMu.Unlock()
	s.cronAdoptMu.Lock()
	defer s.cronAdoptMu.Unlock()
	adoptions, err := s.cronAdoptions(ctx)
	if err != nil || len(adoptions) == 0 {
		return
	}
	// With job sync off the adoption never reached the account, so the other device still runs the job.
	if follows, err := s.cronFollowsAccount(ctx); err != nil || !follows {
		return
	}
	jobs, list, err := s.engine.syncableCronJobs(ctx)
	if err != nil {
		s.engine.logger.Warn("confirm adopted cron jobs failed", "error", err)
		return
	}
	bound := map[string]bool{}
	for _, job := range list {
		bound[job.ID] = !job.ForeignDevice
	}
	for id, at := range adoptions {
		if from.UnixMilli() <= at || report.hasUnresolvedRef(id) {
			continue
		}
		if bound[id] {
			if err := jobs.StartAdopted(ctx, id, time.Now()); err != nil {
				s.engine.logger.Warn("start adopted cron job failed", "job", id, "error", err)
				continue
			}
		}
		if err := s.changeCronAdoptions(ctx, func(adoptions map[string]int64) {
			if adoptions[id] == at {
				delete(adoptions, id)
			}
		}); err != nil {
			s.engine.logger.Warn("record confirmed cron adoption failed", "job", id, "error", err)
		}
	}
}

// dropCronAdoptions ends the adoptions that no account will confirm any more, because job sync was turned off, this
// device signed out or it changed the account. Those jobs stay on this device disabled, with the reason, until the user
// turns them on. An adoption that cannot be ended is tried again when its job is due.
func (s *Service) dropCronAdoptions(ctx context.Context) {
	if !s.desktop {
		return
	}
	ctx = cron.WithInternalAccess(ctx)
	s.cronAdoptMu.Lock()
	defer s.cronAdoptMu.Unlock()
	adoptions, err := s.cronAdoptions(ctx)
	if err != nil || len(adoptions) == 0 {
		if err != nil {
			s.engine.logger.Warn("read cron adoptions failed", "error", err)
		}
		return
	}
	jobs, err := s.engine.cronJobs(ctx)
	if err != nil {
		s.engine.logger.Warn("end cron adoptions failed", "error", err)
		return
	}
	for id := range adoptions {
		if err := jobs.StopAdopted(ctx, id, time.Now()); err != nil && !errors.Is(err, cron.ErrNotFound) {
			s.engine.logger.Warn("disable adopted cron job failed", "job", id, "error", err)
			continue
		}
		if err := s.changeCronAdoptions(ctx, func(adoptions map[string]int64) { delete(adoptions, id) }); err != nil {
			s.engine.logger.Warn("end cron adoption failed", "job", id, "error", err)
		}
	}
}

type CronBoundJobs struct {
	Count int `json:"count"`
}

// CronBoundJobs counts the enabled synced jobs that run where the caller is connected: this device, or the server for a
// browser. After job sync stops here they keep running, also when another device takes one over.
func (s *Service) CronBoundJobs(ctx context.Context) (CronBoundJobs, error) {
	result := CronBoundJobs{}
	if s.desktop {
		if follows, err := s.cronFollowsAccount(ctx); err != nil || !follows {
			return result, err
		}
	} else if userID, ok := s.kindOptInUserID(ctx); !ok {
		return result, nil
	} else if enabled, err := s.store.CronSyncOptIn(ctx, userID); err != nil || !enabled {
		return result, err
	}
	_, list, err := s.engine.syncableCronJobs(ctx)
	if err != nil {
		return result, err
	}
	for _, job := range list {
		if job.Enabled && !job.ForeignDevice {
			result.Count++
		}
	}
	return result, nil
}

// adoptionScope is the scope of the conversation created for an adopted job; empty when no target was given.
func (s *Service) adoptionScope(ctx context.Context, request ForeignCronAdoptRequest) (string, error) {
	scope := tools.Scope{AssetID: request.AssetID}
	switch {
	case request.AssetID != "":
		if _, err := s.store.AssetGetLive(ctx, request.AssetID); err != nil {
			return "", err
		}
	case request.Console:
		scope.Kind = tools.ScopeKindConsole
	default:
		return "", nil
	}
	encoded, err := json.Marshal(map[string]any{"scope": scope})
	return string(encoded), err
}

// adoptCronJob binds the job to this device. The hold is recorded first, so the scheduler cannot start the job between.
func (s *Service) adoptCronJob(ctx context.Context, jobs *cron.SQLStore, id, scope string) error {
	if !s.desktop {
		_, err := jobs.Adopt(ctx, id, scope, time.Now())
		return err
	}
	s.cronAdoptMu.Lock()
	defer s.cronAdoptMu.Unlock()
	follows, err := s.cronFollowsAccount(ctx)
	if err != nil {
		return err
	}
	linked, err := s.linked(ctx)
	if err != nil {
		return err
	}
	if !follows && linked {
		return ipc.NewError(ipc.CodeBadParam, msg.T("Turn on sync for AI scheduled jobs first, so that the other device learns it must stop running this task"))
	}
	if !follows {
		_, err := jobs.Adopt(ctx, id, scope, time.Now())
		return err
	}
	if err := s.changeCronAdoptions(ctx, func(adoptions map[string]int64) { adoptions[id] = time.Now().UnixMilli() }); err != nil {
		return err
	}
	if _, err := jobs.Adopt(ctx, id, scope, time.Now()); err != nil {
		_ = s.changeCronAdoptions(ctx, func(adoptions map[string]int64) { delete(adoptions, id) })
		return err
	}
	return nil
}

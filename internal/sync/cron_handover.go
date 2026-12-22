package sync

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// A synced scheduled job runs only on the device it is bound to. Moving it to another device is safe because each side
// asks the account first:
//   - the bound device runs an occurrence only after a sync round that began once the occurrence was due, so it has
//     seen every adoption the server holds;
//   - the adopting device holds the job until a round has confirmed the adoption, and then schedules it from that
//     moment, so it never runs an occurrence that was due before.
//
// While the server cannot be reached a synced job therefore waits. Versions without this check run their job until
// they have synced.

// settingCronAdoptions holds the jobs adopted here that no sync round has confirmed yet, by job ID with the time.
const settingCronAdoptions = "sync.cron_adoptions"

// cronAskInterval limits how often a waiting job asks for a sync round.
const cronAskInterval = 30 * time.Second

type cronConfirmation struct {
	// from is when the latest successful round began.
	from time.Time
	// unsettled holds the objects that round could not apply.
	unsettled map[string]bool
	askedAt   time.Time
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

// cronFollowsAccount reports whether this device's jobs sync with an account. Before the first sign-in of this run the
// account is not known, so any account with the switch on counts.
func (s *Service) cronFollowsAccount(ctx context.Context) (bool, error) {
	link, found, err := s.store.SettingGet(ctx, settingLink)
	if err != nil || !found || strings.TrimSpace(link) == "" {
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
	allowed, _, err := s.cronJobAllowed(ctx, job, dueAt)
	if err != nil {
		s.engine.logger.Warn("read cron sync state failed", "error", err)
		return false
	}
	if allowed {
		return true
	}
	now := time.Now()
	s.roundMu.Lock()
	ask := now.Sub(s.cronConfirmed.askedAt) >= cronAskInterval
	if ask {
		s.cronConfirmed.askedAt = now
	}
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
	follows, err := s.cronFollowsAccount(ctx)
	if err != nil {
		return err
	}
	link, _, err := s.store.SettingGet(ctx, settingLink)
	if err != nil {
		return err
	}
	if !follows && strings.TrimSpace(link) != "" {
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

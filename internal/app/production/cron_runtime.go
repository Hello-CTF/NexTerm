package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func unattendedPermissions(manager *guard.Manager) func(context.Context) (guard.Config, error) {
	return func(ctx context.Context) (guard.Config, error) {
		config, err := manager.Snapshot(ctx)
		if err != nil {
			return guard.Config{}, err
		}
		if guard.UnattendedFrom(ctx) {
			config.Mode = guard.Unattended
		}
		return config, nil
	}
}

type conversationLookup interface {
	ConvGet(ctx context.Context, id string) (store.ConversationRow, error)
}

func parseConversationScope(scopeJSON string) (tools.Scope, error) {
	var envelope struct {
		Scope tools.Scope `json:"scope"`
	}
	if err := json.Unmarshal([]byte(scopeJSON), &envelope); err != nil {
		return tools.Scope{}, err
	}
	return envelope.Scope, nil
}

func scopeFromConversationRow(row store.ConversationRow) (tools.Scope, error) {
	return parseConversationScope(row.ScopeJSON)
}

func scopeFromConversationValue(value any) (tools.Scope, error) {
	encoded, err := json.Marshal(map[string]any{"scope": value})
	if err != nil {
		return tools.Scope{}, err
	}
	return parseConversationScope(string(encoded))
}

func validatedConversationScopeRow(ctx context.Context, row store.ConversationRow, validator agent.ScopeValidator) (tools.Scope, error) {
	scope, err := scopeFromConversationRow(row)
	if err != nil {
		return tools.Scope{}, err
	}
	if validator != nil {
		if err := validator.ValidateScope(ctx, scope); err != nil {
			return tools.Scope{}, err
		}
	}
	return scope, nil
}

func validatedConversationScope(ctx context.Context, lookup conversationLookup, validator agent.ScopeValidator, conversationID string) (tools.Scope, error) {
	if lookup == nil {
		return tools.Scope{}, nil
	}
	row, err := lookup.ConvGet(ctx, conversationID)
	if err != nil {
		return tools.Scope{}, err
	}
	return validatedConversationScopeRow(ctx, row, validator)
}

func scopeForConversation(lookup conversationLookup, validators ...agent.ScopeValidator) func(context.Context, cron.Trigger) (tools.Scope, error) {
	return func(ctx context.Context, trigger cron.Trigger) (tools.Scope, error) {
		if err := ctx.Err(); err != nil {
			return tools.Scope{}, err
		}
		row, err := lookup.ConvGet(ctx, trigger.SessionID)
		if err != nil {
			return tools.Scope{}, err
		}
		if (trigger.OwnerKind == cron.OwnerKindAccount && row.OwnerID != trigger.OwnerID) ||
			(trigger.OwnerKind != cron.OwnerKindAccount && row.OwnerID != "") {
			return tools.Scope{}, cron.ErrForeignScope
		}
		var validator agent.ScopeValidator
		if len(validators) != 0 {
			validator = validators[0]
		}
		if resolver, ok := validator.(agent.ScopeResolver); ok {
			scope, err := scopeFromConversationRow(row)
			if err != nil {
				return tools.Scope{}, err
			}
			resolved, err := resolver.ResolveScope(ctx, row.ID, scope)
			if err != nil {
				// A disconnected scope asset is handed to the executor's opt-in
				// connect flow; every other resolution failure stays fatal.
				var appErr *ipc.Error
				if errors.As(err, &appErr) && appErr.Code == ipc.CodeDisconnected && strings.TrimSpace(scope.AssetID) != "" {
					return tools.Scope{}, &cron.AssetDisconnectedError{AssetID: scope.AssetID, Err: err}
				}
				return tools.Scope{}, err
			}
			// Asset-only scopes resolve without a session; surface the missing
			// live session here so the opt-in connect flow can handle it instead
			// of failing mid-run.
			if strings.TrimSpace(resolved.AssetID) != "" {
				if scopeResolver, ok := validator.(*productionScopeResolver); ok {
					if _, sessionErr := scopeResolver.liveSessionForAsset(ctx, resolved.AssetID); sessionErr != nil {
						return tools.Scope{}, &cron.AssetDisconnectedError{AssetID: resolved.AssetID, Err: sessionErr}
					}
				}
			}
			return resolved, nil
		}
		return validatedConversationScopeRow(ctx, row, validator)
	}
}

// newCronConnector wires the R-07 connect gate into the cron executor: a
// disconnected scope asset is dialed only with the per-owner explicit opt-in
// and every guard.AuthorizeConnect gate satisfied. Unknown or changed host keys
// are never auto-accepted; rejection never dials.
func newCronConnector(services *ProductionServices) *cron.Connector {
	return &cron.Connector{
		OptIn: func(ctx context.Context, _ cron.Trigger) (bool, error) {
			return cronConnectSetting(ctx, services.Store, cron.ConnectOptInSettingKeyForUser(ctx))
		},
		Evidence: cronConnectEvidence{services: services},
		Dial:     cronConnectDial(services),
		Settings: services.Store,
	}
}

func cronConnectSetting(ctx context.Context, settings guard.Settings, key string) (bool, error) {
	if settings == nil {
		return false, nil
	}
	raw, found, err := settings.SettingGet(ctx, key)
	if err != nil {
		return false, err
	}
	if !found || raw == "" {
		return false, nil
	}
	var value bool
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return false, fmt.Errorf("cron connect setting %s: %w", key, err)
	}
	return value, nil
}

// cronConnectEvidence resolves the real authorization evidence for a cron
// connect attempt against the store, host-key database, and vault.
type cronConnectEvidence struct {
	services *ProductionServices
}

func (e cronConnectEvidence) asset(ctx context.Context, assetID string) (store.AssetRow, error) {
	if e.services.Store == nil {
		return store.AssetRow{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Asset storage is not configured"))
	}
	return e.services.Store.AssetGetLive(ctx, assetID)
}

func (e cronConnectEvidence) resolvedAsset(ctx context.Context, assetID string) (store.ResolvedAsset, error) {
	if e.services.Store == nil {
		return store.ResolvedAsset{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Asset storage is not configured"))
	}
	return e.services.Store.AssetGetLiveResolved(ctx, assetID)
}

func (e cronConnectEvidence) OwnerMatch(ctx context.Context, _ cron.Trigger, assetID string) (bool, error) {
	if strings.HasPrefix(assetID, "device/") {
		// Devices are connected through their agent and carry no host key, credential or environment, so
		// the connect gates have no evidence to evaluate; never fall through to the SSH asset lookup.
		return false, ipc.NewError(ipc.CodeDisconnected, msg.T("The managed device is not currently connected, and scheduled tasks do not connect devices automatically; connect the device on the Devices page first, or keep it online before running"))
	}
	// The scope validator enforces owner scoping for account users and shared
	// visibility for desktop/open mode.
	err := productionScopeValidator(e.services).validateScopeAsset(ctx, assetID)
	if err == nil {
		return true, nil
	}
	var appErr *ipc.Error
	if errors.As(err, &appErr) && (appErr.Code == ipc.CodeForbidden || appErr.Code == ipc.CodeNotFound) {
		return false, nil
	}
	return false, err
}

func (e cronConnectEvidence) HostKey(ctx context.Context, _ cron.Trigger, assetID string) (guard.HostKeyState, error) {
	row, err := e.asset(ctx, assetID)
	if err != nil {
		return "", err
	}
	if row.Kind != session.KindSSH {
		// Only SSH carries known-host verification; other kinds have no host key
		// to auto-accept.
		return guard.HostKeyKnown, nil
	}
	if row.Host == nil || strings.TrimSpace(*row.Host) == "" || e.services.hostKeys == nil {
		// Fail closed: an SSH asset whose host key cannot be verified against the
		// known-host database is never connected.
		return guard.HostKeyUnknown, nil
	}
	port := int32(22)
	if row.Port != nil {
		port = *row.Port
	}
	keys, err := e.services.hostKeys.ApprovedHostKeys(ctx, *row.Host, int(port))
	if err != nil {
		return "", err
	}
	if len(keys) == 0 {
		return guard.HostKeyUnknown, nil
	}
	return guard.HostKeyKnown, nil
}

func (e cronConnectEvidence) VaultReady(ctx context.Context, _ cron.Trigger, assetID string) (bool, error) {
	// The credential the connect will actually use, including one inherited from a group.
	row, err := e.resolvedAsset(ctx, assetID)
	if err != nil {
		return false, err
	}
	if row.CredID == nil || strings.TrimSpace(*row.CredID) == "" {
		// keyPath/agent/password auth needs no vault credential.
		return true, nil
	}
	if e.services.Vault == nil || !e.services.Vault.Status().Unlocked {
		return false, nil
	}
	if _, err := e.services.Store.CredentialGetRow(ctx, *row.CredID); err != nil {
		var appErr *ipc.Error
		if errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (e cronConnectEvidence) Environment(ctx context.Context, _ cron.Trigger, assetID string) (string, error) {
	row, err := e.asset(ctx, assetID)
	if err != nil {
		return "", err
	}
	return store.AssetEnvironment(row), nil
}

func (e cronConnectEvidence) ProductionConfirmed(ctx context.Context, _ cron.Trigger, _ string) (bool, error) {
	return cronConnectSetting(ctx, e.services.Store, cron.ConnectProductionOptInSettingKeyForUser(ctx))
}

// cronConnectDial dials the asset with strict host-key verification forced on
// every hop: auto-accepting unknown host keys is disabled even when stored
// asset options enable it, so unknown or changed keys are never auto-accepted
// and rejection adds no new trust. The strict mark travels with the asset
// options because the session manager detaches the connect context from the
// caller; interactive connects do not set it and keep their configured
// behavior.
func cronConnectDial(services *ProductionServices) func(context.Context, cron.Trigger, string) (string, error) {
	return func(ctx context.Context, trigger cron.Trigger, assetID string) (string, error) {
		return dialAssetStrict(ctx, services, trigger.OwnerID, assetID, connectUnattended)
	}
}

// dialAssetStrict connects the asset with strict host-key verification on
// every hop; the owner ID scopes the session asset conversion, and reason says whether somebody chose the host now.
func dialAssetStrict(ctx context.Context, services *ProductionServices, ownerID, assetID string, reason connectReason) (string, error) {
	if services.Store == nil || services.Sessions == nil {
		return "", ipc.NewError(ipc.CodeUnsupported, msg.T("The terminal session service is not configured"))
	}
	row, err := services.Store.AssetGetLiveResolved(ctx, assetID)
	if err != nil {
		return "", err
	}
	asset, err := connectableSessionAsset(ctx, services.Store, row, false, reason, ownerID)
	if err != nil {
		return "", err
	}
	if options, ok := asset.Options.(map[string]any); ok {
		options["strictHostKey"] = true
	}
	connected, err := services.Sessions.ConnectFor(ctx, asset)
	if err != nil {
		return "", err
	}
	return connected.ID, nil
}

type cronRuntime struct {
	// waiting reports whether sync holds a job back; nil when it never does.
	waiting func(context.Context, cron.Job) bool
	// gate holds the jobs of an encrypted account back.
	gate           ownerGate
	scheduler      *cron.Scheduler
	conversations  conversationLookup
	profiles       profileLookup
	scopeValidator agent.ScopeValidator

	// Injection points for the supervisor; nil selects the scheduler, a
	// cancellable timer and the wall clock.
	run  func(context.Context) error
	wait func(context.Context, time.Duration) error
	now  func() time.Time

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

const (
	cronRestartBackoffInitial = time.Second
	cronRestartBackoffMax     = 5 * time.Minute
)

func (c *cronRuntime) runScheduler(ctx context.Context) error {
	if c.run != nil {
		return c.run(ctx)
	}
	return c.scheduler.Run(ctx)
}

func (c *cronRuntime) sleep(ctx context.Context, d time.Duration) error {
	if c.wait != nil {
		return c.wait(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *cronRuntime) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// supervise restarts the scheduler after a storage or internal failure so a
// transient error cannot silently stop every scheduled job until the process
// restarts. A run that lasted at least the maximum backoff counts as healthy
// and resets the delay.
func (c *cronRuntime) supervise(ctx context.Context) {
	backoff := cronRestartBackoffInitial
	for ctx.Err() == nil {
		started := c.clock()
		err := c.runScheduler(ctx)
		if ctx.Err() != nil {
			return
		}
		if c.clock().Sub(started) >= cronRestartBackoffMax {
			backoff = cronRestartBackoffInitial
		}
		slog.Error("cron scheduler stopped; restarting", "error", err, "retryIn", backoff)
		if c.sleep(ctx, backoff) != nil {
			return
		}
		backoff = min(backoff*2, cronRestartBackoffMax)
	}
}

type profileLookup interface {
	Profile(ctx context.Context, id string) (profiles.Profile, bool, error)
}

func composeCronScheduler(ctx context.Context, services *ProductionServices, options cron.Options) (*cron.Scheduler, *cron.AgentExecutor, error) {
	if services.Store == nil {
		return nil, nil, errors.New("cron runtime requires store and agent services")
	}
	cronStore, err := cron.NewSQLiteStore(ctx, services.Store.GORM(), cron.WithShared(services.desktop || owner.OpenAccess(ctx)), cron.WithInstall(services.deviceInstall))
	if err != nil {
		return nil, nil, err
	}
	if _, err := cronStore.PurgeOwnerless(ctx); err != nil {
		return nil, nil, err
	}
	executor := &cron.AgentExecutor{
		ScopeFor: scopeForConversation(services.Store, productionScopeValidator(services)),
		Connect:  newCronConnector(services),
		Notify: func(ctx context.Context, notice cron.RunNotice) {
			_ = ipc.Emit(ctx, services.Events, ipc.TopicAIConversationRun, cronRunEvent(notice))
		},
	}
	if options.OnError == nil {
		options.OnError = func(err error) {
			slog.Warn("cron scheduler asynchronous failure", "error", err)
			_ = ipc.Emit(context.Background(), services.Events, ipc.TopicAppError, ipc.AppErrorEvent{Code: "cron", Message: err.Error()})
		}
	}
	scheduler, err := cron.NewScheduler(cronStore, executor, options)
	if err != nil {
		return nil, nil, err
	}
	return scheduler, executor, nil
}

type reminderScheduler struct {
	scheduler      *cron.Scheduler
	conversations  conversationLookup
	scopeValidator agent.ScopeValidator
}

func (s reminderScheduler) ScheduleReminder(ctx context.Context, conversationID string, reminder tools.Reminder) (tools.ScheduledReminder, error) {
	if _, err := validatedConversationScope(ctx, s.conversations, s.scopeValidator, conversationID); err != nil {
		return tools.ScheduledReminder{}, err
	}
	job, err := s.scheduler.Register(ctx, cron.Registration{
		SessionID: conversationID,
		Name:      reminderName(reminder.Message),
		Prompt:    reminder.Message,
		Schedule:  cron.AtExpression(reminder.At),
		Timezone:  "UTC",
	})
	if err != nil {
		return tools.ScheduledReminder{}, err
	}
	return tools.ScheduledReminder{ID: job.ID, At: job.NextRunAt}, nil
}

// scheduledJobService lets the AI manage the recurring jobs of its own
// conversation through the same scheduler, scope check and executor as the
// cron panel.
type scheduledJobService struct {
	scheduler      *cron.Scheduler
	conversations  conversationLookup
	scopeValidator agent.ScopeValidator
	now            func() time.Time
}

var errScheduledJobTooFrequent = msg.New("Scheduled job runs must be at least 1 minute apart")

func (s scheduledJobService) ValidateSchedule(_ context.Context, expression, timezone string) error {
	if cron.OneShot(expression) {
		return fmt.Errorf("%w: %q", cron.ErrInvalidSchedule, expression)
	}
	schedule, err := cron.LoadSchedule(expression, timezone)
	if err != nil {
		return err
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	first, ok := schedule.Next(now)
	if !ok {
		return fmt.Errorf("%w: no occurrence within ten years", cron.ErrInvalidSchedule)
	}
	if second, ok := schedule.Next(first); ok && second.Sub(first) < tools.ScheduledJobMinInterval {
		return errScheduledJobTooFrequent
	}
	return nil
}

func (s scheduledJobService) CreateJob(ctx context.Context, conversationID string, spec tools.ScheduledJobSpec) (tools.ScheduledJob, error) {
	if _, err := validatedConversationScope(ctx, s.conversations, s.scopeValidator, conversationID); err != nil {
		return tools.ScheduledJob{}, err
	}
	if err := s.ValidateSchedule(ctx, spec.Schedule, spec.Timezone); err != nil {
		return tools.ScheduledJob{}, err
	}
	name := spec.Name
	if name == "" {
		name = truncatedJobName(spec.Prompt)
	}
	job, err := s.scheduler.Register(ctx, cron.Registration{
		SessionID: conversationID,
		Name:      name,
		Prompt:    spec.Prompt,
		Schedule:  spec.Schedule,
		Timezone:  spec.Timezone,
	})
	if err != nil {
		return tools.ScheduledJob{}, err
	}
	return scheduledJobView(job), nil
}

func (s scheduledJobService) ListJobs(ctx context.Context, conversationID string) ([]tools.ScheduledJob, error) {
	jobs, err := s.scheduler.List(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	result := make([]tools.ScheduledJob, 0, len(jobs))
	for _, job := range jobs {
		result = append(result, scheduledJobView(job))
	}
	return result, nil
}

func (s scheduledJobService) CancelJob(ctx context.Context, conversationID, jobID string) (tools.ScheduledJob, error) {
	job, err := s.scheduler.Get(ctx, conversationID, jobID)
	if err != nil {
		return tools.ScheduledJob{}, err
	}
	if err := s.scheduler.Unregister(ctx, conversationID, jobID); err != nil {
		return tools.ScheduledJob{}, err
	}
	return scheduledJobView(job), nil
}

func scheduledJobView(job cron.Job) tools.ScheduledJob {
	return tools.ScheduledJob{
		ID: job.ID, Name: job.Name, Prompt: job.Prompt, Schedule: job.Schedule, Timezone: job.Timezone,
		Enabled: job.Enabled, Running: job.Running(), NextRunAt: job.NextRunAt, LastRunAt: job.LastRunAt, LastError: job.LastError,
	}
}

func truncatedJobName(text string) string {
	runes := []rune(text)
	if len(runes) > 40 {
		return string(runes[:40]) + "…"
	}
	return text
}

func reminderName(message string) string {
	return msg.Sprintf("Reminder: %s", truncatedJobName(message))
}

func cronModule(runtime *cronRuntime) Module {
	return Module{
		Name:             "cron",
		RegisterCommands: runtime.registerCommands,
		Component:        runtime,
	}
}

func (c *cronRuntime) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return errors.New("cron runtime is already started")
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	c.cancel = cancel
	c.done = done
	go func() {
		defer close(done)
		c.supervise(runCtx)
	}()
	return nil
}

func (c *cronRuntime) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.cancel, c.done = nil, nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type cronRegisterRequest struct {
	SessionID      string `json:"sessionId"`
	Name           string `json:"name,omitempty"`
	Prompt         string `json:"prompt"`
	Schedule       string `json:"schedule"`
	Timezone       string `json:"timezone,omitempty"`
	Disabled       bool   `json:"disabled,omitempty"`
	TimeoutMS      int64  `json:"timeoutMs,omitempty"`
	ModelProfileID string `json:"modelProfileId,omitempty"`
}

type cronJobRequest struct {
	SessionID string `json:"sessionId"`
	JobID     string `json:"jobId"`
}

type cronSetEnabledRequest struct {
	SessionID string `json:"sessionId"`
	JobID     string `json:"jobId"`
	Enabled   bool   `json:"enabled"`
}

func cronIPCError(err error) error {
	if err == nil {
		return nil
	}
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return err
	}
	switch {
	case errors.Is(err, profiles.ErrProfileNotFound), errors.Is(err, profiles.ErrNoActiveProfile), errors.Is(err, profiles.ErrProfileKeyUnavailable):
		return aiIPCError(err)
	case errors.Is(err, cron.ErrNotFound):
		return ipc.WrapError(ipc.CodeNotFound, cron.ErrNotFound.Error(), err)
	case errors.Is(err, cron.ErrConflict):
		return ipc.WrapError(ipc.CodeBadParam, cron.ErrConflict.Error(), err)
	case errors.Is(err, cron.ErrJobLimit):
		return ipc.WrapError(ipc.CodeBadParam, cron.ErrJobLimit.Error(), err)
	case errors.Is(err, cron.ErrForeignDevice):
		return ipc.WrapError(ipc.CodeBadParam, cron.ErrForeignDevice.Error(), err)
	case errors.Is(err, cron.ErrJobRunning):
		return ipc.WrapError(ipc.CodeBadParam, cron.ErrJobRunning.Error(), err)
	case errors.Is(err, cron.ErrInvalidSchedule):
		return ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
	case errors.Is(err, cron.ErrStorage):
		slog.Error("cron IPC storage error", "error", err)
		return ipc.WrapError(ipc.CodeInternal, cron.ErrStorage.Error(), err)
	default:
		return err
	}
}

func (c *cronRuntime) registerCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "cron_register", func(ctx context.Context, _ *ipc.Call, input cronRegisterRequest) (cron.Job, error) {
				if strings.TrimSpace(input.SessionID) == "" {
					return cron.Job{}, ipc.BadParam(msg.New("A scheduled task must be linked to a session"))
				}
				if strings.TrimSpace(input.Prompt) == "" {
					return cron.Job{}, ipc.BadParam(msg.New("The scheduled task prompt cannot be empty"))
				}
				if input.TimeoutMS < 0 {
					return cron.Job{}, ipc.BadParam(msg.New("The timeout cannot be negative"))
				}
				if c.conversations != nil {
					if _, err := validatedConversationScope(ctx, c.conversations, c.scopeValidator, input.SessionID); err != nil {
						return cron.Job{}, cronIPCError(err)
					}
				}
				if input.ModelProfileID != "" && c.profiles != nil {
					_, ok, err := c.profiles.Profile(ctx, input.ModelProfileID)
					if err != nil {
						return cron.Job{}, cronIPCError(err)
					}
					if !ok {
						return cron.Job{}, cronIPCError(profiles.ErrProfileNotFound)
					}
				}
				job, err := c.scheduler.Register(ctx, cron.Registration{
					SessionID:      input.SessionID,
					Name:           input.Name,
					Prompt:         input.Prompt,
					Schedule:       input.Schedule,
					Timezone:       input.Timezone,
					Disabled:       input.Disabled,
					Timeout:        time.Duration(input.TimeoutMS) * time.Millisecond,
					ModelProfileID: input.ModelProfileID,
				})
				return job, cronIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "cron_list", func(ctx context.Context, _ *ipc.Call, input cronJobRequest) ([]cron.Job, error) {
				if strings.TrimSpace(input.SessionID) == "" {
					return nil, ipc.BadParam(msg.New("A scheduled task must be linked to a session"))
				}
				jobs, err := c.scheduler.List(ctx, input.SessionID)
				for index := range jobs {
					jobs[index].WaitingForSync = c.waiting != nil && c.waiting(ctx, jobs[index])
					if err := c.gate.refuse(ctx, jobs[index].OwnerID); err != nil {
						jobs[index].ClosedReason = err.Error()
					}
				}
				return jobs, cronIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "cron_get", func(ctx context.Context, _ *ipc.Call, input cronJobRequest) (cron.Job, error) {
				job, err := c.scheduler.Get(ctx, input.SessionID, input.JobID)
				return job, cronIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "cron_set_enabled", func(ctx context.Context, _ *ipc.Call, input cronSetEnabledRequest) (cron.Job, error) {
				job, err := c.scheduler.SetEnabled(ctx, input.SessionID, input.JobID, input.Enabled)
				return job, cronIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "cron_unregister", func(ctx context.Context, _ *ipc.Call, input cronJobRequest) (any, error) {
				return nil, cronIPCError(c.scheduler.Unregister(ctx, input.SessionID, input.JobID))
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func cronRunEvent(notice cron.RunNotice) ipc.AIConversationRunEvent {
	source := notice.Trigger.Source
	if source == "" {
		source = "cron"
	}
	return ipc.AIConversationRunEvent{
		OwnerID: notice.Trigger.OwnerID, ConversationID: notice.Trigger.SessionID, Name: notice.Trigger.Name,
		Source: source, Phase: string(notice.Phase), At: notice.At.UnixMilli(),
	}
}

package production

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/watches"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
)

// watchService owns the production watch runtime: one executor per owner over
// the durable store, real session sources for live tabs, the sink fan-out to
// the agent runtime (durable tool-data consumer) and the UI topic, and the
// lifecycle reconcile that re-attaches live targets after a restart and
// settles replaced incarnations on session events. Every query stays
// owner-scoped through the caller's context; a target whose tab is missing is
// never auto-settled, because a durable tab can return with the same
// incarnation.
type watchService struct {
	store    *store.Store
	sessions *session.Manager
	events   ipc.Emitter
	sink     *agent.WatchConsumer
	waker    *eventWaker
	logger   *slog.Logger
	gate     ownerGate

	dispatchInterval time.Duration
	pollInterval     time.Duration

	// attachHook, when set (tests only), runs after every successful
	// AttachTarget so a regression can prove a re-attach happened without
	// racing the runner's lifecycle.
	attachHook func(targetID string)

	reconcileMu sync.Mutex
	mu          sync.Mutex
	executors   map[string]*watches.Executor
	closed      bool
}

func newWatchService(storage *store.Store, sessions *session.Manager, events ipc.Emitter, logger *slog.Logger, waker *eventWaker) *watchService {
	if logger == nil {
		logger = slog.Default()
	}
	var consumer *agent.WatchConsumer
	if storage != nil {
		consumer = agent.NewWatchConsumer(storage)
		if waker != nil {
			consumer.OnFresh(waker.Wake)
		}
	}
	return &watchService{
		store: storage, sessions: sessions, events: events, sink: consumer, waker: waker, logger: logger,
		dispatchInterval: time.Second, pollInterval: 200 * time.Millisecond,
		executors: map[string]*watches.Executor{},
	}
}

// ownerCtx returns the background owner context the per-owner executor loops
// run under; request contexts cancel, durable loops must not.
func (s *watchService) ownerCtx(owner string) context.Context {
	return ownerContext(context.Background(), owner)
}

// executorFor returns the owner's executor, creating and starting it lazily.
// The first creation reconciles the owner's durable targets against live tabs
// (restart recovery): live targets re-attach from their watches' evaluated
// positions and pending outbox events resume delivery.
func (s *watchService) executorFor(ctx context.Context, owner string) (*watches.Executor, error) {
	if err := s.gate.refuse(ctx, owner); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, msg.New("The watch service is closed")
	}
	if executor, ok := s.executors[owner]; ok {
		s.mu.Unlock()
		return executor, nil
	}
	ownerCtx := s.ownerCtx(owner)
	executor, err := watches.NewExecutor(ownerCtx, s.store, watchSink{service: s}, watches.ExecutorOptions{DispatchInterval: s.dispatchInterval})
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if err := executor.Start(ownerCtx); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.executors[owner] = executor
	s.mu.Unlock()
	// Registered first and asked again after: a stopOwner in between found nothing to stop.
	if err := s.gate.refuse(ctx, owner); err != nil {
		return nil, errors.Join(err, s.stopExecutor(ctx, owner))
	}
	go s.reconcileOwner(owner)
	return executor, nil
}

// openSource binds a real session source for the tab's current evidenced
// episode; the error is already translated for the watch executor contract.
func (s *watchService) openSource(ctx context.Context, targetID, episode string) (watches.Source, session.WatchStreamState, error) {
	state, ok := s.sessions.WatchStreamState(ctx, targetID)
	if !ok {
		return nil, state, session.ErrWatchTargetGone
	}
	source, err := s.sessions.OpenWatchSource(ctx, targetID, episode, session.WatchSourceOptions{PollInterval: s.pollInterval})
	if err != nil {
		return nil, state, err
	}
	return watchSourceAdapter{source: source}, state, nil
}

// needsAttach reports whether the target must be (re-)attached: always when
// the mirror does not hold the current watch identity, and also when it does
// but the runner is dead — a runner that exited on a terminal source failure
// or stream end leaves the mirror attached while nobody consumes output. The
// returned generation is the incarnation fence the attach must present, read
// from the durable row (never the mirror cache): it pins the durable
// incarnation this decision was made from, and the store's transaction CAS
// rejects the attach if the incarnation advanced since.
func (s *watchService) needsAttach(ctx context.Context, executor *watches.Executor, targetID, identity string) (bool, uint64, error) {
	fence := uint64(0)
	if row, err := s.store.AgentWatchTargetGet(ctx, targetID); err == nil {
		fence = row.Generation
	} else if !errors.Is(err, store.ErrAgentWatchNotFound) {
		return false, 0, err
	}
	mirror, _, attached := executor.AttachedCredential(ctx, targetID)
	if !attached || mirror != identity {
		return true, fence, nil
	}
	return !executor.RunnerAlive(targetID), fence, nil
}

// ensureAttached attaches the target to its current watch identity: a no-op
// when a live runner already consumes that stream, a replacement attach when
// the identity advanced (settling the old incarnation's watches), or a fresh
// attach. The attach presents the incarnation fence read at decision time, so
// a newer incarnation landing in between fails the stale attach with zero
// side effects. The target must exist for the caller and its episode must be
// evidenced; terminals without sequence tracking are honestly unsupported.
func (s *watchService) ensureAttached(ctx context.Context, executor *watches.Executor, targetID string) error {
	state, ok := s.sessions.WatchStreamState(ctx, targetID)
	if !ok {
		return ipc.NewError(ipc.CodeNotFound, msg.T("The watch target does not exist"))
	}
	if !state.EpisodeOK {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The watch target identity cannot be verified"))
	}
	identity := state.WatchIdentity()
	needed, fence, err := s.needsAttach(ctx, executor, targetID, identity)
	if err != nil {
		return err
	}
	if !needed {
		return nil
	}
	source, _, err := s.openSource(ctx, targetID, identity)
	if err != nil {
		return mapWatchSourceError(err)
	}
	if err := executor.AttachTarget(ctx, targetID, identity, source, fence); err != nil {
		_ = source.Close()
		// The startup reconcile may attach the same identity concurrently;
		// losing that race is not a failure when the mirror landed identically.
		if mirror, _, attached := executor.AttachedCredential(ctx, targetID); attached && mirror == identity {
			return nil
		}
		return err
	}
	if s.attachHook != nil {
		s.attachHook(targetID)
	}
	return nil
}

// reconcileOwner re-attaches the owner's live durable targets after a
// restart or a lifecycle event. Targets whose tab is missing keep their
// watches armed (a durable tab can return with the same incarnation); a tab
// whose identity advanced re-attaches with the new identity, settling the old
// incarnation. Reconciles are serialized: concurrent event-driven passes
// would otherwise race the same attaches.
func (s *watchService) reconcileOwner(owner string) {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	ctx := s.ownerCtx(owner)
	executor, err := s.executorFor(ctx, owner)
	if err != nil {
		return
	}
	rows, err := s.store.AgentWatchTargetListByOwner(ctx)
	if err != nil {
		s.logger.Warn("watch target reconcile list failed", "error", err)
		return
	}
	for _, row := range rows {
		if row.Gone {
			continue
		}
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		state, ok := s.sessions.WatchStreamState(ctx, row.TargetID)
		if !ok || !state.EpisodeOK {
			continue
		}
		identity := state.WatchIdentity()
		needed, fence, err := s.needsAttach(ctx, executor, row.TargetID, identity)
		if err != nil || !needed {
			continue
		}
		source, _, err := s.openSource(ctx, row.TargetID, identity)
		if err != nil {
			continue
		}
		if err := executor.AttachTarget(ctx, row.TargetID, identity, source, fence); err != nil {
			_ = source.Close()
			// A concurrent reconcile (creation-triggered or event-driven) may
			// win the same attach; that is not a failure worth logging.
			if mirror, _, attached := executor.AttachedCredential(ctx, row.TargetID); !attached || mirror != identity {
				s.logger.Warn("watch target reconcile attach failed", "target", row.TargetID, "error", err)
			}
			continue
		}
		if s.attachHook != nil {
			s.attachHook(row.TargetID)
		}
	}
}

// onSessionEvent reconciles the event owner's watch targets on session
// status changes, terminal exits and terminal control events; the event
// context carries the owner. Durable tab recovery reports through the
// control topic, so excluding it would leave recovered streams unattached.
// Owners without any durable watch target never get an executor: a busy
// server's session churn must not spawn idle dispatch loops.
func (s *watchService) onSessionEvent(ctx context.Context, event session.Event) {
	if event.Topic == session.TopicTerminalAttention {
		s.onAttention(ctx, event)
		return
	}
	if event.Topic != session.TopicSessionStatus && event.Topic != session.TopicTerminalExit && event.Topic != session.TopicTerminalControl {
		return
	}
	owner := ipc.EventOwnerID(ctx)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	_, running := s.executors[owner]
	s.mu.Unlock()
	if !running {
		rows, err := s.store.AgentWatchTargetListByOwner(s.ownerCtx(owner))
		if err != nil || len(rows) == 0 {
			return
		}
	}
	go s.reconcileOwner(owner)
}

// watchedStates are the attention states a state watch can wait for.
var watchedStates = map[string]bool{watches.StateNeedsMe: true, watches.StateJustFinished: true, watches.StateExited: true}

// onAttention fires the state watches of a tab whose attention state
// changed. It runs on the session emit path, so it returns without any store
// read unless the owner's running executor consumes that tab, and the fire
// itself runs off this goroutine.
func (s *watchService) onAttention(ctx context.Context, event session.Event) {
	attention, ok := event.Payload.(session.AttentionEvent)
	if !ok || !watchedStates[attention.State] || attention.Since == "" {
		return
	}
	since, err := time.Parse(time.RFC3339Nano, attention.Since)
	if err != nil {
		return
	}
	owner := ipc.EventOwnerID(ctx)
	s.mu.Lock()
	executor, running := s.executors[owner]
	closed := s.closed
	s.mu.Unlock()
	if closed || !running || !executor.Watching(attention.TabID) {
		return
	}
	go func() {
		if _, err := executor.ObserveState(s.ownerCtx(owner), attention.TabID, attention.State, since); err != nil && !errors.Is(err, watches.ErrDetached) {
			s.logger.Warn("terminal state watch failed", "tab", attention.TabID, "state", attention.State, "error", err)
		}
	}()
}

// Shutdown stops every executor. Durable state stays in the store: pending
// outbox events and armed watches resume with the next service.
func (s *watchService) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	executors := make([]*watches.Executor, 0, len(s.executors))
	for owner, executor := range s.executors {
		executors = append(executors, executor)
		delete(s.executors, owner)
	}
	s.mu.Unlock()
	var errs []error
	for _, executor := range executors {
		if err := executor.Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	s.waker.Close()
	return errors.Join(errs...)
}

// stopOwner stops the owner's executor and the runs its events started. The watches stay armed in the store.
func (s *watchService) stopOwner(ctx context.Context, owner string) error {
	err := s.stopExecutor(ctx, owner)
	s.waker.stopOwner(ctx, owner)
	return err
}

func (s *watchService) stopExecutor(ctx context.Context, owner string) error {
	s.mu.Lock()
	executor := s.executors[owner]
	delete(s.executors, owner)
	s.mu.Unlock()
	if executor == nil {
		return nil
	}
	return executor.Stop(ctx)
}

// Start satisfies the production component contract; executors start lazily
// per owner.
func (s *watchService) Start(context.Context) error { return nil }

// watchSink is the production sink: the agent-runtime consumer accepts the
// event durably first; the UI topic is best-effort afterwards, so a missed
// notification never loses the durable delivery.
type watchSink struct {
	service *watchService
}

func (s watchSink) DeliverWatchToolData(ctx context.Context, data watches.ToolData) error {
	if s.service.sink != nil {
		if err := s.service.sink.DeliverWatchToolData(ctx, data); err != nil {
			return err
		}
	}
	if err := ipc.Emit(ctx, s.service.events, ipc.TopicAIWatchToolData, watches.ToolDataEvent{OwnerID: ipc.OwnerID(ctx), Data: data}); err != nil && !errors.Is(err, ipc.ErrEventsUnavailable) {
		s.service.logger.Warn("watch tool data UI notification failed", "delivery", data.Event.DeliveryID, "error", err)
	}
	return nil
}

// watchSourceAdapter translates the session source's error vocabulary into
// the watch executor contract.
type watchSourceAdapter struct {
	source *session.WatchSource
}

func (a watchSourceAdapter) Chunk(ctx context.Context, fromSeq int64) ([]byte, int64, error) {
	chunk, next, err := a.source.Chunk(ctx, fromSeq)
	return chunk, next, mapWatchSourceError(err)
}

func (a watchSourceAdapter) End(ctx context.Context) (int64, error) {
	end, err := a.source.End(ctx)
	return end, mapWatchSourceError(err)
}

func (a watchSourceAdapter) Tail(ctx context.Context, beforeSeq int64, maxBytes int) ([]byte, error) {
	tail, err := a.source.Tail(ctx, beforeSeq, maxBytes)
	return tail, mapWatchSourceError(err)
}

func (a watchSourceAdapter) Close() error { return a.source.Close() }

func mapWatchSourceError(err error) error {
	if err == nil {
		return nil
	}
	var gap *session.WatchGapError
	if errors.As(err, &gap) {
		return &watches.GapError{FromSeq: gap.FromSeq}
	}
	var replaced *session.WatchEpisodeReplacedError
	if errors.As(err, &replaced) {
		return &watches.TerminalError{Err: err}
	}
	if errors.Is(err, session.ErrWatchTargetGone) {
		return &watches.TerminalError{Err: err}
	}
	if errors.Is(err, session.ErrWatchEpisodeUnevidenced) {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The watch target identity cannot be verified"))
	}
	if errors.Is(err, session.ErrUnsupported) {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The watch target terminal does not support sequence tracking"))
	}
	return err
}

// WatchConditionDTO mirrors the persisted condition over IPC.
type WatchConditionDTO struct {
	Type    string `json:"type"`
	Pattern string `json:"pattern"`
}

// WatchSummary is the IPC projection of one watch row; it matches the
// reviewed frontend contract field for field.
type WatchSummary struct {
	ID         string            `json:"id"`
	TargetID   string            `json:"targetId"`
	Name       string            `json:"name"`
	Condition  WatchConditionDTO `json:"condition"`
	Status     string            `json:"status"`
	Repeat     bool              `json:"repeat"`
	AnchorSeq  int64             `json:"anchorSeq"`
	Generation uint64            `json:"generation"`
	Revision   uint64            `json:"revision"`
	LastError  string            `json:"lastError,omitempty"`
	UpdatedAt  int64             `json:"updatedAt"`
}

// WatchTargetSummary is the IPC projection of one durable target row enriched
// with live runtime evidence; evidence-bearing states always carry the
// evidence they were classified from.
type WatchTargetSummary struct {
	TargetID string `json:"targetId"`
	Identity string `json:"identity"`
	State    string `json:"state"`
	Evidence string `json:"evidence,omitempty"`
}

func watchSummaryFromRow(row model.AgentWatchRow) (WatchSummary, error) {
	var condition watches.Condition
	if err := json.Unmarshal([]byte(row.ConditionJSON), &condition); err != nil {
		return WatchSummary{}, msg.Errorf("%w: watch %s condition is corrupted", watches.ErrEventCorrupt, row.ID)
	}
	return WatchSummary{
		ID: row.ID, TargetID: row.TargetID, Name: row.Name,
		Condition: WatchConditionDTO{Type: condition.Type, Pattern: condition.Pattern},
		Status:    row.Status, Repeat: row.Repeat, AnchorSeq: row.AnchorSeq,
		Generation: row.Generation, Revision: row.Revision,
		LastError: row.LastError, UpdatedAt: row.UpdatedAt,
	}, nil
}

// targetSummary classifies one durable target row against the live snapshot.
// The snapshot is the evidence: a mirrored attachment only counts when the
// live tab confirms the same episode. Evidence-bearing states are only
// reported with their evidence; a missing tab is disconnected, never gone,
// because a durable tab can return.
func (s *watchService) targetSummary(ctx context.Context, executor *watches.Executor, row model.AgentWatchTargetRow) WatchTargetSummary {
	summary := WatchTargetSummary{TargetID: row.TargetID, Identity: row.Identity}
	state, ok := s.sessions.WatchStreamState(ctx, row.TargetID)
	if ok && state.EpisodeOK && state.WatchIdentity() == row.Identity && !state.Exited && state.Status == session.StatusConnected {
		if identity, attached := executor.AttachedIdentity(ctx, row.TargetID); attached && identity == row.Identity && executor.RunnerAlive(row.TargetID) {
			summary.State = "attached"
			summary.Evidence = identity
			return summary
		}
	}
	if row.Gone {
		summary.State = "gone"
		summary.Evidence = "durable detach recorded"
		return summary
	}
	if !ok {
		summary.State = "disconnected"
		return summary
	}
	if !state.EpisodeOK {
		summary.State = "unverifiable"
		summary.Evidence = "runtime episode cannot be evidenced"
		return summary
	}
	if state.WatchIdentity() != row.Identity {
		summary.State = "replaced"
		summary.Evidence = state.WatchIdentity()
		return summary
	}
	if state.Exited {
		summary.State = "exited"
		summary.Evidence = state.Episode
		return summary
	}
	summary.State = "disconnected"
	summary.Evidence = string(state.Status)
	return summary
}

func watchIPCError(err error) error {
	if err == nil {
		return nil
	}
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return err
	}
	switch {
	case errors.Is(err, watches.ErrNotFound):
		return ipc.WrapError(ipc.CodeNotFound, watches.ErrNotFound.Error(), err)
	case errors.Is(err, watches.ErrConflict):
		return ipc.WrapError(ipc.Code("conflict"), watches.ErrConflict.Error(), err)
	case errors.Is(err, watches.ErrDetached), errors.Is(err, watches.ErrIdentityMismatch):
		return ipc.WrapError(ipc.Code("conflict"), err.Error(), err)
	case errors.Is(err, watches.ErrInvalidCondition):
		return ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
	default:
		return err
	}
}

// registerCommands exposes the production watch surface through the single
// IPC owner: every handler is owner-scoped through the caller's context, and
// the executor it drives is the same per-owner runtime the lifecycle
// reconcile uses.
func (s *watchService) registerCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "ai_watch_create", func(ctx context.Context, _ *ipc.Call, args struct {
				TargetID  string            `json:"targetId"`
				Name      string            `json:"name"`
				Condition WatchConditionDTO `json:"condition"`
				Repeat    bool              `json:"repeat"`
				ExpiresAt int64             `json:"expiresAt"`
			}) (WatchSummary, error) {
				condition := watches.Condition{Type: args.Condition.Type, Pattern: args.Condition.Pattern}
				if err := condition.Validate(); err != nil {
					return WatchSummary{}, watchIPCError(err)
				}
				owner := ipc.OwnerID(ctx)
				executor, err := s.executorFor(ctx, owner)
				if err != nil {
					return WatchSummary{}, err
				}
				if err := s.ensureAttached(ctx, executor, args.TargetID); err != nil {
					return WatchSummary{}, watchIPCError(err)
				}
				params := watches.WatchParams{TargetID: args.TargetID, Name: args.Name, Condition: condition, Repeat: args.Repeat}
				if args.ExpiresAt != 0 {
					params.ExpiresAt = time.UnixMilli(args.ExpiresAt).UTC()
				}
				watch, err := executor.Watch(ctx, params)
				if err != nil {
					return WatchSummary{}, watchIPCError(err)
				}
				row, err := s.store.AgentWatchGet(ctx, watch.ID)
				if err != nil {
					return WatchSummary{}, watchIPCError(err)
				}
				summary, err := watchSummaryFromRow(row)
				return summary, watchIPCError(err)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_watch_list", func(ctx context.Context, _ *ipc.Call, _ struct{}) ([]WatchSummary, error) {
				if _, err := s.executorFor(ctx, ipc.OwnerID(ctx)); err != nil {
					return nil, err
				}
				rows, err := s.store.AgentWatchListByOwner(ctx)
				if err != nil {
					return nil, watchIPCError(err)
				}
				summaries := make([]WatchSummary, 0, len(rows))
				for _, row := range rows {
					summary, err := watchSummaryFromRow(row)
					if err != nil {
						return nil, watchIPCError(err)
					}
					summaries = append(summaries, summary)
				}
				return summaries, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_watch_targets", func(ctx context.Context, _ *ipc.Call, _ struct{}) ([]WatchTargetSummary, error) {
				executor, err := s.executorFor(ctx, ipc.OwnerID(ctx))
				if err != nil {
					return nil, err
				}
				rows, err := s.store.AgentWatchTargetListByOwner(ctx)
				if err != nil {
					return nil, watchIPCError(err)
				}
				summaries := make([]WatchTargetSummary, 0, len(rows))
				for _, row := range rows {
					summaries = append(summaries, s.targetSummary(ctx, executor, row))
				}
				return summaries, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "ai_watch_cancel", func(ctx context.Context, _ *ipc.Call, args struct {
				WatchID          string `json:"watchId"`
				ExpectedRevision uint64 `json:"expectedRevision"`
			}) (WatchSummary, error) {
				if _, err := s.executorFor(ctx, ipc.OwnerID(ctx)); err != nil {
					return WatchSummary{}, err
				}
				watch, err := s.store.AgentWatchCancel(ctx, args.WatchID, args.ExpectedRevision, time.Now().UnixMilli())
				if err != nil {
					if errors.Is(err, store.ErrAgentWatchNotFound) {
						return WatchSummary{}, watchIPCError(watches.ErrNotFound)
					}
					if errors.Is(err, store.ErrAgentWatchConflict) {
						return WatchSummary{}, watchIPCError(watches.ErrConflict)
					}
					return WatchSummary{}, watchIPCError(err)
				}
				summary, err := watchSummaryFromRow(watch)
				return summary, watchIPCError(err)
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

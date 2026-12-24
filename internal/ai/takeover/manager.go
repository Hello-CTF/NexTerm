package takeover

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/cloudwego/eino/adk"
)

type takeoverHooks struct {
	afterResumeCheck  func()
	beforeResumeStart func()
}

type Manager struct {
	deps           Dependencies
	checkpoints    adk.CheckPointStore
	hooks          takeoverHooks
	mu             sync.Mutex
	owners         map[string]*ownership
	jobs           map[string]*runState
	reservedJobs   map[string]struct{}
	locks          map[string]*sync.Mutex
	operationLocks map[string]*sync.Mutex
	closed         bool
}

func NewManager(deps Dependencies) *Manager {
	if deps.NewID == nil {
		deps.NewID = ids.New
	}
	if deps.Permission == nil {
		deps.Permission = func(context.Context) (guard.Config, error) {
			return guard.Config{Mode: guard.ReadWrite}, nil
		}
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.PollInterval <= 0 {
		deps.PollInterval = 100 * time.Millisecond
	}
	if deps.PauseEscalationTimeout <= 0 {
		deps.PauseEscalationTimeout = 30 * time.Second
	}
	if deps.Checkpoints == nil {
		deps.Checkpoints = agent.NewMemoryCheckpoints()
	}
	return &Manager{
		deps: deps, checkpoints: &detachedCheckpoints{CheckPointStore: deps.Checkpoints},
		hooks:  takeoverHooks{afterResumeCheck: func() {}, beforeResumeStart: func() {}},
		owners: make(map[string]*ownership), jobs: make(map[string]*runState), reservedJobs: make(map[string]struct{}),
		locks: make(map[string]*sync.Mutex), operationLocks: make(map[string]*sync.Mutex),
	}
}

func (m *Manager) tabLock(tabID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock := m.locks[tabID]
	if lock == nil {
		lock = &sync.Mutex{}
		m.locks[tabID] = lock
	}
	return lock
}

func (m *Manager) operationLock(tabID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock := m.operationLocks[tabID]
	if lock == nil {
		lock = &sync.Mutex{}
		m.operationLocks[tabID] = lock
	}
	return lock
}

// Active reports whether a takeover currently owns tabID. Other AI writers
// use it to stay out of a tab while a takeover is typing into it.
func (m *Manager) Active(tabID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	owner := m.owners[tabID]
	return !m.closed && owner != nil && owner.ctx.Err() == nil
}

func (m *Manager) Enter(ctx context.Context, tabID string) (string, error) {
	owner, err := m.enter(ctx, tabID)
	if err != nil {
		return "", err
	}
	return owner.token, nil
}

func (m *Manager) enter(ctx context.Context, tabID string) (*ownership, error) {
	if _, err := m.resolveOwner(ctx); err != nil {
		return nil, err
	}
	if err := m.authorizeTab(ctx, tabID); err != nil {
		return nil, err
	}
	return m.enterOwned(ctx, tabID)
}

func (m *Manager) enterOwned(ctx context.Context, tabID string) (*ownership, error) {
	operation := m.operationLock(tabID)
	operation.Lock()
	defer operation.Unlock()
	lock := m.tabLock(tabID)
	lock.Lock()
	defer lock.Unlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, msg.New("The takeover service is closed")
	}
	previous := m.owners[tabID]
	ownerID := requestOwnerID(ctx)
	if previous != nil && previous.ownerID != ownerID {
		m.mu.Unlock()
		return nil, ErrStaleOwnership
	}
	ownerContext, cancel := context.WithCancel(context.WithoutCancel(ctx))
	owner := &ownership{tabID: tabID, token: m.deps.NewID(), ownerID: ownerID, ctx: ownerContext, cancel: cancel}
	m.owners[tabID] = owner
	m.mu.Unlock()
	if previous != nil {
		for _, state := range m.statesForOwner(previous) {
			m.cancelState(state, msg.T("New takeover"))
		}
		previous.cancel()
	}
	return owner, nil
}

func (m *Manager) reserveJob(owner *ownership, jobID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.owners[owner.tabID] != owner {
		return ErrStaleOwnership
	}
	if _, exists := m.reservedJobs[jobID]; m.jobs[jobID] != nil || exists {
		return msg.New("The takeover job ID is duplicated")
	}
	if owner.jobID != "" {
		return ErrOwnershipActive
	}
	for _, state := range m.jobs {
		if state.owner == owner {
			return ErrOwnershipActive
		}
	}
	m.reservedJobs[jobID] = struct{}{}
	owner.jobID = jobID
	return nil
}

func (m *Manager) releaseJob(owner *ownership, jobID string) {
	m.mu.Lock()
	delete(m.reservedJobs, jobID)
	if owner.jobID == jobID {
		owner.jobID = ""
	}
	m.mu.Unlock()
}

func (m *Manager) Run(ctx context.Context, args RunArgs, factory agent.StreamFactory) (RunResponse, error) {
	if factory == nil || m.deps.Model == nil || m.deps.Snapshot == nil || m.deps.WriteAI == nil {
		return RunResponse{}, msg.New("Takeover: Eino ChatModel, terminal or event stream is not configured")
	}
	if args.TabID == "" || strings.TrimSpace(args.Instruction) == "" {
		return RunResponse{}, msg.New("tabId and instruction cannot be empty")
	}
	if args.MaxSteps == 0 {
		args.MaxSteps = 30
	}
	if args.MaxSteps < 1 || args.MaxSteps > 100 {
		return RunResponse{}, msg.New("maxSteps must be between 1 and 100")
	}
	var owner *ownership
	var err error
	if args.Token == "" {
		owner, err = m.enter(ctx, args.TabID)
	} else {
		owner, err = m.authorizeOwnership(ctx, args.TabID, args.Token)
	}
	if err != nil {
		return RunResponse{}, err
	}
	jobID := m.deps.NewID()
	if strings.TrimSpace(jobID) == "" {
		return RunResponse{}, msg.New("The takeover job ID is empty")
	}
	if err := m.reserveJob(owner, jobID); err != nil {
		return RunResponse{}, err
	}
	jobContext, cancel := linkedRequestContext(ctx, owner.ctx)
	deliveryContext, forceCancel := context.WithCancel(context.WithoutCancel(jobContext))
	stream, err := factory(ctx, args.ChannelID, jobID)
	if err != nil {
		m.releaseJob(owner, jobID)
		cancel()
		forceCancel()
		return RunResponse{}, err
	}
	if stream == nil {
		m.releaseJob(owner, jobID)
		cancel()
		forceCancel()
		return RunResponse{}, msg.New("The takeover event stream is empty")
	}
	assetID := ""
	if m.deps.TabAsset != nil {
		id, err := m.deps.TabAsset(ctx, args.TabID)
		if err != nil {
			m.releaseJob(owner, jobID)
			cancel()
			forceCancel()
			_ = stream.Close()
			return RunResponse{}, err
		}
		assetID = id
	}
	jobIterCtx, jobIterCancel := context.WithCancel(jobContext)
	state := &runState{id: jobID, args: args, ctx: jobContext, cancel: cancel, deliveryCtx: deliveryContext, forceCancel: forceCancel, owner: owner, stream: stream, memory: guard.NewMemory(), running: true, assetID: assetID, iterCtx: jobIterCtx, iterCancel: jobIterCancel}
	m.mu.Lock()
	if m.closed || m.owners[args.TabID] != owner || m.jobs[jobID] != nil {
		m.mu.Unlock()
		m.releaseJob(owner, jobID)
		cancel()
		forceCancel()
		_ = stream.Close()
		return RunResponse{}, ErrStaleOwnership
	}
	for _, existing := range m.jobs {
		if existing.owner == owner {
			m.mu.Unlock()
			m.releaseJob(owner, jobID)
			cancel()
			forceCancel()
			_ = stream.Close()
			return RunResponse{}, ErrOwnershipActive
		}
	}
	m.jobs[jobID] = state
	m.mu.Unlock()
	go m.runJob(state)
	return RunResponse{JobID: jobID, Token: owner.token}, nil
}

func (m *Manager) Cancel(jobID string) error {
	m.mu.Lock()
	state := m.jobs[jobID]
	m.mu.Unlock()
	if state == nil {
		return ErrNotFound
	}
	m.cancelState(state, msg.T("Canceled by user"))
	return nil
}

// Pause is the user-input hook: typing into a taken-over terminal pauses the
// AI at its next safe point. Repeated keystrokes keep the one pause.
func (m *Manager) Pause(tabID string) {
	m.mu.Lock()
	owner := m.owners[tabID]
	m.mu.Unlock()
	if owner == nil {
		return
	}
	m.pauseOwner(owner)
}

func (m *Manager) pauseOwner(owner *ownership) string {
	phase := PhaseIdle
	for _, state := range m.statesForOwner(owner) {
		phase = m.pauseState(state)
	}
	return phase
}

// pauseState asks a running job to stop at its next safe point and reports
// the resulting phase. A job already pausing or paused is left alone, and a
// job waiting for a confirmation has nothing in flight to pause.
func (m *Manager) pauseState(state *runState) string {
	state.pendingMu.Lock()
	if state.userPaused || !state.running {
		phase := state.phaseLocked()
		state.pendingMu.Unlock()
		return phase
	}
	state.userPaused = true
	state.pauseReady = false
	state.notifyLocked()
	cancelFn := state.cancelFn
	state.pendingMu.Unlock()
	go m.pauseWatchdog(state)
	if cancelFn != nil {
		m.cancelIteration(cancelFn, state, false)
	}
	return PhasePausing
}

func (m *Manager) pauseWatchdog(state *runState) {
	timer := time.NewTimer(m.deps.PauseEscalationTimeout + 3*time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-state.ctx.Done():
		return
	}
	state.finalizeMu.Lock()
	defer state.finalizeMu.Unlock()
	if state.completed {
		return
	}
	state.pendingMu.Lock()
	stuck := state.userPaused && !state.pauseReady
	state.pendingMu.Unlock()
	if stuck {
		m.completeLocked(state, runResult{err: msg.New("Pause timed out: the model did not respond within a safe point, and the task was stopped")})
	}
}

func (m *Manager) cancelIteration(cancelFn adk.AgentCancelFunc, state *runState, immediate bool) {
	options := []adk.AgentCancelOption{
		adk.WithAgentCancelMode(adk.CancelAfterChatModel | adk.CancelAfterToolCalls),
		adk.WithAgentCancelTimeout(m.deps.PauseEscalationTimeout),
	}
	if immediate {
		options = []adk.AgentCancelOption{adk.WithAgentCancelMode(adk.CancelImmediate)}
	}
	handle, _ := cancelFn(options...)
	go func() {
		var outcome error
		if handle != nil {
			outcome = handle.Wait()
		}
		state.pendingMu.Lock()
		outcomeCh := state.cancelOutcome
		iterCancel := state.iterCancel
		state.pendingMu.Unlock()
		if outcomeCh != nil {
			// The run only drains one outcome per pause; once the run ends
			// nobody reads, so drop the outcome instead of blocking forever.
			select {
			case outcomeCh <- outcome:
			case <-state.ctx.Done():
			}
		}
		if iterCancel != nil {
			iterCancel()
		}
	}()
}

type ResumeArgs struct {
	TabID     string `json:"tabId"`
	Token     string `json:"token"`
	JobID     string `json:"jobId"`
	ChannelID string `json:"-"`
	Locale    string `json:"locale,omitempty"`
}

func (m *Manager) Resume(ctx context.Context, args ResumeArgs, factory agent.StreamFactory) (RunResponse, error) {
	if factory == nil || m.deps.Model == nil || m.deps.Snapshot == nil || m.deps.WriteAI == nil {
		return RunResponse{}, msg.New("Takeover: Eino ChatModel, terminal or event stream is not configured")
	}
	if args.TabID == "" || args.Token == "" || args.JobID == "" {
		return RunResponse{}, msg.New("tabId, token and jobId cannot be empty")
	}
	owner, err := m.authorizeOwnership(ctx, args.TabID, args.Token)
	if err != nil {
		return RunResponse{}, err
	}
	m.mu.Lock()
	existing := m.jobs[args.JobID]
	m.mu.Unlock()
	if existing != nil {
		return m.resumePaused(ctx, owner, existing, args, factory)
	}
	return m.recoverJob(ctx, owner, args, factory)
}

func (m *Manager) resumePaused(ctx context.Context, owner *ownership, state *runState, args ResumeArgs, factory agent.StreamFactory) (RunResponse, error) {
	if state.owner != owner {
		return RunResponse{}, ErrStaleOwnership
	}
	if err := m.awaitPauseSettled(ctx, state); err != nil {
		return RunResponse{}, err
	}
	if err := m.verifyJobAsset(ctx, state); err != nil {
		return RunResponse{}, err
	}
	state.pendingMu.Lock()
	if !(state.userPaused && !state.running && state.pauseReady) {
		state.pendingMu.Unlock()
		return RunResponse{}, ErrOwnershipActive
	}
	state.pauseReady = false
	state.pendingMu.Unlock()
	stream, err := factory(ctx, args.ChannelID, state.id)
	if err != nil || stream == nil {
		state.pendingMu.Lock()
		if state.ctx.Err() == nil {
			state.pauseReady = true
		}
		state.pendingMu.Unlock()
		if err != nil {
			return RunResponse{}, err
		}
		return RunResponse{}, msg.New("The takeover event stream is empty")
	}
	m.mu.Lock()
	current := !m.closed && m.owners[args.TabID] == owner && m.jobs[state.id] == state
	m.mu.Unlock()
	state.pendingMu.Lock()
	if !current || state.ctx.Err() != nil || !state.userPaused || state.running {
		state.pendingMu.Unlock()
		_ = stream.Close()
		return RunResponse{}, ErrStaleOwnership
	}
	state.userPaused = false
	state.running = true
	state.resumeNote = true
	state.installIterationLocked()
	state.notifyLocked()
	state.pendingMu.Unlock()
	state.eventMu.Lock()
	previous := state.stream
	state.stream = stream
	state.eventMu.Unlock()
	if previous != stream {
		_ = previous.Close()
	}
	emitCtx, cancel := context.WithTimeout(context.WithoutCancel(state.ctx), time.Second)
	_ = state.emit(emitCtx, agent.Event{Type: "resumed", TabID: state.args.TabID})
	cancel()
	go m.runJob(state)
	return RunResponse{JobID: state.id, Token: owner.token}, nil
}

// resumeSettleTimeout bounds how long a resume waits for a pause to reach its
// safe point; a model still mid-step past it is reported as still pausing.
const resumeSettleTimeout = 2 * time.Second

// awaitPauseSettled waits until a pause the user asked for has reached its
// safe point, so a resume clicked as the run finishes pausing continues the
// run instead of failing.
func (m *Manager) awaitPauseSettled(ctx context.Context, state *runState) error {
	timeout := time.NewTimer(resumeSettleTimeout)
	defer timeout.Stop()
	for {
		state.pendingMu.Lock()
		if !state.userPaused {
			state.pendingMu.Unlock()
			return ErrOwnershipActive
		}
		if state.pauseReady && !state.running {
			state.pendingMu.Unlock()
			return nil
		}
		changed := state.changedLocked()
		state.pendingMu.Unlock()
		select {
		case <-changed:
		case <-state.ctx.Done():
			return ErrNotFound
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return ErrPauseInProgress
		}
	}
}

func (m *Manager) recoverJob(ctx context.Context, owner *ownership, args ResumeArgs, factory agent.StreamFactory) (RunResponse, error) {
	record, err := m.loadRecovery(ctx, args.JobID)
	if err != nil {
		return RunResponse{}, err
	}
	if record.OwnerID != owner.ownerID {
		return RunResponse{}, ErrStaleOwnership
	}
	if record.TabID != args.TabID {
		return RunResponse{}, ErrResumeMismatch
	}
	if _, found, err := m.checkpoints.Get(ctx, args.JobID); err != nil {
		return RunResponse{}, err
	} else if !found {
		m.deleteRecovery(context.WithoutCancel(ctx), args.JobID)
		return RunResponse{}, ErrNotFound
	}
	assetID := ""
	if m.deps.TabAsset != nil {
		if assetID, err = m.deps.TabAsset(ctx, args.TabID); err != nil {
			return RunResponse{}, err
		}
	}
	if record.AssetID == "" || assetID == "" || record.AssetID != assetID {
		return RunResponse{}, ErrResumeMismatch
	}
	if err := m.reserveJob(owner, args.JobID); err != nil {
		return RunResponse{}, err
	}
	stream, err := factory(ctx, args.ChannelID, args.JobID)
	if err != nil {
		m.releaseJob(owner, args.JobID)
		return RunResponse{}, err
	}
	if stream == nil {
		m.releaseJob(owner, args.JobID)
		return RunResponse{}, msg.New("The takeover event stream is empty")
	}
	jobContext, cancel := linkedRequestContext(ctx, owner.ctx)
	deliveryContext, forceCancel := context.WithCancel(context.WithoutCancel(jobContext))
	jobIterCtx, jobIterCancel := context.WithCancel(jobContext)
	state := &runState{
		id: args.JobID, ctx: jobContext, cancel: cancel, deliveryCtx: deliveryContext, forceCancel: forceCancel,
		owner: owner, stream: stream, memory: guard.NewMemory(), running: true, started: true, resumeNote: true, assetID: assetID, seq: record.Seq,
		iterCtx: jobIterCtx, iterCancel: jobIterCancel,
		args: RunArgs{TabID: args.TabID, Token: args.Token, ChannelID: args.ChannelID, Instruction: record.Instruction, AllowWrite: record.AllowWrite, MaxSteps: record.MaxSteps, Locale: args.Locale},
	}
	m.mu.Lock()
	if m.closed || m.owners[args.TabID] != owner || m.jobs[args.JobID] != nil {
		m.mu.Unlock()
		m.releaseJob(owner, args.JobID)
		cancel()
		forceCancel()
		_ = stream.Close()
		return RunResponse{}, ErrStaleOwnership
	}
	m.jobs[args.JobID] = state
	m.mu.Unlock()
	go m.runJob(state)
	return RunResponse{JobID: args.JobID, Token: owner.token}, nil
}

func (m *Manager) cancelState(state *runState, reason string) {
	state.setReason(reason)
	state.cancel()
	state.pendingMu.Lock()
	running := state.running
	cancelFn := state.cancelFn
	if !running {
		state.pending = nil
	}
	state.pendingMu.Unlock()
	if cancelFn != nil && running {
		_, _ = cancelFn(adk.WithAgentCancelMode(adk.CancelImmediate))
	}
	if !running {
		m.complete(state, runResult{answer: reason, reason: reason, status: EndStopped})
	}
}

func (m *Manager) Confirm(confirmation agent.Confirmation) error {
	return m.confirm(context.Background(), confirmation)
}

func (m *Manager) confirm(ctx context.Context, confirmation agent.Confirmation) error {
	if confirmation.JobID == "" || confirmation.CallID == "" || confirmation.Nonce == "" {
		return agent.ErrInvalidConfirmation
	}
	switch confirmation.Decision {
	case "allow", "allow_session", "allow_persistent", "deny":
	default:
		return agent.ErrInvalidConfirmation
	}
	m.mu.Lock()
	state := m.jobs[confirmation.JobID]
	m.mu.Unlock()
	if state == nil || state.ctx.Err() != nil {
		return ErrNotFound
	}
	if err := m.verifyJobAsset(ctx, state); err != nil {
		return err
	}
	state.pendingMu.Lock()
	if state.ctx.Err() != nil {
		state.pendingMu.Unlock()
		return ErrNotFound
	}
	pending := state.pending
	if pending == nil || pending.callID != confirmation.CallID || pending.nonce != confirmation.Nonce || state.eino == nil {
		state.pendingMu.Unlock()
		return agent.ErrConfirmationStale
	}
	start := !state.running
	state.pending = nil
	state.eino.resume = &adk.ResumeParams{Targets: map[string]any{confirmation.Nonce: confirmation.Decision}}
	if start {
		state.running = true
		state.installIterationLocked()
	}
	state.pendingMu.Unlock()
	if start {
		go m.runJob(state)
	}
	return nil
}

func (m *Manager) Exit(ctx context.Context, tabID, token, reason string) error {
	if tabID == "" || token == "" {
		return ErrStaleOwnership
	}
	if err := m.authorizeTab(ctx, tabID); err != nil {
		return err
	}
	operation := m.operationLock(tabID)
	operation.Lock()
	defer operation.Unlock()
	lock := m.tabLock(tabID)
	lock.Lock()
	defer lock.Unlock()
	m.mu.Lock()
	owner := m.owners[tabID]
	if owner == nil || owner.token != token || owner.ownerID != requestOwnerID(ctx) || owner.ctx.Err() != nil {
		m.mu.Unlock()
		return ErrStaleOwnership
	}
	delete(m.owners, tabID)
	m.mu.Unlock()
	if reason == "" {
		reason = msg.T("Exited by user")
	}
	for _, state := range m.statesForOwner(owner) {
		m.cancelState(state, reason)
	}
	owner.cancel()
	return nil
}

func (m *Manager) statesForOwner(owner *ownership) []*runState {
	m.mu.Lock()
	defer m.mu.Unlock()
	var result []*runState
	for _, state := range m.jobs {
		if state.owner == owner {
			result = append(result, state)
		}
	}
	return result
}

func (m *Manager) Preempt(tabID string) {
	m.preemptOwnership(tabID, msg.T("Taken back by user"))
}

// PreemptOwner ends every takeover of the account.
func (m *Manager) PreemptOwner(ownerID, reason string) {
	m.mu.Lock()
	var tabs []string
	for tabID, owner := range m.owners {
		if ownerID != "" && owner.ownerID == ownerID {
			tabs = append(tabs, tabID)
		}
	}
	m.mu.Unlock()
	for _, tabID := range tabs {
		m.preemptOwnership(tabID, reason)
	}
}

func (m *Manager) preemptOwnership(tabID, reason string) {
	operation := m.operationLock(tabID)
	operation.Lock()
	defer operation.Unlock()
	m.preemptOwnershipLocked(tabID, reason)
}

func (m *Manager) preemptOwnershipLocked(tabID, reason string) {
	m.mu.Lock()
	owner := m.owners[tabID]
	if owner != nil {
		delete(m.owners, tabID)
	}
	m.mu.Unlock()
	if owner == nil {
		return
	}
	for _, state := range m.statesForOwner(owner) {
		m.cancelState(state, reason)
	}
	owner.cancel()
}

func (m *Manager) complete(state *runState, result runResult) {
	state.finalizeMu.Lock()
	defer state.finalizeMu.Unlock()
	m.completeLocked(state, result)
}

func (m *Manager) completeLocked(state *runState, result runResult) {
	if state.completed {
		return
	}
	state.completed = true
	m.cleanupRecords(state)
	if result.err != nil {
		state.finish(agent.Event{Type: "error", Message: result.err.Error(), Retryable: !errors.Is(result.err, context.Canceled)})
	} else {
		status := result.status
		if status == "" {
			status = EndCompleted
			if state.stopReason() != "" {
				status = EndStopped
			}
		}
		state.finish(agent.Event{Type: "done", Answer: result.answer, Turns: result.steps, Reason: result.reason, Status: status})
	}
	m.removeJob(state)
	state.cancel()
	if state.forceCancel != nil {
		state.forceCancel()
	}
}

func (m *Manager) cleanupRecords(state *runState) {
	m.mu.Lock()
	current := m.owners[state.owner.tabID] == state.owner
	m.mu.Unlock()
	cleanupCtx := context.WithoutCancel(state.ctx)
	if current {
		state.owner.cancel()
	}
	if deleter, ok := m.checkpoints.(adk.CheckPointDeleter); ok {
		_ = deleter.Delete(cleanupCtx, state.id)
		_ = deleter.Delete(cleanupCtx, recoveryKey(state.id))
		_ = deleter.Delete(cleanupCtx, execKey(state.id))
	}
}

func (m *Manager) removeJob(state *runState) {
	m.mu.Lock()
	if m.jobs[state.id] == state {
		delete(m.jobs, state.id)
	}
	delete(m.reservedJobs, state.id)
	if state.owner.jobID == state.id {
		state.owner.jobID = ""
	}
	if m.owners[state.owner.tabID] == state.owner {
		delete(m.owners, state.owner.tabID)
	}
	m.mu.Unlock()
}

func (m *Manager) Close() error {
	return m.CloseContext(context.Background())
}

func (m *Manager) CloseContext(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	states := make([]*runState, 0, len(m.jobs))
	for _, state := range m.jobs {
		states = append(states, state)
	}
	m.mu.Unlock()
	for _, state := range states {
		m.pauseState(state)
		m.persistRecovery(state)
		if state.forceCancel != nil {
			state.forceCancel()
		}
	}
	for {
		running := false
		m.mu.Lock()
		for _, state := range m.jobs {
			state.pendingMu.Lock()
			running = running || state.running
			state.pendingMu.Unlock()
		}
		m.mu.Unlock()
		if !running {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	m.mu.Lock()
	for id, state := range m.jobs {
		delete(m.jobs, id)
		state.cancel()
	}
	m.mu.Unlock()
	for _, state := range states {
		_ = state.stream.Close()
	}
	return nil
}

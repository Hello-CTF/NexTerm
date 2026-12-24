package agent

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/Hello-CTF/NexTerm/internal/ai/steer"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ai/usage"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

type Runner struct {
	config       Config
	store        ConversationStore
	runs         RunStore
	checkpoints  adk.CheckPointStore
	hitl         *hitl.Manager
	closeCtx     context.Context
	closeCancel  context.CancelFunc
	mu           sync.Mutex
	jobs         map[string]*job
	reservedJobs map[string]struct{}
	closed       bool
	drainDone    chan struct{}
	shutdownErrs []error
	wg           sync.WaitGroup

	captures     map[string]*Capture
	captureOrder []string

	conversationLocks sync.Map
	titleInFlight     sync.Map
	// sessionMemory keeps "Allow for this session" approvals across the runs of one
	// conversation and one target; see conversationMemory.
	sessionMemory sync.Map
	// referencedTabs keeps each conversation's @-referenced terminals; see
	// referencedTabSet.
	referencedTabs sync.Map
}

// conversationMemory returns the session approvals shared by every run of the
// conversation against the same target. A different host, session, tab or
// database connection gets its own memory, so an approval never follows the
// conversation to another target.
func (r *Runner) conversationMemory(ownerID, conversationID string, scope tools.Scope) *guard.Memory {
	if conversationID == "" {
		return guard.NewMemory()
	}
	key := strings.Join([]string{ownerID, conversationID, scope.AssetID, scope.SessionID, scope.TabID, scope.ConnID}, "\x00")
	memory, _ := r.sessionMemory.LoadOrStore(key, guard.NewMemory())
	return memory.(*guard.Memory)
}

func NewRunner(config Config) *Runner {
	if config.NewID == nil {
		config.NewID = ids.New
	}
	if config.MaxTurns <= 0 {
		config.MaxTurns = DefaultMaxTurns
	}
	if config.MaxImages <= 0 {
		config.MaxImages = 8
	}
	if config.MaxImageBytes <= 0 {
		config.MaxImageBytes = 5 << 20
	}
	if config.MaxPendingSteers <= 0 {
		config.MaxPendingSteers = 16
	}
	if config.TitleTimeout <= 0 {
		config.TitleTimeout = defaultTitleGenerationTimeout
	}
	if config.Permission == nil && config.Permissions != nil {
		config.Permission = config.Permissions.Snapshot
	}
	if config.Permission == nil {
		config.Permission = func(context.Context) (guard.Config, error) {
			return guard.Config{Mode: guard.ReadWrite}, nil
		}
	}
	if config.Model == nil && config.Profiles != nil {
		config.Model = activeProfileModel(config.Profiles)
	}
	if config.Checkpoints == nil {
		config.Checkpoints = NewMemoryCheckpoints()
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	manager := config.HITL
	if manager == nil {
		hitlConfig := hitl.Config{
			Checkpoints:          config.Checkpoints,
			TTL:                  config.HITLTTL,
			TerminalRetention:    config.HITLTerminalRetention,
			Now:                  config.Now,
			AssetResolver:        config.HITLAssetResolver,
			RequestAssetResolver: config.HITLRequestAssetResolver,
			EnvironmentResolver:  config.HITLEnvironmentResolver,
		}
		if config.Runs != nil {
			hitlConfig.Store = hitlStoreBridge{config.Runs}
		}
		var err error
		manager, err = hitl.NewManager(hitlConfig)
		if err != nil {
			panic(fmt.Sprintf("agent: hitl manager: %v", err))
		}
	}
	closeCtx, closeCancel := context.WithCancel(context.Background())
	return &Runner{config: config, store: config.Store, runs: config.Runs, checkpoints: config.Checkpoints, hitl: manager, closeCtx: closeCtx, closeCancel: closeCancel, jobs: make(map[string]*job), reservedJobs: make(map[string]struct{}), captures: make(map[string]*Capture)}
}

func (r *Runner) reserveJobID(jobID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.reservedJobs[jobID]; r.closed || r.jobs[jobID] != nil || exists {
		return msg.New("AI runner is closed or the job ID is duplicated")
	}
	r.reservedJobs[jobID] = struct{}{}
	return nil
}

func (r *Runner) releaseJobID(jobID string) {
	r.mu.Lock()
	delete(r.reservedJobs, jobID)
	r.mu.Unlock()
}

func (r *Runner) Start(ctx context.Context, args ChatArgs, factory StreamFactory) (StartResponse, error) {
	if factory == nil {
		return StartResponse{}, msg.New("AI event stream is not configured")
	}
	if args.Source == SourceEvent {
		// A run tagged as event-triggered never gets more than one; the
		// marker keeps every grant rule from authorizing it.
		ctx = guard.WithEventTriggered(ctx)
	}
	if r.store == nil {
		return StartResponse{}, msg.New("AI conversation store is not configured")
	}
	if strings.TrimSpace(args.Message) == "" && len(args.Images) == 0 {
		return StartResponse{}, msg.New("The message cannot be empty")
	}
	if len(args.Images) > r.config.MaxImages {
		return StartResponse{}, msg.New("The number of images exceeds the limit")
	}
	totalImageBytes := 0
	for _, image := range args.Images {
		size, err := decodedImageSize(image)
		if err != nil || size > r.config.MaxImageBytes {
			return StartResponse{}, msg.New("Images must be valid base64/data URIs within the size limit")
		}
		totalImageBytes += size
		if totalImageBytes > 4*r.config.MaxImageBytes {
			return StartResponse{}, msg.New("The total image size exceeds the limit")
		}
	}
	if err := r.validateExecutionRequest(ctx); err != nil {
		return StartResponse{}, err
	}
	conversationID := args.ConversationID
	persisted := conversationID != ""
	ownerID := ""
	var persistedScope tools.Scope
	if persisted {
		row, getErr := r.store.ConvGet(ctx, conversationID)
		if getErr != nil {
			return StartResponse{}, getErr
		}
		ownerID = row.OwnerID
		persistedScope, getErr = scopeFromConversation(row.ScopeJSON)
		if getErr != nil {
			return StartResponse{}, getErr
		}
	} else {
		resolved, resolveErr := r.resolveScope(ctx, "", args.Scope)
		if resolveErr != nil {
			return StartResponse{}, resolveErr
		}
		args.Scope = resolved
		row, createErr := r.store.ConvCreate(ctx, AutoTitle(args.Message), map[string]any{"scope": args.Scope})
		if createErr != nil {
			return StartResponse{}, createErr
		}
		conversationID = row.ID
		ownerID = row.OwnerID
	}
	if !args.Privacy.Valid() {
		return StartResponse{}, msg.Errorf("Invalid masking choice: %s", args.Privacy)
	}
	executionCtx := provider.WithRequestPrivacy(privacy.WithConversation(conversationExecutionContext(ctx, ownerID), conversationID), args.Privacy)
	if persisted {
		resolved, resolveErr := r.resolveScope(executionCtx, conversationID, persistedScope)
		if resolveErr != nil {
			return StartResponse{}, resolveErr
		}
		args.Scope = resolved
	}
	args.ConversationID = conversationID
	if args.ModelProfileID != "" && r.config.Profiles != nil {
		if _, ok, err := r.config.Profiles.Profile(executionCtx, args.ModelProfileID); err != nil {
			return StartResponse{}, err
		} else if !ok {
			return StartResponse{}, fmt.Errorf("%w: %s", profiles.ErrProfileNotFound, args.ModelProfileID)
		}
	}
	if args.ModelProfileID == "" && args.Source != "" && persisted && r.runs != nil && r.config.Profiles != nil {
		// An unattended run without an explicit profile follows the model the
		// conversation last ran with, when that profile still exists.
		args.ModelProfileID = r.conversationLastProfile(executionCtx, conversationID)
	}
	if args.ModelProfileID == "" && r.config.Profiles != nil {
		profile, ok, err := r.config.Profiles.ActiveProfile(executionCtx)
		if err != nil {
			return StartResponse{}, err
		}
		if ok {
			args.ModelProfileID = profile.ID
		}
	}
	if args.Source == "" && r.config.Profiles != nil {
		r.config.Profiles.ConfirmUse(executionCtx, args.ModelProfileID)
	}
	jobID := r.config.NewID()
	if strings.TrimSpace(jobID) == "" {
		return StartResponse{}, msg.New("AI job ID is empty")
	}
	if err := r.reserveJobID(jobID); err != nil {
		return StartResponse{}, err
	}
	jobContext, cancel := context.WithCancel(context.WithoutCancel(executionCtx))
	jobContext = tools.WithNotifyOwner(jobContext, ownerID)
	deliveryContext, forceCancel := context.WithCancel(context.WithoutCancel(jobContext))
	stream, err := factory(ctx, args.ChannelID, jobID)
	if err != nil {
		r.releaseJobID(jobID)
		cancel()
		forceCancel()
		return StartResponse{}, err
	}
	if stream == nil {
		r.releaseJobID(jobID)
		cancel()
		forceCancel()
		return StartResponse{}, msg.New("AI event stream is empty")
	}

	unlock := r.lockConversation(conversationID)
	defer unlock()
	if persisted {
		busy, busyErr := r.conversationBusy(executionCtx, conversationID)
		if busyErr == nil && busy {
			busyErr = ErrConversationRunBusy
		}
		if busyErr != nil {
			r.releaseJobID(jobID)
			cancel()
			forceCancel()
			_ = stream.Close()
			return StartResponse{}, busyErr
		}
	}
	if err := r.store.MsgInsert(executionCtx, conversationID, "user", userMessageRow(args, jobID), nil, nil); err != nil {
		r.releaseJobID(jobID)
		cancel()
		forceCancel()
		_ = stream.Close()
		return StartResponse{}, err
	}
	if r.runs != nil {
		if err := r.runs.RunInsert(executionCtx, store.RunRow{ID: jobID, ConversationID: conversationID, Status: store.RunStatusRunning, PlanMode: args.PlanMode, Source: args.Source, ProfileID: r.profileIDFor(executionCtx, args), Privacy: string(args.Privacy)}); err != nil {
			r.releaseJobID(jobID)
			cancel()
			forceCancel()
			_ = stream.Close()
			return StartResponse{}, err
		}
	}
	downstream := newSwitchableStream(stream)
	stream = r.wrapStream(downstream, jobID)
	current := &job{id: jobID, ownerID: ownerID, args: args, ctx: jobContext, cancel: cancel, deliveryCtx: deliveryContext, forceCancel: forceCancel, stream: stream, downstream: downstream, memory: r.conversationMemory(ownerID, conversationID, args.Scope), steer: steer.NewQueue(r.config.MaxPendingSteers), running: true, cancelSync: newCancelSync(), doneCh: make(chan struct{})}
	current.capture = r.newJobCapture(jobContext, jobID, conversationID)
	r.mu.Lock()
	if r.closed || r.jobs[jobID] != nil {
		r.mu.Unlock()
		r.releaseJobID(jobID)
		cancel()
		forceCancel()
		_ = stream.Close()
		if r.runs != nil {
			_ = r.runs.RunDelete(ctx, jobID)
		}
		return StartResponse{}, msg.New("AI runner is closed or the job ID is duplicated")
	}
	r.jobs[jobID] = current
	r.wg.Add(1)
	r.mu.Unlock()
	if _, err := r.hitl.RegisterRun(jobContext, jobID, jobID); err != nil {
		r.mu.Lock()
		if r.jobs[jobID] == current {
			delete(r.jobs, jobID)
		}
		r.wg.Done()
		r.mu.Unlock()
		cancel()
		forceCancel()
		_ = stream.Close()
		r.releaseJobID(jobID)
		if r.runs != nil {
			_ = r.runs.RunDelete(ctx, jobID)
		}
		return StartResponse{}, err
	}
	go r.watchHITL(current)
	go r.runJob(current)
	// Registered first and asked again after: a CancelOwner in between found nothing to cancel.
	if err := r.refuseOwner(ctx, ownerID); err != nil {
		_ = r.CancelContext(WithOpenAccess(ctx), jobID)
		return StartResponse{}, err
	}
	return StartResponse{JobID: jobID, ConversationID: conversationID}, nil
}

func decodedImageSize(image string) (int, error) {
	encoded := image
	if index := strings.Index(image, ";base64,"); index >= 0 {
		if !strings.HasPrefix(image, "data:image/") {
			return 0, errors.New("invalid image data URI")
		}
		encoded = image[index+8:]
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return len(decoded), err
}

var cancelTestHook func()

func (r *Runner) Wait(ctx context.Context, jobID string) error {
	r.mu.Lock()
	current := r.jobs[jobID]
	r.mu.Unlock()
	if current != nil {
		select {
		case <-current.doneCh:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if r.runs == nil {
		return ErrJobNotFound
	}
	row, err := r.runs.RunGet(ctx, jobID)
	if err != nil {
		return err
	}
	if row.FinishedAt == nil {
		return ErrJobNotFound
	}
	return nil
}

func (r *Runner) Cancel(jobID string) error {
	return r.CancelContext(WithOpenAccess(context.Background()), jobID)
}

func (r *Runner) CancelContext(ctx context.Context, jobID string) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrJobNotFound
	}
	current := r.jobs[jobID]
	r.mu.Unlock()
	if err := r.authorizeJob(ctx, jobID, current); err != nil {
		return err
	}
	if current == nil {
		if snapshot, err := r.hitl.Snapshot(jobID); err == nil && snapshot.Terminal == nil {
			_, err := r.hitl.Cancel(jobID)
			return err
		}
		return ErrJobNotFound
	}
	current.cancelSync.markStarted()
	current.cancel()
	current.pendingMu.Lock()
	running := current.running
	cancelFn := current.cancelFn
	current.pendingMu.Unlock()
	if cancelFn != nil && running {
		_, _ = cancelFn(adk.WithAgentCancelMode(adk.CancelImmediate))
	}
	watched := false
	if done, err := r.hitl.Done(jobID); err == nil {
		watched = true
		go func() {
			<-done
			current.cancelSync.markRecorded()
		}()
	}
	err := r.cancelRun(jobID)
	if !watched {
		current.cancelSync.markRecorded()
	}
	if cancelTestHook != nil {
		cancelTestHook()
	}
	if !running {
		r.complete(current, "", 0, usage.Usage{}, context.Canceled)
	}
	return err
}

func (r *Runner) refuseOwner(ctx context.Context, ownerID string) error {
	if r.config.RefuseOwner == nil || ownerID == "" {
		return nil
	}
	return r.config.RefuseOwner(ctx, ownerID)
}

// CancelOwner cancels the account's runs, those waiting for a confirmation included, and waits for them until ctx
// ends. It returns how many are left.
func (r *Runner) CancelOwner(ctx context.Context, ownerID string) int {
	if ownerID == "" {
		return 0
	}
	r.mu.Lock()
	var owned []*job
	for _, current := range r.jobs {
		if current.ownerID == ownerID {
			owned = append(owned, current)
		}
	}
	r.mu.Unlock()
	for _, current := range owned {
		_ = r.CancelContext(WithOpenAccess(ctx), current.id)
	}
	left := 0
	for _, current := range owned {
		select {
		case <-current.doneCh:
		case <-ctx.Done():
			left++
		}
	}
	return left
}

func (r *Runner) Steer(jobID, message string) error {
	return r.SteerContext(WithOpenAccess(context.Background()), jobID, message)
}

func (r *Runner) SteerContext(ctx context.Context, jobID, message string) error {
	if strings.TrimSpace(message) == "" {
		return msg.New("AI supplementary instructions cannot be empty")
	}
	r.mu.Lock()
	current := r.jobs[jobID]
	r.mu.Unlock()
	if current == nil {
		return ErrJobNotFound
	}
	if err := r.authorizeJob(ctx, jobID, current); err != nil {
		return err
	}
	if current.ctx.Err() != nil {
		return ErrJobNotFound
	}
	// The row is saved when the model receives the instruction (see
	// deliverSteers), so an instruction reported as dropped never reaches
	// later runs or the reloaded conversation.
	if err := current.steer.Push(schema.UserMessage(message)); err != nil {
		if errors.Is(err, steer.ErrQueueClosed) {
			return ErrJobNotFound
		}
		return fmt.Errorf("%w: %w", ErrSteerQueueFull, err)
	}
	return nil
}

func (r *Runner) cancelRun(jobID string) error {
	_, err := r.hitl.Cancel(jobID)
	if err == nil || errors.Is(err, hitl.ErrRunNotFound) {
		return nil
	}
	if !errors.Is(err, hitl.ErrRunFinished) {
		return err
	}
	snapshot, snapshotErr := r.hitl.Snapshot(jobID)
	if snapshotErr == nil && snapshot.Terminal != nil {
		return nil
	}
	return err
}

func (r *Runner) Confirm(confirmation Confirmation) error {
	return r.ConfirmStream(context.Background(), confirmation, nil)
}

func (r *Runner) ConfirmStream(ctx context.Context, confirmation Confirmation, factory StreamFactory) error {
	return r.ConfirmStreamContext(WithOpenAccess(ctx), confirmation, factory)
}

func (r *Runner) ConfirmStreamContext(ctx context.Context, confirmation Confirmation, factory StreamFactory) error {
	if confirmation.CallID == "" || confirmation.Nonce == "" {
		return ErrInvalidConfirmation
	}
	switch confirmation.Decision {
	case "allow", "allow_session", "allow_persistent", "deny":
	default:
		return ErrInvalidConfirmation
	}
	current := r.lookupJob(confirmation.JobID)
	if err := r.authorizeJob(ctx, confirmation.JobID, current); err != nil {
		return err
	}
	restoredNow := false
	if current == nil {
		restored, err := r.restoreJob(ctx, confirmation.JobID, factory)
		if err != nil {
			return restoreJobError(err)
		}
		current = restored
		restoredNow = true
	}
	if current.ctx.Err() != nil {
		return ErrJobNotFound
	}
	request, err := r.pendingInterrupt(current.id, confirmation.CallID, confirmation.Nonce, hitl.KindConfirm)
	if err != nil {
		return err
	}
	if !restoredNow {
		r.switchJobStream(ctx, current, factory)
	}
	answer := hitl.Answer{
		ID:               r.config.NewID(),
		RunID:            current.id,
		RequestID:        request.ID,
		CheckpointID:     request.CheckpointID,
		TargetID:         request.TargetID,
		CallID:           request.CallID,
		Nonce:            confirmation.Nonce,
		Parameters:       request.Parameters,
		Decision:         hitl.Decision(confirmation.Decision),
		EnvironmentNames: confirmation.EnvironmentNames,
	}
	return r.resumeWithAnswer(current, answer, confirmation.Decision)
}

func (r *Runner) Answer(answer Answer) error {
	return r.AnswerStream(context.Background(), answer, nil)
}

func (r *Runner) AnswerStream(ctx context.Context, answer Answer, factory StreamFactory) error {
	return r.AnswerStreamContext(WithOpenAccess(ctx), answer, factory)
}

func (r *Runner) AnswerStreamContext(ctx context.Context, answer Answer, factory StreamFactory) error {
	if answer.CallID == "" || answer.Nonce == "" || strings.TrimSpace(answer.Text) == "" {
		return ErrInvalidConfirmation
	}
	current := r.lookupJob(answer.JobID)
	if err := r.authorizeJob(ctx, answer.JobID, current); err != nil {
		return err
	}
	restoredNow := false
	if current == nil {
		restored, err := r.restoreJob(ctx, answer.JobID, factory)
		if err != nil {
			return restoreJobError(err)
		}
		current = restored
		restoredNow = true
	}
	if current.ctx.Err() != nil {
		return ErrJobNotFound
	}
	request, err := r.pendingInterrupt(current.id, answer.CallID, answer.Nonce, hitl.KindQuestion)
	if err != nil {
		return err
	}
	if !restoredNow {
		r.switchJobStream(ctx, current, factory)
	}
	hitlAnswer := hitl.Answer{
		ID:           r.config.NewID(),
		RunID:        current.id,
		RequestID:    request.ID,
		CheckpointID: request.CheckpointID,
		TargetID:     request.TargetID,
		CallID:       request.CallID,
		Nonce:        answer.Nonce,
		Parameters:   request.Parameters,
		Text:         answer.Text,
	}
	return r.resumeWithAnswer(current, hitlAnswer, interactionAnswered)
}

func (r *Runner) authorizeJob(ctx context.Context, jobID string, current *job) error {
	if !r.config.ServerMode || openAccessFromContext(ctx) {
		return nil
	}
	requester, ok := ipc.UserIDFromContext(ctx)
	if !ok {
		return ErrJobForbidden
	}
	ownerID := ""
	if current != nil {
		ownerID = current.ownerID
	} else {
		if r.runs == nil {
			return ErrJobNotFound
		}
		row, err := r.runs.RunGet(store.WithAIHistoryInternalAccess(ipc.WithUserID(ctx, "")), jobID)
		if err != nil {
			return ErrJobNotFound
		}
		ownerID = row.OwnerID
	}
	if ownerID == "" || ownerID != requester {
		return ErrJobForbidden
	}
	return nil
}

func (r *Runner) lookupJob(jobID string) *job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.jobs[jobID]
}

func (r *Runner) lockConversation(conversationID string) func() {
	value, _ := r.conversationLocks.LoadOrStore(conversationID, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

func (r *Runner) pendingInterrupt(jobID, callID, nonce string, kind hitl.Kind) (hitl.Interrupt, error) {
	snapshot, err := r.hitl.Snapshot(jobID)
	if err != nil {
		return hitl.Interrupt{}, mapResumeError(err)
	}
	for _, pending := range snapshot.Pending {
		if pending.CallID == callID && pending.Kind == kind && subtle.ConstantTimeCompare([]byte(pending.Nonce), []byte(nonce)) == 1 {
			return pending, nil
		}
	}
	return hitl.Interrupt{}, msg.Errorf("%w: no pending confirmation request matches this call", ErrConfirmationStale)
}

// switchJobStream moves a live job's delivery to the channel of the client
// that answers, so a panel reopened after the run started receives the
// resumed events. Events already sent stay in the journal for catch-up.
func (r *Runner) switchJobStream(ctx context.Context, current *job, factory StreamFactory) {
	if factory == nil || current.downstream == nil {
		return
	}
	opened, err := factory(ctx, "", current.id)
	if err != nil {
		slog.Warn("Failed to switch the AI event stream; keeping the original stream", "job", current.id, "error", err)
		return
	}
	if opened != nil {
		current.downstream.Switch(opened)
	}
}

func (r *Runner) resumeWithAnswer(current *job, answer hitl.Answer, decision string) error {
	current.pendingMu.Lock()
	if current.ctx.Err() != nil || current.eino == nil || current.eino.runner == nil {
		current.pendingMu.Unlock()
		return ErrJobNotFound
	}
	resumer := current.eino.runner
	_, iterator, err := r.hitl.Resume(current.ctx, resumer, answer)
	if err != nil {
		current.pendingMu.Unlock()
		return mapResumeError(err)
	}
	// The resumed consumer emits the resolution before the tool's own events;
	// emitting here could block the answering request behind a slow stream.
	current.queueResolved(answer.CallID, decision)
	r.updateRunStatus(current, store.RunStatusRunning)
	if current.running {
		current.resumeIterator = iterator
		current.pendingMu.Unlock()
		return nil
	}
	current.running = true
	current.pendingMu.Unlock()
	go r.consumeResumed(current, iterator)
	return nil
}

func mapResumeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hitl.ErrRunFinished), errors.Is(err, hitl.ErrRunNotFound), errors.Is(err, hitl.ErrManagerClosed):
		return fmt.Errorf("%w: %w", ErrJobNotFound, err)
	case errors.Is(err, hitl.ErrInvalidArgument):
		return fmt.Errorf("%w: %w", ErrInvalidConfirmation, err)
	case errors.Is(err, hitl.ErrEnvironmentNamesMismatch):
		return fmt.Errorf("%w: %w", ErrInvalidConfirmation, err)
	default:
		return fmt.Errorf("%w: %w", ErrConfirmationStale, err)
	}
}

func (r *Runner) HITLSnapshot(jobID string) (hitl.Snapshot, error) {
	return r.hitl.Snapshot(jobID)
}

func (r *Runner) HITLSnapshotContext(ctx context.Context, jobID string) (hitl.Snapshot, error) {
	if err := r.authorizeHITLRead(ctx, jobID); err != nil {
		return hitl.Snapshot{}, err
	}
	return r.HITLSnapshot(jobID)
}

func (r *Runner) HITLEvents(jobID string, after uint64) ([]hitl.Event, error) {
	return r.hitl.Events(jobID, after)
}

func (r *Runner) HITLEventsContext(ctx context.Context, jobID string, after uint64) ([]hitl.Event, error) {
	if err := r.authorizeHITLRead(ctx, jobID); err != nil {
		return nil, err
	}
	return r.HITLEvents(jobID, after)
}

func (r *Runner) authorizeHITLRead(ctx context.Context, jobID string) error {
	if r.runs == nil {
		if r.config.ServerMode {
			return ErrJobNotFound
		}
		return nil
	}
	_, err := r.runs.RunGet(ctx, jobID)
	return err
}

func (r *Runner) complete(current *job, answer string, turns int, total usage.Usage, terminalErr error) {
	current.completeOnce.Do(func() {
		r.emitQueuedResolved(current)
		r.reportSteerLeftover(current)
		if closeErr := r.closeSubagents(current); closeErr != nil {
			terminalErr = errors.Join(terminalErr, closeErr)
		}
		current.cancelSync.waitRecorded()
		shutdown := terminalErr != nil && current.shutdown.Load()
		if shutdown {
			terminalErr = errRunShutdown
		}
		terminal, _ := r.hitl.FinishError(current.id, terminalErr)
		if !shutdown && terminal.Reason == hitl.TerminalCanceled && !isCancellation(terminalErr) {
			terminalErr = errors.Join(context.Canceled, terminalErr)
		}
		if terminalErr != nil && !isCancellation(terminalErr) {
			status, _ := provider.ErrorDetail(terminalErr)
			slog.Warn("ai run failed", "job", current.id, "class", string(provider.ClassifyError(terminalErr)),
				"status", status, "error", tools.RedactText(terminalErr.Error()))
		}
		if terminalErr != nil {
			// Saved before the status and terminal event, so the row is in
			// place when a client sees the run end and reloads.
			r.persistPartialAnswer(current)
		}
		var statusErr error
		if err := current.finish(answer, turns, total, terminalErr, func() {
			statusErr = r.finishRun(current, answer, turns, total, terminalErr, terminal)
			current.settled.Store(true)
		}); err != nil {
			slog.Warn("Failed to handle the AI termination event", "job", current.id, "error", err)
		}
		if statusErr != nil {
			slog.Warn("Failed to write the AI run completed state", "job", current.id, "error", statusErr)
		}
		r.maybeGenerateConversationTitle(current)
		r.cleanup(current)
	})
}

func (r *Runner) closeSubagents(current *job) error {
	current.pendingMu.Lock()
	current.completed = true
	manager := current.subagents
	current.pendingMu.Unlock()
	if manager == nil {
		return nil
	}
	return manager.Close()
}

func (r *Runner) profileIDFor(ctx context.Context, args ChatArgs) string {
	if args.ModelProfileID != "" {
		return args.ModelProfileID
	}
	if r.config.Profiles != nil {
		if profile, ok, err := r.config.Profiles.ActiveProfile(ctx); err == nil && ok {
			return profile.ID
		}
	}
	return ""
}

func isCancellation(err error) bool {
	var cancelErr *adk.CancelError
	var streamCanceled *adk.StreamCanceledError
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &cancelErr) || errors.As(err, &streamCanceled)
}

func (r *Runner) finishRun(current *job, answer string, turns int, total usage.Usage, terminalErr error, terminal hitl.Event) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(current.ctx), 5*time.Second)
	defer cancel()
	r.recordRunAnswer(current, answer)
	r.sealJobCapture(ctx, current)
	if r.runs == nil {
		return nil
	}
	status := store.RunStatusCompleted
	message := ""
	if errors.Is(terminalErr, errRunShutdown) {
		status = store.RunStatusInterrupted
		message = terminalErr.Error()
	} else if terminalErr != nil {
		message = terminalErr.Error()
		switch terminal.Reason {
		case hitl.TerminalCanceled:
			status = store.RunStatusCanceled
		case hitl.TerminalExpired:
			status = store.RunStatusExpired
		case hitl.TerminalFailed:
			if isCancellation(terminalErr) {
				status = store.RunStatusCanceled
			} else {
				status = store.RunStatusFailed
			}
		default:
			if isCancellation(terminalErr) {
				status = store.RunStatusCanceled
			} else {
				status = store.RunStatusFailed
			}
		}
	}
	// The finish only applies to an unfinished row, so a retry after a
	// transient write failure cannot overwrite a later state.
	var err error
	for attempt := 0; attempt < len(runFinishRetryDelays)+1; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(runFinishRetryDelays[attempt-1])
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return errors.Join(err, ctx.Err())
			}
		}
		err = r.runs.RunFinishUsage(ctx, current.id, status, answer, message, turns,
			usage.SaturatingInt64(total.PromptTokens), usage.SaturatingInt64(total.CompletionTokens),
			usage.SaturatingInt64(total.CacheCreationTokens), usage.SaturatingInt64(uint64(max(total.LatencyMS, 0))))
		if err == nil || isNotFound(err) {
			return err
		}
	}
	return err
}

var runFinishRetryDelays = []time.Duration{100 * time.Millisecond, 400 * time.Millisecond, time.Second}

func isNotFound(err error) bool {
	var appErr *ipc.Error
	return errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound
}

func (r *Runner) updateRunStatus(current *job, status string) {
	if r.runs == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(current.ctx), 5*time.Second)
	defer cancel()
	_ = r.runs.RunUpdateStatus(ctx, current.id, status)
}

func (r *Runner) wrapStream(stream Stream, jobID string) Stream {
	if r.runs != nil {
		return WithRunJournal(stream, r.runs, jobID)
	}
	return WithEventSequence(stream)
}

func (r *Runner) reportSteerLeftover(current *job) {
	r.reportDroppedSteers(current, current.steer.Close())
}

// reportDroppedSteers tells the client which instructions never reached the
// model; they were never saved, so later runs do not see them either.
func (r *Runner) reportDroppedSteers(current *job, leftover []*schema.Message) {
	if len(leftover) == 0 {
		return
	}
	parent := current.deliveryCtx
	if parent == nil {
		parent = context.WithoutCancel(current.ctx)
	}

	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	for _, message := range leftover {
		_ = current.emit(ctx, Event{Type: "steerDropped", Text: message.Content})
	}
}

func (r *Runner) cleanup(current *job) {
	current.cancel()
	r.releaseJobID(current.id)
	if current.forceCancel != nil {
		current.forceCancel()
	}
	if r.config.Tools != nil {
		r.config.Tools.Release(current.id)
	}
	if deleter, ok := r.checkpoints.(adk.CheckPointDeleter); ok {
		_ = deleter.Delete(context.Background(), current.id)
	}
	// Unregister before signalling done, so a Wait that returns never sees the
	// job still registered; a later Wait falls back to the finished run row.
	r.mu.Lock()
	if r.jobs[current.id] == current {
		delete(r.jobs, current.id)
	}
	r.mu.Unlock()
	current.markDone()
	r.wg.Done()
}

func (r *Runner) Close() error {
	return r.CloseContext(context.Background())
}

func (r *Runner) CloseContext(ctx context.Context) error {
	r.mu.Lock()
	if r.closed {
		drain := r.drainDone
		r.mu.Unlock()
		select {
		case <-drain:
			return r.shutdownError()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.closed = true
	r.drainDone = make(chan struct{})
	jobs := make([]*job, 0, len(r.jobs))
	for _, current := range r.jobs {
		jobs = append(jobs, current)
	}
	r.mu.Unlock()
	if r.closeCancel != nil {
		r.closeCancel()
	}
	for _, current := range jobs {
		running, cancelFn := current.state()
		if !running {
			r.parkForShutdown(current)
			continue
		}
		current.shutdown.Store(true)
		current.cancelSync.markStarted()
		if current.forceCancel != nil {
			current.forceCancel()
		}
		current.cancel()
		if cancelFn != nil {
			_, _ = cancelFn(adk.WithAgentCancelMode(adk.CancelImmediate))
		}
		watched := false
		if done, err := r.hitl.Done(current.id); err == nil {
			watched = true
			go func() {
				<-done
				current.cancelSync.markRecorded()
			}()
		}
		_, _ = r.hitl.Cancel(current.id)
		if !watched {
			current.cancelSync.markRecorded()
		}
	}
	if err := r.hitl.Close(); err != nil {
		r.appendShutdownErr(err)
	}
	go func() {
		r.wg.Wait()
		if r.config.Memory != nil {
			if err := r.config.Memory.Close(); err != nil {
				r.appendShutdownErr(err)
			}
		}
		close(r.drainDone)
	}()

	select {
	case <-r.drainDone:
		return r.shutdownError()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runner) Drain() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drainDone
}

func (r *Runner) appendShutdownErr(err error) {
	if err == nil {
		return
	}
	r.mu.Lock()
	r.shutdownErrs = append(r.shutdownErrs, err)
	r.mu.Unlock()
}

func (r *Runner) shutdownError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(r.shutdownErrs...)
}

// userMessageRow is the stored user row of a run. A run started by a
// terminal event records that source, so the panel shows its fixed trigger
// note as a system notice rather than as something the user typed.
func userMessageRow(args ChatArgs, jobID string) map[string]any {
	row := map[string]any{"role": "user", "content": args.Message, "imageCount": len(args.Images), "jobId": jobID}
	if args.Source != "" {
		row["source"] = args.Source
	}
	if args.TriggerName != "" {
		row["triggerName"] = args.TriggerName
	}
	if args.TriggerAt > 0 {
		row["triggerAt"] = args.TriggerAt
	}
	return row
}

// conversationLastProfile returns the profile of the conversation's most
// recent run, or "" when there is none or the profile no longer exists.
func (r *Runner) conversationLastProfile(ctx context.Context, conversationID string) string {
	// Subagent runs share the conversation but use their own profile, so the
	// latest conversation turn is the newest run of any other source.
	rows, err := r.runs.RunList(ctx, conversationID, 20)
	if err != nil {
		return ""
	}
	for _, row := range rows {
		if row.Source == "subagent" {
			continue
		}
		if row.ProfileID == "" {
			return ""
		}
		if _, ok, err := r.config.Profiles.Profile(ctx, row.ProfileID); err != nil || !ok {
			return ""
		}
		return row.ProfileID
	}
	return ""
}

// Package localhelper keeps the supervisor helper of this machine available
// for local terminals. The helper is this application's own executable started
// with the supervisor-helper command, detached so that quitting the app never
// ends a local terminal. A helper is started only when a durable local
// terminal needs one; one that is already running is used as it is, even when
// another build started it. The package never stops a helper that runs
// sessions without the user's consent, and it stops respawning a helper that
// keeps exiting right after it starts.
package localhelper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

// State is the lifecycle state of the local helper.
type State string

const (
	// StateDisabled means this build or mode has no local helper.
	StateDisabled State = "disabled"
	// StateIdle means no helper runs; one starts with the first durable local
	// terminal. No local terminal of an earlier run can be alive.
	StateIdle     State = "idle"
	StateStarting State = "starting"
	// StateReady means a helper of this protocol serves local terminals. It
	// may come from another build (UpdateAvailable).
	StateReady State = "ready"
	// StateFailed means the helper cannot start, or kept exiting right after
	// it started and respawning stopped.
	StateFailed State = "failed"
)

// Status is the user-visible state of the local helper.
type Status struct {
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
	// UpdateAvailable marks a ready helper from another build. It keeps
	// serving; a restart onto this build needs consent.
	UpdateAvailable bool `json:"updateAvailable,omitempty"`
	// ActiveSessions counts the PTY and exec sessions a restart would end;
	// ActivityKnown is false when the helper did not report them.
	ActiveSessions int  `json:"activeSessions,omitempty"`
	ActivityKnown  bool `json:"activityKnown,omitempty"`
	// HelperProtocol and HelperVersion describe a helper of another build.
	HelperProtocol int    `json:"helperProtocol,omitempty"`
	HelperVersion  string `json:"helperVersion,omitempty"`
	// ConsentToken names the exact helper and session count a restart was
	// approved for.
	ConsentToken string `json:"consentToken,omitempty"`
	// Warning is set when the helper runs but may not outlive the app.
	Warning string `json:"warning,omitempty"`
	// Unreachable marks a failed state where the helper still runs but
	// answers on no endpoint. ActiveSessions then counts the terminals its
	// registry records as running, and UnreachableToken names the process
	// and that count for EndUnreachable.
	Unreachable      bool   `json:"unreachable,omitempty"`
	UnreachableToken string `json:"unreachableToken,omitempty"`
}

// Restart outcomes reported to callers of Restart.
var (
	ErrNotOutdated   = errors.New("the local helper does not need a restart")
	ErrStaleConsent  = errors.New("the local helper changed since the restart was approved")
	ErrNotSupported  = errors.New("this build has no local helper")
	ErrServiceClosed = errors.New("the local helper service is closed")
	// ErrNotRunning is returned for existing terminals when no helper runs,
	// so none of them can be alive.
	ErrNotRunning = fmt.Errorf("%w: no local helper is running", durable.ErrUnavailable)
)

// UnavailableError explains why local terminals cannot be durable right now.
type UnavailableError struct {
	Status Status
}

func (e *UnavailableError) Error() string {
	if e.Status.Reason != "" {
		return e.Status.Reason
	}
	return msg.T("The local persistent terminal component is unavailable")
}

func (e *UnavailableError) Unwrap() error { return durable.ErrUnavailable }

// Starting reports a helper that is still starting rather than unavailable.
func (e *UnavailableError) Starting() bool { return e.Status.State == StateStarting }

// Config configures the local helper service.
type Config struct {
	// StateDir is the helper state directory; it names the helper endpoint.
	StateDir string
	// Executable is the binary started as the helper; empty means this one.
	Executable string
	Limits     supervisor.Limits
	Logger     *slog.Logger
	// OnChange is called after every status change, outside any lock.
	OnChange func(Status)
	// StateRules, when set, are pushed to the helper when it becomes ready
	// and after every hello that finds another revision.
	StateRules supervisor.StateRuleSource

	// QuickExit is how soon after becoming ready an exit counts as a crash.
	QuickExit time.Duration
	// BreakerThreshold is how many quick exits in a row stop respawning.
	BreakerThreshold int
	// Backoff is the wait before each respawn; the last entry repeats.
	Backoff []time.Duration
	// PollInterval is how often a helper this process did not spawn, or one
	// of another build, is checked.
	PollInterval time.Duration

	connect func(context.Context, supervisor.HelperConfig) (helperHandle, error)
	inspect func(context.Context, string) (supervisor.RunningHelper, error)
	stop    func(context.Context, string, supervisor.RunningHelper) error
	// stopUnreachable ends an unreachable helper a consent token names.
	stopUnreachable func(context.Context, string, string) error
	selfDigest      func() (string, error)
	// selfVersion is this build's release; a helper of a newer release is never offered a replacement.
	selfVersion func() string
	selfCommit  func() string
	now         func() time.Time
}

// helperHandle is the part of *supervisor.Helper the lifecycle uses.
type helperHandle interface {
	Client() *supervisor.Client
	Exited() <-chan struct{}
	Spawned() bool
	PID() int
	JobBound() bool
}

func connectHelper(ctx context.Context, config supervisor.HelperConfig) (helperHandle, error) {
	helper, err := supervisor.ConnectHelper(ctx, config)
	if err != nil {
		return nil, err
	}
	return helper, nil
}

// Service runs the local helper lifecycle in one goroutine.
type Service struct {
	config Config

	mu       sync.Mutex
	status   Status
	provider *supervisor.RemoteProvider
	// syncs tracks state rule pushes started when a helper became ready.
	syncs   sync.WaitGroup
	changed chan struct{}
	// wanted is set when a durable local terminal asked for a helper.
	wanted bool
	// checked is closed once the first inspection decided the state.
	checked chan struct{}

	ensure   chan struct{}
	requests chan request
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	start    sync.Once
	started  bool

	// refusedReplace is the consent token of the last idle helper that could
	// not be replaced automatically; it is not tried again while unchanged.
	// Only the run goroutine reads or writes it.
	refusedReplace string
}

type requestKind int

const (
	requestRestart requestKind = iota
	requestRetry
	requestEndUnreachable
)

type request struct {
	kind  requestKind
	token string
	reply chan error
}

// New returns a stopped service. Start, or the first provider request,
// launches the lifecycle.
func New(config Config) *Service {
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	if config.QuickExit <= 0 {
		config.QuickExit = 10 * time.Second
	}
	if config.BreakerThreshold <= 0 {
		config.BreakerThreshold = 3
	}
	if len(config.Backoff) == 0 {
		config.Backoff = []time.Duration{500 * time.Millisecond, 2 * time.Second, 5 * time.Second}
	}
	if config.PollInterval <= 0 {
		config.PollInterval = 5 * time.Second
	}
	if config.connect == nil {
		config.connect = connectHelper
	}
	if config.inspect == nil {
		config.inspect = supervisor.InspectHelper
	}
	if config.stop == nil {
		config.stop = supervisor.StopHelper
	}
	if config.stopUnreachable == nil {
		config.stopUnreachable = supervisor.StopUnreachableHelper
	}
	if config.selfDigest == nil {
		config.selfDigest = selfDigest
	}
	if config.selfVersion == nil {
		config.selfVersion = func() string { return version.Version }
	}
	if config.selfCommit == nil {
		config.selfCommit = func() string { return version.Commit }
	}
	if config.now == nil {
		config.now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	initial := Status{State: StateIdle}
	if !Supported || config.StateDir == "" {
		initial = Status{State: StateDisabled, Reason: msg.T("This platform has no local persistent terminal component")}
	}
	service := &Service{
		config:   config,
		status:   initial,
		changed:  make(chan struct{}),
		checked:  make(chan struct{}),
		ensure:   make(chan struct{}, 1),
		requests: make(chan request),
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	return service
}

func (s *Service) dir() string { return s.config.StateDir }

// selfDigest hashes this executable once; the app binary does not change while it runs.
var selfDigest = sync.OnceValues(func() (string, error) {
	metadata, err := supervisor.CurrentRuntimeMetadata()
	if err != nil {
		return "", err
	}
	return metadata.SHA256, nil
})

// Start launches the lifecycle goroutine and returns at once. It attaches to
// a helper that already runs, so terminals of an earlier run stay listable,
// but spawns none until a durable local terminal needs one.
func (s *Service) Start() {
	s.mu.Lock()
	disabled := s.status.State == StateDisabled
	s.mu.Unlock()
	if disabled {
		return
	}
	s.start.Do(func() {
		s.mu.Lock()
		s.started = true
		s.mu.Unlock()
		go s.run()
	})
}

// Close stops the lifecycle. It never stops the helper or its sessions.
func (s *Service) Close() {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	s.cancel()
	if started {
		<-s.done
	}
	s.syncs.Wait()
}

// StateDir returns the helper state directory, which names its endpoint.
func (s *Service) StateDir() string { return s.dir() }

// Status returns the current status.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// stateRulesSyncTimeout bounds one state rule push to the local helper.
const stateRulesSyncTimeout = 5 * time.Second

// SyncStateRules pushes the current state rules to the running helper now.
// Without a ready helper it does nothing: the rules are pushed when one
// becomes ready.
func (s *Service) SyncStateRules(ctx context.Context) error {
	s.mu.Lock()
	provider := s.provider
	ready := s.status.State == StateReady
	s.mu.Unlock()
	if !ready || provider == nil {
		return nil
	}
	return provider.SyncStateRules(ctx)
}

// Provider returns the durable provider of a ready helper, or an
// *UnavailableError that explains why there is none.
func (s *Service) Provider() (base.DurableProvider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.State == StateReady && s.provider != nil {
		return s.provider, nil
	}
	return nil, &UnavailableError{Status: s.status}
}

func (s *Service) existingProvider() (base.DurableProvider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.State == StateReady && s.provider != nil {
		return s.provider, nil
	}
	if s.status.State == StateIdle {
		return nil, ErrNotRunning
	}
	return nil, &UnavailableError{Status: s.status}
}

// WaitExisting returns the provider for listing, attaching to and ending
// terminals that already exist. It never starts a helper: with none running
// it returns ErrNotRunning, as no earlier terminal can be alive.
func (s *Service) WaitExisting(ctx context.Context, limit time.Duration) (base.DurableProvider, error) {
	s.Start()
	return s.wait(ctx, limit, false, s.existingProvider)
}

// WaitReady returns the provider for a new durable local terminal. It starts
// a helper when none runs and waits up to limit while it is starting; other
// states return at once with an *UnavailableError.
func (s *Service) WaitReady(ctx context.Context, limit time.Duration) (base.DurableProvider, error) {
	s.Start()
	s.mu.Lock()
	if s.status.State == StateDisabled {
		s.mu.Unlock()
		return nil, &UnavailableError{Status: s.status}
	}
	s.wanted = true
	s.mu.Unlock()
	select {
	case s.ensure <- struct{}{}:
	default:
	}
	return s.wait(ctx, limit, true, s.Provider)
}

func (s *Service) wait(ctx context.Context, limit time.Duration, wanted bool, provider func() (base.DurableProvider, error)) (base.DurableProvider, error) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		s.mu.Lock()
		status, changed := s.status, s.changed
		s.mu.Unlock()
		state := status.State
		pending := state == StateStarting || wanted && state == StateIdle
		select {
		case <-s.checked:
		default:
			if state != StateDisabled {
				pending = true
			}
		}
		if !pending {
			p, err := provider()
			if err != nil {
				select {
				case <-changed:
					// The status moved on after the snapshot (a helper switch),
					// so the error describes a state that no longer holds.
					continue
				default:
				}
			}
			return p, err
		}
		select {
		case <-changed:
		case <-s.checked:
		case <-timer.C:
			select {
			case <-s.checked:
			default:
				// Not inspected yet: never answer "no helper" for a helper
				// that may still turn out to run.
				return nil, &UnavailableError{Status: Status{State: StateStarting, Reason: msg.T("Checking the local persistent terminal component")}}
			}
			if wanted && state == StateIdle {
				return nil, &UnavailableError{Status: Status{State: StateStarting, Reason: msg.T("The local persistent terminal component is starting")}}
			}
			return provider()
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

// Restart replaces a helper of another build, ending its sessions. token
// must be the ConsentToken the user saw; a helper that changed since, or runs
// more sessions now, is refused.
func (s *Service) Restart(ctx context.Context, token string) error {
	return s.send(ctx, request{kind: requestRestart, token: token})
}

// EndUnreachable ends a helper that runs but answers on no endpoint, with
// every terminal in it, and starts a new one. token must be the
// UnreachableToken the user saw; a helper that changed, records more running
// terminals, or answers again is refused.
func (s *Service) EndUnreachable(ctx context.Context, token string) error {
	return s.send(ctx, request{kind: requestEndUnreachable, token: token})
}

// Retry clears a failure, including an open crash-loop breaker, and starts
// the helper again.
func (s *Service) Retry(ctx context.Context) error {
	return s.send(ctx, request{kind: requestRetry})
}

func (s *Service) send(ctx context.Context, req request) error {
	s.Start()
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		return ErrNotSupported
	}
	req.reply = make(chan error, 1)
	select {
	case s.requests <- req:
	case <-s.done:
		return ErrServiceClosed
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	select {
	case err := <-req.reply:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (s *Service) setStatus(status Status, provider *supervisor.RemoteProvider) {
	s.mu.Lock()
	if status == s.status && provider == s.provider {
		s.mu.Unlock()
		return
	}
	s.status = status
	s.provider = provider
	close(s.changed)
	s.changed = make(chan struct{})
	onChange := s.config.OnChange
	s.mu.Unlock()
	if onChange != nil {
		onChange(status)
	}
}

func (s *Service) isWanted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wanted
}

func (s *Service) setWanted(wanted bool) {
	s.mu.Lock()
	s.wanted = wanted
	s.mu.Unlock()
}

func (s *Service) markChecked() {
	select {
	case <-s.checked:
	default:
		close(s.checked)
	}
}

func (s *Service) helperExecutable() (string, error) {
	executable := s.config.Executable
	if executable == "" {
		resolved, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("resolve the helper executable: %w", err)
		}
		executable = resolved
	}
	if err := supervisor.PrepareStateDir(s.dir()); err != nil {
		return "", err
	}
	// The standalone helper packaged with this build goes into the state directory's helper store, which every
	// program sharing the directory starts its helper from; the store keeps the newest release.
	if bundled, ok := bundledHelper(executable); ok {
		release, err := bundledRelease(bundled)
		if err == nil {
			path, _, err := supervisor.HelperExecutable(s.dir(), bundled, release)
			if err == nil {
				return path, nil
			}
		}
		s.config.Logger.Warn("helper store unavailable; starting the helper from this executable", "helper", bundled, "error", err)
	}
	staged, err := stageExecutable(s.dir(), executable)
	if err != nil {
		return "", fmt.Errorf("stage the helper executable: %w", err)
	}
	return staged, nil
}

func (s *Service) logPath() string {
	return filepath.Join(s.dir(), "helper.log")
}

// untrustedRecheck is how long an untrusted helper endpoint stays reported
// before the next check; a retry from the user ends the wait early.
const untrustedRecheck = time.Minute

// watchOutcome is how a watched helper stopped serving.
type watchOutcome int

const (
	watchClosed watchOutcome = iota
	// watchExited: the helper went away on its own.
	watchExited
	// watchRestarted: the user approved a restart and this service stopped it.
	watchRestarted
	// watchReplaced: an idle helper of an older release was stopped; the
	// next durable terminal starts this build's helper.
	watchReplaced
	// watchUnreachable: the helper still runs but answers on no endpoint.
	watchUnreachable
)

// run is the single actor that inspects, spawns, watches and replaces the
// helper. quickExits counts consecutive helpers this service spawned that
// exited within QuickExit of becoming ready, or failed to start; exits it
// caused itself and helpers replaced by a peer do not count.
func (s *Service) run() {
	defer close(s.done)
	defer s.markChecked()
	quickExits := 0
	for s.ctx.Err() == nil {
		_, inspectErr := s.config.inspect(s.ctx, s.dir())
		if s.ctx.Err() != nil {
			return
		}
		if errors.Is(inspectErr, supervisor.ErrUntrustedEndpoint) {
			if !s.failUntrusted(inspectErr) {
				return
			}
			continue
		}
		if inspectErr != nil && !errors.Is(inspectErr, supervisor.ErrHelperNotRunning) {
			// Something serves the endpoint but cannot be inspected: a hello
			// that times out, a pid that does not match, a protocol error. Its
			// terminals may be alive, so this is reported, never taken for
			// "no helper", and nothing is spawned beside it.
			s.config.Logger.Warn("local helper cannot be inspected", "error", inspectErr)
			status := Status{State: StateFailed, Reason: msg.Sprintf("The local persistent terminal component did not respond or could not be confirmed. Local persistent terminals cannot be listed or created for now: %s", inspectErr.Error())}
			var unreachable *supervisor.UnreachableHelperError
			if errors.As(inspectErr, &unreachable) {
				// Its socket was removed while it runs terminals. A current
				// helper recreates it within a minute; an older one never
				// does, and only ending it (with consent) recovers.
				status.Unreachable = true
				status.UnreachableToken = unreachable.ConsentToken()
				status.ActiveSessions = unreachable.Sessions
				status.ActivityKnown = unreachable.SessionsKnown
				status.Reason = msg.T("The local persistent terminal component is still running, but its connection endpoint was removed, so its persistent terminals cannot be reached. A current component restores the endpoint within a minute. An older component cannot: end it to use local persistent terminals again, which ends the terminals running in it.")
			}
			s.setStatus(status, nil)
			s.markChecked()
			if !s.pauseFor(s.config.PollInterval) {
				return
			}
			continue
		}
		if inspectErr != nil && !s.isWanted() {
			// Nothing runs and nothing asked for a helper yet.
			s.setStatus(Status{State: StateIdle}, nil)
			s.markChecked()
			if !s.awaitEnsure() {
				return
			}
			continue
		}
		// This start answers every durable request made so far; a stale one
		// must not restart a helper after it exits.
		select {
		case <-s.ensure:
		default:
		}
		s.setStatus(Status{State: StateStarting, Reason: msg.T("The local persistent terminal component is starting")}, nil)
		executable, err := s.helperExecutable()
		var helper helperHandle
		if err == nil {
			// Without a durable terminal asking for one, this only attaches to
			// the helper just inspected; it never spawns one.
			helper, err = s.config.connect(s.ctx, supervisor.HelperConfig{
				StateDir: s.dir(), Executable: executable, Limits: s.config.Limits, NoSpawn: !s.isWanted(), SpawnedBy: supervisor.SpawnedByDesktop,
			})
		}
		if s.ctx.Err() != nil {
			return
		}
		if errors.Is(err, supervisor.ErrHelperNotRunning) {
			// The attach found the helper gone; inspect again, which settles
			// on idle without spawning.
			continue
		}
		if errors.Is(err, supervisor.ErrUntrustedEndpoint) {
			if !s.failUntrusted(err) {
				return
			}
			continue
		}
		if err != nil {
			s.config.Logger.Warn("local helper did not start", "error", err)
			if errors.Is(err, supervisor.ErrStateMismatch) || errors.Is(err, supervisor.ErrProtocol) {
				// Another helper answers: inspect it again after a pause.
				if !s.pause(1) {
					return
				}
				continue
			}
			quickExits++
			if quickExits >= s.config.BreakerThreshold {
				s.setStatus(Status{State: StateFailed, Reason: msg.Sprintf("The local persistent terminal component failed to start %d times in a row; automatic retry was stopped (log: %s): %v", quickExits, s.logPath(), err)}, nil)
				s.markChecked()
				if !s.awaitRetry(nil) {
					return
				}
				quickExits = 0
				continue
			}
			if !s.pause(quickExits) {
				return
			}
			continue
		}
		readyAt := s.config.now()
		outcome := s.watch(helper)
		switch outcome {
		case watchClosed:
			return
		case watchReplaced:
			// The older helper ran nothing and was stopped; this build's
			// helper starts when a durable terminal needs it.
			continue
		case watchUnreachable:
			// It still runs its terminals; inspecting it again reports why
			// they cannot be reached.
			continue
		case watchRestarted:
			// The user restarted it onto this build: start the new one now.
			continue
		}
		lived := s.config.now().Sub(readyAt)
		if helper.Spawned() && lived < s.config.QuickExit && !s.replacedBy(helper) {
			quickExits++
		} else {
			quickExits = 0
		}
		s.config.Logger.Warn("local helper exited", "spawned", helper.Spawned(), "uptime", lived, "quick_exits", quickExits)
		if quickExits >= s.config.BreakerThreshold {
			s.setStatus(Status{State: StateFailed, Reason: msg.Sprintf("The local persistent terminal component exited immediately after starting %d times in a row; automatic restart was stopped (log: %s)", quickExits, s.logPath())}, nil)
			if !s.awaitRetry(nil) {
				return
			}
			quickExits = 0
			continue
		}
		// Its terminals ended with it; the next durable terminal starts a
		// new helper.
		s.setWanted(false)
		if quickExits > 0 {
			// The exited helper's provider must not stay offered as ready
			// while the respawn backoff runs.
			s.setStatus(Status{State: StateStarting, Reason: msg.T("The local persistent terminal component has exited and is restarting")}, nil)
			if !s.pause(quickExits) {
				return
			}
		}
	}
}

// failUntrusted reports an endpoint the current user may not trust. It is not
// recovered automatically and does not count toward the start breaker; the
// service waits for a retry or the poll interval before checking again. It
// returns false when the service is closed.
func (s *Service) failUntrusted(err error) bool {
	s.config.Logger.Warn("local helper endpoint is not trusted", "error", err)
	s.setStatus(Status{State: StateFailed, Reason: msg.Sprintf("The local persistent terminal component is unavailable: %s", err.Error())}, nil)
	s.markChecked()
	return s.pauseFor(untrustedRecheck)
}

// replacedBy reports whether another process now serves the endpoint the
// exited helper served, which is not a crash of that helper.
func (s *Service) replacedBy(helper helperHandle) bool {
	running, err := s.config.inspect(s.ctx, s.dir())
	return err == nil && running.PID != helper.PID()
}

// readyStatus describes a ready helper of this protocol and whether it comes
// from another build, which can be restarted onto this one with consent.
func (s *Service) readyStatus(helper helperHandle, running supervisor.RunningHelper, inspected bool) Status {
	status := Status{State: StateReady}
	if helper.JobBound() {
		status.Warning = msg.T("The local persistent terminal component cannot detach from the Windows job object of the current process, so it may be ended when NexTerm exits")
	}
	if !inspected || running.Runtime == nil {
		return status
	}
	if running.NewerThan(supervisor.RuntimeMetadata{Version: s.config.selfVersion()}) {
		// A newer build's helper is never replaced by this older one.
		return status
	}
	digest, err := s.config.selfDigest()
	if err != nil || digest == running.Runtime.SHA256 {
		return status
	}
	// The agent is another executable of the same release; sharing its helper is not an update.
	local := supervisor.RuntimeMetadata{Version: s.config.selfVersion(), Commit: s.config.selfCommit(), SHA256: digest}
	if !running.StaleAgainst(local) {
		return status
	}
	status.UpdateAvailable = true
	status.ActiveSessions = running.Activity.Total()
	status.ActivityKnown = running.ActivityKnown
	status.HelperProtocol = running.Protocol
	status.HelperVersion = running.Runtime.Version
	status.ConsentToken = consentToken(running)
	version := status.HelperVersion
	if version == "" {
		version = msg.T("Unknown")
	}
	status.Reason = msg.Sprintf("The local persistent terminal component is from a different version (%s) and can be updated. %d sessions are running in it; restarting the component will end these sessions.", version, status.ActiveSessions)
	return status
}

// replaceIdleOlder stops an attached helper that readyStatus offers for an
// update when it runs no session and both it and this build are releases with
// this one the later version, as the agent does with its own helper. A newer,
// equal or dev build is left for the user to restart. stopHelper checks the
// session count again, so a terminal that started since the inspection keeps
// the helper. It reports whether the helper was stopped.
func (s *Service) replaceIdleOlder(status Status, running supervisor.RunningHelper) bool {
	if !status.UpdateAvailable || !status.ActivityKnown || status.ActiveSessions != 0 || running.Runtime == nil ||
		status.ConsentToken == "" || status.ConsentToken == s.refusedReplace {
		return false
	}
	local := supervisor.RuntimeMetadata{Version: s.config.selfVersion(), Commit: s.config.selfCommit()}
	if !supervisor.ReleaseOlder(*running.Runtime, local) {
		return false
	}
	stopped, err := s.restartWith(status.ConsentToken)
	if err != nil {
		if s.ctx.Err() == nil {
			s.refusedReplace = status.ConsentToken
			s.config.Logger.Warn("could not replace an idle local helper of an older release", "version", running.Runtime.Version, "pid", running.PID, "error", err)
		}
		return false
	}
	if stopped {
		s.config.Logger.Info("replaced an idle local helper of an older release", "version", running.Runtime.Version, "to", local.Version, "pid", running.PID)
	}
	return stopped
}

func consentToken(running supervisor.RunningHelper) string {
	return supervisor.HelperConsentToken(running)
}

// restartWith stops the helper a consent token names. It reports whether the
// helper was stopped.
// The token must name the helper as it is now; only a session count that
// dropped since consent is accepted, so a hand-made token cannot skip the
// count check.
func (s *Service) restartWith(token string) (bool, error) {
	expected, ok := supervisor.ParseHelperConsent(token)
	if !ok {
		return false, ErrStaleConsent
	}
	current, err := s.config.inspect(s.ctx, s.dir())
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrStaleConsent, err)
	}
	if !supervisor.ConsentCovers(expected, current) {
		return false, ErrStaleConsent
	}
	s.config.Logger.Info("stopping a local helper with consent", "protocol", expected.Protocol, "pid", expected.PID, "sessions", expected.Activity.Total())
	err = s.config.stop(s.ctx, s.dir(), expected)
	if errors.Is(err, supervisor.ErrHelperChanged) {
		return false, fmt.Errorf("%w: %v", ErrStaleConsent, err)
	}
	return err == nil, err
}

// endUnreachable ends the unreachable helper the token names.
func (s *Service) endUnreachable(token string) error {
	s.mu.Lock()
	status := s.status
	s.mu.Unlock()
	if !status.Unreachable || token == "" || token != status.UnreachableToken {
		return ErrStaleConsent
	}
	s.config.Logger.Info("ending an unreachable local helper with consent", "consent", token)
	err := s.config.stopUnreachable(s.ctx, s.dir(), token)
	if errors.Is(err, supervisor.ErrHelperChanged) {
		return fmt.Errorf("%w: %v", ErrStaleConsent, err)
	}
	return err
}

// awaitEnsure waits in the idle state until a durable terminal asks for a
// helper. A retry starts one as well.
func (s *Service) awaitEnsure() bool {
	for {
		select {
		case <-s.ctx.Done():
			return false
		case <-s.ensure:
			s.setWanted(true)
			return true
		case req := <-s.requests:
			if req.kind == requestRetry {
				s.setWanted(true)
				req.reply <- nil
				return true
			}
			req.reply <- refusal(req)
		}
	}
}

// refusal answers a request the current state does not take.
func refusal(req request) error {
	if req.kind == requestEndUnreachable {
		return ErrStaleConsent
	}
	return ErrNotOutdated
}

// awaitRetry blocks a failed helper until Retry, or until ticks fires. A
// restart request is answered with ErrNotOutdated.
func (s *Service) awaitRetry(ticks <-chan time.Time) bool {
	for {
		select {
		case <-s.ctx.Done():
			return false
		case <-ticks:
			return true
		case <-s.ensure:
			// A failed helper is not respawned for a terminal; Retry is needed.
		case req := <-s.requests:
			if req.kind == requestRetry {
				s.setWanted(true)
				// Leave the failure before answering, so a caller that reads
				// the status or waits for a terminal after Retry sees the
				// new attempt rather than the failure it just cleared.
				s.setStatus(Status{State: StateStarting, Reason: msg.T("The local persistent terminal component is starting")}, nil)
				req.reply <- nil
				return true
			}
			if req.kind == requestEndUnreachable {
				err := s.endUnreachable(req.token)
				if err == nil {
					// Its terminals ended with it: start a new helper now. As
					// for a retry, the failure goes before the answer.
					s.setWanted(true)
					s.setStatus(Status{State: StateStarting, Reason: msg.T("The local persistent terminal component is starting")}, nil)
				}
				req.reply <- err
				if err == nil {
					return true
				}
				continue
			}
			req.reply <- ErrNotOutdated
		}
	}
}

// pauseFor waits d, answering requests; a retry ends it early.
func (s *Service) pauseFor(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	return s.awaitRetry(timer.C)
}

// pause waits the backoff for the given attempt, answering requests.
func (s *Service) pause(attempt int) bool {
	index := attempt - 1
	if index < 0 {
		index = 0
	}
	if index >= len(s.config.Backoff) {
		index = len(s.config.Backoff) - 1
	}
	timer := time.NewTimer(s.config.Backoff[index])
	defer timer.Stop()
	return s.awaitRetry(timer.C)
}

// watch serves the ready helper until it goes away, the user restarts it,
// or the service closes. A helper this process spawned is watched through
// its process; one that was already running is inspected on every poll,
// which also keeps the session count of a helper from another build current.
func (s *Service) watch(helper helperHandle) watchOutcome {
	provider := supervisor.NewRemoteProvider(helper.Client())
	if s.config.StateRules != nil {
		provider = provider.WithStateRules(s.config.StateRules)
	}
	running, err := s.config.inspect(s.ctx, s.dir())
	inspected := err == nil && running.Current()
	status := s.readyStatus(helper, running, inspected && !helper.Spawned())
	if s.replaceIdleOlder(status, running) {
		return watchReplaced
	}
	s.setStatus(status, provider)
	s.markChecked()
	if s.config.StateRules != nil {
		// The push runs beside the watch loop. Its outcome reaches the rule
		// source; a helper that cannot take the rules now gets them with
		// the next connection.
		s.syncs.Add(1)
		go func() {
			defer s.syncs.Done()
			ctx, cancel := context.WithTimeout(s.ctx, stateRulesSyncTimeout)
			defer cancel()
			_ = provider.SyncStateRules(ctx)
		}()
	}
	exited := helper.Exited()
	ticker := time.NewTicker(s.config.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return watchClosed
		case <-exited:
			return watchExited
		case <-s.ensure:
		case <-ticker.C:
			if exited != nil {
				// A helper this process spawned is watched through its process.
				continue
			}
			current, err := s.config.inspect(s.ctx, s.dir())
			if s.ctx.Err() != nil {
				return watchClosed
			}
			if errors.Is(err, supervisor.ErrHelperUnreachable) {
				// Its endpoints were deleted: the run loop reports it, and
				// offers to end it, until it restores them.
				s.config.Logger.Warn("local helper is unreachable", "error", err)
				return watchUnreachable
			}
			if err != nil && !errors.Is(err, supervisor.ErrHelperNotRunning) {
				// A helper that does not answer one inspection is retried,
				// not declared gone.
				s.config.Logger.Warn("local helper did not answer an inspection", "error", err)
				continue
			}
			// InspectHelper probes this protocol only. A newer
			// build's helper serves another endpoint, so a peer replacing
			// this helper with a newer protocol reads as an exit here, and
			// the run loop counts it only if this service spawned the helper.
			if err != nil || !current.Current() || current.PID != running.PID && inspected {
				return watchExited
			}
			running, inspected = current, true
			status = s.readyStatus(helper, running, true)
			if s.replaceIdleOlder(status, running) {
				return watchReplaced
			}
			s.setStatus(status, provider)
		case req := <-s.requests:
			switch req.kind {
			case requestRetry:
				req.reply <- nil
			case requestEndUnreachable:
				req.reply <- ErrStaleConsent
			case requestRestart:
				if !status.UpdateAvailable {
					req.reply <- ErrNotOutdated
					continue
				}
				stopped, err := s.restartWith(req.token)
				if stopped {
					// The stopped helper's provider goes before the answer: a
					// terminal opened right after must wait for the new one.
					s.setWanted(true)
					s.setStatus(Status{State: StateStarting, Reason: msg.T("The local persistent terminal component is starting")}, nil)
				}
				req.reply <- err
				if stopped {
					return watchRestarted
				}
				if current, err := s.config.inspect(s.ctx, s.dir()); err == nil {
					running = current
					status = s.readyStatus(helper, running, true)
					s.setStatus(status, provider)
				}
			}
		}
	}
}

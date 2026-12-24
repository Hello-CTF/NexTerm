package localhelper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

type fakeHelper struct {
	client  *supervisor.Client
	exited  chan struct{}
	spawned bool
	pid     int
}

func (h *fakeHelper) Client() *supervisor.Client { return h.client }
func (h *fakeHelper) Exited() <-chan struct{}    { return h.exited }
func (h *fakeHelper) Spawned() bool              { return h.spawned }
func (h *fakeHelper) PID() int                   { return h.pid }
func (h *fakeHelper) JobBound() bool             { return false }

// fakeWorld scripts what the service finds on the machine: the helper that
// InspectHelper reports, and what ConnectHelper does. A connect while a
// helper is reported attaches to it; otherwise it "spawns" one.
type fakeWorld struct {
	mu      sync.Mutex
	running *supervisor.RunningHelper
	// inspectErr, when set, is what inspection returns instead.
	inspectErr error
	inspects   int
	connects   int
	stops      []supervisor.RunningHelper
	connect    func(attempt int) (helperHandle, error)
	connected  chan *fakeHelper
	nextPID    int
	// vanishOnAttach makes the reported helper exit before an attach.
	vanishOnAttach bool
}

func newFakeWorld() *fakeWorld {
	return &fakeWorld{connected: make(chan *fakeHelper, 64), nextPID: 100}
}

func (w *fakeWorld) setRunning(running *supervisor.RunningHelper) {
	w.mu.Lock()
	w.running = running
	w.mu.Unlock()
}

func (w *fakeWorld) config(t *testing.T) Config {
	stateDir := filepath.Join(t.TempDir(), "state")
	return Config{
		StateDir:     stateDir,
		Executable:   "/nonexistent/helper",
		Logger:       slog.New(slog.DiscardHandler),
		QuickExit:    time.Hour,
		Backoff:      []time.Duration{time.Millisecond},
		PollInterval: 10 * time.Millisecond,
		inspect: func(context.Context, string) (supervisor.RunningHelper, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.inspects++
			if w.inspectErr != nil {
				return supervisor.RunningHelper{}, w.inspectErr
			}
			if w.running == nil {
				return supervisor.RunningHelper{}, fmt.Errorf("%w: test", supervisor.ErrHelperNotRunning)
			}
			return *w.running, nil
		},
		stop: func(_ context.Context, _ string, expected supervisor.RunningHelper) error {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.stops = append(w.stops, expected)
			if w.running == nil || w.running.PID != expected.PID ||
				expected.ActivityKnown && w.running.Activity.Total() > expected.Activity.Total() {
				return supervisor.ErrHelperChanged
			}
			w.running = nil
			return nil
		},
		connect: func(_ context.Context, helperConfig supervisor.HelperConfig) (helperHandle, error) {
			w.mu.Lock()
			if helperConfig.NoSpawn && (w.running == nil || w.vanishOnAttach) {
				w.running = nil
				w.mu.Unlock()
				return nil, fmt.Errorf("%w: test", supervisor.ErrHelperNotRunning)
			}
			w.connects++
			attempt := w.connects
			connect := w.connect
			running := w.running
			w.nextPID++
			pid := w.nextPID
			w.mu.Unlock()
			if connect != nil {
				return connect(attempt)
			}
			helper := &fakeHelper{client: supervisor.NewClient(filepath.Join(stateDir, "none.sock"), stateDir), spawned: true, pid: pid}
			if running != nil {
				helper.spawned, helper.pid = false, running.PID
			} else {
				helper.exited = make(chan struct{})
			}
			w.connected <- helper
			return helper, nil
		},
		selfDigest: func() (string, error) { return "self", nil },
	}
}

func (w *fakeWorld) connectCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.connects
}

func (w *fakeWorld) stopCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.stops)
}

func waitState(t *testing.T, service *Service, want State) Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status := service.Status()
		if status.State == want {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v, want state %s", status, want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func startService(t *testing.T, config Config) *Service {
	t.Helper()
	service := New(config)
	service.Start()
	t.Cleanup(service.Close)
	return service
}

// settled proves the lifecycle goroutine is parked in a wait that answers
// requests: a restart round trip completes only there, so anything it would
// have done before has happened.
func settled(t *testing.T, service *Service) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return service.Restart(ctx, "0:0:0:0")
}

func ready(t *testing.T, service *Service) {
	t.Helper()
	if _, err := service.WaitReady(context.Background(), 10*time.Second); err != nil {
		t.Fatalf("helper not ready: %v (%+v)", err, service.Status())
	}
}

func TestServiceStartsIdleAndSpawnsOnlyForADurableTerminal(t *testing.T) {
	world := newFakeWorld()
	service := startService(t, world.config(t))
	if _, err := service.WaitExisting(context.Background(), 10*time.Second); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("existing terminals without a helper = %v, want ErrNotRunning", err)
	}
	if !errors.Is(settled(t, service), ErrNotOutdated) || world.connectCount() != 0 {
		t.Fatalf("an idle service spawned a helper: %d connects", world.connectCount())
	}
	ready(t, service)
	if world.connectCount() != 1 {
		t.Fatalf("connects = %d, want one spawn for the durable terminal", world.connectCount())
	}
}

func TestServiceStopsRespawningAHelperThatKeepsExitingAtOnce(t *testing.T) {
	world := newFakeWorld()
	config := world.config(t)
	config.BreakerThreshold = 3
	service := startService(t, config)
	for attempt := 1; attempt <= 3; attempt++ {
		ready(t, service)
		helper := <-world.connected
		close(helper.exited)
		if attempt < 3 {
			waitState(t, service, StateIdle)
		}
	}
	status := waitState(t, service, StateFailed)
	if status.Reason == "" {
		t.Fatal("an open breaker must explain itself")
	}
	if _, err := service.WaitReady(context.Background(), time.Second); !errors.Is(err, durable.ErrUnavailable) {
		t.Fatalf("a terminal with an open breaker = %v, want unavailable", err)
	}
	if !errors.Is(settled(t, service), ErrNotOutdated) || world.connectCount() != 3 {
		t.Fatalf("connects with the breaker open = %d; respawning must stop", world.connectCount())
	}
	if err := service.Retry(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := service.Status(); status.State == StateFailed {
		t.Fatalf("status right after a retry = %+v; the retry must clear the failure", status)
	}
	ready(t, service)
	if world.connectCount() != 4 {
		t.Fatalf("connects after retry = %d, want 4", world.connectCount())
	}
}

func TestServiceCountsStartFailuresTowardTheBreaker(t *testing.T) {
	world := newFakeWorld()
	world.connect = func(int) (helperHandle, error) {
		return nil, supervisor.ErrHelperExited
	}
	config := world.config(t)
	config.BreakerThreshold = 2
	service := startService(t, config)
	if _, err := service.WaitReady(context.Background(), 10*time.Millisecond); err == nil {
		t.Fatal("a helper that cannot start reported ready")
	}
	waitState(t, service, StateFailed)
	if !errors.Is(settled(t, service), ErrNotOutdated) || world.connectCount() != 2 {
		t.Fatalf("connects = %d, want 2", world.connectCount())
	}
}

func TestServiceResetsTheBreakerAfterAHelperThatRanLongEnough(t *testing.T) {
	world := newFakeWorld()
	config := world.config(t)
	config.BreakerThreshold = 2
	config.QuickExit = 30 * time.Second
	var clock struct {
		sync.Mutex
		now time.Time
	}
	clock.now = time.Unix(1_700_000_000, 0)
	config.now = func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		clock.now = clock.now.Add(time.Minute)
		return clock.now
	}
	service := startService(t, config)
	for attempt := 0; attempt < 4; attempt++ {
		ready(t, service)
		close((<-world.connected).exited)
		waitState(t, service, StateIdle)
	}
}

func TestServiceDoesNotCountAHelperAPeerReplaced(t *testing.T) {
	world := newFakeWorld()
	config := world.config(t)
	config.BreakerThreshold = 2
	service := startService(t, config)
	for attempt := 0; attempt < 3; attempt++ {
		ready(t, service)
		spawned := <-world.connected
		world.setRunning(&supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 900 + attempt, ActivityKnown: true,
			Runtime: &supervisor.RuntimeMetadata{SHA256: "self"}})
		close(spawned.exited)
		if peer := <-world.connected; peer.spawned {
			t.Fatal("a running peer must be attached to, not replaced")
		}
		waitState(t, service, StateReady)
		world.setRunning(nil)
		waitState(t, service, StateIdle)
	}
}

func TestServiceKeepsUsingASameProtocolHelperFromAnotherBuild(t *testing.T) {
	world := newFakeWorld()
	world.running = &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 11, Activity: supervisor.ActivitySnapshot{PTY: 4}, ActivityKnown: true, StateDigest: "abcd1234",
		Runtime: &supervisor.RuntimeMetadata{Version: "1.2.9", SHA256: "other"}}
	service := startService(t, world.config(t))
	ready(t, service)
	status := waitState(t, service, StateReady)
	if !status.UpdateAvailable || status.ActiveSessions != 4 || status.HelperVersion != "1.2.9" || status.ConsentToken == "" {
		t.Fatalf("status = %+v, want a ready helper that can be updated", status)
	}
	if world.stopCount() != 0 {
		t.Fatal("a helper of another build was stopped without consent")
	}
	if err := service.Restart(context.Background(), status.ConsentToken); err != nil {
		t.Fatal(err)
	}
	waitState(t, service, StateReady)
	for service.Status().UpdateAvailable {
		time.Sleep(time.Millisecond)
	}
	if world.stopCount() != 1 {
		t.Fatalf("stops = %d, want the consented restart only", world.stopCount())
	}
}

// releaseWorld reports an attached helper of release 1.4.4 while this build is release 1.5.0.
func releaseWorld(t *testing.T, version string, sessions int) (*fakeWorld, Config) {
	world := newFakeWorld()
	world.running = &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 21, Activity: supervisor.ActivitySnapshot{PTY: sessions}, ActivityKnown: true, StateDigest: "abcd1234",
		Runtime: &supervisor.RuntimeMetadata{Version: version, Commit: "aaa", SHA256: "other"}}
	config := world.config(t)
	config.selfVersion = func() string { return "1.5.0" }
	config.selfCommit = func() string { return "bbb" }
	return world, config
}

func waitStops(t *testing.T, world *fakeWorld, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for world.stopCount() < want {
		if time.Now().After(deadline) {
			t.Fatalf("stops = %d, want %d", world.stopCount(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestServiceReplacesAnIdleHelperOfAnOlderReleaseOnItsOwn(t *testing.T) {
	world, config := releaseWorld(t, "1.4.4", 0)
	service := startService(t, config)
	if err := settled(t, service); !errors.Is(err, ErrNotOutdated) {
		t.Fatalf("settled = %v, want the idle state after the replacement", err)
	}
	if world.stopCount() != 1 || world.connectCount() != 1 {
		t.Fatalf("stops = %d, connects = %d; want the attached helper stopped and nothing spawned yet", world.stopCount(), world.connectCount())
	}
	if status := service.Status(); status.State != StateIdle || status.UpdateAvailable {
		t.Fatalf("status = %+v, want idle until a durable terminal needs a helper", status)
	}
	ready(t, service)
	if world.connectCount() != 2 {
		t.Fatalf("connects = %d, want this build's helper spawned for the terminal", world.connectCount())
	}
}

func TestServiceKeepsAnIdleHelperOfTheSameVersionFromAnotherCommit(t *testing.T) {
	world, config := releaseWorld(t, "1.5.0", 0)
	service := startService(t, config)
	if err := settled(t, service); !errors.Is(err, ErrStaleConsent) {
		t.Fatalf("settled = %v, want the ready helper offered for an update", err)
	}
	if status := service.Status(); !status.UpdateAvailable || world.stopCount() != 0 {
		t.Fatalf("status = %+v, stops = %d; two builds of one version must not replace each other", status, world.stopCount())
	}
}

func TestServiceReplacesAnOlderReleaseHelperOnceItsSessionsEnd(t *testing.T) {
	world, config := releaseWorld(t, "1.4.4", 1)
	service := startService(t, config)
	if err := settled(t, service); !errors.Is(err, ErrStaleConsent) {
		t.Fatalf("settled = %v, want the ready helper offered for an update", err)
	}
	if world.stopCount() != 0 {
		t.Fatal("a helper that runs a session was stopped without consent")
	}
	world.mu.Lock()
	idle := *world.running
	idle.Activity = supervisor.ActivitySnapshot{}
	world.running = &idle
	world.mu.Unlock()
	waitStops(t, world, 1)
	if err := settled(t, service); !errors.Is(err, ErrNotOutdated) {
		t.Fatalf("settled = %v, want the idle state after the replacement", err)
	}
}

func TestServiceDoesNotRetryARefusedAutomaticReplacement(t *testing.T) {
	world, config := releaseWorld(t, "1.4.4", 0)
	config.stop = func(_ context.Context, _ string, expected supervisor.RunningHelper) error {
		world.mu.Lock()
		defer world.mu.Unlock()
		world.stops = append(world.stops, expected)
		return errors.New("refused")
	}
	service := startService(t, config)
	waitStops(t, world, 1)
	world.mu.Lock()
	inspects := world.inspects
	world.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for {
		world.mu.Lock()
		polled := world.inspects - inspects
		world.mu.Unlock()
		if polled >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper was not polled again")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if world.stopCount() != 1 {
		t.Fatalf("stops = %d, want the refused replacement tried once", world.stopCount())
	}
	if status := service.Status(); status.State != StateReady || !status.UpdateAvailable {
		t.Fatalf("status = %+v, want the update still offered to the user", status)
	}
}

func TestServiceUsesACurrentHelperOfThisBuildWithoutAskingToUpdate(t *testing.T) {
	world := newFakeWorld()
	world.running = &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 11, Activity: supervisor.ActivitySnapshot{PTY: 4}, ActivityKnown: true, StateDigest: "abcd1234",
		Runtime: &supervisor.RuntimeMetadata{Version: "dev", SHA256: "self"}}
	service := startService(t, world.config(t))
	if _, err := service.WaitExisting(context.Background(), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if status := service.Status(); status.UpdateAvailable {
		t.Fatalf("a helper of this build offered an update: %+v", status)
	}
	if !errors.Is(settled(t, service), ErrNotOutdated) || world.stopCount() != 0 {
		t.Fatalf("a helper of this build was stopped: %d", world.stopCount())
	}
}

func TestDisabledServiceNeverStarts(t *testing.T) {
	world := newFakeWorld()
	config := world.config(t)
	config.StateDir = ""
	service := New(config)
	service.Start()
	defer service.Close()
	if status := service.Status(); status.State != StateDisabled || status.Reason == "" {
		t.Fatalf("status = %+v, want disabled with a reason", status)
	}
	if _, err := service.WaitReady(context.Background(), time.Second); err == nil {
		t.Fatal("a disabled service reported ready")
	}
	if err := service.Retry(context.Background()); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("retry = %v", err)
	}
	if world.connectCount() != 0 {
		t.Fatal("a disabled service spawned a helper")
	}
}

func TestWaitReadyWaitsOnlyWhileStarting(t *testing.T) {
	world := newFakeWorld()
	release := make(chan struct{})
	world.connect = func(int) (helperHandle, error) {
		<-release
		return &fakeHelper{client: supervisor.NewClient("/nonexistent.sock", "/nonexistent"), exited: make(chan struct{}), spawned: true}, nil
	}
	service := startService(t, world.config(t))
	if _, err := service.WaitReady(context.Background(), 20*time.Millisecond); err == nil {
		t.Fatal("a starting helper reported ready")
	} else {
		var unavailable *UnavailableError
		if !errors.As(err, &unavailable) || !unavailable.Starting() {
			t.Fatalf("starting error = %v, want a starting UnavailableError", err)
		}
	}
	close(release)
	ready(t, service)
}

func (w *fakeWorld) inspectCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inspects
}

func TestServiceReportsAHelperThatCannotBeInspectedInsteadOfNoHelper(t *testing.T) {
	for name, inspectErr := range map[string]error{
		"hello timeout": fmt.Errorf("%w: cannot be inspected: %w", supervisor.ErrUnavailable, context.DeadlineExceeded),
		"pid mismatch":  fmt.Errorf("%w: endpoint served by pid 2, helper.pid names 3", supervisor.ErrStateMismatch),
	} {
		t.Run(name, func(t *testing.T) {
			world := newFakeWorld()
			world.inspectErr = inspectErr
			service := startService(t, world.config(t))
			_, err := service.WaitExisting(context.Background(), 10*time.Second)
			var unavailable *UnavailableError
			if errors.Is(err, ErrNotRunning) || !errors.As(err, &unavailable) || unavailable.Status.Reason == "" {
				t.Fatalf("existing terminals of an uninspectable helper = %v, want an unavailable reason", err)
			}
			if _, err := service.WaitReady(context.Background(), time.Second); err == nil {
				t.Fatal("a new terminal went to a helper that cannot be inspected")
			}
			if status := service.Status(); status.State != StateFailed {
				t.Fatalf("status = %+v, want failed with a reason", status)
			}
			if !errors.Is(settled(t, service), ErrNotOutdated) || world.connectCount() != 0 {
				t.Fatalf("connects = %d; nothing may be spawned beside a helper that answers", world.connectCount())
			}
			world.mu.Lock()
			world.inspectErr = nil
			world.mu.Unlock()
			// Once it can be checked, the earlier durable request is served.
			waitState(t, service, StateReady)
		})
	}
}

func TestServiceKeepsServingAHelperThatMissesAnInspection(t *testing.T) {
	world := newFakeWorld()
	world.running = &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 11, ActivityKnown: true,
		Runtime: &supervisor.RuntimeMetadata{SHA256: "self"}}
	service := startService(t, world.config(t))
	ready(t, service)
	world.mu.Lock()
	world.inspectErr = fmt.Errorf("%w: hello timed out", supervisor.ErrUnavailable)
	world.mu.Unlock()
	seen := world.inspectCount()
	for world.inspectCount() < seen+3 {
		time.Sleep(time.Millisecond)
	}
	if !errors.Is(settled(t, service), ErrNotOutdated) {
		t.Fatal("the service left the ready helper")
	}
	if state := service.Status().State; state != StateReady {
		t.Fatalf("a helper that missed inspections was declared gone: %s", state)
	}
}

func TestStartNeverSpawnsWhenTheHelperVanishesBeforeTheAttach(t *testing.T) {
	world := newFakeWorld()
	world.running = &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 11, ActivityKnown: true,
		Runtime: &supervisor.RuntimeMetadata{SHA256: "self"}}
	world.vanishOnAttach = true
	service := startService(t, world.config(t))
	waitState(t, service, StateIdle)
	if !errors.Is(settled(t, service), ErrNotOutdated) || world.connectCount() != 0 {
		t.Fatalf("connects = %d; starting must never spawn a helper", world.connectCount())
	}
}

func TestRestartRefusesAHandMadeTokenThatHidesTheSessionCount(t *testing.T) {
	world := newFakeWorld()
	world.running = &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 7, Activity: supervisor.ActivitySnapshot{PTY: 3}, ActivityKnown: true, StateDigest: "abcd1234",
		Runtime: &supervisor.RuntimeMetadata{Version: "1.2.9", SHA256: "other"}}
	config := world.config(t)
	config.PollInterval = time.Hour
	service := startService(t, config)
	ready(t, service)
	if status := waitState(t, service, StateReady); !status.UpdateAvailable {
		t.Fatalf("status = %+v, want a helper of another build", status)
	}
	if err := service.Restart(context.Background(), fmt.Sprintf("%d:7:0:0::abcd1234", supervisor.ProtocolVersion)); !errors.Is(err, ErrStaleConsent) {
		t.Fatalf("restart with an unknown-count token for a known count = %v, want ErrStaleConsent", err)
	}
	if world.stopCount() != 0 {
		t.Fatal("a hand-made token stopped the helper")
	}
}

func TestServiceConnectsAsTheDesktopSpawner(t *testing.T) {
	world := newFakeWorld()
	config := world.config(t)
	inner := config.connect
	spawned := make(chan string, 8)
	config.connect = func(ctx context.Context, hc supervisor.HelperConfig) (helperHandle, error) {
		select {
		case spawned <- hc.SpawnedBy:
		default:
		}
		return inner(ctx, hc)
	}
	service := startService(t, config)
	ready(t, service)
	if got := <-spawned; got != supervisor.SpawnedByDesktop {
		t.Fatalf("SpawnedBy = %q, want %q", got, supervisor.SpawnedByDesktop)
	}
}

func TestServiceReportsUntrustedEndpointWithoutBusyRetry(t *testing.T) {
	untrusted := &supervisor.UntrustedEndpointError{Kind: supervisor.EndpointSocketDir, Path: "/srv/other-user/helper", OwnerUID: 4242}
	for _, where := range []string{"connect", "inspect"} {
		t.Run(where, func(t *testing.T) {
			world := newFakeWorld()
			config := world.config(t)
			config.BreakerThreshold = 1000
			if where == "inspect" {
				world.inspectErr = untrusted
			} else {
				world.connect = func(int) (helperHandle, error) { return nil, untrusted }
			}
			var probes atomic.Int64
			probed := make(chan struct{}, 1024)
			note := func() {
				probes.Add(1)
				select {
				case probed <- struct{}{}:
				default:
				}
			}
			innerInspect, innerConnect := config.inspect, config.connect
			config.inspect = func(ctx context.Context, dir string) (supervisor.RunningHelper, error) {
				note()
				return innerInspect(ctx, dir)
			}
			config.connect = func(ctx context.Context, hc supervisor.HelperConfig) (helperHandle, error) {
				note()
				return innerConnect(ctx, hc)
			}
			service := startService(t, config)
			if _, err := service.WaitReady(context.Background(), 10*time.Millisecond); err == nil {
				t.Fatal("an untrusted endpoint reported ready")
			}
			status := waitState(t, service, StateFailed)
			if !strings.Contains(status.Reason, "/srv/other-user/helper") {
				t.Fatalf("reason %q lacks the endpoint path", status.Reason)
			}
			// The retry round trip completes only once the service is parked
			// waiting for the user, so no probe is in flight past this point.
			if err := service.Retry(context.Background()); err != nil {
				t.Fatal(err)
			}
			before := probes.Load()
			for len(probed) > 0 {
				<-probed
			}
			// Only a retry makes the service look again.
			if err := service.Retry(context.Background()); err != nil {
				t.Fatal(err)
			}
			select {
			case <-probed:
			case <-time.After(10 * time.Second):
				t.Fatalf("no new probe after a retry (probes %d)", probes.Load())
			}
			if probes.Load() <= before {
				t.Fatalf("probes = %d, want more than %d after a retry", probes.Load(), before)
			}
		})
	}
}

// Whoever ended or restarted the helper may ask for a terminal at once: the
// answer must not describe the helper that just ended.
func TestATerminalAskedForRightAfterEndingAHelperGetsTheNewOne(t *testing.T) {
	for range 100 {
		world := newFakeWorld()
		world.inspectErr = &supervisor.UnreachableHelperError{PID: 11, StartTime: 7, Sessions: 1, SessionsKnown: true}
		config := world.config(t)
		config.stopUnreachable = func(context.Context, string, string) error {
			world.mu.Lock()
			defer world.mu.Unlock()
			world.inspectErr = nil
			return nil
		}
		service := startService(t, config)
		status := waitState(t, service, StateFailed)
		if err := service.EndUnreachable(context.Background(), status.UnreachableToken); err != nil {
			t.Fatal(err)
		}
		ready(t, service)
		service.Close()
	}
	for range 100 {
		world := newFakeWorld()
		world.running = &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 11, ActivityKnown: true, Activity: supervisor.ActivitySnapshot{PTY: 1}, StateDigest: "abcd1234",
			Runtime: &supervisor.RuntimeMetadata{Version: "1.2.9", SHA256: "other"}}
		service := startService(t, world.config(t))
		status := waitState(t, service, StateReady)
		old, err := service.Provider()
		if err != nil {
			t.Fatal(err)
		}
		if err := service.Restart(context.Background(), status.ConsentToken); err != nil {
			t.Fatal(err)
		}
		if provider, err := service.WaitReady(context.Background(), 10*time.Second); err != nil || provider == old {
			t.Fatalf("terminal after a restart = %v, %v, want the new helper", provider, err)
		}
		service.Close()
	}
}

// A terminal opened right after the user ended a helper must wait for the new one, not get the state of the ended one.
func TestAConsentedEndLeavesTheOldStateBeforeItAnswers(t *testing.T) {
	outdated := &supervisor.RunningHelper{Protocol: supervisor.ProtocolVersion, PID: 11, Activity: supervisor.ActivitySnapshot{PTY: 1}, ActivityKnown: true, StateDigest: "abcd1234",
		Runtime: &supervisor.RuntimeMetadata{Version: "1.2.9", SHA256: "other"}}
	for name, test := range map[string]struct {
		prepare func(*fakeWorld)
		shown   func(Status) bool
		end     func(*Service, Status) error
	}{
		"restart": {
			prepare: func(world *fakeWorld) { world.running = outdated },
			shown:   func(status Status) bool { return status.UpdateAvailable },
			end: func(service *Service, status Status) error {
				return service.Restart(context.Background(), status.ConsentToken)
			},
		},
		"unreachable": {
			prepare: func(world *fakeWorld) {
				world.inspectErr = &supervisor.UnreachableHelperError{PID: 11, Sessions: 1, SessionsKnown: true}
			},
			shown: func(status Status) bool { return status.Unreachable },
			end: func(service *Service, status Status) error {
				return service.EndUnreachable(context.Background(), status.UnreachableToken)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			world := newFakeWorld()
			test.prepare(world)
			config := world.config(t)
			config.PollInterval = time.Hour
			config.stopUnreachable = func(context.Context, string, string) error {
				world.mu.Lock()
				defer world.mu.Unlock()
				world.inspectErr = nil
				return nil
			}
			var armed atomic.Bool
			answered := make(chan struct{})
			early := make(chan bool, 1)
			config.OnChange = func(status Status) {
				if status.State != StateStarting || !armed.CompareAndSwap(true, false) {
					return
				}
				select {
				case <-answered:
					early <- true
				case <-time.After(200 * time.Millisecond):
					early <- false
				}
			}
			service := startService(t, config)
			if _, err := service.WaitReady(context.Background(), 10*time.Second); err != nil && name == "restart" {
				t.Fatal(err)
			}
			status := service.Status()
			if !test.shown(status) {
				t.Fatalf("status = %+v, want the helper offered for ending", status)
			}
			armed.Store(true)
			if err := test.end(service, status); err != nil {
				t.Fatal(err)
			}
			close(answered)
			if <-early {
				t.Fatal("the request was answered while the state of the ended helper was still shown")
			}
			if _, err := service.WaitReady(context.Background(), 10*time.Second); err != nil {
				t.Fatal(err)
			}
		})
	}
}

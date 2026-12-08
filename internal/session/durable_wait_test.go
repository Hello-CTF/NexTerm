package session

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// newGatedDurableManager returns a manager whose helper deployment blocks until release is called.
func newGatedDurableManager(t *testing.T, assetID string) (manager *Manager, sessionID string, release func()) {
	t.Helper()
	provider := &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	resolver := DurableResolverFunc(func(ctx context.Context, _ base.Transport) (base.DurableProvider, error) {
		select {
		case <-gate:
			return provider, nil
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	})
	manager = NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver, OpenAccess: true})
	t.Cleanup(func() {
		release()
		_ = manager.Close()
	})
	connected, err := manager.Connect(t.Context(), Asset{ID: assetID, Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	return manager, connected.ID, release
}

func newFailingDurableManager(t *testing.T, assetID string) (*Manager, string) {
	t.Helper()
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: &countingResolver{err: durable.ErrUnavailable}, OpenAccess: true})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: assetID, Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	return manager, connected.ID
}

func TestWaitDurableReturnsReadyAfterPreparing(t *testing.T) {
	manager, id, release := newGatedDurableManager(t, "ssh-wait-ready")
	first, err := manager.WaitDurable(t.Context(), id, 0)
	if err != nil || first.State != DurablePreparing {
		t.Fatalf("zero timeout readiness = %+v, err = %v; want preparing", first, err)
	}
	time.AfterFunc(30*time.Millisecond, release)
	readiness, err := manager.WaitDurable(t.Context(), id, 10*time.Second)
	if err != nil || readiness.State != DurableReady {
		t.Fatalf("readiness = %+v, err = %v; want ready", readiness, err)
	}
}

func TestWaitDurableTimeoutReturnsPreparing(t *testing.T) {
	manager, id, _ := newGatedDurableManager(t, "ssh-wait-timeout")
	readiness, err := manager.WaitDurable(t.Context(), id, 50*time.Millisecond)
	if err != nil || readiness.State != DurablePreparing {
		t.Fatalf("readiness = %+v, err = %v; want preparing and nil error", readiness, err)
	}
}

func TestWaitDurableCancelledContext(t *testing.T) {
	manager, id, _ := newGatedDurableManager(t, "ssh-wait-cancel")
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(30*time.Millisecond, cancel)
	if _, err := manager.WaitDurable(ctx, id, 10*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want context.Canceled", err)
	}
}

func TestWaitDurableDisabledAndUnavailableReturnImmediately(t *testing.T) {
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: &countingResolver{err: durable.ErrUnavailable}, OpenAccess: true})
	t.Cleanup(func() { _ = manager.Close() })
	regular, err := manager.Connect(t.Context(), Asset{ID: "ssh-wait-regular", Kind: KindSSH, TerminalMode: TerminalModeRegular})
	if err != nil {
		t.Fatal(err)
	}
	readiness, err := manager.WaitDurable(t.Context(), regular.ID, time.Minute)
	if err != nil || readiness.State != DurableDisabled {
		t.Fatalf("regular readiness = %+v, err = %v", readiness, err)
	}
	local, err := manager.Connect(t.Context(), Asset{ID: "local-wait", Kind: KindLocal})
	if err != nil {
		t.Fatal(err)
	}
	readiness, err = manager.WaitDurable(t.Context(), local.ID, time.Minute)
	if err != nil || readiness.State != DurableUnavailable {
		t.Fatalf("local readiness = %+v, err = %v", readiness, err)
	}
	failing, err := manager.Connect(t.Context(), Asset{ID: "ssh-wait-fail", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	readiness, err = manager.WaitDurable(t.Context(), failing.ID, 10*time.Second)
	if err != nil || readiness.State != DurableUnavailable || readiness.Reason == "" {
		t.Fatalf("failing readiness = %+v, err = %v; want unavailable with a reason", readiness, err)
	}
}

func TestCreateTabRequireDurableSucceedsWhenReady(t *testing.T) {
	manager, id, release := newGatedDurableManager(t, "ssh-require-ready")
	release()
	if readiness, err := manager.WaitDurable(t.Context(), id, 10*time.Second); err != nil || readiness.State != DurableReady {
		t.Fatalf("readiness = %+v, err = %v", readiness, err)
	}
	info, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: id, RequireDurable: true})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Durable || info.FallbackNotice != "" {
		t.Fatalf("tab = %+v; want durable without a fallback notice", info)
	}
}

func TestCreateTabRequireDurableErrorsWhilePreparing(t *testing.T) {
	manager, id, _ := newGatedDurableManager(t, "ssh-require-preparing")
	if _, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: id, RequireDurable: true}); !errors.Is(err, ErrDurableUnavailable) {
		t.Fatalf("err = %v; want ErrDurableUnavailable", err)
	}
	if tabs := manager.ListTabs(); len(tabs) != 0 {
		t.Fatalf("a required durable create left tabs: %+v", tabs)
	}
}

func TestCreateTabRequireDurableErrorsWithoutFallbackWhenUnavailable(t *testing.T) {
	manager, id := newFailingDurableManager(t, "ssh-require-fail")
	if readiness, err := manager.WaitDurable(t.Context(), id, 10*time.Second); err != nil || readiness.State != DurableUnavailable {
		t.Fatalf("readiness = %+v, err = %v", readiness, err)
	}
	if _, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: id, RequireDurable: true}); !errors.Is(err, ErrDurableUnavailable) {
		t.Fatalf("err = %v; want ErrDurableUnavailable", err)
	}
	if tabs := manager.ListTabs(); len(tabs) != 0 {
		t.Fatalf("a required durable create left tabs: %+v", tabs)
	}
	// Without the requirement the same session still falls back to a regular terminal.
	info, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: id})
	if err != nil {
		t.Fatal(err)
	}
	if info.Durable || info.FallbackNotice == "" {
		t.Fatalf("default tab = %+v; want regular with a fallback notice", info)
	}
}

func TestCreateTabRequireDurableRejectsRegularAsset(t *testing.T) {
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: &countingResolver{provider: newFakeDurableProvider()}, OpenAccess: true})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-require-regular", Kind: KindSSH, TerminalMode: TerminalModeRegular})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: connected.ID, RequireDurable: true}); !errors.Is(err, ErrDurableUnavailable) {
		t.Fatalf("err = %v; want ErrDurableUnavailable", err)
	}
	info, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: connected.ID})
	if err != nil || info.Durable {
		t.Fatalf("default tab = %+v, err = %v; want regular", info, err)
	}
}

func TestWaitDurableDoesNotRestartACancelledDeployment(t *testing.T) {
	var calls atomic.Int32
	reported := make(chan struct{})
	resolver := DurableResolverFunc(func(ctx context.Context, _ base.Transport) (base.DurableProvider, error) {
		calls.Add(1)
		ReportHelperOperation(ctx, "op-cancel")
		close(reported)
		<-ctx.Done()
		return nil, context.Cause(ctx)
	})
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver, OpenAccess: true})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-wait-user-cancel", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		readiness DurableReadiness
		err       error
	}
	done := make(chan result, 1)
	go func() {
		readiness, err := manager.WaitDurable(t.Context(), connected.ID, 30*time.Second)
		done <- result{readiness, err}
	}()
	select {
	case <-reported:
	case <-time.After(10 * time.Second):
		t.Fatal("deployment did not start")
	}
	if err := manager.CancelHelperOperation(t.Context(), connected.ID, "op-cancel"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.readiness.State != DurableUnavailable || got.readiness.Reason == "" {
			t.Fatalf("result = %+v; want unavailable with a reason", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitDurable did not return after the cancel")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("resolver calls = %d; the cancelled deployment must not restart", n)
	}
}

func TestWaitDurableWaitsOnTheDeploymentInsteadOfPolling(t *testing.T) {
	var modeLookups atomic.Int32
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	provider := &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}
	resolver := DurableResolverFunc(func(ctx context.Context, _ base.Transport) (base.DurableProvider, error) {
		select {
		case <-gate:
			return provider, nil
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	})
	manager := NewManager(Config{
		Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver, OpenAccess: true,
		TerminalModeResolver: func(context.Context, string) (string, error) {
			modeLookups.Add(1)
			return TerminalModeAuto, nil
		},
	})
	t.Cleanup(func() {
		release()
		_ = manager.Close()
	})
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-wait-nopoll", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	// A long preparing phase must cost the initial check and one check on completion, not one per tick.
	time.AfterFunc(600*time.Millisecond, release)
	readiness, err := manager.WaitDurable(t.Context(), connected.ID, 30*time.Second)
	if err != nil || readiness.State != DurableReady {
		t.Fatalf("readiness = %+v, err = %v; want ready", readiness, err)
	}
	if n := modeLookups.Load(); n > 4 {
		t.Fatalf("terminal mode looked up %d times during one wait; the wait must not poll", n)
	}
}

func TestCreateTabRequireDurableNeverAwaitsAfterReconnect(t *testing.T) {
	var calls atomic.Int32
	provider := &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}
	resolver := DurableResolverFunc(func(context.Context, base.Transport) (base.DurableProvider, error) {
		calls.Add(1)
		return provider, nil
	})
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver, OpenAccess: true})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-require-reconnect", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	if readiness, err := manager.WaitDurable(t.Context(), connected.ID, 10*time.Second); err != nil || readiness.State != DurableReady {
		t.Fatalf("readiness = %+v, err = %v", readiness, err)
	}
	// Simulate the session moving to a new generation after readiness was observed.
	session, err := manager.Session(connected.ID)
	if err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	session.generation++
	session.mu.Unlock()
	_, err = manager.OpenTab(t.Context(), OpenTabOptions{
		SessionID: connected.ID, Cols: 80, Rows: 24, Detached: true,
		Durable: &DurableTabOptions{}, durableCachedOnly: true,
	})
	if !errors.Is(err, ErrDurableUnavailable) {
		t.Fatalf("err = %v; want ErrDurableUnavailable", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("resolver calls = %d; a required open must not deploy again", n)
	}
}

func TestCreateTabRequireDurableDeviceKind(t *testing.T) {
	provider := &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: &countingResolver{provider: provider}, OpenAccess: true})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "device/dev-require", Kind: KindDevice})
	if err != nil {
		t.Fatal(err)
	}
	info, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: connected.ID, RequireDurable: true})
	if err != nil || !info.Durable {
		t.Fatalf("tab = %+v, err = %v; want durable", info, err)
	}
}

func TestCreateTabRequireDurableLocalKind(t *testing.T) {
	plain := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), OpenAccess: true})
	t.Cleanup(func() { _ = plain.Close() })
	local, err := plain.Connect(t.Context(), Asset{ID: "local-require-none", Kind: KindLocal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.CreateTab(t.Context(), CreateTabOptions{SessionID: local.ID, RequireDurable: true}); !errors.Is(err, ErrDurableUnavailable) {
		t.Fatalf("err = %v; want ErrDurableUnavailable", err)
	}

	stateDir := filepath.Join(t.TempDir(), "state")
	killLocalHelper(t, stateDir)
	service := startLocalHelper(t, stateDir)
	manager, connected := localHelperManager(t, service)
	info, err := manager.CreateTab(WithOpenAccess(context.Background()), CreateTabOptions{SessionID: connected.ID, RequireDurable: true})
	if err != nil || !info.Durable {
		t.Fatalf("tab = %+v, err = %v; want durable", info, err)
	}
}

func TestCreateTabForceRegularSkipsDurable(t *testing.T) {
	manager, id, release := newGatedDurableManager(t, "ssh-force-regular")
	release()
	if readiness, err := manager.WaitDurable(t.Context(), id, 10*time.Second); err != nil || readiness.State != DurableReady {
		t.Fatalf("readiness = %+v, err = %v", readiness, err)
	}
	info, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: id, ForceRegular: true})
	if err != nil {
		t.Fatal(err)
	}
	if info.Durable {
		t.Fatalf("tab = %+v; want a regular terminal even though durable is ready", info)
	}
	if _, err := manager.CreateTab(t.Context(), CreateTabOptions{SessionID: id, ForceRegular: true, RequireDurable: true}); err == nil {
		t.Fatal("ForceRegular combined with RequireDurable was accepted")
	}
}

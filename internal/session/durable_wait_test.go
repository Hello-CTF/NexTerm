package session

import (
	"context"
	"errors"
	"sync"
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

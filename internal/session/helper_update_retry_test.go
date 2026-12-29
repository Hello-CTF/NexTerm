package session

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type updateWaitingDurableProvider struct {
	*listingDurableProvider
	waiting bool
}

func (p *updateWaitingDurableProvider) UpdateWaiting() bool { return p.waiting }

// sequenceResolver hands out its providers in order and repeats the last one.
type sequenceResolver struct {
	mu        sync.Mutex
	providers []base.DurableProvider
	calls     int
	called    chan struct{}
}

func (r *sequenceResolver) ResolveDurable(context.Context, base.Transport) (base.DurableProvider, error) {
	r.mu.Lock()
	index := min(r.calls, len(r.providers)-1)
	r.calls++
	r.mu.Unlock()
	r.called <- struct{}{}
	return r.providers[index], nil
}

func (r *sequenceResolver) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func openSSHDurableTab(t *testing.T, manager *Manager, sessionID, channel string) TabInfo {
	t.Helper()
	tab, err := manager.OpenTab(t.Context(), OpenTabOptions{
		SessionID: sessionID, ClientID: "client-a", ChannelID: channel, Cols: 80, Rows: 24,
		Durable: &DurableTabOptions{Command: []string{"/bin/sh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tab.Durable {
		t.Fatalf("tab = %+v; want durable", tab)
	}
	return tab
}

func TestClosingTheLastDurableTabRetriesAWaitingHelperUpdate(t *testing.T) {
	old := &updateWaitingDurableProvider{listingDurableProvider: &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}, waiting: true}
	updated := &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}
	resolver := &sequenceResolver{providers: []base.DurableProvider{old, updated}, called: make(chan struct{}, 4)}
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-update", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	first := openSSHDurableTab(t, manager, connected.ID, "remote-1")
	<-resolver.called
	second := openSSHDurableTab(t, manager, connected.ID, "remote-2")

	if err := manager.CloseTab(first.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resolver.called:
		t.Fatal("the helper was resolved again while a durable terminal still ran")
	case <-time.After(50 * time.Millisecond):
	}

	if err := manager.CloseTab(second.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resolver.called:
	case <-time.After(10 * time.Second):
		t.Fatal("closing the last durable terminal did not retry the waiting helper update")
	}
	manager.mu.Lock()
	session := manager.sessions[connected.ID]
	manager.mu.Unlock()
	// The resolver reports the call before it returns; the session takes the new provider only afterwards.
	waitFor(t, func() bool {
		session.durableMu.Lock()
		defer session.durableMu.Unlock()
		return session.durableProvider == base.DurableProvider(updated)
	})
	openSSHDurableTab(t, manager, connected.ID, "remote-next")
	updated.mu.Lock()
	created := updated.createCalls
	updated.mu.Unlock()
	if created != 1 {
		t.Fatalf("updated helper create calls = %d, want 1: new durable terminals did not move to it", created)
	}
	if got := resolver.callCount(); got != 2 {
		t.Fatalf("resolver calls = %d, want 2", got)
	}
}

func TestClosingTheLastDurableTabLeavesACurrentHelperAlone(t *testing.T) {
	current := &updateWaitingDurableProvider{listingDurableProvider: &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}}
	resolver := &sequenceResolver{providers: []base.DurableProvider{current}, called: make(chan struct{}, 4)}
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver})
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-current", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openSSHDurableTab(t, manager, connected.ID, "remote-1")
	<-resolver.called
	if err := manager.CloseTab(tab.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resolver.called:
		t.Fatal("a helper with no waiting update was resolved again")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAWaitingHelperUpdateIsRetriedPeriodicallyUntilItSucceeds(t *testing.T) {
	waiting := func() base.DurableProvider {
		return &updateWaitingDurableProvider{listingDurableProvider: &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}, waiting: true}
	}
	updated := &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}
	resolver := &sequenceResolver{providers: []base.DurableProvider{waiting(), waiting(), updated}, called: make(chan struct{}, 8)}
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver})
	manager.helperUpdateRecheckEvery = 5 * time.Millisecond
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-recheck", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openSSHDurableTab(t, manager, connected.ID, "remote-1")
	<-resolver.called
	select {
	case <-resolver.called:
		t.Fatal("the helper was resolved again while a durable terminal of this session still ran")
	case <-time.After(50 * time.Millisecond):
	}
	if err := manager.CloseTab(tab.ID); err != nil {
		t.Fatal(err)
	}
	// The retry on closing the last terminal still waits (another client's terminal, say); a later periodic
	// retry finds the helper idle and updates it without any action in this session.
	for range 2 {
		select {
		case <-resolver.called:
		case <-time.After(10 * time.Second):
			t.Fatalf("the waiting helper update was not retried (calls = %d)", resolver.callCount())
		}
	}
	manager.mu.Lock()
	session := manager.sessions[connected.ID]
	manager.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for session.helperUpdateRecheck.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the recheck loop kept running after the update")
		}
		time.Sleep(time.Millisecond)
	}
	session.durableMu.Lock()
	provider := session.durableProvider
	session.durableMu.Unlock()
	if provider != base.DurableProvider(updated) {
		t.Fatalf("provider = %T, want the updated helper", provider)
	}
	select {
	case <-resolver.called:
		t.Fatal("the helper was resolved again after the update")
	case <-time.After(50 * time.Millisecond):
	}
}

// blockingCreateProvider is a helper whose update waits for idle and whose Create waits until released.
type blockingCreateProvider struct {
	*updateWaitingDurableProvider
	entered chan struct{}
	release chan struct{}
}

func (p *blockingCreateProvider) Create(ctx context.Context, options base.DurableCreateOptions) (base.DurableAttachment, error) {
	p.entered <- struct{}{}
	<-p.release
	return p.updateWaitingDurableProvider.Create(ctx, options)
}

func TestAWaitingHelperUpdateIsNotRetriedWhileADurableTerminalOpens(t *testing.T) {
	provider := &blockingCreateProvider{
		updateWaitingDurableProvider: &updateWaitingDurableProvider{listingDurableProvider: &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}, waiting: true},
		entered:                      make(chan struct{}, 1),
		release:                      make(chan struct{}),
	}
	resolver := &sequenceResolver{providers: []base.DurableProvider{provider}, called: make(chan struct{}, 8)}
	manager := NewManager(Config{Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(), DurableResolver: resolver})
	manager.helperUpdateRecheckEvery = time.Hour
	t.Cleanup(func() { _ = manager.Close() })
	connected, err := manager.Connect(t.Context(), Asset{ID: "ssh-opening", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan error, 1)
	go func() {
		_, err := manager.OpenTab(t.Context(), OpenTabOptions{
			SessionID: connected.ID, ClientID: "client-a", ChannelID: "remote-1", Cols: 80, Rows: 24,
			Durable: &DurableTabOptions{Command: []string{"/bin/sh"}},
		})
		opened <- err
	}()
	<-resolver.called
	<-provider.entered
	manager.mu.Lock()
	session := manager.sessions[connected.ID]
	manager.mu.Unlock()
	// The terminal is being created on the current helper but is not registered yet; it must still hold the update.
	manager.retryWaitingHelperUpdate(session)
	session.mu.Lock()
	retrying := session.helperUpdateRetrying
	session.mu.Unlock()
	close(provider.release)
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	if retrying || resolver.callCount() != 1 {
		t.Fatalf("the helper update was retried while a durable terminal of this session was opening (calls = %d)", resolver.callCount())
	}
}

func TestHelperUpdateRecheckBackoffAndQuietScope(t *testing.T) {
	base := 5 * time.Minute
	d1 := nextHelperUpdateRecheckDelay(base, base)
	d2 := nextHelperUpdateRecheckDelay(base, d1)
	d3 := nextHelperUpdateRecheckDelay(base, d2)
	d4 := nextHelperUpdateRecheckDelay(base, d3)
	if d1 != 15*time.Minute || d2 != 30*time.Minute || d3 != 60*time.Minute || d4 != 60*time.Minute {
		t.Fatalf("backoff sequence = %v, %v, %v, %v; want 15m, 30m, 60m, 60m", d1, d2, d3, d4)
	}
}

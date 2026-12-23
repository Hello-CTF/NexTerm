package session

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type lockedLog struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.String()
}

// uploadingResolver deploys until it is told to finish or its context ends. A canceled deployment then cleans up over
// the connection and reports whether that was still open.
type uploadingResolver struct {
	started chan struct{}
	finish  chan error
	cleaned chan bool
}

func newUploadingResolver() *uploadingResolver {
	return &uploadingResolver{started: make(chan struct{}, 8), finish: make(chan error, 8), cleaned: make(chan bool, 8)}
}

func (r *uploadingResolver) ResolveDurable(ctx context.Context, transport base.Transport) (base.DurableProvider, error) {
	r.started <- struct{}{}
	select {
	case err := <-r.finish:
		if err != nil {
			return nil, err
		}
		return &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}, nil
	case <-ctx.Done():
	}
	time.Sleep(50 * time.Millisecond)
	r.cleaned <- transport.IsAlive()
	return nil, context.Cause(ctx)
}

func (r *uploadingResolver) awaitStart(t *testing.T) {
	t.Helper()
	select {
	case <-r.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the helper deployment did not start")
	}
}

func (r *uploadingResolver) awaitCleanup(t *testing.T) {
	t.Helper()
	select {
	case open := <-r.cleaned:
		if !open {
			t.Fatal("the connection closed before the canceled deployment cleaned up")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper deployment was not canceled")
	}
}

func newDeployingManager(t *testing.T, resolver DurableResolver, config Config) (*Manager, *fakeConnector) {
	t.Helper()
	connector := newFakeConnector()
	config.Connector, config.Terminals, config.DurableResolver, config.OpenAccess = connector, newFakeTerminalFactory(), resolver, true
	manager := NewManager(config)
	t.Cleanup(func() { _ = manager.Close() })
	return manager, connector
}

// connectDeploying connects a session without a terminal whose helper deployment has started.
func connectDeploying(t *testing.T, manager *Manager, resolver *uploadingResolver, id string) *Session {
	t.Helper()
	connected := connectForRelease(t, manager, id)
	connected.mu.Lock()
	transport, generation := connected.transport, connected.generation
	connected.mu.Unlock()
	if _, _, err := manager.ensureBackgroundHelper(connected, transport, generation, true); err != nil {
		t.Fatal(err)
	}
	resolver.awaitStart(t)
	return connected
}

func sessionGone(manager *Manager, id string) bool {
	_, err := manager.Session(id)
	return errors.Is(err, ErrSessionNotFound)
}

func TestReleaseIdleWaitsForARunningHelperDeployment(t *testing.T) {
	for name, result := range map[string]error{"installed": nil, "failed": errors.New("upload failed")} {
		t.Run(name, func(t *testing.T) {
			resolver := newUploadingResolver()
			manager, connector := newDeployingManager(t, resolver, Config{})
			connected := connectDeploying(t, manager, resolver, "deploying")
			assertReleased(t, manager, connected, true, false)
			resolver.finish <- result
			waitFor(t, func() bool { return sessionGone(manager, connected.ID) && !connector.transport(0).IsAlive() })
		})
	}
}

func TestReleaseIdleWaitsForARetriedHelperUpdate(t *testing.T) {
	old := &updateWaitingDurableProvider{listingDurableProvider: &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}, waiting: true}
	uploading := newUploadingResolver()
	var once sync.Once
	resolver := DurableResolverFunc(func(ctx context.Context, transport base.Transport) (base.DurableProvider, error) {
		first := false
		once.Do(func() { first = true })
		if first {
			return old, nil
		}
		return uploading.ResolveDurable(ctx, transport)
	})
	manager, _ := newDeployingManager(t, resolver, Config{})
	connected := connectForRelease(t, manager, "updating")
	tab := openSSHDurableTab(t, manager, connected.ID, "remote-1")
	if err := manager.CloseTab(tab.ID); err != nil {
		t.Fatal(err)
	}
	uploading.awaitStart(t)
	assertReleased(t, manager, connected, true, false)
	uploading.finish <- nil
	waitFor(t, func() bool { return sessionGone(manager, connected.ID) })
}

func TestASessionUsedAgainDuringADeploymentIsNotReleased(t *testing.T) {
	for name, use := range map[string]func(*testing.T, *Manager, *Session){
		"connect": func(t *testing.T, manager *Manager, connected *Session) {
			if again := connectForRelease(t, manager, "reopened"); again != connected {
				t.Fatal("connecting again did not reuse the session")
			}
		},
		"files or another service": func(t *testing.T, manager *Manager, connected *Session) {
			if _, err := manager.Transport(t.Context(), connected.ID); err != nil {
				t.Fatal(err)
			}
		},
		"restored terminal": func(t *testing.T, manager *Manager, connected *Session) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
			defer cancel()
			// The restore waits for the deployment; giving up here does not matter.
			_, _ = manager.RecoverRemoteDurable(ctx, "0123456789abcdef0123456789abcdef", OpenTabOptions{
				SessionID: connected.ID, ClientID: "client-a", ChannelID: "restored", Cols: 80, Rows: 24,
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			resolver := newUploadingResolver()
			manager, _ := newDeployingManager(t, resolver, Config{})
			connected := connectDeploying(t, manager, resolver, "reopened")
			assertReleased(t, manager, connected, true, false)
			use(t, manager, connected)
			connected.mu.Lock()
			running := connected.transport.helperRun()
			connected.mu.Unlock()
			resolver.finish <- nil
			<-running
			time.Sleep(50 * time.Millisecond)
			if status := connected.Info().Status; status != StatusConnected {
				t.Fatalf("the reopened session is %s, want connected", status)
			}
		})
	}
}

// slowListingProvider holds the question which persistent terminals the host has.
type slowListingProvider struct {
	*listingDurableProvider
	asked, answer chan struct{}
}

func (p *slowListingProvider) ListDurableDescriptors(context.Context) ([]base.DurableDescriptor, error) {
	p.asked <- struct{}{}
	<-p.answer
	return nil, nil
}

func TestASessionUsedAgainWhileTheHostIsAskedIsNotReleased(t *testing.T) {
	for _, afterDeployment := range []bool{true, false} {
		for name, use := range map[string]func(*testing.T, *Manager, *Session){
			"connect": func(t *testing.T, manager *Manager, connected *Session) {
				if again := connectForRelease(t, manager, "reopened"); again != connected {
					t.Error("connecting again did not reuse the session")
				}
			},
			"transport": func(t *testing.T, manager *Manager, connected *Session) {
				if _, err := manager.Transport(t.Context(), connected.ID); err != nil {
					t.Error(err)
				}
			},
		} {
			t.Run(name+" after deployment "+strconv.FormatBool(afterDeployment), func(t *testing.T) {
				provider := &slowListingProvider{
					listingDurableProvider: &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()},
					asked:                  make(chan struct{}, 1), answer: make(chan struct{}),
				}
				started, finish := make(chan struct{}, 1), make(chan struct{})
				resolver := DurableResolverFunc(func(context.Context, base.Transport) (base.DurableProvider, error) {
					started <- struct{}{}
					<-finish
					return provider, nil
				})
				manager, _ := newDeployingManager(t, resolver, Config{})
				connected := connectDeploying(t, manager, &uploadingResolver{started: started}, "reopened")
				connected.mu.Lock()
				running := connected.transport.helperRun()
				connected.mu.Unlock()
				released := make(chan bool, 1)
				if afterDeployment {
					assertReleased(t, manager, connected, true, false)
					close(finish)
				} else {
					close(finish)
					<-running
					go func() {
						done, _ := manager.ReleaseIdleFor(WithOpenAccess(context.Background()), connected.ID, true)
						released <- done
					}()
				}
				select {
				case <-provider.asked:
				case <-time.After(10 * time.Second):
					t.Fatal("the release did not ask the host")
				}
				use(t, manager, connected)
				close(provider.answer)
				if afterDeployment {
					time.Sleep(100 * time.Millisecond)
				} else if <-released {
					t.Error("the release reports the reused session as released")
				}
				if status := connected.Info().Status; status != StatusConnected {
					t.Fatalf("the reopened session is %s, want connected", status)
				}
			})
		}
	}
}

func TestConnectDoesNotReturnASessionReleasedMeanwhile(t *testing.T) {
	manager := newReleaseManager(t)
	connected := connectForRelease(t, manager, "released")
	if !manager.keepSession(connected) {
		t.Fatal("a connected session is reported as gone")
	}
	assertReleased(t, manager, connected, true, true)
	if manager.keepSession(connected) {
		t.Fatal("a released session is reported as still connected")
	}
	if again := connectForRelease(t, manager, "released"); again == connected || again.Info().Status != StatusConnected {
		t.Fatal("connecting again returned the released session")
	}
}

func TestAnExplicitReconnectDropsAWaitingRelease(t *testing.T) {
	for name, reconnect := range map[string]func(*Manager, *Session) error{
		"start": func(m *Manager, s *Session) error { return m.StartReconnect(s.ID) },
		"wait":  func(m *Manager, s *Session) error { return m.Reconnect(context.Background(), s.ID) },
		"once": func(m *Manager, s *Session) error {
			return m.ReconnectOnceFor(WithOpenAccess(context.Background()), s.ID, s.Asset())
		},
	} {
		t.Run(name, func(t *testing.T) {
			resolver := newUploadingResolver()
			manager, _ := newDeployingManager(t, resolver, Config{ReconnectBackoff: []time.Duration{time.Millisecond}})
			connected := connectDeploying(t, manager, resolver, "reconnected")
			assertReleased(t, manager, connected, true, false)
			if err := reconnect(manager, connected); err != nil {
				t.Fatal(err)
			}
			resolver.awaitCleanup(t)
			waitFor(t, func() bool { return connected.Info().Status == StatusConnected })
			time.Sleep(100 * time.Millisecond)
			if status := connected.Info().Status; status != StatusConnected {
				t.Fatalf("the reconnected session is %s, want connected", status)
			}
		})
	}
}

func TestIdleSweepKeepsASessionWhileItsHelperIsDeployed(t *testing.T) {
	clock := newSessionTestClock()
	resolver := newUploadingResolver()
	manager, _ := newDeployingManager(t, resolver, Config{Now: clock.Now, IdleTimeout: time.Minute, SweepInterval: time.Hour})
	connected := connectDeploying(t, manager, resolver, "swept")
	clock.Advance(2 * time.Minute)
	if err := manager.SweepIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status := connected.Info().Status; status != StatusConnected {
		t.Fatalf("session with a running deployment is %s after the sweep, want connected", status)
	}
	resolver.finish <- nil
	waitFor(t, func() bool {
		if err := manager.SweepIdle(t.Context()); err != nil {
			t.Fatal(err)
		}
		return connected.Info().Status == StatusDisconnected
	})
}

func TestEndingAConnectionLetsACanceledDeploymentCleanUp(t *testing.T) {
	for name, end := range map[string]func(*Manager, string) error{
		"disconnect": func(m *Manager, id string) error { return m.Disconnect(id) },
		"requested release": func(m *Manager, id string) error {
			released, err := m.ReleaseIdleFor(WithOpenAccess(context.Background()), id, false)
			if err == nil && !released {
				err = errors.New("the session was not released")
			}
			return err
		},
		"reconnect": func(m *Manager, id string) error { return m.StartReconnect(id) },
		"reconnect once": func(m *Manager, id string) error {
			return m.ReconnectOnceFor(WithOpenAccess(context.Background()), id, Asset{ID: "ending", Kind: KindSSH})
		},
		"quit": func(m *Manager, _ string) error { return m.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			resolver := newUploadingResolver()
			log := &lockedLog{}
			manager, connector := newDeployingManager(t, resolver, Config{Logger: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
			connected := connectDeploying(t, manager, resolver, "ending")
			if err := end(manager, connected.ID); err != nil {
				t.Fatal(err)
			}
			resolver.awaitCleanup(t)
			waitFor(t, func() bool { return !connector.transport(0).IsAlive() })
			if !strings.Contains(log.String(), "background helper deployment canceled") {
				t.Fatalf("log does not name the cancellation: %s", log.String())
			}
		})
	}
}

// stuckResolver ignores its context and returns only once its connection is closed.
type stuckResolver struct{ started chan struct{} }

func (r stuckResolver) ResolveDurable(_ context.Context, transport base.Transport) (base.DurableProvider, error) {
	r.started <- struct{}{}
	for transport.IsAlive() {
		time.Sleep(time.Millisecond)
	}
	return nil, base.ErrDisconnected
}

func TestADeploymentThatDoesNotStopDelaysQuitOnlyOnce(t *testing.T) {
	const sessions = 5
	resolver := stuckResolver{started: make(chan struct{}, sessions)}
	manager, _ := newDeployingManager(t, resolver, Config{})
	manager.helperCleanupWait = time.Second
	watch := &uploadingResolver{started: resolver.started}
	for index := range sessions {
		connectDeploying(t, manager, watch, "stuck-"+strconv.Itoa(index))
	}
	// One is already being disconnected when the app quits; the call itself does not wait.
	started := time.Now()
	if err := manager.Disconnect(manager.ListSessions()[0].ID); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed >= manager.helperCleanupWait {
		t.Fatalf("Disconnect waited %s for the deployment", elapsed)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed >= 3*manager.helperCleanupWait {
		t.Fatalf("quit took %s with a shared limit of %s", elapsed, manager.helperCleanupWait)
	}
}

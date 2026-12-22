package sync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

// deadNetwork forwards to a sync server. While dead it leaves requests without an answer, as a connection does that
// was cut while the device slept.
type deadNetwork struct {
	*httptest.Server
	dead   atomic.Bool
	stuck  atomic.Int64
	closed chan struct{}
}

func newDeadNetwork(t *testing.T, target string) *deadNetwork {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(parsed)
	network := &deadNetwork{closed: make(chan struct{})}
	network.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if network.dead.Load() {
			network.stuck.Add(1)
			select {
			case <-r.Context().Done():
			case <-network.closed:
			}
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		close(network.closed)
		network.Server.CloseClientConnections()
		network.Server.Close()
	})
	return network
}

// After a suspend, a round stuck on a dead connection gives way to a new one, and that is not reported as a failure.
func TestResumeReplacesAStuckRound(t *testing.T) {
	db := openLinkStore(t)
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-password")
	network := newDeadNetwork(t, server.URL)
	seedSavedLink(t, db, "", network.URL, "alice", "alice-password")
	service, _ := restartService(t, db, &probeEventRecorder{})
	service.resumeGrace = 20 * time.Millisecond
	startProbeService(t, service)
	waitForCondition(t, "first round", func() bool { return roundSucceeded(service) })

	network.dead.Store(true)
	stuckBefore := network.stuck.Load()
	group, err := db.GroupCreate(context.Background(), store.GroupInput{Name: "Office"})
	if err != nil {
		t.Fatal(err)
	}
	// Leaving the foreground sends the edit at once, without the gathering delay.
	service.SetBackground(true)
	waitForCondition(t, "a round waiting on the dead network", func() bool {
		run, _ := service.round.running()
		return run != 0 && network.stuck.Load() > stuckBefore
	})
	network.dead.Store(false)
	service.background.mu.Lock()
	service.background.since = time.Now().Add(-time.Minute)
	service.background.mu.Unlock()
	service.SetBackground(false)

	waitForCondition(t, "the edit reached the server after the resume", func() bool { return serverObjectIDs(t, server)[group.ID] })
	service.roundMu.Lock()
	defer service.roundMu.Unlock()
	if service.roundStatus.LastError != "" {
		t.Fatalf("the replaced round is reported as a failure: %s", service.roundStatus.LastError)
	}
}

// Repeated and reversed lifecycle events, as iOS may deliver them, race with rounds without harm.
func TestBackgroundEventsAreIdempotent(t *testing.T) {
	instance := newTestInstance(t, true)
	defer func() { _ = instance.service.Shutdown(context.Background()) }()
	var group stdsync.WaitGroup
	for index := range 16 {
		group.Go(func() {
			instance.service.SetBackground(index%2 == 0)
			instance.service.noteLocalChange("")
		})
	}
	group.Wait()
	instance.service.SetBackground(false)
	instance.service.background.mu.Lock()
	defer instance.service.background.mu.Unlock()
	if !instance.service.background.since.IsZero() {
		t.Fatal("the app is in the foreground but counted as in the background")
	}
}

func TestInterruptEndsOnlyTheNamedOperation(t *testing.T) {
	var running interruptible
	first, endFirst := running.begin(context.Background())
	run, _ := running.running()
	endFirst()
	if interrupted(first) {
		t.Fatal("a finished operation counts as interrupted")
	}
	second, endSecond := running.begin(context.Background())
	defer endSecond()
	if running.interrupt(run) || second.Err() != nil {
		t.Fatal("interrupting a finished operation ended the next one")
	}
	if !running.interrupt(0) || !interrupted(second) {
		t.Fatal("the current operation was not interrupted")
	}
}

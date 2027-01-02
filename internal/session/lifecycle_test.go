package session

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/ssh"
)

func TestSetBackgroundResumeSupersedesHungReconnectDial(t *testing.T) {
	firstDialStarted := make(chan struct{}, 1)
	firstDialAborted := make(chan struct{}, 1)
	var dialCount atomic.Int32
	connector := newFakeConnector()
	connector.connect = func(ctx context.Context, asset Asset, _ uint64, call int) (base.Transport, error) {
		if call == 1 {
			return newFakeTransport(asset.Kind, 1001), nil
		}
		n := dialCount.Add(1)
		if n == 1 {
			select {
			case firstDialStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case firstDialAborted <- struct{}{}:
			default:
			}
			return nil, ctx.Err()
		}
		return newFakeTransport(asset.Kind, uint64(call)+1000), nil
	}
	statuses := make(chan StatusEvent, 32)
	manager := NewManager(Config{
		Connector:        connector,
		Terminals:        newFakeTerminalFactory(),
		ReconnectMax:     5,
		ReconnectBackoff: []time.Duration{10 * time.Millisecond},
		OpenAccess:       true,
		Emitter: EmitterFunc(func(_ context.Context, event Event) error {
			if status, ok := event.Payload.(StatusEvent); ok {
				statuses <- status
			}
			return nil
		}),
	})
	t.Cleanup(func() { _ = manager.Close() })

	connected, err := manager.Connect(context.Background(), Asset{ID: "ssh-bg", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartReconnect(connected.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstDialStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("initial reconnect dial did not start")
	}

	manager.SetBackground(true)
	manager.SetBackground(false)

	select {
	case <-firstDialAborted:
	case <-time.After(5 * time.Second):
		t.Fatal("hung pre-suspend dial was not aborted on foreground resume")
	}
	deadline := time.After(5 * time.Second)
	for {
		if info := connected.Info(); info.Status == StatusConnected && dialCount.Load() >= 2 {
			break
		}
		select {
		case <-statuses:
		case <-deadline:
			t.Fatalf("session did not reconnect after foreground resume: %+v", connected.Info())
		}
	}
}

func TestSetBackgroundResumeRestartsRetryableFailedSessionOnly(t *testing.T) {
	var failRetryable atomic.Bool
	failRetryable.Store(true)
	connector := newFakeConnector()
	connector.connect = func(_ context.Context, asset Asset, _ uint64, call int) (base.Transport, error) {
		if call <= 2 {
			return newFakeTransport(asset.Kind, uint64(call)+1000), nil
		}
		if asset.ID == "auth-fail" {
			return nil, &ssh.ConnectError{Kind: ssh.ErrorKindAuth, Err: errors.New("permission denied")}
		}
		if failRetryable.Load() {
			return nil, errors.New("network unreachable")
		}
		return newFakeTransport(asset.Kind, uint64(call)+1000), nil
	}
	statuses := make(chan StatusEvent, 32)
	manager := NewManager(Config{
		Connector:        connector,
		Terminals:        newFakeTerminalFactory(),
		ReconnectMax:     1,
		ReconnectBackoff: []time.Duration{time.Millisecond},
		OpenAccess:       true,
		Emitter: EmitterFunc(func(_ context.Context, event Event) error {
			if status, ok := event.Payload.(StatusEvent); ok {
				statuses <- status
			}
			return nil
		}),
	})
	t.Cleanup(func() { _ = manager.Close() })

	retryableSession, err := manager.Connect(context.Background(), Asset{ID: "net-fail", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	authSession, err := manager.Connect(context.Background(), Asset{ID: "auth-fail", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartReconnect(retryableSession.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.StartReconnect(authSession.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for retryableSession.Info().Status != StatusFailed || authSession.Info().Status != StatusFailed {
		select {
		case <-statuses:
		case <-deadline:
			t.Fatalf("sessions did not reach failed: retryable=%+v auth=%+v", retryableSession.Info(), authSession.Info())
		}
	}

	failRetryable.Store(false)
	manager.SetBackground(true)
	manager.SetBackground(false)

	deadline = time.After(5 * time.Second)
	for retryableSession.Info().Status != StatusConnected {
		select {
		case <-statuses:
		case <-deadline:
			t.Fatalf("retryable failed session did not reconnect on resume: %+v", retryableSession.Info())
		}
	}
	if got := authSession.Info().Status; got != StatusFailed {
		t.Fatalf("non-retryable auth-failed session status = %s, want failed", got)
	}
}

func TestLivenessTrackerResumeSilenceBudget(t *testing.T) {
	policy := livenessTestPolicy
	policy.ResumeSilenceBudget = 15 * time.Second
	tracker := newLivenessTracker(policy, livenessAt(0), 0)

	// Simulate returning from mobile background after 5 minutes.
	wake := 5 * time.Minute
	tracker.noteResume(livenessAt(wake))
	if got := tracker.nextInterval(); got != policy.SuspectInterval {
		t.Fatalf("nextInterval after resume = %v, want %v", got, policy.SuspectInterval)
	}
	if got := tracker.observe(livenessAt(wake+5*time.Second), missed(0)); got != LivenessSuspect {
		t.Fatalf("5s after resume: state = %s, want suspect", got)
	}
	if got := tracker.observe(livenessAt(wake+10*time.Second), missed(0)); got != LivenessSuspect {
		t.Fatalf("10s after resume: state = %s, want suspect", got)
	}
	if got := tracker.observe(livenessAt(wake+15*time.Second), missed(0)); got != LivenessDead {
		t.Fatalf("15s of silence after resume: state = %s, want dead", got)
	}

	// If the link proves alive after resume, the normal 90s silence budget applies again.
	tracker2 := newLivenessTracker(policy, livenessAt(0), 0)
	tracker2.noteResume(livenessAt(wake))
	if got := tracker2.observe(livenessAt(wake+2*time.Second), livenessObservation{result: heartbeatOK, inbound: 0}); got != LivenessAlive {
		t.Fatalf("reply after resume: state = %s, want alive", got)
	}
	if got := tracker2.observe(livenessAt(wake+20*time.Second), missed(0)); got != LivenessSuspect {
		t.Fatalf("20s after live reply: state = %s, want suspect (not dead)", got)
	}
}

func TestRetryReconnectNowAbortsHungDial(t *testing.T) {
	dialStarted := make(chan int, 4)
	firstAborted := make(chan struct{}, 1)
	var calls atomic.Int32
	connector := newFakeConnector()
	connector.connect = func(ctx context.Context, asset Asset, _ uint64, call int) (base.Transport, error) {
		if call == 1 {
			return newFakeTransport(asset.Kind, 1001), nil
		}
		attempt := int(calls.Add(1))
		dialStarted <- attempt
		if attempt == 1 {
			<-ctx.Done()
			firstAborted <- struct{}{}
			return nil, ctx.Err()
		}
		return newFakeTransport(asset.Kind, uint64(call)+1000), nil
	}
	statuses := make(chan StatusEvent, 32)
	manager := NewManager(Config{
		Connector:        connector,
		Terminals:        newFakeTerminalFactory(),
		ReconnectMax:     1,
		ReconnectBackoff: []time.Duration{time.Hour},
		OpenAccess:       true,
		Emitter: EmitterFunc(func(_ context.Context, event Event) error {
			if status, ok := event.Payload.(StatusEvent); ok {
				statuses <- status
			}
			return nil
		}),
	})
	t.Cleanup(func() { _ = manager.Close() })

	connected, err := manager.Connect(context.Background(), Asset{ID: "retry-hung", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.startReconnectImmediate(connected.ID, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case attempt := <-dialStarted:
		if attempt != 1 {
			t.Fatalf("first dial attempt = %d, want 1", attempt)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first dial did not start")
	}

	if _, err := manager.RetryReconnectNowFor(context.Background(), connected.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstAborted:
	case <-time.After(5 * time.Second):
		t.Fatal("RetryReconnectNowFor did not abort the hung dial")
	}
	deadline := time.After(5 * time.Second)
	for connected.Info().Status != StatusConnected {
		select {
		case <-statuses:
		case <-deadline:
			t.Fatalf("session did not reconnect immediately after RetryReconnectNowFor: %+v", connected.Info())
		}
	}
}

func TestManualReconnectSupersedesStuckManualReconnectWithSameTarget(t *testing.T) {
	firstStarted := make(chan struct{}, 1)
	firstAborted := make(chan struct{}, 1)
	var manualCalls atomic.Int32
	connector := newFakeConnector()
	connector.connect = func(ctx context.Context, asset Asset, _ uint64, call int) (base.Transport, error) {
		if call == 1 {
			return newFakeTransport(asset.Kind, 1001), nil
		}
		if manualCalls.Add(1) == 1 {
			firstStarted <- struct{}{}
			<-ctx.Done()
			firstAborted <- struct{}{}
			return nil, ctx.Err()
		}
		return newFakeTransport(asset.Kind, uint64(call)+1000), nil
	}
	statuses := make(chan StatusEvent, 32)
	manager := NewManager(Config{
		Connector:        connector,
		Terminals:        newFakeTerminalFactory(),
		ReconnectMax:     5,
		ReconnectBackoff: []time.Duration{time.Hour},
		OpenAccess:       true,
		Emitter: EmitterFunc(func(_ context.Context, event Event) error {
			if status, ok := event.Payload.(StatusEvent); ok {
				statuses <- status
			}
			return nil
		}),
	})
	t.Cleanup(func() { _ = manager.Close() })

	owner := ipc.WithUserID(context.Background(), "owner-a")
	asset := Asset{ID: "manual-same", Kind: KindSSH, TargetFingerprint: "fp-1", ByHand: true}
	connected, err := manager.Connect(owner, asset)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartReconnectWithAssetFor(owner, connected.ID, asset); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first manual reconnect did not start")
	}
	if err := manager.StartReconnectWithAssetFor(owner, connected.ID, asset); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstAborted:
	case <-time.After(5 * time.Second):
		t.Fatal("second manual reconnect did not abort the stuck first one")
	}
	deadline := time.After(5 * time.Second)
	for connected.Info().Status != StatusConnected {
		select {
		case <-statuses:
		case <-deadline:
			t.Fatalf("session did not reconnect after superseding manual reconnect: %+v", connected.Info())
		}
	}
}

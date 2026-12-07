package sync

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Settings reads and writes that do not use the network must not wait for a
// sync round that is blocked on the server.
func TestSettingsCallsDoNotWaitForBlockedSyncRound(t *testing.T) {
	instance := newTestInstance(t, true)
	server := newTestSyncServer(t)
	ctx := context.Background()
	server.createUser(t, "alice", "alice-password")
	if _, err := instance.service.LinkSet(ctx, linkPatch(server.URL, "alice", "alice-password")); err != nil {
		t.Fatal(err)
	}
	idsReached := make(chan struct{})
	releaseSync := make(chan struct{})
	server.afterIDs = func() {
		close(idsReached)
		<-releaseSync
	}
	released := false
	release := func() {
		if !released {
			released = true
			close(releaseSync)
		}
	}
	defer release()

	syncDone := make(chan error, 1)
	go func() {
		_, err := instance.service.Sync(ctx)
		syncDone <- err
	}()
	select {
	case <-idsReached:
	case <-time.After(5 * time.Second):
		t.Fatal("sync round did not reach the remote IDs request")
	}

	type settingsResult struct {
		get KindOptIn
		set KindOptIn
		err error
	}
	settingsDone := make(chan settingsResult, 1)
	go func() {
		var result settingsResult
		enabled := true
		if result.set, result.err = instance.service.KindOptInSet(ctx, KindOptInPatch{KnownHost: &enabled}); result.err == nil {
			result.get, result.err = instance.service.KindOptInGet(ctx)
		}
		if result.err == nil {
			instance.service.updateLinkedPassword(ctx, "alice-password", "alice-new-password")
		}
		settingsDone <- result
	}()
	var result settingsResult
	select {
	case result = <-settingsDone:
	case <-time.After(5 * time.Second):
		t.Fatal("settings calls waited for the blocked sync round")
	}
	if result.err != nil {
		t.Fatal(result.err)
	}
	if !result.set.KnownHost || !result.get.KnownHost {
		t.Fatalf("opt-in after set = %+v, get = %+v, want KnownHost enabled", result.set, result.get)
	}
	secret, err := instance.service.readLinkSecret(ctx)
	if err != nil || secret.Password != "alice-new-password" {
		t.Fatalf("linked password not updated during the round: %v", err)
	}

	release()
	select {
	case err := <-syncDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sync round did not finish after release")
	}
}

func TestServiceShutdownHonorsContextWhileOperationHoldsLock(t *testing.T) {
	instance := newTestInstance(t, true)
	instance.service.engine.opMu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- instance.service.Shutdown(ctx) }()
	select {
	case err := <-shutdownDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown error = %v, want DeadlineExceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown ignored its context while an operation held the engine lock")
	}
	instance.service.engine.opMu.Unlock()
	if err := instance.service.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown after the operation finished: %v", err)
	}
}

package localhelper

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func currentHelper(pid, sessions int) *supervisor.RunningHelper {
	return &supervisor.RunningHelper{
		Protocol: supervisor.ProtocolVersion, PID: pid, ActivityKnown: true,
		Activity: supervisor.ActivitySnapshot{PTY: sessions}, StateDigest: "abcd1234",
		Runtime: &supervisor.RuntimeMetadata{Version: "dev", SHA256: "self"},
	}
}

func TestServiceDoesNotOfferToReplaceANewerHelper(t *testing.T) {
	world := newFakeWorld()
	world.running = currentHelper(11, 3)
	world.running.Runtime = &supervisor.RuntimeMetadata{Version: "9.0.0", SHA256: "newer"}
	config := world.config(t)
	config.selfVersion = func() string { return "1.0.0" }
	service := startService(t, config)
	ready(t, service)
	status := waitState(t, service, StateReady)
	if status.UpdateAvailable || status.ConsentToken != "" {
		t.Fatalf("a newer helper was offered for replacement: %+v", status)
	}
	if err := service.Restart(context.Background(), "1:11:3:1::abcd1234"); err == nil || world.stopCount() != 0 {
		t.Fatalf("restart of a newer helper: err %v, stops %d", err, world.stopCount())
	}
}

func TestServiceTreatsTheSameReleaseOfAnotherExecutableAsCurrent(t *testing.T) {
	world := newFakeWorld()
	world.running = currentHelper(11, 3)
	world.running.Runtime = &supervisor.RuntimeMetadata{Version: "1.4.0", Commit: "abc", SHA256: "agent-binary"}
	config := world.config(t)
	config.selfVersion = func() string { return "1.4.0" }
	config.selfCommit = func() string { return "abc" }
	service := startService(t, config)
	ready(t, service)
	if status := waitState(t, service, StateReady); status.UpdateAvailable || status.ConsentToken != "" {
		t.Fatalf("same release offered as an update: %+v", status)
	}
	// A different commit of the same version still is one.
	world2 := newFakeWorld()
	world2.running = currentHelper(12, 0)
	world2.running.Runtime = &supervisor.RuntimeMetadata{Version: "1.4.0", Commit: "old", SHA256: "agent-binary"}
	config2 := world2.config(t)
	config2.selfVersion = func() string { return "1.4.0" }
	config2.selfCommit = func() string { return "abc" }
	service2 := startService(t, config2)
	ready(t, service2)
	if status := waitState(t, service2, StateReady); !status.UpdateAvailable {
		t.Fatalf("other commit not offered: %+v", status)
	}
}

type stubProvider struct{ base.DurableProvider }

// A status change between wait's snapshot and the provider read must make
// wait look again instead of returning the error of the stale state.
func TestWaitRetriesWhenTheStatusChangesBeforeTheProviderRead(t *testing.T) {
	service := New(Config{StateDir: filepath.Join(t.TempDir(), "state"), Logger: slog.New(slog.DiscardHandler)})
	t.Cleanup(service.Close)
	close(service.checked)
	service.setStatus(Status{State: StateReady}, nil)
	want := stubProvider{}
	calls := 0
	provider := func() (base.DurableProvider, error) {
		calls++
		if calls > 1 {
			return want, nil
		}
		starting := Status{State: StateStarting, Reason: "switching"}
		service.setStatus(starting, nil)
		go service.setStatus(Status{State: StateReady}, nil)
		return nil, &UnavailableError{Status: starting}
	}
	// Starts from Ready, so the first provider read races the switch.
	got, err := service.wait(context.Background(), 10*time.Second, true, provider)
	if err != nil || got != want {
		t.Fatalf("wait = %v, %v; want the provider after the switch", got, err)
	}
}

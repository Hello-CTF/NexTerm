package mount

import (
	"context"
	"testing"
	"time"
)

// within runs fn and fails the test when it does not return in time.
func within[T any](t *testing.T, what string, fn func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- fn() }()
	select {
	case value := <-done:
		return value
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return while another mount command was running", what)
		panic("unreachable")
	}
}

func TestMountCommandsDoNotBlockOtherMountPoints(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	table := "alice@box:/srv on /mnt/slow type fuse.sshfs (rw)\n" +
		"alice@box:/data on /mnt/fast type fuse.sshfs (rw)\n"
	runner := &fakeRunner{
		lookups: map[string]string{"sshfs": "sshfs", "mount": "mount", "fusermount3": "fusermount3"},
		run: func(ctx context.Context, input command) (commandResult, error) {
			switch {
			case input.name == "mount":
				return commandResult{stdout: table}, nil
			case input.name == "sshfs" && input.args[1] == "/mnt/slow":
				select {
				case <-release:
					return commandResult{}, nil
				default:
				}
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return commandResult{}, ctx.Err()
				}
			}
			return commandResult{}, nil
		},
	}
	service := newTestService("linux", runner, &fakeAuditor{})
	ctx := t.Context()

	slow := make(chan error, 1)
	go func() {
		_, err := service.Create(ctx, CreateArgs{SessionID: "session-1", RemotePath: "box:/srv", LocalPoint: "/mnt/slow", Username: "alice"})
		slow <- err
	}()
	<-started

	if err := within(t, "a mount of another point", func() error {
		_, err := service.Create(ctx, CreateArgs{SessionID: "session-1", RemotePath: "box:/data", LocalPoint: "/mnt/fast", Username: "alice"})
		return err
	}); err != nil {
		t.Fatalf("mount of another point: %v", err)
	}
	// A second mount of the same point waits for the first and is then refused.
	duplicate := make(chan error, 1)
	go func() {
		_, err := service.Create(ctx, CreateArgs{SessionID: "session-1", RemotePath: "box:/srv", LocalPoint: "/mnt/slow", Username: "alice"})
		duplicate <- err
	}()
	listed := within(t, "listing", func() []Entry {
		entries, err := service.ListFor(ctx, listRequest{SessionID: "session-1"})
		if err != nil {
			t.Errorf("list: %v", err)
		}
		return entries
	})
	if len(listed) != 1 || listed[0].LocalPoint != "/mnt/fast" {
		t.Fatalf("listing during a running mount = %+v; want only /mnt/fast", listed)
	}

	close(release)
	if err := <-slow; err != nil {
		t.Fatalf("held mount: %v", err)
	}
	if err := <-duplicate; err == nil {
		t.Fatal("a second mount of a point being mounted was accepted")
	}
	entries, err := service.ListFor(ctx, listRequest{SessionID: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("listing after both mounts = %+v; want both", entries)
	}
	if err := service.Remove(ctx, RemoveArgs{LocalPoint: "/mnt/slow", SessionID: "session-1"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := service.Create(ctx, CreateArgs{SessionID: "session-1", RemotePath: "box:/srv", LocalPoint: "/mnt/slow", Username: "alice"}); err != nil {
		t.Fatalf("mount after remove: %v", err)
	}
}

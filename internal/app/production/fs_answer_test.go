package production

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
)

// silentFileSystem never answers and ignores its context, like a directory on a dead mount.
type silentFileSystem struct {
	base.FileSystem
	channel string
	release chan struct{}
}

func (f silentFileSystem) silent() error {
	<-f.release
	return nil
}

func (f silentFileSystem) FileChannel() string { return f.channel }
func (f silentFileSystem) Roots(context.Context) (base.FileSystemRoots, error) {
	return base.FileSystemRoots{}, f.silent()
}
func (f silentFileSystem) List(context.Context, string) ([]base.FileEntry, error) {
	return nil, f.silent()
}
func (f silentFileSystem) Exists(context.Context, string) (bool, error) { return false, nil }
func (f silentFileSystem) CreateFile(context.Context, string) error     { return f.silent() }
func (f silentFileSystem) Mkdir(context.Context, string) error          { return f.silent() }
func (f silentFileSystem) Rename(context.Context, string, string) error { return f.silent() }
func (f silentFileSystem) Delete(context.Context, string, bool) error   { return f.silent() }

type silentFileTransport struct {
	base.Transport
	files base.FileSystem
}

func (t silentFileTransport) FileSystem(context.Context) (base.FileSystem, error) {
	return t.files, nil
}

func silentHost(t *testing.T, channel string) func(ctx context.Context, command, args string) ipc.Response {
	t.Helper()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	manager := session.NewManager(session.Config{OpenAccess: true, Connector: session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
		return silentFileTransport{Transport: local.NewWithConfig(local.Config{Shell: "/bin/sh"}), files: silentFileSystem{channel: channel, release: release}}, nil
	})})
	connected, err := manager.Connect(t.Context(), session.Asset{ID: "silent", Kind: session.KindLocal})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := ipc.NewDispatcher()
	if err := registerFSCommands(dispatcher, manager, nil); err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, command, args string) ipc.Response {
		t.Helper()
		done := make(chan ipc.Response, 1)
		go func() {
			done <- dispatcher.Dispatch(ctx, ipc.Request{Command: command, Args: json.RawMessage(`{"sessionId":"` + connected.ID + `",` + args + `}`)}, ipc.Environment{})
		}()
		select {
		case response := <-done:
			return response
		case <-time.After(5 * time.Second):
			t.Fatalf("%s still waits for a host that never answers", command)
			return ipc.Response{}
		}
	}
}

func TestFileRequestsGiveUpOnAHostThatNeverAnswers(t *testing.T) {
	fast, slow := fsAnswerTimeout, fsSlowAnswerTimeout
	fsAnswerTimeout, fsSlowAnswerTimeout = 30*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { fsAnswerTimeout, fsSlowAnswerTimeout = fast, slow })
	const (
		lookupText = "The host did not answer in time. Refresh to try again. On a Mac, a permission prompt may be waiting on its screen, or NexTerm may need Full Disk Access there; a network drive that is not reachable can also cause this"
		changeText = "The host did not answer in time. The change may still take effect there; refresh to check before you try again"
	)
	type request struct{ command, args, text string }
	lookups := []request{{"fs_roots", `"path":""`, lookupText}, {"fs_list", `"path":"/x"`, lookupText}}
	changes := []request{
		{"fs_create", `"path":"/x"`, changeText},
		{"fs_mkdir", `"path":"/x"`, changeText},
		{"fs_rename", `"from":"/x","to":"/y"`, changeText},
		{"fs_delete", `"path":"/x"`, changeText},
	}
	for channel, requests := range map[string][]request{
		base.FileChannelLocal:  append(lookups, changes...),
		base.FileChannelSFTP:   append(lookups, changes...),
		base.FileChannelDevice: changes,
	} {
		dispatch := silentHost(t, channel)
		for _, request := range requests {
			response := dispatch(t.Context(), request.command, request.args)
			if response.Error == nil || response.Error.Code != ipc.CodeTimeout || response.Error.Message != request.text {
				t.Errorf("%s over %s = %+v, want the timeout %q", request.command, channel, response.Error, request.text)
			}
		}
	}
}

func TestListingEndsWhenItsCallerGivesUp(t *testing.T) {
	dispatch := silentHost(t, base.FileChannelLocal)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	response := dispatch(ctx, "fs_list", `"path":"/x"`)
	if response.Error == nil || response.Error.Code != ipc.Code("cancelled") {
		t.Fatalf("cancelled fs_list = %+v", response.Error)
	}
}

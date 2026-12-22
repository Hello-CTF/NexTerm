package production

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type blockingTransferWriteFS struct {
	base.FileSystem
	started chan context.Context
}

func (f *blockingTransferWriteFS) OpenWrite(ctx context.Context, _ string, _ bool) (base.RemoteWriter, error) {
	return &blockingTransferWriter{ctx: ctx, started: f.started}, nil
}

type blockingTransferWriter struct {
	ctx     context.Context
	started chan context.Context
}

func (w *blockingTransferWriter) Write(_ []byte) (int, error) {
	w.started <- w.ctx
	<-w.ctx.Done()
	return 0, w.ctx.Err()
}

func (w *blockingTransferWriter) Sync() error  { return nil }
func (w *blockingTransferWriter) Close() error { return nil }

func dispatchFSTransferTest(dispatcher *ipc.Dispatcher, ctx context.Context, command string, input any, events ipc.Emitter) ipc.Response {
	payload, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	return dispatcher.Dispatch(ctx, ipc.Request{Command: command, Args: payload}, ipc.Environment{Events: events})
}

func decodeFSTransferTest[T any](t *testing.T, response ipc.Response) T {
	t.Helper()
	if !response.OK {
		t.Fatalf("dispatch failed: %+v", response)
	}
	var result T
	if err := json.Unmarshal(response.Data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func newFSTransferTestDispatcher(t *testing.T, filesystem base.FileSystem, events ipc.Emitter, uploads ...*fsChunkUploadRegistry) (*ipc.Dispatcher, *session.Manager) {
	t.Helper()
	manager := session.NewManager(session.Config{Connector: session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
		return fakeProviderTransport{kind: "ssh", fs: filesystem}, nil
	})})
	t.Cleanup(func() { _ = manager.Close() })
	dispatcher := ipc.NewDispatcher()
	if err := registerFSCommands(dispatcher, manager, nil, uploads...); err != nil {
		t.Fatal(err)
	}
	return dispatcher, manager
}

func TestFSTransferIPCRunningCancelChecksOwner(t *testing.T) {
	started := make(chan context.Context, 1)
	filesystem := &blockingTransferWriteFS{FileSystem: fslocal.New(), started: started}
	dispatcher, manager := newFSTransferTestDispatcher(t, filesystem, nil)
	ownerA := ipc.WithUserID(t.Context(), "owner-a")
	ownerB := ipc.WithUserID(t.Context(), "owner-b")
	connected, err := manager.ConnectFor(ownerA, session.Asset{ID: "asset-transfer-cancel", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "source.bin")
	if err := os.WriteFile(source, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	request := fsRequest{
		SessionID: connected.ID, LocalPath: source, RemotePath: "remote.bin", TaskID: "shared-task", AttemptID: "attempt-running",
	}
	done := make(chan ipc.Response, 1)
	go func() {
		done <- dispatchFSTransferTest(dispatcher, ownerA, "fs_upload", request, nil)
	}()
	var transferCtx context.Context
	select {
	case transferCtx = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("upload did not reach the blocking writer")
	}

	crossOwner := dispatchFSTransferTest(dispatcher, ownerB, "fs_cancel", fsRequest{TaskID: request.TaskID}, nil)
	if crossOwner.OK || crossOwner.Error == nil || crossOwner.Error.Code != ipc.CodeForbidden {
		t.Fatalf("cross-owner cancel = %+v, want forbidden", crossOwner)
	}
	if transferCtx.Err() != nil {
		t.Fatal("cross-owner cancel interrupted the upload")
	}
	canceled := decodeFSTransferTest[bool](t, dispatchFSTransferTest(dispatcher, ownerA, "fs_cancel", fsRequest{TaskID: request.TaskID}, nil))
	if !canceled {
		t.Fatal("owner cancel returned false for a running upload")
	}
	select {
	case response := <-done:
		if response.OK || !errors.Is(response.Error, context.Canceled) {
			t.Fatalf("canceled upload = %+v, want context cancellation", response)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("owner cancel did not unblock the upload")
	}
	after := decodeFSTransferTest[bool](t, dispatchFSTransferTest(dispatcher, ownerA, "fs_cancel", fsRequest{TaskID: request.TaskID}, nil))
	if after {
		t.Fatal("completed upload remained in the cancellation registry")
	}
}

func TestFSTransferIPCCancelBeforeBeginIsNotLost(t *testing.T) {
	started := make(chan context.Context, 1)
	filesystem := &blockingTransferWriteFS{FileSystem: fslocal.New(), started: started}
	dispatcher, manager := newFSTransferTestDispatcher(t, filesystem, nil)
	ownerA := ipc.WithUserID(t.Context(), "owner-a")
	ownerB := ipc.WithUserID(t.Context(), "owner-b")
	connected, err := manager.ConnectFor(ownerA, session.Asset{ID: "asset-transfer-early-cancel", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	request := fsRequest{
		SessionID: connected.ID, LocalPath: filepath.Join(t.TempDir(), "source.bin"), RemotePath: "remote.bin",
		TaskID: "early-task", AttemptID: "early-attempt",
	}
	for index := 0; index < 2; index++ {
		accepted := decodeFSTransferTest[bool](t, dispatchFSTransferTest(dispatcher, ownerA, "fs_cancel", fsRequest{
			TaskID: request.TaskID, AttemptID: request.AttemptID,
		}, nil))
		if !accepted {
			t.Fatalf("pending cancel %d returned false", index+1)
		}
	}
	crossOwner := dispatchFSTransferTest(dispatcher, ownerB, "fs_cancel", fsRequest{
		TaskID: request.TaskID, AttemptID: request.AttemptID,
	}, nil)
	if crossOwner.OK || crossOwner.Error == nil || crossOwner.Error.Code != ipc.CodeForbidden {
		t.Fatalf("cross-owner pending cancel = %+v, want forbidden", crossOwner)
	}

	response := dispatchFSTransferTest(dispatcher, ownerA, "fs_upload", request, nil)
	if response.OK || response.Error == nil || response.Error.Code != ipc.Code("cancelled") || !errors.Is(response.Error, context.Canceled) {
		t.Fatalf("late begin after cancel = %+v, want context.Canceled", response)
	}
	select {
	case <-started:
		t.Fatal("canceled late begin reached the writer")
	default:
	}
	after := decodeFSTransferTest[bool](t, dispatchFSTransferTest(dispatcher, ownerA, "fs_cancel", fsRequest{
		TaskID: request.TaskID, AttemptID: request.AttemptID,
	}, nil))
	if after {
		t.Fatal("consumed cancellation tombstone remained active")
	}
}

func TestFSTransferIPCStagedAndRemoteNotFoundDetailsAreDistinct(t *testing.T) {
	staged := &fakeStagedBlobResolver{dir: t.TempDir()}
	manager := session.NewManager(session.Config{Connector: session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
		return fakeProviderTransport{kind: "ssh", fs: fslocal.New()}, nil
	})})
	t.Cleanup(func() { _ = manager.Close() })
	dispatcher := ipc.NewDispatcher()
	if err := registerFSCommands(dispatcher, manager, staged); err != nil {
		t.Fatal(err)
	}
	ctx := ipc.WithUserID(t.Context(), "owner-a")
	connected, err := manager.ConnectFor(ctx, session.Asset{ID: "asset-transfer-staged-detail", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	stagedFailure := dispatchFSTransferTest(dispatcher, ctx, "fs_upload", fsRequest{
		SessionID: connected.ID, LocalPath: "other-id/upload.bin", RemotePath: "remote.bin",
		TaskID: "staged-task", AttemptID: "staged-attempt",
	}, nil)
	if stagedFailure.OK || stagedFailure.Error == nil || stagedFailure.Error.Code != ipc.CodeNotFound {
		t.Fatalf("staged failure = %+v, want not_found", stagedFailure)
	}
	detail, ok := stagedFailure.Error.Detail.(map[string]any)
	if !ok || detail["resource"] != "local_staging" || detail["reason"] != "staged_not_found" {
		t.Fatalf("staged detail = %#v, want local_staging/staged_not_found", stagedFailure.Error.Detail)
	}

	remoteFailure := dispatchFSTransferTest(dispatcher, ctx, "fs_download", fsRequest{
		SessionID: connected.ID, LocalPath: "staged-id/download.bin", RemotePath: filepath.Join(t.TempDir(), "missing.bin"),
		TaskID: "remote-task", AttemptID: "remote-attempt",
	}, nil)
	if remoteFailure.OK || remoteFailure.Error == nil || remoteFailure.Error.Code != ipc.CodeNotFound {
		t.Fatalf("remote failure = %+v, want not_found", remoteFailure)
	}
	detail, ok = remoteFailure.Error.Detail.(map[string]any)
	if !ok || detail["resource"] != "path" || detail["resource"] == "local_staging" {
		t.Fatalf("remote detail = %#v, must not be classified as local staging", remoteFailure.Error.Detail)
	}
}

// breakingLinkFS ends every transfer after breakAfter bytes of a file, until it is set to 0, and counts the bytes read.
type breakingLinkFS struct {
	base.FileSystem
	breakAfter int64
	read       int64
}

var errLinkBroken = errors.New("link broken")

func (f *breakingLinkFS) OpenRead(ctx context.Context, path string) (base.RemoteReader, error) {
	reader, err := f.FileSystem.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	return &breakingLinkReader{RemoteReader: reader, fs: f, left: f.breakAfter}, nil
}

func (f *breakingLinkFS) OpenWrite(ctx context.Context, path string, appendMode bool) (base.RemoteWriter, error) {
	writer, err := f.FileSystem.OpenWrite(ctx, path, appendMode)
	if err != nil {
		return nil, err
	}
	return &breakingLinkWriter{RemoteWriter: writer, breaks: f.breakAfter > 0, left: f.breakAfter}, nil
}

type breakingLinkReader struct {
	base.RemoteReader
	fs   *breakingLinkFS
	left int64
}

func (r *breakingLinkReader) ModTime() time.Time {
	return r.RemoteReader.(interface{ ModTime() time.Time }).ModTime()
}

func (r *breakingLinkReader) Seek(offset int64, whence int) (int64, error) {
	return r.RemoteReader.(io.Seeker).Seek(offset, whence)
}

func (r *breakingLinkReader) Read(p []byte) (int, error) {
	if r.fs.breakAfter > 0 {
		if r.left <= 0 {
			return 0, errLinkBroken
		}
		p = p[:min(int64(len(p)), r.left)]
	}
	n, err := r.RemoteReader.Read(p)
	r.left -= int64(n)
	r.fs.read += int64(n)
	return n, err
}

type breakingLinkWriter struct {
	base.RemoteWriter
	breaks bool
	left   int64
}

func (w *breakingLinkWriter) Write(p []byte) (int, error) {
	if w.breaks && w.left < int64(len(p)) {
		n, _ := w.RemoteWriter.Write(p[:w.left])
		w.left -= int64(n)
		return n, errLinkBroken
	}
	n, err := w.RemoteWriter.Write(p)
	w.left -= int64(n)
	return n, err
}

// PrefixChecksum stands for the shell of the host, which reads nothing over the link.
func (f *breakingLinkFS) PrefixChecksum(_ context.Context, path string, length int64) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data[:length])
	return hex.EncodeToString(sum[:]), nil
}

func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestFSTransferIPCResumesTheTaskOfItsOwner(t *testing.T) {
	const size, broken = 6 << 20, 4 << 20
	payload := bytes.Repeat([]byte("0123456789abcdef"), size/16)
	link := &breakingLinkFS{FileSystem: fslocal.New(), breakAfter: broken}
	events := &fsEventRecorder{}
	dispatcher, manager := newFSTransferTestDispatcher(t, link, events)
	ctx := ipc.WithUserID(t.Context(), "owner-a")
	connected, err := manager.ConnectFor(ctx, session.Asset{ID: "asset-transfer-resume", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	remoteDir, localDir := t.TempDir(), t.TempDir()
	remote, local := filepath.Join(remoteDir, "file.bin"), filepath.Join(localDir, "file.bin")
	if err := os.WriteFile(remote, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	request := fsRequest{SessionID: connected.ID, RemotePath: remote, LocalPath: local, TaskID: "task", AttemptID: "1"}
	if response := dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, events); response.OK {
		t.Fatal("the download over a broken link succeeded")
	}
	if data, err := os.ReadFile(local); err != nil || string(data) != "previous" {
		t.Fatalf("a failed download changed its target: %d bytes, %v", len(data), err)
	}
	if names := filesIn(t, localDir); len(names) != 2 {
		t.Fatalf("local files = %v, want the target and the partial file", names)
	}
	discard := func(owner string) {
		t.Helper()
		if response := dispatchFSTransferTest(dispatcher, ipc.WithUserID(t.Context(), owner), "fs_transfer_discard", fsTransferDiscardRequest{TaskID: "task"}, events); !response.OK {
			t.Fatalf("discard: %+v", response)
		}
	}
	discard("owner-b")
	if names := filesIn(t, localDir); len(names) != 2 {
		t.Fatalf("another owner discarded the partial file: %v", names)
	}

	link.breakAfter, link.read = 0, 0
	request.AttemptID, request.Resume = "2", true
	if got := decodeFSTransferTest[int64](t, dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, events)); got != size {
		t.Fatalf("resumed download = %d bytes, want %d", got, size)
	}
	if data, err := os.ReadFile(local); err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("resumed download differs from its source: %d bytes, %v", len(data), err)
	}
	if link.read > size-broken {
		t.Fatalf("the resume read %d bytes again, want at most the missing %d", link.read, size-broken)
	}
	if names := filesIn(t, localDir); len(names) != 1 {
		t.Fatalf("local files after the resume = %v", names)
	}
	events.mu.Lock()
	for _, event := range events.events {
		if progress, ok := event.Payload.(fslocal.Progress); event.Event == ipc.TopicFSProgress && (!ok || progress.TaskID != "task") {
			t.Fatalf("progress = %#v, want the task's", event.Payload)
		}
	}
	events.mu.Unlock()

	// A partial upload is on the host, and goes when the task is cleared.
	link.breakAfter = broken
	request = fsRequest{SessionID: connected.ID, RemotePath: filepath.Join(remoteDir, "up.bin"), LocalPath: local, TaskID: "task", AttemptID: "3"}
	if response := dispatchFSTransferTest(dispatcher, ctx, "fs_upload", request, events); response.OK {
		t.Fatal("the upload over a broken link succeeded")
	}
	if names := filesIn(t, remoteDir); len(names) != 2 {
		t.Fatalf("remote files = %v, want the source and the partial file", names)
	}
	discard("owner-a")
	deadline := time.Now().Add(5 * time.Second)
	for len(filesIn(t, remoteDir)) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("the partial upload stayed on the host: %v", filesIn(t, remoteDir))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// growingFS appends to a file between asking for its size and opening it, like a log that is being written.
type growingFS struct {
	base.FileSystem
}

func (f growingFS) OpenRead(ctx context.Context, path string) (base.RemoteReader, error) {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	_, err = file.WriteString("more")
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	return f.FileSystem.OpenRead(ctx, path)
}

func TestFSDownloadReservesTheSizeOfTheFile(t *testing.T) {
	staged := &fakeStagedBlobResolver{dir: t.TempDir(), grantSize: true}
	manager := session.NewManager(session.Config{Connector: session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
		return fakeProviderTransport{kind: "ssh", fs: growingFS{FileSystem: fslocal.New()}}, nil
	})})
	t.Cleanup(func() { _ = manager.Close() })
	dispatcher := ipc.NewDispatcher()
	if err := registerFSCommands(dispatcher, manager, staged); err != nil {
		t.Fatal(err)
	}
	ctx := ipc.WithUserID(t.Context(), "owner-a")
	connected, err := manager.ConnectFor(ctx, session.Asset{ID: "asset", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(t.TempDir(), "log")
	for index, content := range []string{"", "some lines"} {
		if err := os.WriteFile(remote, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		request := fsRequest{SessionID: connected.ID, RemotePath: remote, LocalPath: "staged-id/log", TaskID: "t" + content}
		got := decodeFSTransferTest[int64](t, dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, &fsEventRecorder{}))
		if got != int64(len(content)+len("more")) {
			t.Fatalf("download %d = %d bytes", index, got)
		}
		if size := staged.sizes[index]; size <= 0 || size > 2<<20 {
			t.Fatalf("reserved %d bytes for a file of %d", size, len(content))
		}
	}
	if staged.reserved.Load() != 0 {
		t.Fatal("a finished download still holds its reservation")
	}
}

func TestFSPartialRegistryHandsAPartialFileToOneAttempt(t *testing.T) {
	dir := t.TempDir()
	registry := newFSPartialRegistry(nil)
	source := filepath.Join(dir, "source")
	if err := os.WriteFile(source, make([]byte, 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := fsPartialSpec{sessionID: "s", localPath: filepath.Join(dir, "target"), remotePath: source}
	fail := func(taskID string) *fslocal.Partial {
		t.Helper()
		partial := registry.take("o", taskID, spec, false)
		link := &breakingLinkFS{FileSystem: fslocal.New(), breakAfter: 2 << 20}
		if _, err := fslocal.Download(t.Context(), link, source, spec.localPath, fslocal.TransferOptions{Partial: partial}); !errors.Is(err, errLinkBroken) {
			t.Fatal(err)
		}
		registry.keep("o", taskID, spec, partial)
		return partial
	}
	kept := fail("a")
	var wait sync.WaitGroup
	var handed atomic.Int32
	for range 8 {
		wait.Go(func() {
			if registry.take("o", "a", spec, false) == kept {
				handed.Add(1)
			}
		})
	}
	wait.Wait()
	if handed.Load() != 1 {
		t.Fatalf("the partial file went to %d attempts, want 1", handed.Load())
	}
	registry.keep("o", "a", spec, kept)
	other := spec
	other.localPath += "2"
	if registry.take("o", "a", other, false).Path() != "" {
		t.Fatal("a task with another target got the old partial file")
	}
	if _, err := os.Stat(kept.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the partial file of the old target stayed: %v", err)
	}
	last := fail("b")
	registry.close()
	if _, err := os.Stat(last.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("closing kept the partial file: %v", err)
	}
}

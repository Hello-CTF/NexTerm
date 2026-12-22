package production

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fs/chunked"
	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

func TestDownloadStagingRecordFollowsThePartialFile(t *testing.T) {
	record := newDownloadStagingRecord(filepath.Join(t.TempDir(), downloadStagingEntry))
	uploads := newFSChunkUploadRegistry()
	uploads.downloadStaging = record
	link := &breakingLinkFS{FileSystem: fslocal.New(), breakAfter: 2 << 20}
	dispatcher, manager := newFSTransferTestDispatcher(t, link, nil, uploads)
	ctx := ipc.WithUserID(t.Context(), "owner-a")
	connected, err := manager.ConnectFor(ctx, session.Asset{ID: "asset-staging-record", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	remote, dir := filepath.Join(t.TempDir(), "remote"), t.TempDir()
	local := filepath.Join(dir, "local")
	writeLocalFile(t, remote, string(make([]byte, 3<<20)))
	request := fsRequest{SessionID: connected.ID, RemotePath: remote, LocalPath: local, TaskID: "t", AttemptID: "1"}
	fail := func(attempt string) string {
		t.Helper()
		request.AttemptID = attempt
		if response := dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, nil); response.OK {
			t.Fatal("the download over a broken link succeeded")
		}
		names := filesIn(t, dir)
		if len(names) != 1 {
			t.Fatalf("files = %v, want the partial one", names)
		}
		path := filepath.Join(dir, names[0])
		if got := record.recorded(); !slices.Equal(got, []string{path}) {
			t.Fatalf("recorded %v, want %s", got, path)
		}
		return path
	}
	fail("1")
	if response := dispatchFSTransferTest(dispatcher, ctx, "fs_transfer_discard", fsTransferDiscardRequest{TaskID: "t"}, nil); !response.OK {
		t.Fatalf("discard = %+v", response)
	}
	if got := record.recorded(); len(got) != 0 || len(filesIn(t, dir)) != 0 {
		t.Fatalf("after a discard: recorded %v, files %v", got, filesIn(t, dir))
	}
	fail("2")
	link.breakAfter, request.AttemptID, request.Resume = 0, "3", true
	decodeFSTransferTest[int64](t, dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, nil))
	if got := record.recorded(); len(got) != 0 || !slices.Equal(filesIn(t, dir), []string{"local"}) {
		t.Fatalf("after completion: recorded %v, files %v", got, filesIn(t, dir))
	}
}

func TestStartDeletesOnlyTheStagingFilesOfAnEarlierProcess(t *testing.T) {
	dir, data := t.TempDir(), filepath.Join(t.TempDir(), downloadStagingEntry)
	staged := func(name string) string { return chunked.StagingPath(filepath.Join(dir, name), ids.New(), "commit") }
	left, unrecorded, folder, link := staged("left"), staged("unrecorded"), staged("folder"), staged("link")
	user := filepath.Join(dir, "user.txt")
	for _, path := range []string{left, unrecorded, user} {
		writeLocalFile(t, path, "content")
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(user, link); err != nil {
		t.Skip("no links here:", err)
	}
	earlier := newDownloadStagingRecord(data)
	for _, path := range []string{left, folder, link, user, staged("gone")} {
		earlier.add(path)
	}
	// A damaged entry must not turn into a file to delete.
	writeLocalFile(t, filepath.Join(data, ids.New()), user)

	uploads := newFSChunkUploadRegistry()
	uploads.downloadStaging = newDownloadStagingRecord(data)
	if err := uploads.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); len(filesIn(t, data)) != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("entries stayed: %v", filesIn(t, data))
		}
	}
	if _, err := os.Lstat(left); err == nil {
		t.Fatal("the file of the killed process stayed")
	}
	for _, path := range []string{unrecorded, folder, link, user} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("%s was deleted", path)
		}
	}
}

func TestErasingLocalDataCoversTheStagingRecord(t *testing.T) {
	if !slices.Contains(platform.LocalDataEntries, downloadStagingEntry) {
		t.Fatalf("%s is not erased", downloadStagingEntry)
	}
}

// On Android 8 and 9 a folder download stays in the app folder, where the user may already have the file.
func TestFolderDownloadIntoTheAppFolderKeepsTheFileThatIsThere(t *testing.T) {
	_, root := useMobileSaves(t)
	link := &breakingLinkFS{FileSystem: fslocal.New(), breakAfter: 2 << 20}
	dispatcher, manager := newFSTransferTestDispatcher(t, link, nil)
	if err := registerLocalFolderCommands(dispatcher); err != nil {
		t.Fatal(err)
	}
	ctx := ipc.WithUserID(t.Context(), "owner-a")
	connected, err := manager.ConnectFor(ctx, session.Asset{ID: "asset-app-folder", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	remote, target := filepath.Join(t.TempDir(), "remote"), filepath.Join(root, "proj", "a.txt")
	writeLocalFile(t, target, "old")
	unchanged := func(when string) {
		t.Helper()
		if data, err := os.ReadFile(target); err != nil || string(data) != "old" {
			t.Fatalf("%s: %d bytes, %v", when, len(data), err)
		}
		// What is pending and incomplete is deleted when the app starts again.
		if saves := pendingSaves(t, dispatcher); len(saves) != 0 {
			t.Fatalf("%s: pending %+v", when, saves)
		}
	}
	discard := func() {
		t.Helper()
		for command, input := range map[string]any{
			"fs_transfer_discard":    fsTransferDiscardRequest{TaskID: "t"},
			"local_file_save_settle": localFileSaveSettleRequest{Path: target, Remove: true},
		} {
			if response := dispatchFSTransferTest(dispatcher, ctx, command, input, nil); !response.OK {
				t.Fatalf("%s = %+v", command, response)
			}
		}
	}
	discard()
	unchanged("a queued download was cancelled and cleared")

	request := fsRequest{SessionID: connected.ID, RemotePath: remote, LocalPath: target, TaskID: "t", AttemptID: "1"}
	if response := dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, nil); response.OK {
		t.Fatal("a missing remote file was downloaded")
	}
	unchanged("the remote file could not be opened")

	content := string(make([]byte, 3<<20))
	writeLocalFile(t, remote, content)
	request.AttemptID = "2"
	if response := dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, nil); response.OK {
		t.Fatal("the download over a broken link succeeded")
	}
	unchanged("the link broke")
	discard()
	unchanged("the failed download was cleared")
	if names := filesIn(t, filepath.Dir(target)); len(names) != 1 {
		t.Fatalf("files = %v", names)
	}

	link.breakAfter, request.AttemptID = 0, "3"
	decodeFSTransferTest[int64](t, dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, nil))
	if data, err := os.ReadFile(target); err != nil || string(data) != content {
		t.Fatalf("after the download: %d bytes, %v", len(data), err)
	}
}

func TestStagingRecordWaitsForAnUnmountedDrive(t *testing.T) {
	record := newDownloadStagingRecord(filepath.Join(t.TempDir(), downloadStagingEntry))
	drive := filepath.Join(t.TempDir(), "drive")
	path := chunked.StagingPath(filepath.Join(drive, "file"), ids.New(), "commit")
	record.add(path)
	record.remove(record.recorded())
	if got := record.recorded(); !slices.Equal(got, []string{path}) {
		t.Fatalf("recorded without the drive = %v", got)
	}
	writeLocalFile(t, path, "content")
	record.remove(record.recorded())
	if got := record.recorded(); len(got) != 0 || len(filesIn(t, drive)) != 0 {
		t.Fatalf("with the drive: recorded %v, files %v", got, filesIn(t, drive))
	}
}

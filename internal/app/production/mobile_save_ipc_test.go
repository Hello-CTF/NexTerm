package production

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

func useMobileSaves(t *testing.T) (*platform.MobileSaves, string) {
	t.Helper()
	root := t.TempDir()
	saves := platform.NewMobileSaves(root, filepath.Join(t.TempDir(), "ledger"))
	original := mobileSaves
	mobileSaves = func() *platform.MobileSaves { return saves }
	t.Cleanup(func() { mobileSaves = original })
	return saves, root
}

func usePickedFiles(t *testing.T) (*platform.PickedFiles, string) {
	t.Helper()
	data := t.TempDir()
	cache := filepath.Join(data, "cache", "wails-picker")
	picked := platform.NewPickedFiles(cache, filepath.Join(data, "keys"))
	original := pickedFiles
	pickedFiles = func() *platform.PickedFiles { return picked }
	t.Cleanup(func() { pickedFiles = original })
	return picked, cache
}

func pendingSaves(t *testing.T, dispatcher *ipc.Dispatcher) []platform.MobileSave {
	t.Helper()
	return decodeFSTransferTest[localFileSavePendingDTO](t, dispatchFSTransferTest(dispatcher, t.Context(), "local_file_save_pending", struct{}{}, nil)).Saves
}

func TestLocalFileWritePartBuildsTheFileOnce(t *testing.T) {
	dispatcher := newLocalFolderDispatcher(t)
	dir := filepath.Join(t.TempDir(), "nested")
	path := filepath.Join(dir, "a.bin")
	send := func(part string, offset int64, content string, last bool) ipc.Response {
		return dispatchFSTransferTest(dispatcher, t.Context(), "local_file_write_part", localFileWritePartRequest{
			Path: path, Part: part, Offset: offset, ContentBase64: base64.StdEncoding.EncodeToString([]byte(content)), Last: last,
		}, nil)
	}
	decodeFSTransferTest[localFileWriteDTO](t, send("aaaaaaaa", 0, "hel", false))
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("an incomplete file is visible under its name")
	}
	if result := decodeFSTransferTest[localFileWriteDTO](t, send("aaaaaaaa", 3, "lo", true)); result.Exists || result.Bytes != 5 {
		t.Fatalf("result = %+v", result)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "hello" {
		t.Fatalf("content = %q, %v", data, err)
	}
	if result := decodeFSTransferTest[localFileWriteDTO](t, send("bbbbbbbb", 0, "other", true)); !result.Exists {
		t.Fatalf("an existing file was not reported: %+v", result)
	}

	path = filepath.Join(dir, "b.bin")
	decodeFSTransferTest[localFileWriteDTO](t, send("cccccccc", 0, "abc", false))
	if gap := send("cccccccc", 5, "x", true); gap.OK {
		t.Fatal("a gap was accepted")
	}
	decodeFSTransferTest[localFileWriteDTO](t, send("dddddddd", 0, "abc", false))
	// The name was taken while the parts arrived.
	writeLocalFile(t, path, "first")
	if result := decodeFSTransferTest[localFileWriteDTO](t, send("dddddddd", 3, "d", true)); !result.Exists {
		t.Fatalf("result = %+v", result)
	}
	path = filepath.Join(dir, "c.bin")
	decodeFSTransferTest[localFileWriteDTO](t, send("eeeeeeee", 0, "abc", false))
	if aborted := dispatchFSTransferTest(dispatcher, t.Context(), "local_file_write_part", localFileWritePartRequest{Path: path, Part: "eeeeeeee", Abort: true}, nil); !aborted.OK {
		t.Fatalf("abort = %+v", aborted)
	}
	if bad := send("../escape", 0, "x", true); bad.OK {
		t.Fatal("an unsafe part name was accepted")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("parts were left behind: %v, %v", entries, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "b.bin")); string(data) != "first" {
		t.Fatalf("an existing file was replaced: %q", data)
	}
}

func TestFSDownloadRecordsWhatMustBePublished(t *testing.T) {
	_, root := useMobileSaves(t)
	ctx := ipc.WithUserID(t.Context(), "owner-a")
	link := &breakingLinkFS{FileSystem: fslocal.New(), breakAfter: 3}
	dispatcher, manager := newFSTransferTestDispatcher(t, link, nil)
	if err := registerLocalFolderCommands(dispatcher); err != nil {
		t.Fatal(err)
	}
	connected, err := manager.ConnectFor(ctx, session.Asset{ID: "asset-mobile-save", Kind: session.KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(t.TempDir(), "a.txt")
	writeLocalFile(t, remote, "abcdef")
	target := filepath.Join(root, "dl-aaaaaaaa", "a.txt")
	request := fsRequest{SessionID: connected.ID, RemotePath: remote, LocalPath: target, TaskID: "t", AttemptID: "1"}
	if response := dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, nil); response.OK {
		t.Fatal("the download over a broken link succeeded")
	}
	if saves := pendingSaves(t, dispatcher); len(saves) != 1 || saves[0].State != platform.MobileSaveFailed {
		t.Fatalf("after a failure: %+v", saves)
	}
	// What another process left under that name is no part of this file.
	writeLocalFile(t, target, "XX")
	link.breakAfter = 0
	request.AttemptID, request.Resume = "2", true
	decodeFSTransferTest[int64](t, dispatchFSTransferTest(dispatcher, ctx, "fs_download", request, nil))
	if saves := pendingSaves(t, dispatcher); len(saves) != 1 || saves[0].State != platform.MobileSaveReady || saves[0].Path != target || saves[0].Name != "a.txt" {
		t.Fatalf("after the download: %+v", saves)
	}
	if response := dispatchFSTransferTest(dispatcher, t.Context(), "local_file_save_settle", localFileSaveSettleRequest{Path: target, Remove: true}, nil); !response.OK {
		t.Fatalf("settle = %+v", response)
	}
	if _, err := os.Lstat(target); err == nil || len(pendingSaves(t, dispatcher)) != 0 {
		t.Fatal("the published file or its entry stayed")
	}
	outside := dispatchFSTransferTest(dispatcher, t.Context(), "local_file_save_settle", localFileSaveSettleRequest{Path: remote, Remove: true}, nil)
	if outside.OK || outside.Error.Code != ipc.CodeBadParam {
		t.Fatalf("a path outside the download directory = %+v", outside)
	}
}

func TestPickedKeySavedByPathLeavesThePickerCache(t *testing.T) {
	_, cache := usePickedFiles(t)
	dispatcher, database, _, _ := newAssetLifecycleFixture(t)
	create := func(path string) string {
		t.Helper()
		args, err := json.Marshal(map[string]any{"args": map[string]any{"kind": "ssh", "name": "a", "host": "h", "port": 22, "authKind": "key", "keyPath": path}})
		if err != nil {
			t.Fatal(err)
		}
		asset := decodeFSTransferTest[assetDTO](t, dispatcher.Dispatch(t.Context(), ipc.Request{Command: "asset_create", Args: args}, ipc.Environment{}))
		return *asset.KeyPath
	}
	key := filepath.Join(cache, "p7", "id_rsa")
	writeLocalFile(t, key, "key")
	kept := create(key)
	if data, err := os.ReadFile(kept); err != nil || string(data) != "key" || kept == key {
		t.Fatalf("saved %q: %q, %v", kept, data, err)
	}
	if plain := create("/home/me/id_rsa"); plain != "/home/me/id_rsa" {
		t.Fatalf("an ordinary path became %q", plain)
	}

	// A path an old version saved keeps its copy; an unreferenced copy of that version goes.
	host, auth, saved := "h", "key", "/data/user/0/app/cache/wails-picker/11/id_rsa"
	if _, err := database.AssetCreate(t.Context(), store.AssetInput{Kind: "ssh", Name: "old", Host: &host, AuthKind: &auth, KeyPath: &saved, OptionsJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"11", "12", "p13"} {
		writeLocalFile(t, filepath.Join(cache, folder, "id_rsa"), "key")
	}
	sweepMobileLeftovers(t.Context(), nil, pickedFiles(), database, time.Now().Add(time.Hour))
	entries, err := os.ReadDir(cache)
	if err != nil || len(entries) != 1 || entries[0].Name() != "11" {
		t.Fatalf("left in the cache: %v, %v", entries, err)
	}
}

func TestKeptKeysAreDeletedOnceNothingRefersToThem(t *testing.T) {
	picked, cache := usePickedFiles(t)
	database, err := store.OpenInMemory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	credentialVault := vault.Load(t.Context(), database)
	if err := credentialVault.InitMaster(t.Context(), "test password"); err != nil {
		t.Fatal(err)
	}
	keep := func(name string) string {
		key := filepath.Join(cache, name, "id_rsa")
		writeLocalFile(t, key, "key")
		kept, err := picked.Keep(key)
		if err != nil {
			t.Fatal(err)
		}
		return kept
	}
	byHost, byCredential, byOptions, unused := keep("p1"), keep("p2"), keep("p3"), keep("p10")
	host, auth := "h", "key"
	options, _ := json.Marshal(map[string]string{"certPath": byOptions})
	asset, err := database.AssetCreate(t.Context(), store.AssetInput{Kind: "ssh", Name: "a", Host: &host, AuthKind: &auth, KeyPath: &byHost, OptionsJSON: string(options)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := putProductionCredential(t.Context(), credentialVault, database, "", "k", vault.KindPrivateKey, vault.ReferencedPrivateKey(byCredential, nil).Encode()); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	expect := func(step string, want map[string]bool) {
		t.Helper()
		for path, exists := range want {
			if _, err := os.Stat(path); (err == nil) != exists {
				t.Fatalf("%s: %s exists = %v, want %v", step, path, err == nil, exists)
			}
		}
	}

	sweepKeptKeys(t.Context(), picked, credentialVault, database, time.Now().Add(-time.Hour))
	expect("copies of this run", map[string]bool{byHost: true, byCredential: true, byOptions: true, unused: true})

	credentialVault.Lock()
	sweepKeptKeys(t.Context(), picked, credentialVault, database, later)
	expect("locked vault", map[string]bool{byHost: true, byCredential: true, byOptions: true, unused: true})

	if err := credentialVault.UnlockMaster(t.Context(), "test password"); err != nil {
		t.Fatal(err)
	}
	sweepKeptKeys(t.Context(), picked, credentialVault, database, later)
	expect("open vault", map[string]bool{byHost: true, byCredential: true, byOptions: true, unused: false})

	if err := database.AssetDelete(t.Context(), asset.ID); err != nil {
		t.Fatal(err)
	}
	sweepKeptKeys(t.Context(), picked, credentialVault, database, later)
	expect("deleted host", map[string]bool{byHost: false, byCredential: true, byOptions: false})
}

func TestLocalFileShareValidatesDownloadDirAndDelegates(t *testing.T) {
	dispatcher := newLocalFolderDispatcher(t)
	root := t.TempDir()
	outside := t.TempDir()

	insideFile := filepath.Join(root, "nexterm-debug-a.zip")
	writeLocalFile(t, insideFile, "zip")
	outsideFile := filepath.Join(outside, "secret.txt")
	writeLocalFile(t, outsideFile, "secret")

	origValidate := validateMobileShare
	origShare := shareMobileFile
	var sharedPath string
	validateMobileShare = func(path string) (string, error) {
		return platform.ValidateMobileDownloadFileInDir(root, path)
	}
	shareMobileFile = func(path string) bool {
		sharedPath = path
		return true
	}
	t.Cleanup(func() {
		validateMobileShare = origValidate
		shareMobileFile = origShare
	})

	realInside, err := filepath.EvalSymlinks(insideFile)
	if err != nil {
		t.Fatal(err)
	}

	okResp := dispatchFSTransferTest(dispatcher, t.Context(), "local_file_share", localFileShareRequest{Path: insideFile}, nil)
	if shared := decodeFSTransferTest[bool](t, okResp); !shared {
		t.Fatal("expected local_file_share to return true")
	}
	if sharedPath != realInside {
		t.Fatalf("sharedPath = %q, want %q", sharedPath, realInside)
	}

	sharedPath = ""
	badResp := dispatchFSTransferTest(dispatcher, t.Context(), "local_file_share", localFileShareRequest{Path: outsideFile}, nil)
	if badResp.OK || badResp.Error == nil || badResp.Error.Code != ipc.CodeBadParam {
		t.Fatalf("outside path response = %+v, want bad_param", badResp)
	}
	if sharedPath != "" {
		t.Fatalf("shareMobileFile should not be called for outside path, got %q", sharedPath)
	}

	dirResp := dispatchFSTransferTest(dispatcher, t.Context(), "local_file_share", localFileShareRequest{Path: root}, nil)
	if dirResp.OK || dirResp.Error == nil || dirResp.Error.Code != ipc.CodeBadParam {
		t.Fatalf("directory path response = %+v, want bad_param", dirResp)
	}
}

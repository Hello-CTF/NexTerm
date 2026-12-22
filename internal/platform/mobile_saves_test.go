package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeSaved(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func pendingStates(t *testing.T, saves *MobileSaves) map[string]string {
	t.Helper()
	list, err := saves.Pending()
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, save := range list {
		states[save.Path] = save.State
	}
	return states
}

func TestMobileDownloadPathSeparatesSavesOfOneName(t *testing.T) {
	root := t.TempDir()
	orig := androidSharedStorageRoot
	androidSharedStorageRoot = root
	t.Cleanup(func() { androidSharedStorageRoot = orig })
	resolve := func(target string) string {
		t.Helper()
		got, ok, err := mobileDownloadPath(MobileDownloadPrefix+target, "android",
			func() (string, bool) { return "/data/data/com.example.nexterm/files", true },
			func() (string, error) { return "", errors.New("unused") })
		if err != nil || !ok {
			t.Fatalf("%q: ok=%v err=%v", target, ok, err)
		}
		return got
	}
	dir := filepath.Join(root, "0", "Android", "data", "com.example.nexterm", "files", "Download")
	if got := resolve("dl-aaaaaaaa/a.txt"); got != filepath.Join(dir, "dl-aaaaaaaa", "a.txt") {
		t.Fatalf("got %q", got)
	}
	if got := resolve("dl-bbbbbbbb/a.txt"); got != filepath.Join(dir, "dl-bbbbbbbb", "a.txt") {
		t.Fatalf("got %q", got)
	}
	for _, target := range []string{"dl-aaaaaaaa/../../x.txt", "dl-aaaaaaaa/..\\x.txt"} {
		if got := resolve(target); got != filepath.Join(dir, "dl-aaaaaaaa", "x.txt") {
			t.Fatalf("%q: got %q", target, got)
		}
	}
}

func TestMobileDownloadPathGivesFreeNamesOnIOS(t *testing.T) {
	home := t.TempDir()
	resolve := func(target string) string {
		t.Helper()
		got, _, err := mobileDownloadPath(MobileDownloadPrefix+target, "ios",
			func() (string, bool) { return "", false },
			func() (string, error) { return home, nil })
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Base(got)
	}
	writeSaved(t, filepath.Join(home, "Documents", "a.tar.gz"))
	first := resolve("dl-ios00001/a.tar.gz")
	if first != "a (1).tar.gz" {
		t.Fatalf("got %q", first)
	}
	// Not written yet, but promised to the first save.
	if got := resolve("dl-ios00002/a.tar.gz"); got != "a (2).tar.gz" {
		t.Fatalf("got %q", got)
	}
	writeSaved(t, filepath.Join(home, "Documents", first))
	if got := resolve("dl-ios00001/a.tar.gz"); got != first {
		t.Fatalf("a resume must find its own file: got %q", got)
	}
}

func TestMobileSavesPublishOnlyCompleteFiles(t *testing.T) {
	root, ledger := t.TempDir(), filepath.Join(t.TempDir(), "ledger")
	saves := NewMobileSaves(root, ledger)
	done, partial, running := filepath.Join(root, "dl-1", "a"), filepath.Join(root, "dl-2", "a"), filepath.Join(root, "dl-3", "a")
	recording := filepath.Join(root, "dl-4", "a.log")
	for _, path := range []string{done, partial, running, recording} {
		writeSaved(t, path)
	}
	saves.Begin(done)(true)
	saves.Begin(partial)(false)
	endRunning := saves.Begin(running)
	saves.Recording(recording, "tab-1")

	want := map[string]string{done: MobileSaveReady, partial: MobileSaveFailed, running: MobileSaveActive, recording: MobileSaveRecording}
	if got := pendingStates(t, saves); !equalStates(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// A new process: nothing is written any more and the recording ended.
	next := NewMobileSaves(root, ledger)
	want[running], want[recording] = MobileSaveInterrupted, MobileSaveReady
	if got := pendingStates(t, next); !equalStates(got, want) {
		t.Fatalf("after a restart: got %v, want %v", got, want)
	}
	endRunning(true)
	if got := pendingStates(t, saves)[running]; got != MobileSaveReady {
		t.Fatalf("got %q", got)
	}
}

func equalStates(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func TestMobileSavesSettle(t *testing.T) {
	root := t.TempDir()
	saves := NewMobileSaves(root, filepath.Join(t.TempDir(), "ledger"))
	published, kept, gone := filepath.Join(root, "trzsz-1", "docs", "a"), filepath.Join(root, "dl-1", "b"), filepath.Join(root, "dl-2", "c")
	for _, path := range []string{published, kept, gone} {
		writeSaved(t, path)
		if err := saves.Ready(path, "docs/x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := saves.Settle(published, true); err != nil {
		t.Fatal(err)
	}
	if err := saves.Settle(kept, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if got := pendingStates(t, saves); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if fileExists(filepath.Join(root, "trzsz-1")) || !fileExists(kept) || !fileExists(root) {
		t.Fatal("settling must delete the published file with its folders and nothing else")
	}
	outside := filepath.Join(t.TempDir(), "x")
	writeSaved(t, outside)
	for _, path := range []string{outside, root, root + "/../x", "relative"} {
		if err := saves.Settle(path, true); !errors.Is(err, ErrOutsideMobileDownloads) {
			t.Fatalf("%q: %v", path, err)
		}
		if err := saves.Ready(path, "x"); !errors.Is(err, ErrOutsideMobileDownloads) {
			t.Fatalf("%q: %v", path, err)
		}
	}
	if !fileExists(outside) {
		t.Fatal("a file outside the download directory was deleted")
	}
}

func TestMobileSavesReleaseUnderAFreeName(t *testing.T) {
	root := t.TempDir()
	saves := NewMobileSaves(root, filepath.Join(t.TempDir(), "ledger"))
	writeSaved(t, filepath.Join(root, "a.txt"))
	download, received := filepath.Join(root, "dl-1", "a.txt"), filepath.Join(root, "trzsz-1", "a.txt")
	for path, want := range map[string]string{download: filepath.Join(root, "a (1).txt"), received: received} {
		writeSaved(t, path)
		if err := saves.Ready(path, "a.txt"); err != nil {
			t.Fatal(err)
		}
		if got, err := saves.Release(path); err != nil || got != want || !fileExists(want) {
			t.Fatalf("%q: got %q, %v", path, got, err)
		}
	}
	if fileExists(filepath.Dir(download)) || len(pendingStates(t, saves)) != 0 {
		t.Fatal("the folder or an entry stayed")
	}
}

func TestMobileSavesForgetADownloadThatWroteNothing(t *testing.T) {
	root := t.TempDir()
	saves := NewMobileSaves(root, filepath.Join(t.TempDir(), "ledger"))
	path := filepath.Join(root, "dl-1", "a")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	saves.Begin(path)(false)
	if fileExists(filepath.Dir(path)) || len(pendingStates(t, saves)) != 0 {
		t.Fatal("the empty folder or its entry stayed")
	}
}

func TestMobileSavesKeepTheFoldersOfAFolderDownload(t *testing.T) {
	root := t.TempDir()
	saves := NewMobileSaves(root, filepath.Join(t.TempDir(), "ledger"))
	first := filepath.Join(root, "dl-aaaaaaaa", "proj", "a.txt")
	second := filepath.Join(root, "dl-aaaaaaaa", "proj", "sub", "b.txt")
	endFirst, endSecond := saves.Begin(first), saves.Begin(second)
	if !fileExists(first) || !fileExists(second) {
		t.Fatal("a started download has no file")
	}
	writeSaved(t, first)
	endFirst(true)
	endSecond(false)
	if fileExists(filepath.Dir(second)) || !fileExists(first) {
		t.Fatal("the unfinished empty file must go without its neighbour")
	}
	list, err := saves.Pending()
	if err != nil || len(list) != 1 || list[0].Name != "proj/a.txt" || list[0].State != MobileSaveReady {
		t.Fatalf("pending = %+v, %v; want the finished file under its place in the folder", list, err)
	}
}

func TestMobileSavesLeaveFilesTheyDidNotMake(t *testing.T) {
	root := t.TempDir()
	saves := NewMobileSaves(root, filepath.Join(t.TempDir(), "ledger"))
	kept, foreign := filepath.Join(root, "proj", "a.txt"), filepath.Join(root, "dl-aaaaaaaa", "a.txt")
	for _, path := range []string{kept, foreign} {
		writeSaved(t, path)
		if saves.Tracks(path) {
			t.Fatalf("%s was there before and is no download of the ledger", path)
		}
		if err := saves.Settle(path, true); err != nil || !fileExists(path) {
			t.Fatalf("discarding a download that never ran deleted %s (%v)", path, err)
		}
	}
	for path, want := range map[string]bool{
		filepath.Join(filepath.Dir(root), "x"):           false,
		filepath.Join(root, "proj", "new.txt"):           false,
		filepath.Join(root, "dl-aaaaaaaa", "sub", "new"): true,
	} {
		if got := saves.Tracks(path); got != want {
			t.Fatalf("Tracks(%s) = %v", path, got)
		}
	}
	own := filepath.Join(root, "dl-bbbbbbbb", "a.txt")
	end := saves.Begin(own)
	writeSaved(t, own)
	end(false)
	if !saves.Tracks(own) {
		t.Fatal("a second attempt must continue in the file of the first")
	}
	if err := saves.Settle(own, true); err != nil || fileExists(own) {
		t.Fatalf("the unfinished file stayed (%v)", err)
	}
}

func TestMobileSavesSweepOnlyOldParts(t *testing.T) {
	root := t.TempDir()
	saves := NewMobileSaves(root, filepath.Join(t.TempDir(), "ledger"))
	old, fresh, file := filepath.Join(root, "trzsz-1", ".aa"+MobilePartSuffix), filepath.Join(root, "trzsz-2", ".bb"+MobilePartSuffix), filepath.Join(root, "dl-1", "a")
	for _, path := range []string{old, fresh, file} {
		writeSaved(t, path)
	}
	started := time.Now().Add(-time.Hour)
	for _, path := range []string{old, file} {
		if err := os.Chtimes(path, started.Add(-time.Minute), started.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	saves.SweepParts(started)
	if fileExists(filepath.Dir(old)) || !fileExists(fresh) || !fileExists(file) {
		t.Fatal("only the old part must go")
	}
}

func TestMobileSavesNilRecordsNothing(t *testing.T) {
	var saves *MobileSaves
	saves.Begin("/a")(true)
	saves.Recording("/a", "t")
	saves.SweepParts(time.Now())
	if err := errors.Join(saves.Ready("/a", "a"), saves.Settle("/a", true)); err != nil {
		t.Fatal(err)
	}
	if list, err := saves.Pending(); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("got %v, %v", list, err)
	}
}

func TestPickedFilesDiscardOnlyPickedCopies(t *testing.T) {
	data := t.TempDir()
	cache := filepath.Join(data, "cache", "wails-picker")
	picked := NewPickedFiles(cache, filepath.Join(data, "keys"))
	current, old := filepath.Join(cache, "p12", "id_rsa"), filepath.Join(cache, "34", "id_rsa")
	others := []string{filepath.Join(cache, "x1", "a"), filepath.Join(data, "other", "p12", "a"), filepath.Join(cache, "loose")}
	for _, path := range append([]string{current, old}, others...) {
		writeSaved(t, path)
		if err := picked.Discard(path); err != nil {
			t.Fatal(err)
		}
	}
	if fileExists(filepath.Dir(current)) || fileExists(filepath.Dir(old)) {
		t.Fatal("a picked copy stayed")
	}
	for _, path := range others {
		if !fileExists(path) {
			t.Fatalf("%s is not a picked copy but was deleted", path)
		}
	}
}

func TestPickedFilesKeepAndSweep(t *testing.T) {
	data := t.TempDir()
	cache := filepath.Join(data, "cache", "wails-picker")
	picked := NewPickedFiles(cache, filepath.Join(data, "keys"))
	key := filepath.Join(cache, "p1", "id_rsa")
	writeSaved(t, key)
	kept, err := picked.Keep(key)
	if err != nil || !fileExists(kept) || fileExists(key) {
		t.Fatalf("kept %q: %v", kept, err)
	}
	if again, err := picked.Keep(key); err != nil || again != kept {
		t.Fatalf("a repeated save got %q, %v", again, err)
	}
	if same, err := picked.Keep("/home/me/id_rsa"); err != nil || same != "/home/me/id_rsa" {
		t.Fatalf("got %q, %v", same, err)
	}

	stale, fresh, referenced, unreferenced := filepath.Join(cache, "p2"), filepath.Join(cache, "p3"), filepath.Join(cache, "4"), filepath.Join(cache, "5")
	started := time.Now().Add(-time.Hour)
	for _, folder := range []string{stale, fresh, referenced, unreferenced} {
		writeSaved(t, filepath.Join(folder, "a"))
		if folder != fresh {
			if err := os.Chtimes(folder, started.Add(-time.Minute), started.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := picked.Sweep(started, func(path string) bool { return path == referenced }); err != nil {
		t.Fatal(err)
	}
	if fileExists(stale) || fileExists(unreferenced) || !fileExists(fresh) || !fileExists(referenced) || !fileExists(kept) {
		t.Fatal("the sweep must delete the old unreferenced copies only")
	}
}

func TestErasingLocalDataDeletesKeptPickedKeys(t *testing.T) {
	files := filepath.Join(t.TempDir(), "files")
	dataDir, err := desktopDataDir("android", files)
	if err != nil {
		t.Fatal(err)
	}
	picked := androidPickedFiles(files)
	copied := filepath.Join(picked.cache, "p1", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(copied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept, err := picked.Keep(copied)
	if err != nil {
		t.Fatal(err)
	}
	if err := RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatalf("the kept key survived the erase: %v", err)
	}
}

func TestKeepingAnOldPickedKeyLeavesItForOtherHosts(t *testing.T) {
	data := t.TempDir()
	picked := NewPickedFiles(filepath.Join(data, "cache"), filepath.Join(data, "keys"))
	key := filepath.Join(picked.cache, "1700000000", "id_rsa")
	writeSaved(t, key)
	first, err := picked.Keep(key)
	if err != nil || first == key || !fileExists(first) {
		t.Fatalf("kept %q: %v", first, err)
	}
	if !fileExists(key) {
		t.Fatal("another host that refers to the old path lost its key")
	}
	if second, err := picked.Keep(key); err != nil || second != first || !fileExists(second) {
		t.Fatalf("a second host got %q, %v", second, err)
	}
}

package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

func writeEntry(t *testing.T, dir, owner string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files = maps.Clone(files)
	if owner != "-" {
		files[blobMetaName] = `{"owner_id":"` + owner + `"}`
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Only entries whose metadata names the account are found, opened and removed.
func TestWorkspaceFilesAreThoseOfTheAccount(t *testing.T) {
	data := t.TempDir()
	alice, bob := ids.New(), ids.New()
	mine, theirs, nobodys, unlabelled, linked, odd := ids.New(), ids.New(), ids.New(), ids.New(), ids.New(), ids.New()
	kept := filepath.Join(data, "files")
	writeEntry(t, filepath.Join(kept, mine), alice, map[string]string{"a.txt": "mine"})
	writeEntry(t, filepath.Join(kept, theirs), bob, map[string]string{"b.txt": "theirs"})
	writeEntry(t, filepath.Join(kept, nobodys), "", map[string]string{"c.txt": "nobody"})
	writeEntry(t, filepath.Join(kept, unlabelled), "-", map[string]string{"d.txt": "unlabelled"})
	writeEntry(t, filepath.Join(kept, odd), alice, map[string]string{"e.txt": "one", "f.txt": "two"})
	outside := filepath.Join(t.TempDir(), "outside")
	writeEntry(t, outside, alice, map[string]string{"g.txt": "outside"})
	if err := os.Symlink(outside, filepath.Join(kept, linked)); err != nil {
		t.Skip("no symbolic links here")
	}
	writeEntry(t, filepath.Join(data, "blobs", ids.New()), alice, map[string]string{"part": "12345"})
	writeEntry(t, filepath.Join(data, "blobs", ids.New()), bob, map[string]string{"part": "12345"})
	writeEntry(t, filepath.Join(data, "later", "users"), "-", map[string]string{})
	for name, content := range map[string]string{"inventory-ssh-watches.json": `["` + alice + `","` + bob + `","` + alice + `"]`, "data.db": `"` + alice + `"`,
		"later/" + alice + ".bin": "x", "logs": "", "lost+found": `"` + alice + `"`} {
		if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The copy of the host keys has the account only as a checksum in its name.
	if err := errors.Join(os.Mkdir(filepath.Join(data, platform.HostKeyDir), 0o700),
		os.WriteFile(filepath.Join(data, platform.HostKeyDir, platform.HostKeyFile(alice)), []byte("keys"), 0o600),
		os.WriteFile(filepath.Join(data, platform.HostKeyDir, platform.HostKeyFile(bob)), []byte("others"), 0o600),
		os.WriteFile(filepath.Join(data, "holiday.jpg"), []byte("x"), 0o600), os.WriteFile(filepath.Join(data, "master.key"), []byte("x"), 0o600)); err != nil {
		t.Fatal(err)
	}
	files := workspaceFiles{blobs: NewBlobStore(data, testLogger())}
	found := map[string]syncservice.E2EEWorkspaceFile{}
	for _, file := range need(files.Kept(alice)) {
		found[file.ID] = file
	}
	if len(found) != 2 || found[mine].Name != "a.txt" || found[mine].Bytes != 4 || found[mine].Irregular || !found[odd].Irregular {
		t.Fatalf("kept = %+v", found)
	}
	others := need(files.Others(alice))
	if want := map[string][2]int64{"inventory-ssh-watches.json": {2, 0}, "later": {1, 0},
		syncservice.E2EEWorkspaceUnassigned: {4, 0}}; !maps.Equal(others, want) {
		t.Fatalf("others = %v, want %v", others, want)
	}
	for _, id := range []string{theirs, nobodys, unlabelled, linked, "..", "", "../blobs"} {
		if _, _, err := files.OpenKept(alice, id); err == nil {
			t.Fatalf("%q was opened", id)
		}
		if err := files.RemoveKept(alice, id); err == nil {
			t.Fatalf("%q was removed", id)
		}
	}
	if err := files.RemoveKept("", nobodys); err == nil {
		t.Fatal("a file without an owner was removed")
	}
	if keys := need(files.HostKeys(alice)); string(keys) != "keys" || need(files.HostKeys(ids.New())) != nil {
		t.Fatalf("host keys = %q", keys)
	}
	for _, step := range []struct {
		content string
		left    int
	}{{"changed meanwhile", 2}, {"keys", 1}} {
		if err := files.RemoveHostKeys(alice, []byte(step.content)); err != nil {
			t.Fatal(err)
		}
		if left := need(os.ReadDir(filepath.Join(data, platform.HostKeyDir))); len(left) != step.left {
			t.Fatalf("%d files are left, want %d", len(left), step.left)
		}
	}
	draft := func(owner string) string {
		return filepath.Join(data, platform.HostKeyDir, "."+platform.HostKeyFile(owner)+"-123")
	}
	stranger := ids.New()
	for _, owner := range []string{alice, stranger} {
		if err := os.WriteFile(draft(owner), []byte("draft"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.RemoveHostKeyLeftovers(alice); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(draft(alice)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the draft of the account: %v", err)
	}
	if _, err := os.Stat(draft(stranger)); err != nil {
		t.Errorf("the draft of another account: %v", err)
	}
	before := found[mine].Content
	later := time.Now().Add(time.Hour)
	if err := errors.Join(os.WriteFile(filepath.Join(kept, mine, "a.txt"), []byte("four"), 0o600), os.Chtimes(filepath.Join(kept, mine, "a.txt"), later, later)); err != nil {
		t.Fatal(err)
	}
	for _, file := range need(files.Kept(alice)) {
		if file.ID == mine && file.Content == before {
			t.Fatal("a changed file has the same content mark")
		}
	}
	if err := files.RemoveKept(alice, mine); err != nil {
		t.Fatal(err)
	}
	for id, gone := range map[string]bool{mine: true, theirs: false, nobodys: false, unlabelled: false, linked: false} {
		if _, err := os.Stat(filepath.Join(kept, id)); errors.Is(err, os.ErrNotExist) != gone {
			t.Fatalf("%s after the removal: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "g.txt")); err != nil {
		t.Fatal("a file outside of the data directory is gone")
	}
}

// From an app through the real routes: a browser gets nothing, the password is checked, the work of the account is
// stopped first, files go, and the audit log says it without any content.
func TestWorkspaceThroughTheServer(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t, func(config *Config) {
		database := config.Settings.(*store.Store)
		config.SyncObjects = syncservice.New(database, vault.Load(ctx, database), syncservice.WithMetadata("test", false)).ObjectHandler()
	})
	shared := &fakeShared{owned: map[string]string{w.userID: "watch", "somebody": "else"}}
	w.server.workspaceShared = map[string]syncservice.E2EEWorkspaceShared{syncservice.E2EEWorkspaceInventoryWatches: shared}
	w.server.UseWorkspaceFiles(w.config.SyncObjects)
	app := w.app(t, "alice")
	app.sync(t)
	w.prepareEnable(t, app)
	if result := need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword})); !result.Done {
		t.Fatalf("enable = %+v", result.Problem)
	}
	browser := w.loginAs(t, "alice", "browser")
	for _, action := range []string{"status", "inventory", "items", "export", "settle", "delete"} {
		if call := w.call(t, http.MethodPost, "/sync/e2ee/workspace/"+action, map[string]any{"protocol": 1}, browser, browser.csrf, nil); call.status != http.StatusForbidden {
			t.Fatalf("%s from a browser = %d %v", action, call.status, call.body)
		}
	}
	// An app that signed in and is no device of the account.
	native := w.loginAs(t, "alice", "desktop")
	if call := w.call(t, http.MethodPost, "/sync/e2ee/workspace/inventory", map[string]any{"protocol": 1}, native, native.csrf, nil); call.status == http.StatusOK {
		t.Fatalf("an unlinked app got the inventory: %v", call.body)
	}
	kept := filepath.Join(w.server.blobStore.keepRoot(), ids.New())
	writeEntry(t, kept, w.userID, map[string]string{"salary.txt": "a secret"})
	staged := filepath.Join(w.server.blobStore.stageRoot(), ids.New())
	writeEntry(t, staged, w.userID, map[string]string{"half.txt": "a secret"})
	// The user let the assistant only read.
	key := guard.PermissionSettingKeyForUser(ipc.WithUserID(ctx, w.userID))
	if err := w.config.Settings.(*store.Store).SettingSet(ctx, key, `{"mode":"read_only","dangerRules":["salary"]}`); err != nil {
		t.Fatal(err)
	}
	inventory := need(app.E2EEWorkspaceInventory(ctx))
	if inventory.Problem != nil || inventory.Open != 1 {
		t.Fatalf("inventory = %+v, %+v", inventory, inventory.Problem)
	}
	export := need(app.E2EEWorkspaceExport(ctx, syncservice.E2EEWorkspaceExportRequest{Path: filepath.Join(t.TempDir(), "a.zip")}))
	if export.Problem != nil || export.Exported != 1 {
		t.Fatalf("export = %+v, %+v", export, export.Problem)
	}
	inventory = need(app.E2EEWorkspaceInventory(ctx))
	request := syncservice.E2EEWorkspaceDeleteRequest{Digest: inventory.Digest, Deletable: inventory.Deletable, Lost: inventory.Lost, Password: "wrong"}
	// A few typing errors are free, then the refusal says how long to wait, as when encryption is turned on or off.
	now := time.Now()
	w.server.accountThrottle.confirm.SetNowForTest(func() time.Time { return now })
	for range 5 {
		if reason := reasonOf(need(app.E2EEWorkspaceDelete(ctx, request)).Problem); reason != syncservice.E2EEReasonWrongPassword {
			t.Fatalf("wrong password: %q", reason)
		}
	}
	request.Password = e2eePassword
	if problem := need(app.E2EEWorkspaceDelete(ctx, request)).Problem; reasonOf(problem) != syncservice.E2EEReasonThrottled || problem.RetryAfter != 30 {
		t.Fatalf("after five wrong passwords: %+v", problem)
	}
	now = now.Add(30 * time.Second)
	status := need(app.E2EEWorkspaceDelete(ctx, request))
	for deadline := time.Now().Add(10 * time.Second); status.State == syncservice.E2EEWorkspaceDeleting && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		status = need(app.E2EEWorkspaceStatus(ctx))
	}
	if status.Problem != nil || status.State != syncservice.E2EEWorkspaceDone || status.Left != 0 {
		t.Fatalf("status = %+v, %+v", status, status.Problem)
	}
	for _, dir := range []string{kept, staged} {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is still there: %v", dir, err)
		}
	}
	if len(shared.owned) != 1 || shared.owned["somebody"] == "" {
		t.Fatalf("shared entries = %v", shared.owned)
	}
	config := need(guard.GeneralConfig(ipc.WithUserID(ctx, w.userID), w.config.Settings.(*store.Store)))
	if _, found, err := w.config.Settings.(*store.Store).SettingGet(ctx, key); err != nil || found || config.Mode != guard.ReadOnly || len(config.DangerRules) != 0 {
		t.Fatalf("AI permissions = %v, %+v, %v", found, config, err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if rows := w.rows(t); strings.Contains(rowKinds(rows), "e2ee_workspace_deleted") {
			break
		}
	}
	for _, kind := range []string{"e2ee_workspace_exported", "e2ee_workspace_delete", "e2ee_workspace_deleted"} {
		row := w.only(t, kind)
		if row.owner != w.userID {
			t.Fatalf("audit = %+v", row)
		}
		for _, value := range row.payload {
			if text, ok := value.(string); ok && strings.Contains(text, "salary") {
				t.Fatalf("the audit log names content: %+v", row)
			}
		}
	}
	app.sync(t)
}

func rowKinds(rows []authAuditRow) string {
	var kinds strings.Builder
	for _, row := range rows {
		kinds.WriteString(row.kind + "\n")
	}
	return kinds.String()
}

// fakeShared is a file for many accounts whose content the test sets.
type fakeShared struct {
	owned map[string]string
	err   error
}

func (f *fakeShared) Owned(userID string) ([]byte, int64, error) {
	content, ok := f.owned[userID]
	if f.err != nil || !ok {
		return nil, 0, f.err
	}
	return []byte(content), 3, nil
}

func (f *fakeShared) Remove(userID string, content []byte) error {
	if f.owned[userID] != string(content) {
		return syncservice.ErrE2EEWorkspaceFileChanged
	}
	delete(f.owned, userID)
	return nil
}

func TestWorkspaceLeftoverUploads(t *testing.T) {
	data := t.TempDir()
	alice, bob := ids.New(), ids.New()
	blobs := NewBlobStore(data, testLogger())
	files := workspaceFiles{blobs: blobs}
	staged := func(id string) string { return filepath.Join(blobs.stageRoot(), id) }
	const kind = syncservice.E2EEWorkspaceStagedFiles
	mine, busy, changed, theirs, nobodys, odd, empty := ids.New(), ids.New(), ids.New(), ids.New(), ids.New(), ids.New(), ids.New()
	for id, owner := range map[string]string{mine: alice, busy: alice, changed: alice, theirs: bob, nobodys: "", odd: alice} {
		writeEntry(t, staged(id), owner, map[string]string{"part": "12345"})
	}
	writeEntry(t, staged(empty), alice, map[string]string{})
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(staged(odd), "link")); err != nil {
		t.Skip("no symbolic links here")
	}
	found := map[string]syncservice.E2EEWorkspaceFile{}
	for _, file := range need(files.Leftovers(alice, kind)) {
		found[file.ID] = file
	}
	if len(found) != 3 || found[mine].Bytes != 5 || found[busy].ID == "" || found[changed].ID == "" {
		t.Fatalf("uploads = %+v", found)
	}
	// What NexTerm never writes itself blocks as unknown instead of being deleted. A name without content is nothing.
	if others := need(files.Others(alice)); others[kind] != [2]int64{1, 5} || others[syncservice.E2EEWorkspaceUnassigned] != [2]int64{1, 0} {
		t.Fatalf("others = %v", others)
	}
	_, release, err := blobs.ReserveStagedWrite(filepath.Join(staged(busy), "part"), alice, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged(changed), "part"), []byte("123456"), 0o600); err != nil {
		t.Fatal(err)
	}
	stays := func(userID string, file syncservice.E2EEWorkspaceFile) {
		t.Helper()
		if err := files.RemoveLeftover(userID, kind, file); !errors.Is(err, syncservice.ErrE2EEWorkspaceFileChanged) {
			t.Fatalf("remove = %v", err)
		}
	}
	stays(alice, found[busy])
	stays(alice, found[changed])
	stays(bob, found[mine])
	stays("", syncservice.E2EEWorkspaceFile{ID: nobodys})
	stays(alice, syncservice.E2EEWorkspaceFile{ID: theirs, Content: found[mine].Content})
	stays(alice, syncservice.E2EEWorkspaceFile{ID: filepath.Join("..", "blobs", mine), Content: found[mine].Content})
	release()
	for _, id := range []string{mine, busy} {
		if err := files.RemoveLeftover(alice, kind, found[id]); err != nil {
			t.Fatal(err)
		}
	}
	for id, gone := range map[string]bool{mine: true, busy: true, changed: false, theirs: false, nobodys: false, odd: false, empty: false} {
		if _, err := os.Stat(staged(id)); errors.Is(err, os.ErrNotExist) != gone {
			t.Errorf("%s: %v", id, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal(err)
	}

	// What an interruption leaves names its owner until the end, and goes with the next attempt.
	for name, root := range map[string]string{kind: blobs.stageRoot(), syncservice.E2EEWorkspaceKeptDirectory: blobs.keepRoot()} {
		half, full := ids.New(), ids.New()
		writeEntry(t, filepath.Join(root, half), alice, map[string]string{})
		writeEntry(t, filepath.Join(root, full), alice, map[string]string{"a": "1"})
		for id, by := range map[string]string{half: alice, full: alice} {
			if err := errors.Join(files.RemoveEmpty(bob, name, id), files.RemoveEmpty("", name, id)); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, id)); err != nil {
				t.Fatalf("another account removed %s", id)
			}
			if err := files.RemoveEmpty(by, name, id); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Stat(filepath.Join(root, half)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the rest is still there: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(root, full)); err != nil {
			t.Errorf("%s: an entry with content is gone", name)
		}
		if err := os.Mkdir(filepath.Join(root, ids.New()), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if others := need(files.Others(alice)); others[syncservice.E2EEWorkspaceUnassigned] != [2]int64{1, 0} {
		t.Fatalf("an empty directory counts: %v", others)
	}
}

func TestWorkspaceLeftoversInSharedFiles(t *testing.T) {
	data := t.TempDir()
	alice, bob := ids.New(), ids.New()
	const name = syncservice.E2EEWorkspaceInventoryWatches
	if err := os.WriteFile(filepath.Join(data, name), []byte(`"`+alice+`"`), 0o600); err != nil {
		t.Fatal(err)
	}
	shared := &fakeShared{owned: map[string]string{alice: "a", bob: "b"}}
	files := workspaceFiles{blobs: NewBlobStore(data, testLogger()), shared: map[string]syncservice.E2EEWorkspaceShared{name: shared}}
	list := need(files.Leftovers(alice, name))
	if len(list) != 1 || list[0].Content != "a" || list[0].Records != 3 || len(need(files.Others(alice))) != 0 {
		t.Fatalf("list = %+v, others = %v", list, need(files.Others(alice)))
	}
	if len(need(files.Leftovers("", name)))+len(need(files.Leftovers(ids.New(), name))) != 0 {
		t.Fatal("an account without entries has some")
	}
	if err := files.RemoveLeftover(bob, name, list[0]); !errors.Is(err, syncservice.ErrE2EEWorkspaceFileChanged) {
		t.Fatalf("remove = %v", err)
	}
	if err := files.RemoveLeftover(alice, name, list[0]); err != nil || len(shared.owned) != 1 {
		t.Fatalf("remove = %v, %v", err, shared.owned)
	}
	shared.err = errors.New("broken")
	if _, err := files.Leftovers(alice, name); !errors.Is(err, syncservice.ErrE2EEWorkspaceFileUnreadable) {
		t.Fatalf("leftovers = %v", err)
	}
	// Without the program that writes the file it is only counted, and blocks.
	files.shared = nil
	if len(need(files.Leftovers(alice, name))) != 0 || need(files.Others(alice))[name] != [2]int64{1, 0} {
		t.Fatal("the file is not reported")
	}
}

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

	"github.com/Hello-CTF/NexTerm/internal/ids"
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
	files := workspaceFiles{NewBlobStore(data, testLogger())}
	found := map[string]syncservice.E2EEWorkspaceFile{}
	for _, file := range need(files.Kept(alice)) {
		found[file.ID] = file
	}
	if len(found) != 2 || found[mine].Name != "a.txt" || found[mine].Bytes != 4 || found[mine].Irregular || !found[odd].Irregular {
		t.Fatalf("kept = %+v", found)
	}
	others := need(files.Others(alice))
	if want := map[string][2]int64{"blobs": {1, 5}, "inventory-ssh-watches.json": {2, 0}, "later": {1, 0},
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
	if _, err := os.Stat(kept); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the kept file is still there: %v", err)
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

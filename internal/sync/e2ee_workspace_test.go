package sync

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// workspaceWorld is an encrypted account whose browser workspace left readable data on the server.
type workspaceWorld struct {
	*switchWorld
	engine *Engine // of the server
	files  *fakeWorkspaceFiles
	app    *e2eeClient
	source *e2eeClient // another device, which made the data and is not in the account
	ctx    context.Context
}

func newWorkspaceWorld(t *testing.T) *workspaceWorld {
	t.Helper()
	w, app := newEncryptedSwitchWorld(t)
	return withWorkspace(t, w, app)
}

// withWorkspace adds the browser workspace to an account that is encrypted already.
func withWorkspace(t *testing.T, w *switchWorld, app *e2eeClient) *workspaceWorld {
	t.Helper()
	engine := NewEngine(w.db, newSyncTestVault(t, w.db, ""), nil)
	engine.aiShared, engine.native = false, false
	out := &workspaceWorld{switchWorld: w, engine: engine, app: app, ctx: applyingRemote(ipc.WithUserID(context.Background(), w.account.userID)),
		files: &fakeWorkspaceFiles{kept: map[string]map[string]string{}, others: map[string]map[string][2]int64{}}}
	handler := NewObjectHandler(w.db.GORM(), nil)
	w.workspace = newWorkspaceServer(handler.e2ee, engine)
	w.workspace.files = out.files
	t.Cleanup(w.workspace.done.Wait)
	instance := newTestInstance(t, true)
	out.source = &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
	return out
}

// leave puts a synced object into the browser workspace.
func (w *workspaceWorld) leave(t *testing.T, id, kind string, payload []byte) {
	t.Helper()
	report := &SyncReport{}
	if applied, identical := w.engine.applyDecryptedObject(w.ctx, id, kind, payload, report, w.account.userID); !applied && !identical {
		t.Fatalf("%s %s was not stored on the server: %v", kind, id, report.Warnings)
	}
}

func (w *workspaceWorld) leaveSnippet(t *testing.T, id, name string, updatedAt int64) {
	t.Helper()
	w.leave(t, id, KindSnippet, must(marshalObject(snippetObject{ID: id, Name: name, Body: "echo " + name, CreatedAt: 1, UpdatedAt: updatedAt})))
}

func (w *workspaceWorld) leaveEverything(t *testing.T) map[string]localObject {
	t.Helper()
	putEveryKind(t, w.source, w.account.userID)
	collected := must(w.source.engine.collectLocalObjects(context.Background(), &SyncReport{}, allKindOptIn(), w.account.userID))
	host := ""
	for id, object := range collected {
		if object.kind == KindAIPermission || object.kind == KindAIGrant {
			delete(collected, id) // nobody decided about them yet, so they are not transferred
		}
		if object.kind == KindAsset {
			host = id
		}
	}
	collected[preferenceObjectPrefix+account.ForwardRulesKey] = localObject{KindPreference, forwardRules(100, forwardRuleEntry(ids.New(), host, 100, 8080))}
	for _, kind := range decryptOrder { // a host refers to its group and its credential
		for id, object := range collected {
			if object.kind == kind && kind != KindAsset {
				w.leave(t, id, kind, object.plaintext)
			}
		}
		if kind == KindCredential {
			w.leave(t, host, KindAsset, collected[host].plaintext)
		}
	}
	w.files.kept[w.account.userID] = map[string]string{ids.New(): "kept content"}
	return collected
}

func forwardRuleEntry(id, asset string, at int64, port int32) string {
	return fmt.Sprintf(`{"id":%q,"at":%d,"value":%s}`, id, at, must(json.Marshal(account.SyncedForwardRule{AssetID: asset, Name: "web " + id, ListenPort: port, TargetHost: "127.0.0.1", TargetPort: 80, CreatedAt: 1})))
}

func forwardRules(updatedAt int64, entries ...string) []byte {
	return must(marshalObject(preferenceObject{ID: preferenceObjectPrefix + account.ForwardRulesKey, Key: account.ForwardRulesKey,
		Value: json.RawMessage(`{"items":[` + strings.Join(entries, ",") + `]}`), UpdatedAt: updatedAt}))
}

func (w *workspaceWorld) inventory(t *testing.T) (E2EEWorkspaceInventory, map[string]E2EEWorkspaceEntry) {
	t.Helper()
	inventory := must(w.app.service.E2EEWorkspaceInventory(context.Background()))
	if inventory.Problem != nil {
		t.Fatalf("inventory = %+v", inventory.Problem)
	}
	entries := map[string]E2EEWorkspaceEntry{}
	for _, entry := range inventory.Entries {
		entries[entry.Kind] = entry
	}
	return inventory, entries
}

func (w *workspaceWorld) items(t *testing.T, kind string) (items []E2EEWorkspaceItem) {
	t.Helper()
	for after := ""; ; {
		page := must(w.app.service.E2EEWorkspaceItems(context.Background(), E2EEWorkspaceItemsRequest{Kind: kind, After: after}))
		if page.Problem != nil {
			t.Fatalf("items = %+v", page.Problem)
		}
		items = append(items, page.Items...)
		if page.Next == "" {
			return items
		}
		after = page.Next
	}
}

func (w *workspaceWorld) transfer(t *testing.T, request E2EEWorkspaceTransferRequest) E2EEWorkspaceTransferResult {
	t.Helper()
	result := must(w.app.service.E2EEWorkspaceTransfer(context.Background(), request))
	if result.Problem != nil {
		t.Fatalf("transfer = %+v", result.Problem)
	}
	return result
}

// transferAll also agrees to what has to be seen first.
func (w *workspaceWorld) transferAll(t *testing.T) E2EEWorkspaceTransferResult {
	t.Helper()
	first := w.transfer(t, E2EEWorkspaceTransferRequest{})
	if len(first.Review) == 0 {
		return first
	}
	var request E2EEWorkspaceTransferRequest
	for _, review := range first.Review {
		request.Approve = append(request.Approve, E2EEWorkspaceApproval{E2EEWorkspaceItemRef: review.E2EEWorkspaceItemRef, Content: review.Content})
	}
	second := w.transfer(t, request)
	second.Transferred += first.Transferred
	return second
}

func (w *workspaceWorld) confirmation(t *testing.T) E2EEWorkspaceDeleteRequest {
	inventory, _ := w.inventory(t)
	return E2EEWorkspaceDeleteRequest{Digest: inventory.Digest, Deletable: inventory.Deletable, Lost: inventory.Lost, AccountKept: inventory.AccountKept, Password: e2eeTestPassword}
}

func (w *workspaceWorld) finished(t *testing.T) E2EEWorkspaceStatus {
	t.Helper()
	w.workspace.done.Wait()
	status := must(w.app.service.E2EEWorkspaceStatus(context.Background()))
	if status.Problem != nil || status.State != E2EEWorkspaceDone {
		t.Fatalf("status = %+v, %+v", status, status.Problem)
	}
	return status
}

func readZip(t *testing.T, path string) map[string]string {
	t.Helper()
	reader, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	files := map[string]string{}
	for _, file := range reader.File {
		content := must(file.Open())
		files[file.Name] = string(must(io.ReadAll(content)))
		_ = content.Close()
	}
	return files
}

func folderEntries(t *testing.T, dir string) (names []string) {
	t.Helper()
	for _, entry := range must(os.ReadDir(dir)) {
		names = append(names, entry.Name())
	}
	return names
}

// From the inventory to the deletion with every kind that syncs.
func TestE2EEWorkspaceEveryKind(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	b := w.approve(t, w.app, "phone")
	enableAllKinds(t, b, w.account.userID)
	left := w.leaveEverything(t)
	inventory, entries := w.inventory(t)
	for name := range workspaceSyncKinds {
		if entry := entries[name]; entry.Open == 0 || entry.Unavailable != 0 {
			t.Errorf("%s = %+v", name, entry)
		}
	}
	refused := must(w.app.service.E2EEWorkspaceDelete(ctx, w.confirmation(t)))
	requireReason(t, refused.Problem, E2EEReasonWorkspaceOpen)
	if refused.State != E2EEWorkspaceIdle || inventory.Open == 0 {
		t.Fatalf("refused = %+v", refused)
	}

	result := w.transferAll(t)
	_, entries = w.inventory(t)
	for name := range workspaceSyncKinds {
		if entry := entries[name]; entry.Open != 0 || entry.Transferred != entry.Items {
			t.Errorf("%s after the transfer = %+v", name, entry)
		}
	}
	if len(result.Conflicts) != 0 || result.Transferred == 0 {
		t.Fatalf("transfer = %+v", result)
	}
	// Another device gets what the workspace had.
	b.round(t)
	got := must(b.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), w.account.userID))
	for id, object := range left {
		if object.kind == KindTranscript || object.kind == KindKnownHost {
			continue
		}
		if object.kind == KindVoicePreferences {
			object.plaintext = must(unguardedVoice(object.plaintext))
		}
		if other, ok := got[id]; !ok || other.kind != object.kind || !sameContent(other.plaintext, object.plaintext) {
			t.Errorf("%s %s on the other device:\n%s\nwant\n%s", object.kind, id, other.plaintext, object.plaintext)
		}
	}

	path := filepath.Join(t.TempDir(), "server data.zip")
	export := must(w.app.service.E2EEWorkspaceExport(ctx, E2EEWorkspaceExportRequest{Path: path}))
	if export.Problem != nil || export.Path != path || export.Exported == 0 {
		t.Fatalf("export = %+v, %+v", export, export.Problem)
	}
	if names := folderEntries(t, filepath.Dir(path)); !slices.Equal(names, []string{"server data.zip"}) {
		t.Fatalf("left behind: %v", names)
	}
	files, all := readZip(t, path), ""
	for name, content := range files {
		all += name + "\n" + content + "\n"
	}
	if !strings.Contains(all, "kept content") || !strings.Contains(all, "output.txt") {
		t.Fatalf("the archive holds %v", slices.Sorted(maps.Keys(files)))
	}
	confirm := w.confirmation(t)
	wrong := confirm
	wrong.Password = "wrong"
	requireReason(t, must(w.app.service.E2EEWorkspaceDelete(ctx, wrong)).Problem, E2EEReasonWrongPassword)
	w.switches.mu.Lock()
	w.switches.stopErr = errors.New("a job does not end")
	w.switches.mu.Unlock()
	requireReason(t, must(w.app.service.E2EEWorkspaceDelete(ctx, confirm)).Problem, E2EEReasonWorkspaceInUse)
	w.switches.mu.Lock()
	w.switches.stopErr = nil
	w.switches.mu.Unlock()
	if status := must(w.app.service.E2EEWorkspaceDelete(ctx, confirm)); status.Problem != nil || status.Digest != confirm.Digest {
		t.Fatalf("delete = %+v, %+v", status, status.Problem)
	}
	if status := w.finished(t); status.Left != 0 || status.Deleted != confirm.Deletable || status.Total != confirm.Deletable {
		t.Fatalf("done = %+v of %d", status, confirm.Deletable)
	}
	if inventory, _ := w.inventory(t); inventory.Deletable != 0 || inventory.Open != 0 {
		t.Fatalf("after the deletion: %+v", inventory)
	}
	// The audit log names kinds and counts, never content.
	w.switches.mu.Lock()
	audit := strings.Join(w.switches.audit, "\n")
	w.switches.mu.Unlock()
	if !strings.Contains(audit, "e2ee_workspace_delete") || strings.Contains(audit, "hunter2") || strings.Contains(audit, "disk") || strings.Contains(audit, "web.example.com") {
		t.Fatalf("audit = %s", audit)
	}
	b.round(t) // the account itself is untouched
	if !strings.Contains(strings.Join(slices.Collect(maps.Values(w.encrypted(t, w.app))), "\n"), "hunter2") {
		t.Fatal("the credential is gone from the account")
	}
}

// What the account holds in another version waits for the user.
func TestE2EEWorkspaceConflicts(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	same, differs, deleted, newer := ids.New(), ids.New(), ids.New(), ids.New()
	for id, name := range map[string]string{same: "same", differs: "mine", deleted: "deleted"} {
		putDeviceSnippet(t, w.app.testDevice, id, name, "echo "+name, 100)
	}
	w.app.round(t)
	if err := w.app.engine.syncTombstonePut(ctx, deleted, KindSnippet, 500); err != nil {
		t.Fatal(err)
	}
	if err := w.app.db.GORM().Where("id = ?", deleted).Delete(&store.SnippetRow{}).Error; err != nil {
		t.Fatal(err)
	}
	w.app.round(t)
	w.store(t, w.app, func(keys *e2ee.Keyring) []WireObject {
		return []WireObject{sealed(keys, "hologram", newer, []byte(`{"from":"3.0"}`))}
	})
	w.leaveSnippet(t, same, "same", 50)
	w.leaveSnippet(t, differs, "theirs", 200)
	w.leaveSnippet(t, deleted, "deleted", 100)
	w.leaveSnippet(t, newer, "newer", 100)

	result := w.transfer(t, E2EEWorkspaceTransferRequest{Kinds: []string{"snippets"}})
	if result.Transferred != 1 || len(result.Conflicts) != 3 {
		t.Fatalf("transfer = %+v", result)
	}
	conflicts, use := map[string]E2EEWorkspaceConflict{}, []E2EEWorkspaceItemRef{}
	for _, conflict := range result.Conflicts {
		conflicts[conflict.ID] = conflict
		use = append(use, conflict.E2EEWorkspaceItemRef)
	}
	if c := conflicts[differs]; c.ServerUpdatedAt != 200 || c.AccountUpdatedAt != 100 || c.AccountDeleted || c.Name != "theirs" {
		t.Fatalf("conflict = %+v", c)
	}
	if c := conflicts[deleted]; !c.AccountDeleted || c.AccountUpdatedAt != 500 {
		t.Fatalf("conflict with a deletion = %+v", c)
	}
	w.app.round(t)
	if w.app.snippet(t, differs) != "mine" {
		t.Fatal("a conflict changed the account")
	}
	result = w.transfer(t, E2EEWorkspaceTransferRequest{UseServer: use})
	if result.Transferred != 2 || len(result.Conflicts) != 1 || result.Conflicts[0].ID != newer {
		t.Fatalf("with the version of the server: %+v", result)
	}
	w.app.round(t)
	if w.app.snippet(t, differs) != "theirs" || w.app.snippet(t, deleted) != "deleted" {
		t.Fatal("the version of the server did not reach the device")
	}
}

// Giving up can be taken back, and a changed item is another one.
func TestE2EEWorkspaceGiveUp(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	first, second := ids.New(), ids.New()
	w.leaveSnippet(t, first, "first", 100)
	w.leaveSnippet(t, second, "second", 100)
	refs := []E2EEWorkspaceItemRef{}
	for _, item := range w.items(t, "snippets") {
		refs = append(refs, item.E2EEWorkspaceItemRef)
	}
	w.leaveSnippet(t, second, "changed", 200)
	give := func(undo bool, refs ...E2EEWorkspaceItemRef) E2EEWorkspaceGiveUpResult {
		t.Helper()
		result := must(w.app.service.E2EEWorkspaceGiveUp(ctx, E2EEWorkspaceGiveUpRequest{Items: refs, Undo: undo}))
		if result.Problem != nil {
			t.Fatalf("give up = %+v", result.Problem)
		}
		return result
	}
	if result := give(false, refs...); result.GivenUp != 1 || result.Changed != 1 {
		t.Fatalf("give up = %+v", result)
	}
	inventory, entries := w.inventory(t)
	if entry := entries["snippets"]; entry.GivenUp != 1 || entry.Open != 1 || inventory.Lost != 1 {
		t.Fatalf("snippets = %+v", entry)
	}
	seen := w.confirmation(t)
	if result := give(true, refs[0], refs[1]); result.GivenUp != min(1, result.GivenUp) || result.Changed != 1 {
		t.Fatalf("undo = %+v", result)
	}
	if _, entries = w.inventory(t); entries["snippets"].Open != 2 {
		t.Fatalf("after the undo: %+v", entries["snippets"])
	}
	requireReason(t, must(w.app.service.E2EEWorkspaceDelete(ctx, seen)).Problem, E2EEReasonWorkspaceChanged)
	if result := w.transfer(t, E2EEWorkspaceTransferRequest{}); result.Transferred != 2 {
		t.Fatalf("transfer after the undo = %+v", result)
	}
	// Only what was given up can be taken back this way.
	for _, item := range w.items(t, "snippets") {
		if result := give(true, item.E2EEWorkspaceItemRef); result.GivenUp != 0 {
			t.Fatalf("a transferred item became open: %+v", result)
		}
	}
	if _, err := w.app.service.E2EEWorkspaceGiveUp(ctx, E2EEWorkspaceGiveUpRequest{Items: []E2EEWorkspaceItemRef{{Kind: "audit_log", ID: "x", Hash: "y"}}}); err == nil {
		t.Fatal("a kind that stays was given up")
	}
}

// An answer that is lost never turns into a wrong statement about the deletion.
func TestE2EEWorkspaceDeleteLosesItsAnswer(t *testing.T) {
	ctx := context.Background()
	for name, cut := range map[string]cutConnection{"before": cutBefore, "after": cutAfter} {
		t.Run(name, func(t *testing.T) {
			w := newWorkspaceWorld(t)
			w.leaveSnippet(t, ids.New(), "one", 100)
			w.transfer(t, E2EEWorkspaceTransferRequest{})
			confirm := w.confirmation(t)
			online := w.loseAnswer(e2eeWorkspaceDeletePath, cut)
			status := must(w.app.service.E2EEWorkspaceDelete(ctx, confirm))
			if status.State != E2EEWorkspaceUnclear {
				t.Fatalf("offline = %+v", status)
			}
			requireReason(t, status.Problem, E2EEReasonOffline)
			status = must(w.app.service.E2EEWorkspaceStatus(ctx))
			if status.State != E2EEWorkspaceUnclear {
				t.Fatalf("status while offline = %+v", status)
			}
			requireReason(t, status.Problem, E2EEReasonOffline)
			inventory := must(w.app.service.E2EEWorkspaceInventory(ctx))
			requireReason(t, inventory.Problem, E2EEReasonOffline)
			online()
			if cut == cutAfter {
				w.finished(t)
				return
			}
			if status = must(w.app.service.E2EEWorkspaceStatus(ctx)); status.State != E2EEWorkspaceIdle || status.Problem != nil {
				t.Fatalf("nothing had begun: %+v", status)
			}
			// Only the answer of the request is lost now: the device finds out by itself.
			lost := false
			w.setCut(func(r proxiedRequest) cutConnection {
				if !lost && r.path == e2eePathPrefix+e2eeWorkspaceDeletePath {
					lost = true
					return cutAfter
				}
				return cutNever
			})
			if status = must(w.app.service.E2EEWorkspaceDelete(ctx, confirm)); status.Problem != nil || status.Digest != confirm.Digest {
				t.Fatalf("after a lost answer: %+v, %+v", status, status.Problem)
			}
			w.finished(t)
		})
	}
}

func TestE2EEWorkspaceAccess(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	w.leaveSnippet(t, ids.New(), "one", 100)
	stranger := w.newcomer(t)
	inventory := must(stranger.service.E2EEWorkspaceInventory(ctx))
	if inventory.Problem == nil || len(inventory.Entries) != 0 {
		t.Fatalf("a device without keys got %+v", inventory)
	}
	// A session that is not linked to a device gets nothing from the server, whatever the app says.
	if err := w.db.GORM().Model(&store.UserSession{}).Where("user_id = ?", w.account.userID).Update("e2ee_member", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := w.workspace.requireMember(ctx, w.account.userID, "unknown"); err == nil {
		t.Fatal("an unknown session passed")
	}
	other := newSwitchWorld(t)
	plain := other.newcomer(t)
	requireReason(t, must(plain.service.E2EEWorkspaceInventory(ctx)).Problem, E2EEReasonNotEncrypted)
	requireReason(t, must(plain.service.E2EEWorkspaceStatus(ctx)).Problem, E2EEReasonNotEncrypted)
}

// A secret behind the locked vault of the server can be given up, and the inventory says that it is locked.
func TestE2EEWorkspaceLockedVault(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	w.leave(t, ids.New(), KindCredential, must(marshalObject(credentialObject{ID: ids.New(), Name: "root", Kind: "password", Secret: "hunter2", UpdatedAt: 100})))
	w.engine.vault.Lock()
	_, entries := w.inventory(t)
	if entry := entries["credentials"]; entry.Open != 1 || entry.Unavailable != 1 || entry.Locked != 1 {
		t.Fatalf("credentials = %+v", entry)
	}
	items := w.items(t, "credentials")
	if len(items) != 1 || items[0].Unavailable != workspaceLocked {
		t.Fatalf("items = %+v", items)
	}
	if result := w.transfer(t, E2EEWorkspaceTransferRequest{}); result.Transferred != 0 || result.Unavailable != 1 {
		t.Fatalf("transfer = %+v", result)
	}
	if result := must(w.app.service.E2EEWorkspaceGiveUp(ctx, E2EEWorkspaceGiveUpRequest{Items: []E2EEWorkspaceItemRef{items[0].E2EEWorkspaceItemRef}})); result.GivenUp != 1 {
		t.Fatalf("give up = %+v, %+v", result, result.Problem)
	}
}

// Nothing counts as exported before the complete file is where the user finds it.
func TestE2EEWorkspaceExportFailures(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	kept := ids.New()
	w.files.kept[w.account.userID] = map[string]string{kept: strings.Repeat("content ", 1<<19)}
	dir := t.TempDir()
	path := filepath.Join(dir, "export.zip")
	open := func(left ...string) {
		t.Helper()
		if _, entries := w.inventory(t); entries[workspaceKeptFiles].Open != 1 {
			t.Fatalf("kept files = %+v", entries[workspaceKeptFiles])
		}
		if names := folderEntries(t, dir); !slices.Equal(names, left) {
			t.Fatalf("left behind: %v", names)
		}
	}
	// The connection breaks in the middle of a file.
	reads := 0
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeWorkspaceExportPath {
			if reads++; reads == 2 {
				return cutBefore
			}
		}
		return cutNever
	})
	result := must(w.app.service.E2EEWorkspaceExport(ctx, E2EEWorkspaceExportRequest{Path: path}))
	requireReason(t, result.Problem, E2EEReasonOffline)
	w.setCut(nil)
	open()

	// The list of unpublished files cannot be written: the file must not count.
	previous := keepWorkspaceExport
	t.Cleanup(func() { keepWorkspaceExport = previous })
	keepWorkspaceExport = func(string) error { return errors.New("no space") }
	if result, err := w.app.service.E2EEWorkspaceExport(ctx, E2EEWorkspaceExportRequest{Path: path}); err == nil || result.Exported != 0 {
		t.Fatalf("export = %+v, %v", result, err)
	}
	open()

	// While the file is kept the items are still open, and the file is complete.
	calls := 0
	keepWorkspaceExport = func(at string) error {
		calls++
		var row int64
		if err := w.db.GORM().Model(&store.UserE2EEWorkspaceItem{}).Count(&row).Error; err != nil || row != 0 {
			t.Errorf("%d items were marked before the file was kept, %v", row, err)
		}
		if files := readZip(t, at); len(files) != 2 {
			t.Errorf("the kept file holds %d entries", len(files))
		}
		return nil
	}
	result = must(w.app.service.E2EEWorkspaceExport(ctx, E2EEWorkspaceExportRequest{Path: path}))
	if result.Problem != nil || result.Exported != 1 || calls != 1 {
		t.Fatalf("export = %+v, %+v", result, result.Problem)
	}
	if files := readZip(t, path); files["kept_files/"+kept+"/"+kept+".txt"] != w.files.kept[w.account.userID][kept] {
		t.Fatalf("the archive holds %v", slices.Sorted(maps.Keys(files)))
	}
	// The file changes later: the exported copy does not count for it.
	w.files.mu.Lock()
	w.files.kept[w.account.userID][kept] = "new content"
	w.files.mu.Unlock()
	open("export.zip")
}

// The archive is compared with what was received, so a damaged file is noticed.
func TestE2EEWorkspaceArchiveCheck(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "a.zip")
	build := func() *workspaceArchive {
		archive := must(newWorkspaceArchive(path))
		item := E2EEWorkspaceItem{E2EEWorkspaceItemRef: E2EEWorkspaceItemRef{Kind: "recordings", ID: "../../etc"}}
		if err := errors.Join(archive.begin(item, false), archive.add(E2EEWorkspacePart{Name: "a.txt", Data: []byte("one")}),
			archive.add(E2EEWorkspacePart{Name: "../b.txt", Data: []byte("two")}), archive.add(E2EEWorkspacePart{Name: "a.txt", Data: []byte("three")}), archive.end()); err != nil {
			t.Fatal(err)
		}
		return archive
	}
	archive := build()
	archive.items[0].Files[1].SHA256 = strings.Repeat("0", 64)
	if _, err := archive.finish(ctx); !errors.Is(err, errArchiveDiffers) {
		t.Fatalf("a wrong content passed: %v", err)
	}
	archive.discard()
	archive = build()
	archive.items[0].Files = archive.items[0].Files[:1]
	if _, err := archive.finish(ctx); !errors.Is(err, errArchiveDiffers) {
		t.Fatalf("a wrong count passed: %v", err)
	}
	archive.discard()
	if names := folderEntries(t, filepath.Dir(path)); len(names) != 0 {
		t.Fatalf("left behind: %v", names)
	}
	archive = build()
	if _, err := archive.finish(ctx); err != nil {
		t.Fatal(err)
	}
	files := readZip(t, path)
	delete(files, "manifest.json")
	if want := map[string]string{"recordings/.._.._etc/a.txt": "onethree", "recordings/.._.._etc/.._b.txt": "two"}; !maps.Equal(files, want) {
		t.Fatalf("files = %v", files)
	}
}

// On Android the file waits in the durable list of saves, which a restarted app publishes from.
func TestE2EEWorkspaceExportIsKeptOnAndroid(t *testing.T) {
	root, ledger := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "dl-12345678", "export.zip")
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("zip"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := keepExport("android", platform.NewMobileSaves(root, ledger), path); err != nil {
		t.Fatal(err)
	}
	pending := must(platform.NewMobileSaves(root, ledger).Pending()) // the next start of the app
	if len(pending) != 1 || pending[0].Path != path || pending[0].State != platform.MobileSaveReady || pending[0].Name != "export.zip" {
		t.Fatalf("pending = %+v", pending)
	}
	if keepExport("android", nil, path) == nil || keepExport("android", platform.NewMobileSaves(root, ledger), "/elsewhere/a.zip") == nil {
		t.Fatal("a file that nobody publishes counts as kept")
	}
	for _, goos := range []string{"ios", "darwin", "windows", "linux"} {
		if err := keepExport(goos, nil, path); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
	}
}

func TestE2EEWorkspaceStop(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	w.leaveSnippet(t, ids.New(), "one", 100)
	reached, stopped := make(chan struct{}), make(chan struct{})
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeWorkspaceItemsPath {
			close(reached)
			<-stopped
		}
		return cutNever
	})
	done := make(chan E2EEWorkspaceTransferResult, 1)
	go func() {
		result, err := w.app.service.E2EEWorkspaceTransfer(ctx, E2EEWorkspaceTransferRequest{})
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	<-reached
	if status := must(w.app.service.E2EEWorkspaceStatus(ctx)); status.Progress == nil || status.Progress.Kind != "snippets" {
		t.Errorf("status = %+v", status)
	}
	requireReason(t, must(w.app.service.E2EEWorkspaceGiveUp(ctx, E2EEWorkspaceGiveUpRequest{})).Problem, E2EEReasonSwitchRunning)
	time.AfterFunc(50*time.Millisecond, func() { close(stopped) })
	status := must(w.app.service.E2EEWorkspaceStop(ctx))
	requireReason(t, (<-done).Problem, E2EEReasonCancelled)
	if status.State != E2EEWorkspaceIdle || status.Progress != nil {
		t.Fatalf("status = %+v, %+v", status, status.Problem)
	}
	w.setCut(nil)
	if _, entries := w.inventory(t); entries["snippets"].Open != 1 {
		t.Fatal("a stopped transfer marked something")
	}
}

// A list that several devices edit is joined entry by entry.
func TestMergedTransfer(t *testing.T) {
	theirs, removed := forwardRules(1, forwardRuleEntry("a", "h", 5, 8080)), `{"id":"a","at":7,"removed":true}`
	merged, all, ok := mergedTransfer(theirs, forwardRules(3, forwardRuleEntry("b", "h", 6, 9090)), false, 9)
	if !ok || !all || !bytes.Contains(merged, []byte("8080")) || !bytes.Contains(merged, []byte("9090")) || localRevision(KindPreference, merged) != 9 {
		t.Fatalf("merged = %s", merged)
	}
	for name, held := range map[string][]byte{"removed": forwardRules(3, removed), "changed": forwardRules(3, forwardRuleEntry("a", "h", 7, 7070))} {
		if _, all, ok = mergedTransfer(theirs, held, false, 9); !ok || all {
			t.Fatalf("%s: an entry that is not in the result was taken for transferred", name)
		}
		if merged, all, _ = mergedTransfer(theirs, held, true, 9); !all || !bytes.Contains(merged, []byte("8080")) {
			t.Fatalf("%s: with the version of the server: %s", name, merged)
		}
	}
	held := forwardRules(3, forwardRuleEntry("a", "h", 5, 8080))
	if merged, all, _ = mergedTransfer(theirs, held, false, 9); !all || !bytes.Equal(merged, held) {
		t.Fatalf("an equal list was changed: %s", merged)
	}
}

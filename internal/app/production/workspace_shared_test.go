package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fleetinventory "github.com/Hello-CTF/NexTerm/internal/fleet/inventory"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// sharedFixture is a data directory whose two shared files hold entries of alice and bob.
func sharedFixture(t *testing.T) (*Production, string, map[string]syncservice.E2EEWorkspaceShared) {
	t.Helper()
	dir := t.TempDir()
	uploads := newFSChunkUploadRegistry()
	uploads.targetsPath = filepath.Join(dir, fsStagingTargetsFileName)
	p := &Production{}
	p.Services.inventory = newInventoryService(nil, nil, false, dir)
	p.Services.fsUploads = uploads
	for _, owner := range []string{"alice", "bob"} {
		if err := p.Services.inventory.watchFile.SaveSSHWatch(context.Background(), fleetinventory.SSHWatch{OwnerID: owner, Path: "/home/" + owner}); err != nil {
			t.Fatal(err)
		}
	}
	write(t, uploads.targetsPath, `[{"owner":"alice","assetId":"2","dir":"/srv"},{"owner":"bob","assetId":"1","dir":"/bob"},{"owner":"alice","assetId":"1","dir":"/srv"},{"owner":"","assetId":"1","dir":"/old"}]`)
	return p, dir, p.WorkspaceShared()
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSharedFilesLoseOnlyTheEntriesOfTheAccount(t *testing.T) {
	p, dir, shared := sharedFixture(t)
	for name, entries := range map[string]int64{inventoryWatchStoreFileName: 1, fsStagingTargetsFileName: 2} {
		path := filepath.Join(dir, name)
		before := readText(t, path)
		content, count, err := shared[name].Owned("alice")
		if err != nil || count != entries || strings.Contains(string(content), "bob") {
			t.Fatalf("%s: %d entries %s, %v", name, count, content, err)
		}
		if content, count, err := shared[name].Owned("carol"); err != nil || count != 0 || content != nil {
			t.Fatalf("%s: carol has %s, %v", name, content, err)
		}
		// Not with another account's content, nor with one that is out of date.
		for _, wrong := range []struct{ user, content string }{{"bob", string(content)}, {"alice", "[]"}, {"alice", "{}"}, {"carol", "null"}} {
			if err := shared[name].Remove(wrong.user, []byte(wrong.content)); !errors.Is(err, syncservice.ErrE2EEWorkspaceFileChanged) {
				t.Fatalf("%s: remove %+v = %v", name, wrong, err)
			}
		}
		if readText(t, path) != before {
			t.Fatalf("%s changed", name)
		}
		if err := shared[name].Remove("alice", content); err != nil {
			t.Fatal(err)
		}
		if after := readText(t, path); strings.Contains(after, "alice") || !strings.Contains(after, "bob") {
			t.Fatalf("%s = %s", name, after)
		}
		if _, count, err := shared[name].Owned("alice"); err != nil || count != 0 {
			t.Fatalf("%s: %d entries are left, %v", name, count, err)
		}
	}
	if after := readText(t, p.Services.fsUploads.targetsPath); !strings.Contains(after, "/old") {
		t.Fatalf("an entry without an owner is gone: %s", after)
	}
}

// What the program holds in memory does not come back with the next entry of another account, and what it could not
// write yet is found as well.
func TestSharedFilesAreForgottenInMemory(t *testing.T) {
	p, _, shared := sharedFixture(t)
	uploads, service := p.Services.fsUploads, p.Services.inventory
	record := func(owner, session, path string) {
		uploads.sessionAsset = func(context.Context, string) (string, error) { return "9", nil }
		uploads.recordStagingTarget(context.Background(), fsChunkUploadKey{owner: owner, sessionID: session}, &fsChunkUploadEntry{remotePath: path})
	}
	uploads.loadStagingTargetsLocked()
	good := uploads.targetsPath
	uploads.targetsPath = filepath.Join(good, "nowhere", "x")
	record("alice", "s", "/secret/file")
	uploads.targetsPath = good
	content, count, err := shared[fsStagingTargetsFileName].Owned("alice")
	if err != nil || count != 3 {
		t.Fatalf("%d entries, %v", count, err)
	}
	service.watchResults["alice"], service.watchResults["bob"] = inventorySyncDTO{}, inventorySyncDTO{}
	watch, _, err := shared[inventoryWatchStoreFileName].Owned("alice")
	if err != nil {
		t.Fatal(err)
	}

	// Nothing goes while something of the account runs.
	key := fsChunkUploadKey{owner: "alice", sessionID: "s", uploadID: "u"}
	uploads.entries[key] = &fsChunkUploadEntry{}
	if err := shared[fsStagingTargetsFileName].Remove("alice", content); !errors.Is(err, syncservice.ErrE2EEWorkspaceFileChanged) {
		t.Fatalf("remove during an upload = %v", err)
	}
	delete(uploads.entries, key)
	uploads.entries[fsChunkUploadKey{owner: "bob"}] = &fsChunkUploadEntry{}

	if err := errors.Join(shared[fsStagingTargetsFileName].Remove("alice", content), shared[inventoryWatchStoreFileName].Remove("alice", watch)); err != nil {
		t.Fatal(err)
	}
	record("bob", "s", "/bob/new")
	if after := readText(t, good); strings.Contains(after, "alice") || strings.Contains(after, "secret") || strings.Count(after, "bob") < 3 {
		t.Fatalf("targets = %s", after)
	}
	if len(uploads.entries) != 1 {
		t.Fatal("an upload of another account is gone")
	}
	if _, found := service.watchResults["alice"]; found || len(service.watchResults) != 1 {
		t.Fatalf("results = %v", service.watchResults)
	}
}

func TestSharedFilesThatCannotBeReadStay(t *testing.T) {
	for name, contents := range map[string][]string{
		inventoryWatchStoreFileName: {`{`, ``, `null`, `{"version":2,"watches":[]}`, `{"version":1,"watches":[],"later":1}`, `{"version":1,"watches":[]} x`,
			`{"version":1,"watches":[{"ownerId":"alice","path":"/a","groupId":"","later":1}]}`, `{"version":1,"watches":[{"ownerId":"","path":"/a","groupId":""}]}`,
			`{"version":1,"watches":[{"ownerId":"alice","path":"/a","groupId":""},{"ownerId":"alice","path":"/b","groupId":""}]}`},
		fsStagingTargetsFileName: {`{`, ``, `{"alice":1}`, `[{"owner":"alice","assetId":"1","dir":"/srv","later":1}]`, `[] []`},
	} {
		_, dir, shared := sharedFixture(t)
		path := filepath.Join(dir, name)
		content, _, err := shared[name].Owned("alice")
		if err != nil {
			t.Fatal(err)
		}
		refused := func(what string) {
			t.Helper()
			if _, _, err := shared[name].Owned("alice"); err == nil {
				t.Errorf("%s: %s was read", name, what)
			}
			if err := shared[name].Remove("alice", content); err == nil || errors.Is(err, syncservice.ErrE2EEWorkspaceFileChanged) {
				t.Errorf("%s: %s: remove = %v", name, what, err)
			}
		}
		good := readText(t, path)
		for _, text := range contents {
			write(t, path, text)
			refused(text)
			if readText(t, path) != text {
				t.Errorf("%s: %s was changed", name, text)
			}
		}
		// A link is not followed, not even to a good file.
		target := filepath.Join(t.TempDir(), "elsewhere")
		write(t, target, good)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skip("no symbolic links here")
		}
		refused("a link")
		if readText(t, target) != good {
			t.Errorf("%s: the target of a link was changed", name)
		}
	}
}

// Another account keeps writing while the entries of one go.
func TestSharedFilesWhileOthersWrite(t *testing.T) {
	p, dir, shared := sharedFixture(t)
	uploads, store := p.Services.fsUploads, p.Services.inventory.watchFile
	uploads.sessionAsset = func(context.Context, string) (string, error) { return "9", nil }
	const writers = 8
	done := make(chan error, 2*writers+2)
	for index := range writers {
		owner := fmt.Sprintf("user%d", index)
		go func() {
			done <- store.SaveSSHWatch(context.Background(), fleetinventory.SSHWatch{OwnerID: owner, Path: "/" + owner})
		}()
		go func() {
			uploads.recordStagingTarget(context.Background(), fsChunkUploadKey{owner: owner}, &fsChunkUploadEntry{remotePath: "/" + owner + "/x"})
			done <- nil
		}()
	}
	for _, name := range []string{inventoryWatchStoreFileName, fsStagingTargetsFileName} {
		go func() {
			content, _, err := shared[name].Owned("alice")
			if err == nil {
				err = shared[name].Remove("alice", content)
			}
			done <- err
		}()
	}
	for range cap(done) {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	var watches struct{ Watches []fleetinventory.SSHWatch }
	var targets []fsStagingTargetRecord
	if err := errors.Join(json.Unmarshal([]byte(readText(t, filepath.Join(dir, inventoryWatchStoreFileName))), &watches),
		json.Unmarshal([]byte(readText(t, uploads.targetsPath)), &targets)); err != nil {
		t.Fatal(err)
	}
	// bob, the eight writers, and for the targets the entry without an owner.
	if len(watches.Watches) != writers+1 || len(targets) != writers+2 ||
		slices.ContainsFunc(targets, func(record fsStagingTargetRecord) bool { return record.Owner == "alice" }) {
		t.Fatalf("watches = %+v, targets = %+v", watches.Watches, targets)
	}
}

// A watch that runs would write its record again.
func TestSharedWatchThatRunsStays(t *testing.T) {
	p, _, shared := sharedFixture(t)
	service := p.Services.inventory
	manager, err := fleetinventory.NewWatchManager(service.watchFile, func(_ context.Context, watch fleetinventory.SSHWatch) (fleetinventory.SSHWatch, error) {
		return watch, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	service.watchManager = manager
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	if _, err := manager.Start(context.Background(), "alice", "/home/alice", ""); err != nil {
		t.Fatal(err)
	}
	content, _, err := shared[inventoryWatchStoreFileName].Owned("alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := shared[inventoryWatchStoreFileName].Remove("alice", content); !errors.Is(err, syncservice.ErrE2EEWorkspaceFileChanged) {
		t.Fatalf("remove = %v", err)
	}
	if err := manager.Pause(context.Background(), "alice"); err != nil {
		t.Fatal(err)
	}
	if err := shared[inventoryWatchStoreFileName].Remove("alice", content); err != nil {
		t.Fatal(err)
	}
}

// The server that is really built hands both files over, and a desktop has no file of watches.
func TestSharedFilesOfTheServer(t *testing.T) {
	dir := t.TempDir()
	p := newOwnerStopProduction(t, dir)
	write(t, filepath.Join(dir, fsStagingTargetsFileName), `[{"owner":"alice","assetId":"1","dir":"/srv"}]`)
	write(t, filepath.Join(dir, inventoryWatchStoreFileName), `{"version":1,"watches":[{"ownerId":"alice","path":"/a","groupId":""}]}`)
	shared := p.WorkspaceShared()
	for _, name := range []string{syncservice.E2EEWorkspaceInventoryWatches, syncservice.E2EEWorkspaceStagingTargets} {
		if shared[name] == nil {
			t.Fatalf("%s is missing", name)
		}
		if _, count, err := shared[name].Owned("alice"); err != nil || count != 1 {
			t.Fatalf("%s: %d entries, %v", name, count, err)
		}
	}
	if p.Services.inventory = newInventoryService(nil, nil, true, ""); len(p.WorkspaceShared()) != 1 {
		t.Fatal("a desktop hands over a file of watches")
	}
}

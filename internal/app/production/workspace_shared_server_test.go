//go:build !windows

package production

import (
	"path/filepath"
	"testing"

	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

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

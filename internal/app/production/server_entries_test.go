package production

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/transport/ssh"
)

// What a server creates in its data directory is known, and the host keys of an account are where the list of its data
// looks for them.
func TestServerDataEntriesAreKnown(t *testing.T) {
	dir := t.TempDir()
	production, err := NewProduction(t.Context(), ProductionConfig{DataDir: dir, Desktop: false})
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	key := ssh.HostKey{Host: "web", Port: 22, KeyType: "ssh-ed25519", Fingerprint: "SHA256:x", Key: "eA=="}
	if err := production.Services.hostKeys.PutHostKey(ipc.WithUserID(t.Context(), "alice"), key, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, platform.HostKeyDir, platform.HostKeyFile("alice"))); err != nil {
		t.Error(err)
	}
	if err := production.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !platform.IsServerDataEntry(entry.Name()) {
			t.Errorf("%s is not known", entry.Name())
		}
	}
}

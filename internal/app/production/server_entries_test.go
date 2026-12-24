package production

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/remotedesktop"
	"github.com/Hello-CTF/NexTerm/internal/store"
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
	// A connection that is still being made when the account is encrypted brings neither the file nor the row back.
	if err := os.Remove(filepath.Join(dir, platform.HostKeyDir, platform.HostKeyFile("alice"))); err != nil {
		t.Fatal(err)
	}
	setEncrypted(t, production.Services.Store, "alice", "active")
	key.Host = "late"
	if err := production.Services.hostKeys.PutHostKey(ipc.WithUserID(t.Context(), "alice"), key, true); !errors.Is(err, account.ErrE2EEServerClosed) {
		t.Errorf("a late key = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, platform.HostKeyDir, platform.HostKeyFile("alice"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file is back: %v", err)
	}
	certificates := gatedCertificates{remotedesktop.NewStoreCertificates(production.Services.Store), production.Services.gate}
	if err := certificates.Accept(ipc.WithUserID(t.Context(), "alice"), "late", 3389, "rdp-tls", "SHA256:y"); !errors.Is(err, account.ErrE2EEServerClosed) {
		t.Errorf("a late certificate = %v", err)
	}
	if err := certificates.Accept(ipc.WithUserID(t.Context(), "bob"), "late", 3389, "rdp-tls", "SHA256:y"); err != nil {
		t.Errorf("the certificate of another account = %v", err)
	}
	if rows, err := production.Services.Store.KnownHostList(ipc.WithUserID(t.Context(), "alice")); err != nil || len(rows) != 1 {
		t.Errorf("rows = %v, %v", rows, err)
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

func setEncrypted(t *testing.T, database *store.Store, ownerID, mode string) {
	t.Helper()
	if err := database.GORM().Create(&store.AppUser{ID: ownerID, Username: ownerID, Role: "user", State: "active", PasswordHash: "x", CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.GORM().Save(&store.UserE2EE{UserID: ownerID, Mode: mode, Manifest: []byte("m"), ResetTokenHash: "hash-" + ownerID, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
}

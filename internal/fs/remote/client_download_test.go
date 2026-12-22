package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/fs/transfer"
)

func TestArchiveDownloadNeedsNoOtherFileInTheFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not apply to root")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "archive.tar.gz")
	if err := os.WriteFile(target, []byte("old archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	written, err := writeDownload(target, strings.NewReader("new"), transfer.Options{})
	if err != nil || written != 3 {
		t.Fatalf("writeDownload = %d, %v", written, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "new" {
		t.Fatalf("content = %q, %v", data, err)
	}
}

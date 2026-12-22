package ssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// shellExecutor runs the commands on this machine, whose files the test SFTP server serves.
type shellExecutor struct{}

func (shellExecutor) Exec(ctx context.Context, command string, _ base.ExecOptions) (base.ExecResult, error) {
	var output bytes.Buffer
	run := exec.CommandContext(ctx, "sh", "-c", command)
	run.Stdout = &output
	err := run.Run()
	code := run.ProcessState.ExitCode()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = nil
	}
	return base.ExecResult{Stdout: output.String(), ExitCode: &code}, err
}

func TestPrefixChecksum(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		if _, err := exec.LookPath("shasum"); err != nil {
			t.Skip("no checksum tool")
		}
	}
	filesystem, root := newTestFS(t, shellExecutor{})
	path := filepath.Join(root, "a $(touch pwned) 'b'")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A name that ran would leave its file in the working directory.
	t.Chdir(root)
	want := sha256.Sum256([]byte("abc"))
	if got, err := filesystem.PrefixChecksum(t.Context(), path, 3); err != nil || got != hex.EncodeToString(want[:]) {
		t.Fatalf("PrefixChecksum = %q, %v", got, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("the file name ran as a command: %v, %v", entries, err)
	}
	if got, err := filesystem.PrefixChecksum(t.Context(), filepath.Join(root, "missing"), 3); err == nil {
		t.Fatalf("a missing file has the checksum %q", got)
	}
	filesystem, _ = newTestFS(t, nil)
	if _, err := filesystem.PrefixChecksum(t.Context(), path, 3); !errors.Is(err, base.ErrUnsupported) {
		t.Fatalf("without a shell = %v, want ErrUnsupported", err)
	}
	// A shell that prints something else, such as a banner, gives no checksum.
	filesystem, _ = newTestFS(t, &fakeExecutor{})
	if _, err := filesystem.PrefixChecksum(t.Context(), path, 3); err == nil {
		t.Fatal("empty output was taken for a checksum")
	}
}

func TestOpenWriteAtDropsWhatFollows(t *testing.T) {
	filesystem, root := newTestFS(t, nil)
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("abcdefgh"), 0o600); err != nil {
		t.Fatal(err)
	}
	writer, err := filesystem.OpenWriteAt(t.Context(), path, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("XY")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	assertRemoteContent(t, filesystem, path, "abcXY")
}

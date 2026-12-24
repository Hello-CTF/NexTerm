package remote

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	sshfs "github.com/Hello-CTF/NexTerm/internal/fs/ssh"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func TestFileSystemPackDownloadCommandExpandsHome(t *testing.T) {
	var commands []string
	filesystem := NewFileSystem(Options{
		Dial: func(context.Context) (net.Conn, error) { return nil, errors.New("no bridge") },
		Exec: func(_ context.Context, command string, _ base.ExecOptions) (base.ExecResult, error) {
			commands = append(commands, command)
			code := 0
			return base.ExecResult{ExitCode: &code}, nil
		},
	})
	for _, testCase := range []struct {
		path   string
		suffix string
	}{
		{"~/packs", ` -C "$HOME" -- 'packs'`},
		{"~", ` -C "$HOME" -- '.'`},
		{"/data/dir", ` -C '/data' -- 'dir'`},
		{"/~", ` -C '/' -- '~'`},
		{"-weird", ` -C '.' -- './-weird'`},
	} {
		if _, err := filesystem.packDownloadWithShell(context.Background(), testCase.path, filepath.Join(t.TempDir(), "x.tar.gz"), sshfs.TransferOptions{}); err == nil {
			t.Fatalf("PackDownload(%q) unexpectedly succeeded without a file bridge", testCase.path)
		}
		command := commands[len(commands)-1]
		cut := strings.Index(command, " -C ")
		if !strings.HasPrefix(command, "umask 077 && tar -czf '/tmp/nexterm-pack-") || cut < 0 {
			t.Fatalf("PackDownload(%q) command = %q, want a random /tmp tar target", testCase.path, command)
		}
		if command[cut:] != testCase.suffix {
			t.Errorf("PackDownload(%q) command tail = %q, want %q", testCase.path, command[cut:], testCase.suffix)
		}
	}
}

func TestFileSystemExtractExpandsHome(t *testing.T) {
	var commands []string
	filesystem := NewFileSystem(Options{Exec: func(_ context.Context, command string, _ base.ExecOptions) (base.ExecResult, error) {
		commands = append(commands, command)
		code := 0
		return base.ExecResult{ExitCode: &code}, nil
	}})
	for _, testCase := range []struct {
		path    string
		target  string
		command string
	}{
		{"~/x.tar", "~", `tar -xf "$HOME"'/x.tar' -C "$HOME"`},
		{"~/packs/x.tar", "~/packs", `tar -xf "$HOME"'/packs/x.tar' -C "$HOME"'/packs'`},
		{"~", ".", `tar -xf "$HOME" -C '.'`},
		{"/data/x.tar", "/data", `tar -xf '/data/x.tar' -C '/data'`},
	} {
		target, err := filesystem.extractWithShell(context.Background(), testCase.path)
		if err != nil {
			t.Fatalf("Extract(%q) = %v", testCase.path, err)
		}
		if target != testCase.target {
			t.Errorf("Extract(%q) target = %q, want %q", testCase.path, target, testCase.target)
		}
		if commands[len(commands)-1] != testCase.command {
			t.Errorf("Extract(%q) command = %q, want %q", testCase.path, commands[len(commands)-1], testCase.command)
		}
	}
}

// A device refuses an absolute link itself; the tar of the host unpacks the archive, as it did before the device read xz.
func TestDeviceExtractsARefusedXZWithTheTarOfTheHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows devices have no fallback")
	}
	for _, tool := range []string{"tar", "xz"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "a"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/proc/self/mounts", filepath.Join(source, "mtab")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "rootfs.tar.xz")
	if output, err := exec.Command("tar", "-cJf", archive, "-C", source, "a", "mtab").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v, %s", err, output)
	}
	filesystem := muxFileSystem(t, func(conn net.Conn) { _ = NewServer().ServeConn(t.Context(), conn) })
	filesystem.exec = func(ctx context.Context, command string, _ base.ExecOptions) (base.ExecResult, error) {
		output, err := exec.CommandContext(ctx, "sh", "-c", command).CombinedOutput()
		code := 0
		if err != nil {
			code = 1
		}
		return base.ExecResult{ExitCode: &code, Stderr: string(output)}, nil
	}
	unpacked, err := filesystem.Extract(t.Context(), archive)
	if err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(filepath.Join(unpacked, "mtab")); err != nil || link != "/proc/self/mounts" {
		t.Fatalf("link = %q, %v", link, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "rootfs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused attempt left a directory behind, %v", err)
	}
}

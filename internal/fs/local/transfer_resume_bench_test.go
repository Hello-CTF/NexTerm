package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	sshfs "github.com/Hello-CTF/NexTerm/internal/fs/ssh"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// BenchmarkResumeAtNinetyPercent finishes a 32 MiB transfer of which 90% arrived.
func BenchmarkResumeAtNinetyPercent(b *testing.B) {
	payload := randomPayload(32<<20, 5)
	part := payload[:len(payload)/10*9]
	b.Run("upload", func(b *testing.B) {
		filesystem, root := newLatencySFTPWithShell(b, benchLatency)
		local := filepath.Join(b.TempDir(), "big")
		if err := os.WriteFile(local, payload, 0o600); err != nil {
			b.Fatal(err)
		}
		for range b.N {
			b.StopTimer()
			remote := filepath.Join(root, "big")
			partial := partialOf(b, local, remote+".part", part)
			b.StartTimer()
			if _, err := Upload(context.Background(), local, filesystem, remote, TransferOptions{Resume: true, Partial: partial}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("download", func(b *testing.B) {
		filesystem, root := newLatencySFTPWithShell(b, benchLatency)
		remote := filepath.Join(root, "big")
		if err := os.WriteFile(remote, payload, 0o600); err != nil {
			b.Fatal(err)
		}
		local := filepath.Join(b.TempDir(), "big")
		for range b.N {
			b.StopTimer()
			partial := partialOf(b, remote, local+".part", part)
			b.StartTimer()
			if _, err := Download(context.Background(), filesystem, remote, local, TransferOptions{Resume: true, Partial: partial}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// partialOf writes what an interrupted transfer of source left at path.
func partialOf(b *testing.B, source, path string, content []byte) *Partial {
	info, err := os.Stat(source)
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		b.Fatal(err)
	}
	// SFTP reports whole seconds.
	modTime := info.ModTime()
	if filepath.Base(source) == "big" && filepath.Dir(path) != filepath.Dir(source) {
		modTime = modTime.Truncate(time.Second)
		if err := os.Chtimes(source, modTime, modTime); err != nil {
			b.Fatal(err)
		}
	}
	return &Partial{localStaging: localStaging{path: path}, arrived: int64(len(content)), source: sourceIdentity{size: info.Size(), modTime: modTime}}
}

// newLatencySFTPWithShell is newLatencySFTP on a host that also runs commands, one round trip each.
func newLatencySFTPWithShell(b *testing.B, latency time.Duration) (base.FileSystem, string) {
	filesystem, _, root := newLatencySFTP(b, latency)
	return &shellFS{FS: filesystem, latency: latency}, root
}

type shellFS struct {
	*sshfs.FS
	latency time.Duration
}

func (f *shellFS) PrefixChecksum(_ context.Context, path string, length int64) (string, error) {
	time.Sleep(f.latency)
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	_, err = io.CopyN(digest, file, length)
	return hex.EncodeToString(digest.Sum(nil)), err
}

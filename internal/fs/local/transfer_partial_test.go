package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fs/chunked"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

var errLinkLost = errors.New("link lost")

// lossyFS is a remote side whose link breaks after breakAfter bytes of one file, and which counts the bytes moved.
type lossyFS struct {
	base.FileSystem
	breakAfter int64
	read       int64
	written    int64
	// checksums says that the host can compute the checksum of a prefix itself.
	checksums bool
	// forwardOnly readers cannot seek.
	forwardOnly bool
}

func (f *lossyFS) PrefixChecksum(_ context.Context, path string, length int64) (string, error) {
	if !f.checksums {
		return "", base.ErrUnsupported
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data[:length])
	return hex.EncodeToString(sum[:]), nil
}

func (f *lossyFS) AtomicRename(ctx context.Context, from, to string) error {
	return chunked.AtomicRename(ctx, f.FileSystem, from, to)
}

func (f *lossyFS) OpenRead(ctx context.Context, path string) (base.RemoteReader, error) {
	reader, err := f.FileSystem.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	lossy := &lossyReader{RemoteReader: reader, fs: f}
	if f.forwardOnly {
		return lossy, nil
	}
	return &seekingLossyReader{lossyReader: lossy}, nil
}

func (f *lossyFS) OpenWrite(ctx context.Context, path string, appendMode bool) (base.RemoteWriter, error) {
	writer, err := f.FileSystem.OpenWrite(ctx, path, appendMode)
	if err != nil {
		return nil, err
	}
	return &lossyWriter{RemoteWriter: writer, fs: f}, nil
}

type lossyReader struct {
	base.RemoteReader
	fs *lossyFS
}

func (r *lossyReader) ModTime() time.Time { return r.RemoteReader.(modTimeReader).ModTime() }

func (r *lossyReader) Read(p []byte) (int, error) {
	if limit := r.fs.breakAfter; limit > 0 {
		if r.fs.read >= limit {
			return 0, errLinkLost
		}
		p = p[:min(int64(len(p)), limit-r.fs.read)]
	}
	n, err := r.RemoteReader.Read(p)
	r.fs.read += int64(n)
	return n, err
}

type seekingLossyReader struct{ *lossyReader }

func (r *seekingLossyReader) Seek(offset int64, whence int) (int64, error) {
	return r.RemoteReader.(io.Seeker).Seek(offset, whence)
}

type lossyWriter struct {
	base.RemoteWriter
	fs *lossyFS
}

func (w *lossyWriter) Write(p []byte) (int, error) {
	if limit := w.fs.breakAfter; limit > 0 {
		if w.fs.written >= limit {
			return 0, errLinkLost
		}
		p = p[:min(int64(len(p)), limit-w.fs.written)]
	}
	n, err := w.RemoteWriter.Write(p)
	w.fs.written += int64(n)
	return n, err
}

func stagedFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var staged []string
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".nexterm-") {
			staged = append(staged, filepath.Join(dir, entry.Name()))
		}
	}
	return staged
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedDownloadKeepsTheOldFileAndContinues(t *testing.T) {
	const size, lost = 3 << 20, 2 << 20
	for _, test := range []struct {
		name string
		fs   lossyFS
		// read is what the second attempt may take from the link.
		read int64
	}{
		{name: "host computes checksum", fs: lossyFS{checksums: true}, read: size - lost},
		{name: "compare content", read: size},
		{name: "source cannot seek", fs: lossyFS{forwardOnly: true, checksums: true}, read: size},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := randomPayload(size, 21)
			remote := filepath.Join(t.TempDir(), "remote")
			dir := t.TempDir()
			local := filepath.Join(dir, "local")
			writeTestFile(t, remote, data)
			writeTestFile(t, local, []byte("old"))
			source := test.fs
			source.FileSystem, source.breakAfter = New(), lost
			partial := &Partial{}
			if _, err := Download(context.Background(), &source, remote, local, TransferOptions{Partial: partial}); !errors.Is(err, errLinkLost) {
				t.Fatalf("interrupted download = %v", err)
			}
			assertBytes(t, local, []byte("old"))
			if staged := stagedFiles(t, dir); len(staged) != 1 || staged[0] != partial.Path() {
				t.Fatalf("staged files = %v, partial = %q", staged, partial.Path())
			}

			source.breakAfter, source.read = 0, 0
			var progress []Progress
			transferred, err := Download(context.Background(), &source, remote, local, TransferOptions{Resume: true, Partial: partial, Progress: func(p Progress) {
				progress = append(progress, p)
			}})
			if err != nil || transferred != size {
				t.Fatalf("resumed download = %d, %v", transferred, err)
			}
			assertBytes(t, local, data)
			assertDoneProgress(t, progress, size)
			if source.read != test.read {
				t.Fatalf("resume read %d bytes from the link, want %d", source.read, test.read)
			}
			if staged := stagedFiles(t, dir); len(staged) != 0 || partial.Path() != "" {
				t.Fatalf("staged files after completion = %v, partial = %q", staged, partial.Path())
			}
		})
	}
}

func TestInterruptedUploadKeepsTheOldFileAndContinues(t *testing.T) {
	const size, lost = 3 << 20, 2 << 20
	for _, test := range []struct {
		name      string
		checksums bool
		read      int64
	}{
		{name: "host computes checksum", checksums: true},
		{name: "compare content", read: lost},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := randomPayload(size, 22)
			local := filepath.Join(t.TempDir(), "local")
			dir := t.TempDir()
			remote := filepath.Join(dir, "remote")
			writeTestFile(t, local, data)
			writeTestFile(t, remote, []byte("old"))
			destination := &lossyFS{FileSystem: New(), checksums: test.checksums, breakAfter: lost}
			partial := &Partial{}
			if _, err := Upload(context.Background(), local, destination, remote, TransferOptions{Partial: partial}); !errors.Is(err, errLinkLost) {
				t.Fatalf("interrupted upload = %v", err)
			}
			assertBytes(t, remote, []byte("old"))

			destination.breakAfter, destination.written = 0, 0
			transferred, err := Upload(context.Background(), local, destination, remote, TransferOptions{Resume: true, Partial: partial})
			if err != nil || transferred != size {
				t.Fatalf("resumed upload = %d, %v", transferred, err)
			}
			assertBytes(t, remote, data)
			if destination.written != size-lost || destination.read != test.read {
				t.Fatalf("resume wrote %d and read %d bytes, want %d and %d", destination.written, destination.read, size-lost, test.read)
			}
			if staged := stagedFiles(t, dir); len(staged) != 0 {
				t.Fatalf("staged files after completion = %v", staged)
			}
		})
	}
}

func TestResumeStartsOverWhenEitherSideChanged(t *testing.T) {
	const size, lost = 3 << 20, 2 << 20
	for _, change := range []string{"source", "partial", "partial gone"} {
		for _, direction := range []string{"upload", "download"} {
			t.Run(direction+" "+change, func(t *testing.T) {
				data := randomPayload(size, 23)
				from, dir := filepath.Join(t.TempDir(), "from"), t.TempDir()
				to := filepath.Join(dir, "to")
				writeTestFile(t, from, data)
				link := &lossyFS{FileSystem: New(), breakAfter: lost, checksums: true}
				partial := &Partial{}
				run := func(resume bool) error {
					options := TransferOptions{Resume: resume, Partial: partial}
					if direction == "upload" {
						_, err := Upload(context.Background(), from, link, to, options)
						return err
					}
					_, err := Download(context.Background(), link, from, to, options)
					return err
				}
				if err := run(false); !errors.Is(err, errLinkLost) {
					t.Fatalf("interrupted transfer = %v", err)
				}
				switch change {
				case "source":
					data = randomPayload(size, 24)
					writeTestFile(t, from, data)
					later := time.Now().Add(time.Minute)
					if err := os.Chtimes(from, later, later); err != nil {
						t.Fatal(err)
					}
				case "partial":
					staged, err := os.ReadFile(partial.Path())
					if err != nil {
						t.Fatal(err)
					}
					staged[len(staged)/2] ^= 1
					writeTestFile(t, partial.Path(), staged)
				case "partial gone":
					if err := os.Remove(partial.Path()); err != nil {
						t.Fatal(err)
					}
				}
				link.breakAfter = 0
				if err := run(true); err != nil {
					t.Fatal(err)
				}
				assertBytes(t, to, data)
				if staged := stagedFiles(t, dir); len(staged) != 0 {
					t.Fatalf("staged files = %v", staged)
				}
			})
		}
	}
}

func TestInterruptedTransferLeavesNothingWhenItCannotBeResumed(t *testing.T) {
	data := randomPayload(3<<20, 25)
	for _, test := range []struct {
		name       string
		breakAfter int64
		partial    *Partial
		upload     bool
	}{
		{name: "small download", breakAfter: 1000, partial: &Partial{}},
		{name: "small upload", breakAfter: 1000, partial: &Partial{}, upload: true},
		{name: "upload without partial", breakAfter: 2 << 20, upload: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			from, dir := filepath.Join(t.TempDir(), "from"), t.TempDir()
			to := filepath.Join(dir, "to")
			writeTestFile(t, from, data)
			writeTestFile(t, to, []byte("old"))
			link := &lossyFS{FileSystem: New(), breakAfter: test.breakAfter}
			var err error
			if test.upload {
				_, err = Upload(context.Background(), from, link, to, TransferOptions{Partial: test.partial})
			} else {
				_, err = Download(context.Background(), link, from, to, TransferOptions{Partial: test.partial})
			}
			if !errors.Is(err, errLinkLost) {
				t.Fatalf("interrupted transfer = %v", err)
			}
			assertBytes(t, to, []byte("old"))
			if staged := stagedFiles(t, dir); len(staged) != 0 {
				t.Fatalf("staged files = %v", staged)
			}
		})
	}
}

func TestDownloadInPlaceContinuesInTheTarget(t *testing.T) {
	const size, lost = 3 << 20, 2 << 20
	data := randomPayload(size, 26)
	remote, local := filepath.Join(t.TempDir(), "remote"), filepath.Join(t.TempDir(), "local")
	writeTestFile(t, remote, data)
	source := &lossyFS{FileSystem: New(), breakAfter: lost, checksums: true}
	partial := &Partial{InPlace: true}
	if _, err := Download(context.Background(), source, remote, local, TransferOptions{Partial: partial}); !errors.Is(err, errLinkLost) {
		t.Fatalf("interrupted download = %v", err)
	}
	assertBytes(t, local, data[:lost])
	source.breakAfter, source.read = 0, 0
	if _, err := Download(context.Background(), source, remote, local, TransferOptions{Resume: true, Partial: partial}); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, local, data)
	if source.read != size-lost {
		t.Fatalf("resume read %d bytes, want %d", source.read, size-lost)
	}
}

func TestDownloadReplacesTheFileBehindALinkAndKeepsItsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix links and modes")
	}
	dir := t.TempDir()
	remote, real, link := filepath.Join(dir, "remote"), filepath.Join(dir, "real"), filepath.Join(dir, "link")
	writeTestFile(t, remote, []byte("new"))
	writeTestFile(t, real, []byte("old"))
	if err := os.Chmod(real, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Download(context.Background(), New(), remote, link, TransferOptions{Partial: &Partial{}}); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, real, []byte("new"))
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link was replaced: %v, %v", info, err)
	}
	if info, err := os.Stat(real); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
}

func TestDownloadIntoAFolderThatTakesNoNewFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folder permissions that apply")
	}
	remote, dir := filepath.Join(t.TempDir(), "remote"), t.TempDir()
	local := filepath.Join(dir, "local")
	writeTestFile(t, remote, []byte("new"))
	writeTestFile(t, local, []byte("old"))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := Download(context.Background(), New(), remote, local, TransferOptions{Partial: &Partial{}}); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, local, []byte("new"))
}

func TestTransfersOfTheLongestFileName(t *testing.T) {
	dir := t.TempDir()
	// 85 characters of three bytes each: the most a file system takes, and no room for a longer staging name.
	name := strings.Repeat("\u7ec8", 85)
	source, target := filepath.Join(t.TempDir(), "source"), filepath.Join(dir, name)
	writeTestFile(t, source, []byte("content"))
	if _, err := Upload(context.Background(), source, New(), target, TransferOptions{}); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, target, []byte("content"))
	writeTestFile(t, source, []byte("changed"))
	if _, err := Download(context.Background(), New(), source, target, TransferOptions{Partial: &Partial{}}); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, target, []byte("changed"))
}

func TestReplaceFileKeepsTheTargetUntilWriteSucceeds(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "archive.tar.gz")
	writeTestFile(t, target, []byte("old"))
	if err := ReplaceFile(target, nil, func(path string) error {
		writeTestFile(t, path, []byte("half"))
		return errLinkLost
	}); !errors.Is(err, errLinkLost) {
		t.Fatalf("ReplaceFile = %v", err)
	}
	assertBytes(t, target, []byte("old"))
	if err := ReplaceFile(target, nil, func(path string) error { return os.WriteFile(path, []byte("new"), 0o600) }); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, target, []byte("new"))
	if staged := stagedFiles(t, dir); len(staged) != 0 {
		t.Fatalf("staged files = %v", staged)
	}
}

// Concurrent writes that were on their way when the link broke leave holes at the end of the staged file.
func TestUploadOverSFTPResumesBeforeTheHolesOfABrokenLink(t *testing.T) {
	filesystem, _, root := newLatencySFTP(t, time.Millisecond)
	payload := randomPayload(12<<20, 27)
	local, remote := filepath.Join(t.TempDir(), "big"), filepath.Join(root, "big")
	writeTestFile(t, local, payload)
	info, err := os.Stat(local)
	if err != nil {
		t.Fatal(err)
	}
	staged := bytes.Clone(payload[:10<<20])
	clear(staged[9<<20 : 9<<20+64<<10])
	partial := &Partial{localStaging: localStaging{path: filepath.Join(root, ".big.nexterm-staged.commit")}, arrived: int64(len(staged))}
	partial.source = sourceIdentity{size: info.Size(), modTime: info.ModTime()}
	writeTestFile(t, partial.path, staged)
	log := &progressLog{}
	transferred, err := Upload(context.Background(), local, filesystem, remote, TransferOptions{Resume: true, Partial: partial, ProgressInterval: time.Nanosecond, Progress: log.add})
	if err != nil || transferred != int64(len(payload)) {
		t.Fatalf("resumed upload = %d, %v", transferred, err)
	}
	assertBytes(t, remote, payload)
	if first := log.snapshot()[0].Transferred; first < 6<<20 {
		t.Fatalf("upload started over at %d", first)
	}
	if left := stagedFiles(t, root); len(left) != 0 {
		t.Fatalf("staged files = %v", left)
	}
}

func interruptedDownload(t *testing.T, source *lossyFS, remote, local string, partial *Partial) {
	t.Helper()
	source.breakAfter = 2 << 20
	if _, err := Download(context.Background(), source, remote, local, TransferOptions{Partial: partial}); !errors.Is(err, errLinkLost) {
		t.Fatalf("interrupted download = %v", err)
	}
	source.breakAfter = 0
}

func TestInterruptedDownloadInPlaceNeverTouchesTheTargetLater(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix links and folder permissions that apply")
	}
	data := randomPayload(3<<20, 31)
	remote := filepath.Join(t.TempDir(), "remote")
	writeTestFile(t, remote, data)
	for _, test := range []struct {
		name string
		// prepare returns the target of the download and the file it writes to.
		prepare func(dir string) (target, written string)
	}{
		{"dangling link", func(dir string) (string, string) {
			link, real := filepath.Join(dir, "link"), filepath.Join(dir, "real")
			if err := os.Symlink(real, link); err != nil {
				t.Fatal(err)
			}
			return link, real
		}},
		{"folder that takes no new file", func(dir string) (string, string) {
			target := filepath.Join(dir, "file")
			writeTestFile(t, target, []byte("old"))
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			return target, target
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			target, written := test.prepare(t.TempDir())
			before, err := os.Lstat(target)
			if err != nil {
				t.Fatal(err)
			}
			source, partial := &lossyFS{FileSystem: New(), checksums: true}, &Partial{}
			interruptedDownload(t, source, remote, target, partial)
			if partial.Path() != "" {
				t.Fatalf("the target itself was kept as the partial file %q", partial.Path())
			}
			partial.DiscardDownload()
			if _, err := os.Lstat(target); err != nil {
				t.Fatalf("discarding deleted the target: %v", err)
			}
			if err := os.Chmod(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := Download(context.Background(), source, remote, target, TransferOptions{Resume: true, Partial: partial}); err != nil {
				t.Fatal(err)
			}
			assertBytes(t, written, data)
			if after, err := os.Lstat(target); err != nil || after.Mode().Type() != before.Mode().Type() {
				t.Fatalf("the target became %v, %v", after, err)
			}
		})
	}
}

func TestDownloadWhoseFinalRenameFailedOnlyRepeatsTheRename(t *testing.T) {
	data := randomPayload(3<<20, 32)
	remote, local := filepath.Join(t.TempDir(), "remote"), filepath.Join(t.TempDir(), "local")
	writeTestFile(t, remote, data)
	blocked := filepath.Join(local, "in the way")
	source := &lossyFS{FileSystem: New(), checksums: true}
	announced := ""
	options := TransferOptions{Partial: &Partial{}, Staging: func(path string) {
		announced = path
		if _, err := os.Lstat(path); err == nil {
			t.Error("the staging file was there before it was announced")
		}
		if err := os.MkdirAll(blocked, 0o700); err != nil {
			t.Error(err)
		}
	}}
	if transferred, err := Download(context.Background(), source, remote, local, options); err == nil || transferred != int64(len(data)) {
		t.Fatalf("download over a folder = %d, %v", transferred, err)
	}
	if announced == "" || options.Partial.Path() != announced {
		t.Fatalf("announced %q, kept %q", announced, options.Partial.Path())
	}
	if err := os.RemoveAll(local); err != nil {
		t.Fatal(err)
	}
	source.read, options.Resume = 0, true
	if _, err := Download(context.Background(), source, remote, local, options); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, local, data)
	if source.read != 0 {
		t.Fatalf("the resume read %d bytes again", source.read)
	}
}

func TestDownloadKeepsOtherNamesOfTheTarget(t *testing.T) {
	remote, dir := filepath.Join(t.TempDir(), "remote"), t.TempDir()
	local, other := filepath.Join(dir, "local"), filepath.Join(dir, "other")
	writeTestFile(t, remote, []byte("new"))
	writeTestFile(t, local, []byte("old"))
	if err := os.Link(local, other); err != nil {
		t.Skip("no hard links here:", err)
	}
	if _, err := Download(context.Background(), New(), remote, local, TransferOptions{Partial: &Partial{}}); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, other, []byte("new"))
}

func TestDownloadRefusesAReadOnlyTargetFirst(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not apply to root")
	}
	remote, dir := filepath.Join(t.TempDir(), "remote"), t.TempDir()
	local := filepath.Join(dir, "local")
	writeTestFile(t, remote, []byte("new"))
	writeTestFile(t, local, []byte("old"))
	if err := os.Chmod(local, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(local, 0o600) })
	source := &lossyFS{FileSystem: New()}
	if _, err := Download(context.Background(), source, remote, local, TransferOptions{Partial: &Partial{}}); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("download over a read-only file = %v", err)
	}
	if err := ReplaceFile(local, nil, func(string) error { t.Error("the archive was fetched"); return nil }); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("ReplaceFile = %v", err)
	}
	assertBytes(t, local, []byte("old"))
	if staged := stagedFiles(t, dir); len(staged) != 0 || source.read != 0 {
		t.Fatalf("staged files = %v, read %d", staged, source.read)
	}
}

func TestDownloadSurvivesARefusedMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix modes")
	}
	refused := 0
	chmodFile = func(string, os.FileMode) error { refused++; return os.ErrPermission }
	t.Cleanup(func() { chmodFile = os.Chmod })
	remote, local := filepath.Join(t.TempDir(), "remote"), filepath.Join(t.TempDir(), "local")
	writeTestFile(t, remote, []byte("new"))
	for mode, want := range map[os.FileMode]int{0o600: 0, 0o640: 1} {
		refused = 0
		_ = os.Remove(local)
		writeTestFile(t, local, []byte("old"))
		if err := os.Chmod(local, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Download(context.Background(), New(), remote, local, TransferOptions{Partial: &Partial{}}); err != nil {
			t.Fatalf("%o: %v", mode, err)
		}
		assertBytes(t, local, []byte("new"))
		if refused != want {
			t.Fatalf("%o: the mode was set %d times, want %d", mode, refused, want)
		}
	}
}

func TestReplaceFileInAFolderThatTakesNoNewFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folder permissions that apply")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "archive.tar.gz")
	writeTestFile(t, target, []byte("old"))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := ReplaceFile(target, nil, func(path string) error { return os.WriteFile(path, []byte("new"), 0o600) }); err != nil {
		t.Fatal(err)
	}
	assertBytes(t, target, []byte("new"))
}

package local

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func TestDownloadRejectsHomeSameFileAndHardlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	filesystem := New()
	source := filepath.Join(home, "same")
	hardlink := filepath.Join(home, "hardlink")
	if err := os.WriteFile(source, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, hardlink); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"~/same", "~/hardlink"} {
		if _, err := Download(context.Background(), filesystem, "~/same", target, TransferOptions{}); err == nil {
			t.Fatalf("Download(~same, %s) unexpectedly succeeded", target)
		}
	}
	assertBytes(t, source, []byte("keep"))
	assertBytes(t, hardlink, []byte("keep"))
}

func TestUploadSourceChangesAfterStat(t *testing.T) {
	t.Run("shrink", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "source")
		remote := filepath.Join(dir, "remote")
		if err := os.WriteFile(source, []byte("abcdef"), 0o600); err != nil {
			t.Fatal(err)
		}
		destination := &mutateOpenWriteFS{FileSystem: New(), mutate: func() {
			if err := os.WriteFile(source, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}}
		var progress []Progress
		transferred, err := Upload(context.Background(), source, destination, remote, TransferOptions{Progress: func(p Progress) {
			progress = append(progress, p)
		}})
		if !errors.Is(err, io.ErrUnexpectedEOF) || transferred != 1 {
			t.Fatalf("shrunk upload = %d, %v", transferred, err)
		}
		if _, statErr := os.Stat(remote); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("failed non-resume upload exposed a partial target: %v", statErr)
		}
		artifacts, globErr := filepath.Glob(filepath.Join(filepath.Dir(remote), "."+filepath.Base(remote)+".nexterm-*.commit"))
		if globErr != nil || len(artifacts) != 0 {
			t.Fatalf("failed upload artifacts = %v, %v", artifacts, globErr)
		}
		assertFailedProgress(t, progress, 1, 6)
	})
	t.Run("growth", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "source")
		remote := filepath.Join(dir, "remote")
		if err := os.WriteFile(source, []byte("abcdef"), 0o600); err != nil {
			t.Fatal(err)
		}
		destination := &mutateOpenWriteFS{FileSystem: New(), mutate: func() {
			if err := os.WriteFile(source, []byte("abcdefgh"), 0o600); err != nil {
				t.Fatal(err)
			}
		}}
		transferred, err := Upload(context.Background(), source, destination, remote, TransferOptions{})
		if err != nil || transferred != 6 {
			t.Fatalf("grown upload = %d, %v", transferred, err)
		}
		assertBytes(t, remote, []byte("abcdef"))
	})
	t.Run("mtime", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "source")
		remote := filepath.Join(dir, "remote")
		if err := os.WriteFile(source, []byte("abcdef"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(source)
		if err != nil {
			t.Fatal(err)
		}
		destination := &mutateOpenWriteFS{FileSystem: New(), mutate: func() {
			changed := info.ModTime().Add(1e9)
			if err := os.Chtimes(source, changed, changed); err != nil {
				t.Fatal(err)
			}
		}}
		transferred, err := Upload(context.Background(), source, destination, remote, TransferOptions{})
		if err != nil || transferred != 6 {
			t.Fatalf("mtime-only changed upload = %d, %v", transferred, err)
		}
		assertBytes(t, remote, []byte("abcdef"))
	})
}

func TestDownloadShortAndGrowingSources(t *testing.T) {
	t.Run("short", func(t *testing.T) {
		source := &staticReaderFS{reader: &sizedStringReader{Reader: strings.NewReader("abc"), size: 6}}
		local := filepath.Join(t.TempDir(), "local")
		var progress []Progress
		transferred, err := Download(context.Background(), source, "remote", local, TransferOptions{Progress: func(p Progress) {
			progress = append(progress, p)
		}})
		if !errors.Is(err, io.ErrUnexpectedEOF) || transferred != 3 {
			t.Fatalf("short download = %d, %v", transferred, err)
		}
		assertBytes(t, local, []byte("abc"))
		assertFailedProgress(t, progress, 3, 6)
	})
	t.Run("growth", func(t *testing.T) {
		source := &staticReaderFS{reader: &sizedStringReader{Reader: strings.NewReader("abcdefgh"), size: 6}, finalSize: 8}
		local := filepath.Join(t.TempDir(), "local")
		transferred, err := Download(context.Background(), source, "remote", local, TransferOptions{})
		if err != nil || transferred != 6 {
			t.Fatalf("growing download = %d, %v", transferred, err)
		}
		assertBytes(t, local, []byte("abcdef"))
	})
	t.Run("mtime", func(t *testing.T) {
		dir := t.TempDir()
		remote := filepath.Join(dir, "remote")
		local := filepath.Join(dir, "local")
		if err := os.WriteFile(remote, []byte("abcdef"), 0o600); err != nil {
			t.Fatal(err)
		}
		source := &changedSourceMtimeFS{FileSystem: New()}
		transferred, err := Download(context.Background(), source, remote, local, TransferOptions{})
		if err != nil || transferred != 6 {
			t.Fatalf("mtime-only changed download = %d, %v", transferred, err)
		}
		assertBytes(t, local, []byte("abcdef"))
	})
}

func TestFailedUploadLeavesTheTargetAndNoFiles(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	remote := filepath.Join(dir, "remote")
	if err := os.WriteFile(source, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remote, []byte("keep-oversized"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("write failed")
	destination := &failingWriteFS{FileSystem: New(), err: writeErr}
	if _, err := Upload(context.Background(), source, destination, remote, TransferOptions{}); !errors.Is(err, writeErr) {
		t.Fatalf("initial atomic upload = %v", err)
	}
	assertBytes(t, remote, []byte("keep-oversized"))
	artifacts, err := filepath.Glob(filepath.Join(dir, ".remote.nexterm-*.commit"))
	if err != nil || len(artifacts) != 0 {
		t.Fatalf("failed upload artifacts = %v, %v", artifacts, err)
	}
	if _, err := Upload(context.Background(), source, New(), remote, TransferOptions{}); err != nil {
		t.Fatalf("full restart = %v", err)
	}
	assertBytes(t, remote, []byte("abc"))
}

func TestFinishTransferDoneRequiresSyncAndClose(t *testing.T) {
	for _, test := range []struct {
		name     string
		syncErr  error
		closeErr error
	}{
		{"sync", errors.New("sync failed"), nil},
		{"close", nil, errors.New("close failed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := &boundaryWriter{syncErr: test.syncErr, closeErr: test.closeErr}
			var progress []Progress
			_, err := finishTransfer(context.Background(), strings.NewReader("abc"), target, 0, 3, TransferOptions{Progress: func(p Progress) {
				progress = append(progress, p)
			}})
			if err == nil {
				t.Fatal("failure unexpectedly succeeded")
			}
			assertNoDoneProgress(t, progress)
		})
	}
}

func TestOrdinaryTransfersDoNotRequireSizeOrParentListing(t *testing.T) {
	data := []byte("abcdef")
	t.Run("upload size unsupported", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "source")
		remote := filepath.Join(dir, "remote")
		if err := os.WriteFile(source, data, 0o600); err != nil {
			t.Fatal(err)
		}
		destination := &verificationFS{FileSystem: New(), sizeErr: base.ErrUnsupported}
		transferred, err := Upload(context.Background(), source, destination, remote, TransferOptions{})
		if err != nil || transferred != int64(len(data)) {
			t.Fatalf("ordinary upload without size = %d, %v", transferred, err)
		}
		assertBytes(t, remote, data)
		if destination.sizeCalls != 0 {
			t.Fatalf("ordinary upload made %d size calls", destination.sizeCalls)
		}
	})
	t.Run("download size unsupported", func(t *testing.T) {
		dir := t.TempDir()
		remote := filepath.Join(dir, "remote")
		local := filepath.Join(dir, "local")
		if err := os.WriteFile(remote, data, 0o600); err != nil {
			t.Fatal(err)
		}
		source := &verificationFS{FileSystem: New(), sizeErr: base.ErrUnsupported}
		transferred, err := Download(context.Background(), source, remote, local, TransferOptions{})
		if err != nil || transferred != int64(len(data)) {
			t.Fatalf("ordinary download without size = %d, %v", transferred, err)
		}
		assertBytes(t, local, data)
		if source.sizeCalls != 0 || source.listCalls != 0 {
			t.Fatalf("ordinary download made %d size calls and %d list calls", source.sizeCalls, source.listCalls)
		}
	})
	t.Run("download parent cannot list", func(t *testing.T) {
		dir := t.TempDir()
		remote := filepath.Join(dir, "remote")
		local := filepath.Join(dir, "local")
		if err := os.WriteFile(remote, data, 0o600); err != nil {
			t.Fatal(err)
		}
		source := &verificationFS{FileSystem: New(), listErr: errors.New("parent cannot be listed")}
		transferred, err := Download(context.Background(), source, remote, local, TransferOptions{})
		if err != nil || transferred != int64(len(data)) {
			t.Fatalf("ordinary download without parent listing = %d, %v", transferred, err)
		}
		assertBytes(t, local, data)
		if source.sizeCalls != 0 || source.listCalls != 0 {
			t.Fatalf("ordinary download made %d size calls and %d list calls", source.sizeCalls, source.listCalls)
		}
	})
}

func TestDownloadSymlinkSource(t *testing.T) {
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(remote, []byte("abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(remote, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, resume := range []bool{false, true} {
		t.Run(strconv.FormatBool(resume), func(t *testing.T) {
			local := filepath.Join(dir, "local-"+strconv.FormatBool(resume))
			transferred, err := Download(context.Background(), New(), link, local, TransferOptions{Resume: resume})
			if err != nil || transferred != 6 {
				t.Fatalf("symlink download = %d, %v", transferred, err)
			}
			assertBytes(t, local, []byte("abcdef"))
		})
	}
}

type verificationFS struct {
	*FileSystem
	sizeErr       error
	listErr       error
	checksumErr   error
	openReadErr   error
	sizeCalls     int
	listCalls     int
	checksumCalls int
}

func (f *verificationFS) Size(ctx context.Context, path string) (int64, error) {
	f.sizeCalls++
	size, err := f.FileSystem.Size(ctx, path)
	if err != nil {
		return 0, err
	}
	if f.sizeErr != nil {
		return 0, f.sizeErr
	}
	return size, nil
}

func (f *verificationFS) List(ctx context.Context, path string) ([]base.FileEntry, error) {
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.FileSystem.List(ctx, path)
}

func (f *verificationFS) Checksum(ctx context.Context, path, algorithm string) (string, error) {
	f.checksumCalls++
	if f.checksumErr != nil {
		return "", f.checksumErr
	}
	return f.FileSystem.Checksum(ctx, path, algorithm)
}

func (f *verificationFS) OpenRead(ctx context.Context, path string) (base.RemoteReader, error) {
	if f.openReadErr != nil {
		return nil, f.openReadErr
	}
	return f.FileSystem.OpenRead(ctx, path)
}

type mutateOpenWriteFS struct {
	*FileSystem
	mutate func()
}

func (f *mutateOpenWriteFS) OpenWrite(ctx context.Context, path string, appendMode bool) (base.RemoteWriter, error) {
	f.mutate()
	return f.FileSystem.OpenWrite(ctx, path, appendMode)
}

type staticReaderFS struct {
	base.FileSystem
	reader    base.RemoteReader
	finalSize int64
}

func (f *staticReaderFS) OpenRead(context.Context, string) (base.RemoteReader, error) {
	return f.reader, nil
}

func (f *staticReaderFS) List(context.Context, string) ([]base.FileEntry, error) {
	return nil, base.ErrUnsupported
}

func (f *staticReaderFS) Size(context.Context, string) (int64, error) {
	if f.finalSize != 0 {
		return f.finalSize, nil
	}
	return f.reader.Size(), nil
}

type sizedStringReader struct {
	*strings.Reader
	size int64
}

func (r *sizedStringReader) Size() int64 {
	return r.size
}

func (r *sizedStringReader) Close() error {
	return nil
}

type boundaryWriter struct {
	bytes.Buffer
	syncErr  error
	closeErr error
	synced   bool
	closed   bool
}

func (w *boundaryWriter) Sync() error {
	w.synced = true
	return w.syncErr
}

func (w *boundaryWriter) Close() error {
	w.closed = true
	return w.closeErr
}

func assertNoDoneProgress(t *testing.T, progress []Progress) {
	t.Helper()
	for _, event := range progress {
		if event.Done {
			t.Fatalf("unexpected done progress: %#v", event)
		}
	}
}

func assertDoneProgress(t *testing.T, progress []Progress, transferred int64) {
	t.Helper()
	if len(progress) == 0 {
		t.Fatal("missing final progress")
	}
	last := progress[len(progress)-1]
	if !last.Done || last.Error != "" || last.Transferred != transferred || last.Total != transferred {
		t.Fatalf("final progress = %#v", last)
	}
}

func assertFailedProgress(t *testing.T, progress []Progress, transferred, total int64) {
	t.Helper()
	if len(progress) == 0 {
		t.Fatal("missing failure progress")
	}
	last := progress[len(progress)-1]
	if !last.Done || last.Error == "" || last.Transferred != transferred || last.Total != total {
		t.Fatalf("failure progress = %#v", last)
	}
}

type changedSourceMtimeFS struct {
	*FileSystem
	listCalls int
}

func (f *changedSourceMtimeFS) List(ctx context.Context, path string) ([]base.FileEntry, error) {
	entries, err := f.FileSystem.List(ctx, path)
	f.listCalls++
	if f.listCalls > 1 {
		for index := range entries {
			entries[index].ModTime = entries[index].ModTime.Add(1e9)
		}
	}
	return entries, err
}

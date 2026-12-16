//go:build linux

package supervisor

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func accessTime(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return time.Unix(stat.Atim.Sec, stat.Atim.Nsec)
}

func TestTemporaryKeepaliveFreshensHelperFilesInATempRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "nexterm-501", "nexterm")
	stateDir := filepath.Join(root, "daemon")
	history := filepath.Join(stateDir, "sessions", "s1", "history")
	executable := filepath.Join(root, "bin", "nexterm-helper-abc")
	outside := filepath.Join(t.TempDir(), "outside")
	for _, dir := range []string{filepath.Dir(history), filepath.Dir(executable)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{history, executable, filepath.Join(stateDir, "helper.pid"), filepath.Join(stateDir, "helper.lock"), outside} {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(stateDir, "link")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	aged := []string{history, executable, filepath.Join(stateDir, "helper.pid"), filepath.Join(stateDir, "helper.lock"), outside,
		filepath.Dir(history), filepath.Dir(filepath.Dir(history)), stateDir, filepath.Dir(executable), root, filepath.Dir(root)}
	for _, path := range aged {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}

	keep := newTemporaryKeepalive(stateDir, executable, []string{base})
	now := time.Now().Truncate(time.Second)
	keep.freshen(now)

	for _, path := range aged {
		if path == outside {
			continue
		}
		if got := accessTime(t, path); got.Before(now) {
			t.Errorf("%s access time = %v, want at least %v", path, got, now)
		}
	}
	for _, file := range []string{history, executable} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(old) {
			t.Errorf("%s modification time = %v, want it kept at %v", file, info.ModTime(), old)
		}
	}
	if got := accessTime(t, outside); !got.Equal(old) {
		t.Errorf("symlink target outside the state directory was touched: %v", got)
	}
	for _, path := range append(keep.paths, keep.trees...) {
		if path == base {
			// base itself is shared: only its entries are the helper's.
			t.Errorf("shared temporary directory %s is kept fresh", base)
		}
	}
}

func TestTemporaryKeepaliveIgnoresAStableRoot(t *testing.T) {
	stable := t.TempDir()
	keep := newTemporaryKeepalive(filepath.Join(stable, "daemon"), filepath.Join(stable, "bin", "helper"), []string{filepath.Join(t.TempDir(), "tmp")})
	if !keep.empty() {
		t.Fatalf("a helper outside every temporary directory keeps %+v fresh", keep)
	}
}

package supervisor

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// temporaryFreshenInterval is how often a helper whose files sit in a
// temporary directory marks them as used. Age-based cleaners work in days
// (systemd-tmpfiles 10 days for /tmp, macOS 3 days) or hours (the XDG
// runtime directory may be cleaned after 6 hours without access).
var temporaryFreshenInterval = time.Hour

// temporaryBases lists the directories whose entries an age-based cleaner
// may delete: the process temp directory, the XDG runtime directory and the
// usual system temp directories. A remote helper falls back to these when
// its home cannot hold an executable helper.
func temporaryBases(getenv func(string) string) []string {
	bases := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		bases = append(bases, getenv("XDG_RUNTIME_DIR"), getenv("TMPDIR"), "/tmp", "/var/tmp", "/dev/shm")
	}
	var cleaned []string
	for _, base := range bases {
		if base == "" || !filepath.IsAbs(base) {
			continue
		}
		cleaned = append(cleaned, filepath.Clean(base))
		// macOS links /tmp and /var to /private; a path may use either.
		if resolved, err := filepath.EvalSymlinks(base); err == nil && resolved != filepath.Clean(base) {
			cleaned = append(cleaned, resolved)
		}
	}
	return cleaned
}

// temporaryBase returns the temporary directory path lies in, the deepest
// when several contain it.
func temporaryBase(path string, bases []string) (string, bool) {
	candidates := []string{filepath.Clean(path)}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != candidates[0] {
		candidates = append(candidates, resolved)
	}
	found := ""
	for _, candidate := range candidates {
		for _, base := range bases {
			if within(candidate, base) && len(base) > len(found) {
				found = base
			}
		}
	}
	return found, found != ""
}

func within(path, base string) bool {
	relative, err := filepath.Rel(base, path)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

// temporaryKeepalive names the files a helper keeps from an age-based
// cleaner: its whole state directory (registry, history, lock, pid file and
// sockets), its executable, and the directories between them and the
// temporary directory they live in. The executable matters too: an SSH
// client reaches the helper by running that file as a bridge.
type temporaryKeepalive struct {
	// trees are walked whole; paths are touched alone.
	trees []string
	paths []string
}

func newTemporaryKeepalive(stateDir, executable string, bases []string) temporaryKeepalive {
	var keep temporaryKeepalive
	seen := make(map[string]bool)
	addPath := func(path string) {
		if !seen[path] {
			seen[path] = true
			keep.paths = append(keep.paths, path)
		}
	}
	add := func(path string, tree bool) {
		if path == "" {
			return
		}
		base, ok := temporaryBase(path, bases)
		if !ok {
			return
		}
		path = filepath.Clean(path)
		if !within(path, base) {
			// Only the resolved path lies in base (/var against /private/var).
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return
			}
			path = resolved
		}
		if tree {
			keep.trees = append(keep.trees, path)
		} else {
			addPath(path)
		}
		// The directories up to, not including, the shared temp directory.
		for parent := filepath.Dir(path); within(parent, base); parent = filepath.Dir(parent) {
			addPath(parent)
		}
	}
	add(stateDir, true)
	add(executable, false)
	return keep
}

func (k temporaryKeepalive) empty() bool {
	return len(k.trees) == 0 && len(k.paths) == 0
}

// freshen marks every kept file as accessed now. Only the access time
// changes (the change time follows), so history and registry entries keep
// their modification times; every cleaner in use (systemd-tmpfiles, macOS,
// tmpreaper, the XDG runtime directory rules) keeps a file whose access time
// is recent. Directories also get a new modification time, which nothing
// reads. Symbolic links are never followed and errors are skipped: the
// next round tries again.
func (k temporaryKeepalive) freshen(ctx context.Context, now time.Time) {
	touch := func(path string, dir bool) {
		if dir {
			_ = os.Chtimes(path, now, now)
			return
		}
		_ = os.Chtimes(path, now, time.Time{})
	}
	for _, tree := range k.trees {
		_ = filepath.WalkDir(tree, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				// A stopping helper does not wait for a large history.
				return filepath.SkipAll
			}
			if err != nil {
				if entry != nil && entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			touch(path, entry.IsDir())
			return nil
		})
	}
	for _, path := range k.paths {
		if ctx.Err() != nil {
			return
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		touch(path, info.IsDir())
	}
}

// keepTemporaryFilesLoop freshens the helper's files every
// temporaryFreshenInterval while they live in a temporary directory. A
// cleaner that deleted them under a running helper would leave its
// persistent terminals running with no way to reach them. Touching works
// whatever the cleaner's configuration; an exclusion (a tmpfiles.d "x"
// line) would need root on every host.
func keepTemporaryFilesLoop(ctx context.Context, keep temporaryKeepalive, log *helperLog) {
	if keep.empty() {
		return
	}
	log.event("temporary_root", "trees", keep.trees, "paths", keep.paths)
	keep.freshen(ctx, time.Now())
	ticker := time.NewTicker(temporaryFreshenInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			keep.freshen(ctx, now)
		}
	}
}

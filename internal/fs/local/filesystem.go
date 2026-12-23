package local

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const BackupSuffix = ".nexterm-bak"

type FileSystem struct {
	// conditionalPreVerifyHook and conditionalPreCommitHook interpose inside
	// the conditional-create race window so tests can mutate the environment
	// mid-operation without package-level state.
	conditionalPreVerifyHook func()
	conditionalPreCommitHook func()
}

func New() *FileSystem {
	return &FileSystem{}
}

func (f *FileSystem) Roots(ctx context.Context) (base.FileSystemRoots, error) {
	if err := ctx.Err(); err != nil {
		return base.FileSystemRoots{}, err
	}
	result, err := platformRoots()
	if err != nil {
		return base.FileSystemRoots{}, err
	}
	if home, err := os.UserHomeDir(); err == nil {
		if homePath, err := filepath.Abs(home); err == nil {
			result.HomePath = homePath
		}
	}
	return result, nil
}

// Capabilities describes the local filesystem of a goos host: Windows maps chmod to the read-only attribute, and
// Windows and macOS default to case-insensitive names. PackDownload is implemented here; extraction is not.
func Capabilities(goos string) base.FileCapabilities {
	capabilities := base.FileCapabilities{Chmod: base.ChmodPOSIX, Pack: true, Extract: true}
	switch goos {
	case "windows":
		capabilities.Chmod = base.ChmodReadOnly
		capabilities.CaseInsensitive = true
	case "darwin", "ios":
		capabilities.CaseInsensitive = true
	}
	return capabilities
}

func (f *FileSystem) LocalPath(path string) string {
	return real(path)
}

func real(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") && !strings.HasPrefix(path, `~\`) {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	rest := strings.TrimLeft(path[1:], `/\`)
	if rest == "" {
		return home
	}
	return filepath.Join(home, rest)
}

// List reports a *base.NoAnswerError when the directory stops answering for ReadStallTimeout.
func (f *FileSystem) List(ctx context.Context, path string) ([]base.FileEntry, error) {
	return f.ListProgress(ctx, path, nil)
}

// ListProgress is List calling progress as the directory answers, also to a listing this one waits for. progress must
// not block, and can be called once more after ListProgress returned.
func (f *FileSystem) ListProgress(ctx context.Context, path string, progress func()) ([]base.FileEntry, error) {
	root := real(path)
	if root != "" {
		absoluteRoot, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", root, err)
		}
		root = absoluteRoot
	}
	return readDirectory(ctx, &directoryReads, root, readStallTimeout, progress, func(ctx context.Context, advanced func()) ([]base.FileEntry, error) {
		return listDirectory(ctx, root, advanced)
	})
}

// readBatch is how many names one step of reading a directory asks for.
const readBatch = 1024

func readEntries(ctx context.Context, root string, advanced func()) ([]fs.DirEntry, error) {
	directory, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	var entries []fs.DirEntry
	for {
		batch, err := directory.ReadDir(readBatch)
		entries = append(entries, batch...)
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		advanced()
	}
}

func listDirectory(ctx context.Context, root string, advanced func()) ([]base.FileEntry, error) {
	entries, err := readEntries(ctx, root, advanced)
	if err != nil {
		return nil, normalizeFilesystemError(fmt.Errorf("list %s: %w", root, err))
	}
	result := make([]base.FileEntry, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		advanced()
		path := filepath.Join(root, entry.Name())
		item := base.FileEntry{Name: entry.Name(), Path: path, Kind: base.FileOther}
		info, err := entry.Info()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			info, err = os.Lstat(path)
		}
		if err != nil {
			result = append(result, item)
			continue
		}
		item.Size = info.Size()
		item.Mode = info.Mode()
		item.ModTime = info.ModTime()
		item.Owner, item.Group = ownerGroup(info)
		classifyEntry(path, info, &item)
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		if (result[i].Kind == base.FileDirectory) != (result[j].Kind == base.FileDirectory) {
			return result[i].Kind == base.FileDirectory
		}
		return result[i].Name < result[j].Name
	})
	return result, nil
}

// classifyEntry fills Kind, Hidden, SymlinkTarget and TargetKind from the entry's own metadata, following links
// only to learn what they point at.
func classifyEntry(path string, info fs.FileInfo, item *base.FileEntry) {
	item.Kind = platformFileKind(path, info)
	item.Hidden = platformHidden(item.Name, info)
	if item.Kind != base.FileSymlink {
		return
	}
	item.SymlinkTarget, _ = os.Readlink(path)
	if target, err := os.Stat(path); err == nil {
		item.TargetKind = base.TargetKindOf(target.Mode())
	}
}

func fileKind(mode fs.FileMode) base.FileKind {
	switch {
	case mode&fs.ModeSymlink != 0:
		return base.FileSymlink
	case mode.IsDir():
		return base.FileDirectory
	case mode.IsRegular():
		return base.FileFile
	default:
		return base.FileOther
	}
}

func (f *FileSystem) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 {
		return nil, fmt.Errorf("read limit must not be negative")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(real(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file exceeds read limit (%d > %d bytes)", info.Size(), maxBytes)
	}
	var data []byte
	if maxBytes == int64(^uint64(0)>>1) {
		data, err = io.ReadAll(file)
	} else {
		data, err = io.ReadAll(io.LimitReader(file, maxBytes+1))
	}
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds read limit (%d > %d bytes)", len(data), maxBytes)
	}
	return data, nil
}

func (f *FileSystem) Mkdir(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.MkdirAll(real(path), 0o755)
}

// MkdirPrivate creates path exclusively with mode 0700: an existing file, directory or symlink fails with
// fs.ErrExist, and the parent must already exist.
func (f *FileSystem) MkdirPrivate(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target := real(path)
	if err := os.Mkdir(target, 0o700); err != nil {
		return err
	}
	if err := verifyPrivateDir(target, path); err != nil {
		removeOwnEmptyDir(target)
		return err
	}
	return nil
}

func verifyPrivateDir(target, display string) error {
	info, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s: %w", display, base.ErrNotPrivateDir)
	}
	// The umask can only clear bits; Chmod pins the exact owner-only mode.
	if err := os.Chmod(target, 0o700); err != nil {
		return err
	}
	info, err = os.Lstat(target)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o700) {
		return fmt.Errorf("%s: %w", display, base.ErrNotPrivateDir)
	}
	return nil
}

// removeOwnEmptyDir undoes a failed private-directory creation. It removes only a real directory, never a symlink,
// and only when empty; in a sticky temp directory the kernel also refuses unless the caller owns it.
func removeOwnEmptyDir(target string) {
	if info, err := os.Lstat(target); err == nil && info.IsDir() && info.Mode()&fs.ModeSymlink == 0 {
		_ = os.Remove(target)
	}
}

func (f *FileSystem) Rename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(real(from), real(to))
}

func (f *FileSystem) AtomicRename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return replaceFile(real(from), real(to))
}

func (f *FileSystem) Delete(ctx context.Context, path string, isDir bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if isDir {
		return os.RemoveAll(real(path))
	}
	return os.Remove(real(path))
}

func (f *FileSystem) Checksum(ctx context.Context, path, algorithm string) (string, error) {
	var digest hash.Hash
	switch strings.ToLower(strings.TrimSpace(algorithm)) {
	case "md5":
		digest = md5.New()
	case "sha256", "sha-256":
		digest = sha256.New()
	default:
		return "", fmt.Errorf("unsupported checksum algorithm %q (want md5 or sha256)", algorithm)
	}
	file, err := os.Open(real(path))
	if err != nil {
		return "", err
	}
	defer file.Close()
	buffer := make([]byte, 1024*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := file.Read(buffer)
		if n > 0 {
			if _, err := digest.Write(buffer[:n]); err != nil {
				return "", err
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (f *FileSystem) Exists(ctx context.Context, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	_, err := os.Stat(real(path))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (f *FileSystem) Size(ctx context.Context, path string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := os.Stat(real(path))
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (f *FileSystem) FileMode(ctx context.Context, path string) (fs.FileMode, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := os.Stat(real(path))
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}

var (
	_ base.FileSystem  = (*FileSystem)(nil)
	_ base.FileCreator = (*FileSystem)(nil)
)

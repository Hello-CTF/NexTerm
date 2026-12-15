package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// privateDirParent is the host temp root under which fs_mkdir_private may create directories. Tests point it at a
// scratch directory.
var privateDirParent = "/tmp"

// privateDirPrefix is the only name prefix fs_mkdir_private accepts, so the command cannot create arbitrary paths.
const privateDirPrefix = "nexterm-paste-"

// privateDirParentFor is the directory fs_mkdir_private may create in for a session: the paste upload directory
// configured on its asset, which is how the file channel sees the host (a chrooted SFTP account may expose the shell's
// /tmp as /), or the host temp root when none is configured.
func privateDirParentFor(assetOptions any) string {
	return configuredPrivateDir(assetOptions, store.AssetOptionPasteUploadDir)
}

// privateDirParentForPath also accepts the shell's view of the paste upload
// directory as the parent of dir: the helper file channel sees the host as the
// shell does, where a chrooted SFTP account would not.
func privateDirParentForPath(assetOptions any, dir string) string {
	parent := privateDirParentFor(assetOptions)
	terminal := configuredPrivateDir(assetOptions, store.AssetOptionPasteTerminalDir)
	if terminal != privateDirParent && path.Dir(dir) == terminal {
		return terminal
	}
	return parent
}

func configuredPrivateDir(assetOptions any, key string) string {
	raw, err := json.Marshal(assetOptions)
	if err != nil {
		return privateDirParent
	}
	var options map[string]any
	if json.Unmarshal(raw, &options) != nil {
		return privateDirParent
	}
	configured, _ := options[key].(string)
	configured = strings.TrimSpace(configured)
	if configured == "" || !path.IsAbs(configured) {
		return privateDirParent
	}
	for _, r := range configured {
		if unicode.IsControl(r) {
			return privateDirParent
		}
	}
	for _, segment := range strings.Split(configured, "/") {
		if segment == ".." {
			return privateDirParent
		}
	}
	return path.Clean(configured)
}

// validPrivateDir accepts only a canonical direct child of parent named nexterm-paste-<suffix>.
func validPrivateDir(dir, parent string) bool {
	if dir == "" || !path.IsAbs(dir) || path.Clean(dir) != dir {
		return false
	}
	name := path.Base(dir)
	return path.Dir(dir) == parent && strings.HasPrefix(name, privateDirPrefix) && len(name) > len(privateDirPrefix)
}

// mkdirPrivate creates dir exclusively with owner-only permissions. Backends that implement base.PrivateDirCreator
// guarantee exclusivity atomically. Other backends (the device bridge) get a refuse-if-present check, a single-level
// Mkdir, a real-directory check before Chmod 0700 and a mode verification through the parent listing; callers pass an
// unguessable name, so the window between the presence check and Mkdir cannot be targeted.
func mkdirPrivate(ctx context.Context, filesystem base.FileSystem, dir, parent string) error {
	if !validPrivateDir(dir, parent) {
		return ipc.BadParam(msg.Errorf("The private directory must be a direct subdirectory of %s that starts with %s: %q", parent, privateDirPrefix, dir))
	}
	if creator, ok := filesystem.(base.PrivateDirCreator); ok {
		return creator.MkdirPrivate(ctx, dir)
	}
	exists, err := filesystem.Exists(ctx, dir)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%s: %w", dir, fs.ErrExist)
	}
	parent, name := path.Dir(dir), path.Base(dir)
	parentExists, err := filesystem.Exists(ctx, parent)
	if err != nil {
		return err
	}
	if !parentExists {
		return fmt.Errorf("%s: %w", parent, fs.ErrNotExist)
	}
	if err := filesystem.Mkdir(ctx, dir); err != nil {
		return err
	}
	if err := verifyListedPrivateDir(ctx, filesystem, dir, parent, name); err != nil {
		// Undo only a real directory, non-recursively: a non-empty or foreign directory is left alone.
		if entry, lerr := listedEntry(ctx, filesystem, parent, name); lerr == nil && entry != nil && entry.Kind == base.FileDirectory {
			_ = filesystem.Delete(ctx, dir, false)
		}
		return err
	}
	return nil
}

func verifyListedPrivateDir(ctx context.Context, filesystem base.FileSystem, dir, parent, name string) error {
	entry, err := listedEntry(ctx, filesystem, parent, name)
	if err != nil {
		return err
	}
	if entry == nil || entry.Kind != base.FileDirectory {
		return fmt.Errorf("%s: %w", dir, base.ErrNotPrivateDir)
	}
	if err := filesystem.Chmod(ctx, dir, 0o700); err != nil {
		return err
	}
	entry, err = listedEntry(ctx, filesystem, parent, name)
	if err != nil {
		return err
	}
	if entry == nil || entry.Kind != base.FileDirectory || entry.Mode.Perm() != 0o700 {
		return fmt.Errorf("%s: %w", dir, base.ErrNotPrivateDir)
	}
	return nil
}

// listedEntry returns the parent listing's entry for name without following symlinks, or nil when it is absent.
func listedEntry(ctx context.Context, filesystem base.FileSystem, parent, name string) (*base.FileEntry, error) {
	entries, err := filesystem.List(ctx, parent)
	if err != nil {
		return nil, err
	}
	for index := range entries {
		if entries[index].Name == name {
			return &entries[index], nil
		}
	}
	return nil, nil
}

// privateDirIPCError keeps an occupied or unverifiable private directory visible as its own reason.
func privateDirIPCError(kind string, err error) error {
	if errors.Is(err, fs.ErrExist) {
		return ipc.WrapError(ipc.Code("conflict"), msg.Sprintf("The temporary directory already exists; reuse refused: %s", err.Error()), err).WithDetail(map[string]any{
			"resource": "path", "reason": "exists",
		})
	}
	if errors.Is(err, base.ErrNotPrivateDir) {
		return ipc.WrapError(ipc.Code("conflict"), msg.Sprintf("The temporary directory is not a real directory accessible only to the current user: %s", err.Error()), err).WithDetail(map[string]any{
			"resource": "path", "reason": "not_private",
		})
	}
	return fsIPCError(kind, err)
}

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// mountWorkspaceRoutes serves what a device of an encrypted account does with the readable data the browser workspace
// left on the server. Whether the session belongs to a device of the account is checked by the handler.
func (s *Server) mountWorkspaceRoutes(mux *routeMux, guarded func(http.Handler) http.Handler, sync http.Handler) {
	for _, action := range []string{"status", "inventory", "items", "export", "settle", "delete"} {
		mux.Handle("POST /sync/e2ee/workspace/"+action, guarded(sync))
	}
}

// UseWorkspaceFiles connects the sync handler with the files of this server and its audit log. Call it once before
// serving and before ResumeEncryptionCleanups.
func (s *Server) UseWorkspaceFiles(sync http.Handler) {
	handler, ok := sync.(interface {
		UseE2EEWorkspace(syncservice.E2EEWorkspaceFiles, func(string, syncservice.E2EEWorkspaceDeleted))
	})
	if !ok || s.blobStore == nil {
		return
	}
	handler.UseE2EEWorkspace(workspaceFiles{s.blobStore, s.workspaceShared}, func(userID string, result syncservice.E2EEWorkspaceDeleted) {
		if s.audit == nil {
			return
		}
		ctx, cancel := context.WithTimeout(ipc.WithUserID(context.Background(), userID), 5*time.Second)
		defer cancel()
		if err := s.audit(ctx, authAuditSource, "e2ee_workspace_deleted", map[string]any{"actor_id": userID, "target_user_id": userID,
			"digest": result.Digest, "member_id": result.MemberID, "items": result.Total, "items_deleted": result.Deleted, "items_left": result.Left, "items_missing": result.Missing}); err != nil {
			s.logger.Warn("write account audit record", "kind", "e2ee_workspace_deleted", "error", err)
		}
	})
}

// workspaceFiles finds what the data directory holds for one account.
type workspaceFiles struct {
	blobs *BlobStore
	// shared are the files with entries of many accounts, by their name.
	shared map[string]syncservice.E2EEWorkspaceShared
}

// workspaceServerEntries are entries of the data directory that hold nothing of one account, or whose rows in the
// database say what they hold.
var workspaceServerEntries = []string{"files", "transcript-shares", "logs", "ai-privacy", "helper-cache", "update", "durable", "fleet", "shell", "lost+found"}

var errKeptFileMissing = ipc.NewError(ipc.CodeNotFound, msg.T("The file is not on the server any more"))

// ownedDir returns the directory of a kept entry when its metadata names the account. A link is never followed.
func (f workspaceFiles) ownedDir(root, userID, id string) (string, bool) {
	if userID == "" || !ids.Valid(id) {
		return "", false
	}
	dir := filepath.Join(root, id)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return "", false
	}
	meta, err := os.Lstat(filepath.Join(dir, blobMetaName))
	if err != nil || !meta.Mode().IsRegular() {
		return "", false
	}
	owner, ok := stagedOwner(dir)
	return dir, ok && owner == userID
}

func (f workspaceFiles) owned(root, userID string) (map[string]string, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dirs := map[string]string{}
	for _, entry := range entries {
		if dir, ok := f.ownedDir(root, userID, entry.Name()); ok {
			dirs[entry.Name()] = dir
		}
	}
	return dirs, nil
}

func (f workspaceFiles) Kept(userID string) ([]syncservice.E2EEWorkspaceFile, error) {
	return f.entries(f.blobs.keepRoot(), userID)
}

// entries describes the entries of the account in one directory. One that holds only the name of its owner is what an
// interrupted removal left, or an upload that has not begun: there is nothing to show or to lose.
func (f workspaceFiles) entries(root, userID string) ([]syncservice.E2EEWorkspaceFile, error) {
	dirs, err := f.owned(root, userID)
	if err != nil {
		return nil, err
	}
	var files []syncservice.E2EEWorkspaceFile
	for id, dir := range dirs {
		file := syncservice.E2EEWorkspaceFile{ID: id}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue // the server removes old uploads by itself
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Name() == blobMetaName {
				continue
			}
			info, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			file.Content += fmt.Sprintf("%q %v %d %d\n", entry.Name(), info.Mode().Type(), info.Size(), info.ModTime().UnixNano())
			if !info.Mode().IsRegular() || file.Name != "" {
				file.Irregular = true
				continue
			}
			file.Name, file.Bytes, file.Modified = entry.Name(), info.Size(), info.ModTime().UnixMilli()
		}
		if file.Content != "" {
			files = append(files, file)
		}
	}
	return files, nil
}

func (f workspaceFiles) OpenKept(userID, id string) (string, io.ReadSeekCloser, error) {
	files, err := f.Kept(userID)
	if err != nil {
		return "", nil, err
	}
	for _, file := range files {
		if file.ID == id && !file.Irregular {
			opened, err := os.Open(filepath.Join(f.blobs.keepRoot(), id, file.Name))
			return file.Name, opened, err
		}
	}
	return "", nil, errKeptFileMissing
}

func (f workspaceFiles) RemoveKept(userID, id string) error {
	f.blobs.persistMu.Lock()
	defer f.blobs.persistMu.Unlock()
	dir, ok := f.ownedDir(f.blobs.keepRoot(), userID, id)
	if !ok {
		return errKeptFileMissing
	}
	return removeOwned(dir)
}

// removeOwned deletes an entry with the name of its owner last. What an interruption leaves still belongs to the account.
func removeOwned(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil // the server removed the old upload by itself
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != blobMetaName {
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(dir)
}

func (f workspaceFiles) Leftovers(userID, name string) ([]syncservice.E2EEWorkspaceFile, error) {
	if name == syncservice.E2EEWorkspaceStagedFiles {
		files, err := f.entries(f.blobs.stageRoot(), userID)
		return slices.DeleteFunc(files, func(file syncservice.E2EEWorkspaceFile) bool { return file.Irregular }), err // see Others
	}
	shared := f.shared[name]
	if shared == nil || userID == "" {
		return nil, nil // see Others
	}
	content, count, err := shared.Owned(userID)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", syncservice.ErrE2EEWorkspaceFileUnreadable, name, err)
	}
	if count == 0 {
		return nil, nil
	}
	return []syncservice.E2EEWorkspaceFile{{ID: name, Content: string(content), Bytes: int64(len(content)), Records: count}}, nil
}

func (f workspaceFiles) RemoveLeftover(userID, name string, file syncservice.E2EEWorkspaceFile) error {
	if name != syncservice.E2EEWorkspaceStagedFiles {
		shared := f.shared[name]
		if shared == nil || userID == "" {
			return syncservice.ErrE2EEWorkspaceFileChanged
		}
		return shared.Remove(userID, []byte(file.Content))
	}
	// No upload or download begins to write into an entry while the lock is held, and one that writes has a reservation.
	f.blobs.stageMu.Lock()
	defer f.blobs.stageMu.Unlock()
	current, err := f.Leftovers(userID, name)
	if err != nil {
		return err
	}
	dir := filepath.Join(f.blobs.stageRoot(), file.ID)
	for _, reservation := range f.blobs.reservations {
		if filepath.Dir(reservation.path) == dir {
			return syncservice.ErrE2EEWorkspaceFileChanged
		}
	}
	for _, found := range current {
		if found.ID == file.ID && found.Content == file.Content {
			return removeOwned(dir)
		}
	}
	return syncservice.ErrE2EEWorkspaceFileChanged
}

func (f workspaceFiles) RemoveEmpty(userID, name, id string) error {
	if name != syncservice.E2EEWorkspaceStagedFiles && name != syncservice.E2EEWorkspaceKeptDirectory {
		return nil
	}
	root := f.blobs.keepRoot()
	mu := &f.blobs.persistMu
	if name == syncservice.E2EEWorkspaceStagedFiles {
		root, mu = f.blobs.stageRoot(), &f.blobs.stageMu
	}
	mu.Lock()
	defer mu.Unlock()
	dir, ok := f.ownedDir(root, userID, id)
	if !ok {
		return nil
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		return err
	}
	return os.RemoveAll(dir)
}

func (f workspaceFiles) HostKeys(userID string) ([]byte, error) {
	path := filepath.Join(f.blobs.dataDir, platform.HostKeyDir, platform.HostKeyFile(userID))
	if info, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) || userID == "" {
		return nil, nil
	} else if err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return []byte{}, nil // never followed and never removed: it cannot be read as a list of keys
	}
	return os.ReadFile(path)
}

func (f workspaceFiles) RemoveHostKeys(userID string, content []byte) error {
	current, err := f.HostKeys(userID)
	if err != nil || current == nil || !bytes.Equal(current, content) {
		return err
	}
	return os.Remove(filepath.Join(f.blobs.dataDir, platform.HostKeyDir, platform.HostKeyFile(userID)))
}

// RemoveHostKeyLeftovers deletes what interrupted writes of the account's own file left, see atomicfile.
func (f workspaceFiles) RemoveHostKeyLeftovers(userID string) error {
	dir := filepath.Join(f.blobs.dataDir, platform.HostKeyDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) || userID == "" {
		return nil
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "."+platform.HostKeyFile(userID)+"-") && entry.Type().IsRegular() {
			if removeErr := os.Remove(filepath.Join(dir, entry.Name())); !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, removeErr)
			}
		}
	}
	return err
}

// Others looks for the account in everything but the kept files. A name that is not in the list of the server's own
// entries is reported, so that data of another version is noticed. An entry that neither names the account nor is known
// to NexTerm could be anybody's: it is only counted, without its name, because it can belong to somebody else.
func (f workspaceFiles) Others(userID string) (map[string][2]int64, error) {
	found := map[string][2]int64{}
	add := func(name string, count, size int64) {
		if count > 0 {
			found[name] = [2]int64{found[name][0] + count, found[name][1] + size}
		}
	}
	staged, err := f.entries(f.blobs.stageRoot(), userID)
	if err != nil {
		return nil, err
	}
	for _, file := range staged {
		if file.Irregular { // NexTerm does not write such an upload, so nobody can say what it is
			add(syncservice.E2EEWorkspaceStagedFiles, 1, file.Bytes)
		}
	}
	for _, root := range []string{f.blobs.keepRoot(), f.blobs.stageRoot()} {
		inner, err := os.ReadDir(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, entry := range inner {
			if content, err := os.ReadDir(filepath.Join(root, entry.Name())); entry.IsDir() && err == nil && len(content) == 0 {
				continue // the last step of a removal was interrupted
			}
			if owner, ok := stagedOwner(filepath.Join(root, entry.Name())); !entry.IsDir() || !ok || owner == "" { // a link is nobody's
				add(syncservice.E2EEWorkspaceUnassigned, 1, 0)
			}
		}
	}
	entries, err := os.ReadDir(f.blobs.dataDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "blobs" || strings.HasPrefix(name, "data.db") || slices.Contains(workspaceServerEntries, name) {
			continue
		}
		if f.shared[name] != nil { // see Leftovers
			continue
		}
		if strings.Contains(name, userID) {
			add(name, 1, 0)
		}
		switch {
		case entry.IsDir():
			inner, err := os.ReadDir(filepath.Join(f.blobs.dataDir, name))
			if err != nil {
				return nil, err
			}
			for _, file := range inner {
				if strings.Contains(file.Name(), userID) {
					add(name, 1, 0)
				} else if file.Type().IsRegular() {
					add(name, namedIn(filepath.Join(f.blobs.dataDir, name, file.Name()), userID), 0)
				}
			}
		case entry.Type().IsRegular():
			add(name, namedIn(filepath.Join(f.blobs.dataDir, name), userID), 0)
		}
		if _, named := found[name]; !named && !platform.IsServerDataEntry(name) {
			add(syncservice.E2EEWorkspaceUnassigned, 1, 0)
		}
	}
	return found, nil
}

// namedIn counts how often a small file names the account.
func namedIn(path, userID string) int64 {
	info, err := os.Stat(path)
	if err != nil || info.Size() > 16<<20 {
		return 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return int64(bytes.Count(data, []byte(`"`+userID+`"`)))
}

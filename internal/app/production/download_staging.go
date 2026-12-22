package production

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/Hello-CTF/NexTerm/internal/fs/chunked"
)

// downloadStagingEntry is the data directory entry of the downloadStagingRecord, which platform.LocalDataEntries lists.
const downloadStagingEntry = "download-staging"

// downloadStagingRecord lists, on disk, the hidden files that running and interrupted downloads collect in, one entry
// each. Those a process leaves behind when it is killed are deleted at the next start. A nil record does nothing.
type downloadStagingRecord struct {
	dir string
}

func newDownloadStagingRecord(dir string) *downloadStagingRecord {
	return &downloadStagingRecord{dir: dir}
}

// entry is the file that records path; empty when path is not named like a staging file.
func (r *downloadStagingRecord) entry(path string) string {
	id, kind, ok := chunked.ParseStagingName(filepath.Base(path))
	if !ok || kind != "commit" || !filepath.IsAbs(path) {
		return ""
	}
	return filepath.Join(r.dir, id)
}

// add records path. Without the entry the download itself still works; only a crash would leave its file.
func (r *downloadStagingRecord) add(path string) {
	if r == nil {
		return
	}
	entry := r.entry(path)
	if entry == "" || os.MkdirAll(r.dir, 0o700) != nil {
		return
	}
	_ = os.WriteFile(entry, []byte(path), 0o600)
}

// forgetDeleted drops the entries of those paths that are gone. While their folder is missing too, as on a drive that
// is not mounted, the entry stays for a later start.
func (r *downloadStagingRecord) forgetDeleted(paths ...string) {
	if r == nil {
		return
	}
	for _, path := range paths {
		entry := r.entry(path)
		if entry == "" {
			continue
		}
		if _, err := os.Stat(filepath.Dir(path)); err != nil {
			continue
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(entry)
		}
	}
}

// recorded returns the recorded paths and drops entries that name anything but a staging file of their own.
func (r *downloadStagingRecord) recorded() []string {
	if r == nil {
		return nil
	}
	entries, _ := os.ReadDir(r.dir)
	var paths []string
	for _, item := range entries {
		file := filepath.Join(r.dir, item.Name())
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if path := string(data); r.entry(path) == file {
			paths = append(paths, path)
		} else {
			_ = os.Remove(file)
		}
	}
	return paths
}

// remove deletes the recorded files at paths, never following a link or deleting a folder.
func (r *downloadStagingRecord) remove(paths []string) {
	for _, path := range paths {
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			_ = os.Remove(r.entry(path))
			continue
		}
		_ = os.Remove(path)
		r.forgetDeleted(path)
	}
}

package diagcapture

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/platform"
)

// Entry describes one finished or running capture folder.
type Entry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
	TimeMs    int64  `json:"timeMs"`
	// Archive is the packed zip path when one exists next to the folder.
	Archive string `json:"archive,omitempty"`
}

// List returns capture folders, newest first.
func List(paths platform.Paths) ([]Entry, error) {
	root := Root(paths)
	items, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Entry{}, nil
		}
		return nil, err
	}
	entries := []Entry{}
	for _, item := range items {
		if !item.IsDir() || item.Type()&fs.ModeSymlink != 0 {
			continue
		}
		dir := filepath.Join(root, item.Name())
		info, err := item.Info()
		if err != nil {
			continue
		}
		entry := Entry{Name: item.Name(), Path: dir, SizeBytes: dirSize(dir), TimeMs: info.ModTime().UnixMilli()}
		if _, err := os.Stat(dir + ".zip"); err == nil {
			entry.Archive = dir + ".zip"
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name > entries[j].Name })
	return entries, nil
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// ResolveCapture validates that dir names a capture folder directly under the capture root and returns its
// cleaned path. Anything else (nested paths, traversal, symlinks, other folders) is rejected.
func ResolveCapture(paths platform.Paths, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("capture folder is empty")
	}
	root, err := filepath.Abs(Root(paths))
	if err != nil {
		return "", err
	}
	candidate := filepath.Clean(dir)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	if filepath.Dir(candidate) != root || filepath.Base(candidate) == ".." || filepath.Base(candidate) == "." {
		return "", fmt.Errorf("capture folder must be directly under %s", root)
	}
	info, err := os.Lstat(candidate)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return "", errors.New("capture folder is not a plain directory")
	}
	return candidate, nil
}

// ResolveArchive validates that file is a plain .zip file directly under the capture root and returns its
// cleaned path. Nested paths, traversal, symlinks and other file types are rejected.
func ResolveArchive(paths platform.Paths, file string) (string, error) {
	if strings.TrimSpace(file) == "" {
		return "", errors.New("archive path is empty")
	}
	root, err := filepath.Abs(Root(paths))
	if err != nil {
		return "", err
	}
	candidate := filepath.Clean(file)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	if filepath.Dir(candidate) != root || !strings.EqualFold(filepath.Ext(candidate), ".zip") {
		return "", fmt.Errorf("archive must be a .zip file directly under %s", root)
	}
	info, err := os.Lstat(candidate)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("archive is not a plain file")
	}
	return candidate, nil
}

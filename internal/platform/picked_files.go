package platform

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
)

// The Android document picker returns no path, so MainActivity.copyUriToCache copies each picked document to
// <cache>/wails-picker/p<n>/<name>. Those copies can be private keys: they are deleted once they were used, and what
// is left of them when the app starts again. Versions before the "p" named the folder <n> and never deleted it.

// pickedKeysEntry is the data directory entry that holds the kept copies.
const pickedKeysEntry = "picked-keys"

// pendingSavesEntry is the data directory entry of the ledger of AndroidSaves.
const pendingSavesEntry = "pending-saves"

// PickedFiles manages the picked copies below cache; kept copies move to keep.
type PickedFiles struct {
	cache string
	keep  string
}

func NewPickedFiles(cache, keep string) *PickedFiles {
	return &PickedFiles{cache: cache, keep: keep}
}

// AndroidPickedFiles is nil outside Android, where the picker returns the document itself.
func AndroidPickedFiles() *PickedFiles {
	if runtime.GOOS != "android" {
		return nil
	}
	filesDir, ok := androidFilesDir()
	if !ok {
		return nil
	}
	return androidPickedFiles(filesDir)
}

func androidPickedFiles(filesDir string) *PickedFiles {
	// Below the data directory, so that erasing local data deletes the kept keys as well.
	return NewPickedFiles(filepath.Join(filepath.Dir(filesDir), "cache", "wails-picker"), filepath.Join(filesDir, "nexterm", pickedKeysEntry))
}

// folder returns the folder of its own a picked copy lies in, or false for any other path. The directories are
// compared by identity: Java names the app data /data/user/0, which this process knows as /data/data.
func (p *PickedFiles) folder(path string) (string, bool) {
	if p == nil || !filepath.IsAbs(path) {
		return "", false
	}
	folder := filepath.Dir(filepath.Clean(path))
	if strings.Trim(strings.TrimPrefix(filepath.Base(folder), "p"), "0123456789") != "" {
		return "", false
	}
	parent, err := os.Stat(filepath.Dir(folder))
	if err != nil {
		return "", false
	}
	cache, err := os.Stat(p.cache)
	return folder, err == nil && os.SameFile(parent, cache)
}

// Discard deletes a picked copy; every other path is left alone.
func (p *PickedFiles) Discard(path string) error {
	folder, ok := p.folder(path)
	if !ok {
		return nil
	}
	return os.RemoveAll(folder)
}

// Keep moves a picked copy that is saved by reference, such as the key file of a host, out of the cache and returns
// its new path. Every other path is returned unchanged. Old versions saved the path in the cache itself, so several
// hosts may refer to one of their copies: such a copy stays, and Sweep deletes it once nothing refers to it.
func (p *PickedFiles) Keep(path string) (string, error) {
	folder, ok := p.folder(path)
	if !ok {
		return path, nil
	}
	if err := os.MkdirAll(p.keep, 0o700); err != nil {
		return "", err
	}
	target := filepath.Join(p.keep, filepath.Base(folder))
	kept := filepath.Join(target, filepath.Base(path))
	if !strings.HasPrefix(filepath.Base(folder), "p") {
		return kept, copyPickedFile(path, kept)
	}
	if err := os.Rename(folder, target); err != nil {
		// A save that failed after the move is tried again with the old path.
		if _, statErr := os.Stat(kept); statErr != nil {
			return "", err
		}
	}
	return kept, nil
}

func copyPickedFile(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	return atomicfile.Write(to, 0o600, func(writer io.Writer) error {
		_, err := io.Copy(writer, source)
		return err
	})
}

// Sweep deletes the copies made before the given time, that is by an earlier process. keepOld says whether a copy
// of an old version may still be referenced and has to stay.
func (p *PickedFiles) Sweep(before time.Time, keepOld func(path string) bool) error {
	if p == nil {
		return nil
	}
	folders, err := os.ReadDir(p.cache)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failed error
	for _, folder := range folders {
		info, err := folder.Info()
		if err != nil || !info.ModTime().Before(before) {
			continue
		}
		path := filepath.Join(p.cache, folder.Name())
		if !strings.HasPrefix(folder.Name(), "p") && keepOld(path) {
			continue
		}
		failed = errors.Join(failed, os.RemoveAll(path))
	}
	return failed
}

// SweepKept deletes the kept copies made before the given time that no saved path refers to anymore. A path refers to
// a copy by the name of its folder, because Java and this process name the app data directory differently.
func (p *PickedFiles) SweepKept(before time.Time, referenced []string) error {
	if p == nil {
		return nil
	}
	folders, err := os.ReadDir(p.keep)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failed error
	for _, folder := range folders {
		info, err := folder.Info()
		if err != nil || !info.ModTime().Before(before) {
			continue
		}
		part := "/" + filepath.Base(p.keep) + "/" + folder.Name() + "/"
		if slices.ContainsFunc(referenced, func(text string) bool { return strings.Contains(text, part) }) {
			continue
		}
		failed = errors.Join(failed, os.RemoveAll(filepath.Join(p.keep, folder.Name())))
	}
	return failed
}

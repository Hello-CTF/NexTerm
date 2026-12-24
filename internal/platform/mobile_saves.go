package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
	"github.com/Hello-CTF/NexTerm/internal/ids"
)

// MobilePartSuffix ends the name of a file the page is still sending in parts.
const MobilePartSuffix = ".nxpart"

// States of a MobileSave as Pending reports them.
const (
	// MobileSaveReady is a complete file that is not yet known to be in the shared Downloads folder.
	MobileSaveReady = "ready"
	// MobileSaveActive is a file this process is writing.
	MobileSaveActive = "active"
	// MobileSaveRecording is a recording of a terminal of this process; the terminal knows whether it still runs.
	MobileSaveRecording = "recording"
	// MobileSaveInterrupted is an incomplete file whose process ended while writing it.
	MobileSaveInterrupted = "interrupted"
	// MobileSaveFailed is an incomplete file whose download failed or was cancelled, which the user was told.
	MobileSaveFailed = "failed"
)

// ErrOutsideMobileDownloads refuses a path that is not a file below the app download directory.
var ErrOutsideMobileDownloads = errors.New("the path is not inside the app download directory")

// MobileSave is a file of the app download directory that still has to be published.
type MobileSave struct {
	Path string `json:"path"`
	// Name is the name to publish the file under; it may carry subfolders.
	Name  string `json:"name"`
	State string `json:"state"`
	// TabID is the terminal a recording belongs to.
	TabID string `json:"tabId,omitempty"`
	// Run is the process that wrote the entry.
	Run string `json:"run"`
}

// MobileSaves records, on disk, which files of the Android app download directory still have to be copied to the
// shared Downloads folder. The page does the copying and can disappear at any moment; the next one continues from
// here. A nil *MobileSaves, as on every other platform, records nothing.
type MobileSaves struct {
	mu     sync.Mutex
	root   string
	ledger string
	run    string
	active map[string]bool
}

// NewMobileSaves records saves below root in the ledger directory.
func NewMobileSaves(root, ledger string) *MobileSaves {
	return &MobileSaves{root: filepath.Clean(root), ledger: ledger, run: ids.New(), active: map[string]bool{}}
}

// AndroidSaves is the ledger of this process; nil outside Android.
var AndroidSaves = sync.OnceValue(func() *MobileSaves {
	if runtime.GOOS != "android" {
		return nil
	}
	filesDir, ok := androidFilesDir()
	if !ok {
		return nil
	}
	root, err := prepareMobileDownloadDir(runtime.GOOS, androidFilesDir, os.UserHomeDir)
	if err != nil {
		return nil
	}
	return NewMobileSaves(root, filepath.Join(filesDir, "nexterm", pendingSavesEntry))
})

func (m *MobileSaves) contains(path string) bool {
	rel, err := filepath.Rel(m.root, filepath.Clean(path))
	return err == nil && filepath.IsAbs(path) && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Tracks reports whether the ledger follows a download into path: only one in the folder of its own that a file to be
// published gets, and not over a file the ledger does not know, which this app did not make for that download.
// Everything else in the app download directory is downloaded like any other file and stays there.
func (m *MobileSaves) Tracks(path string) bool {
	if m == nil || !m.contains(path) {
		return false
	}
	rel, err := filepath.Rel(m.root, filepath.Clean(path))
	if err != nil || !mobileSaveTarget.MatchString(filepath.ToSlash(rel)) {
		return false
	}
	_, err = os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist) || m.recorded(path)
}

func (m *MobileSaves) recorded(path string) bool {
	_, err := os.Lstat(m.entryPath(path))
	return err == nil
}

func (m *MobileSaves) entryPath(path string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(path)))
	return filepath.Join(m.ledger, hex.EncodeToString(sum[:16])+".json")
}

func (m *MobileSaves) put(save MobileSave) error {
	if err := os.MkdirAll(m.ledger, 0o700); err != nil {
		return err
	}
	save.Path, save.Run = filepath.Clean(save.Path), m.run
	data, err := json.Marshal(save)
	if err != nil {
		return err
	}
	return atomicfile.Write(m.entryPath(save.Path), 0o600, func(writer io.Writer) error {
		_, err := writer.Write(data)
		return err
	})
}

// publicName is the name to publish path under: its place below the root, without the folder of its own that a save
// gets. A folder download keeps its structure that way.
func (m *MobileSaves) publicName(path string) string {
	rel, err := filepath.Rel(m.root, path)
	if err != nil {
		return filepath.Base(path)
	}
	name := filepath.ToSlash(rel)
	if match := mobileSaveTarget.FindStringSubmatch(name); match != nil {
		return match[2]
	}
	return name
}

// Begin records that this process starts writing path. The returned function must be called when it stops, saying
// whether the file is complete; a file that is not stays for a resume. The file exists from here on, with its folder:
// publishing another file of a folder download removes the folders that leaves empty.
func (m *MobileSaves) Begin(path string) (end func(complete bool)) {
	if m == nil || !m.contains(path) {
		return func(bool) {}
	}
	path = filepath.Clean(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active[path] = true
	createWithParents(path)
	name := m.publicName(path)
	// Without the entry the save itself still works; only its recovery is lost.
	_ = m.put(MobileSave{Path: path, Name: name, State: MobileSaveActive})
	return func(complete bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.active, path)
		if complete {
			_ = m.put(MobileSave{Path: path, Name: name, State: MobileSaveReady})
			return
		}
		if info, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) || (err == nil && info.Mode().IsRegular() && info.Size() == 0) {
			_ = os.Remove(path)
			_ = os.Remove(m.entryPath(path))
			m.removeEmptyParents(path)
			return
		}
		_ = m.put(MobileSave{Path: path, Name: name, State: MobileSaveFailed})
	}
}

// createWithParents leaves an existing file as it is. The page may delete the folder between its creation and that of
// the file. A lasting error shows up when the download opens the file.
func createWithParents(path string) {
	for range 5 {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
		if err == nil {
			_ = file.Close()
			return
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return
		}
	}
}

// Recording records that the terminal tabID records into path.
func (m *MobileSaves) Recording(path, tabID string) {
	if m == nil || !m.contains(path) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.put(MobileSave{Path: path, Name: filepath.Base(path), State: MobileSaveRecording, TabID: tabID})
}

// Ready records that path is complete and is to be published as name.
func (m *MobileSaves) Ready(path, name string) error {
	if m == nil {
		return nil
	}
	if !m.contains(path) {
		return ErrOutsideMobileDownloads
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.put(MobileSave{Path: path, Name: name, State: MobileSaveReady}); err != nil {
		return err
	}
	atomicfile.SyncDir(m.ledger)
	return nil
}

// Pending lists the recorded files. Entries whose file is gone were dealt with and are dropped.
func (m *MobileSaves) Pending() ([]MobileSave, error) {
	saves := []MobileSave{}
	if m == nil {
		return saves, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entries, err := os.ReadDir(m.ledger)
	if errors.Is(err, fs.ErrNotExist) {
		return saves, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		file := filepath.Join(m.ledger, entry.Name())
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var save MobileSave
		if json.Unmarshal(data, &save) != nil || !m.contains(save.Path) {
			_ = os.Remove(file)
			continue
		}
		if m.active[save.Path] {
			saves = append(saves, save)
			continue
		}
		if info, err := os.Lstat(save.Path); err != nil || !info.Mode().IsRegular() {
			_ = os.Remove(file)
			continue
		}
		switch {
		case save.State == MobileSaveActive:
			save.State = MobileSaveInterrupted
		case save.State == MobileSaveRecording && save.Run != m.run:
			// The process that recorded is gone, so the recording ended with it.
			save.State = MobileSaveReady
		}
		saves = append(saves, save)
	}
	return saves, nil
}

// Settle forgets path: it was published, or it stays where it is. remove also deletes the file and the folders that
// leaves empty, unless the ledger does not know the file: then it is not one of its downloads.
func (m *MobileSaves) Settle(path string, remove bool) error {
	if m == nil {
		return nil
	}
	if !m.contains(path) {
		return ErrOutsideMobileDownloads
	}
	path = filepath.Clean(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	if remove && !m.active[path] && m.recorded(path) {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		m.removeEmptyParents(path)
	}
	if err := os.Remove(m.entryPath(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Release settles a download this device cannot publish: it leaves the folder of its own for a free name in the app
// download directory, where a file manager shows it. It returns where the file is now.
func (m *MobileSaves) Release(path string) (string, error) {
	if m == nil {
		return path, nil
	}
	if !m.contains(path) {
		return "", ErrOutsideMobileDownloads
	}
	path = filepath.Clean(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	target := path
	if dir := filepath.Dir(path); filepath.Dir(dir) == m.root && strings.HasPrefix(filepath.Base(dir), "dl-") {
		free, err := (&savedNames{paths: map[string]string{}}).resolve("", m.root, filepath.Base(path))
		if err != nil {
			return "", err
		}
		if err := os.Rename(path, free); err != nil {
			return "", err
		}
		target = free
		m.removeEmptyParents(path)
	}
	if err := os.Remove(m.entryPath(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return target, nil
}

func (m *MobileSaves) removeEmptyParents(path string) {
	// Remove refuses a folder that still holds something.
	for dir := filepath.Dir(path); m.contains(dir) && os.Remove(dir) == nil; {
		dir = filepath.Dir(dir)
	}
}

// SweepParts deletes the parts an earlier process left behind, which nothing can complete any more.
func (m *MobileSaves) SweepParts(before time.Time) {
	if m == nil {
		return
	}
	_ = filepath.WalkDir(m.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), MobilePartSuffix) {
			return nil
		}
		if info, err := entry.Info(); err == nil && info.ModTime().Before(before) && os.Remove(path) == nil {
			m.removeEmptyParents(path)
		}
		return nil
	})
}

package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

// MobileDownloadPrefix marks a local path the frontend cannot pick itself: the Wails mobile shells have no save dialog.
const MobileDownloadPrefix = "nexterm-mobile-download:"

// mobileSaveTarget is a file name behind the id of one save ("dl-<id>/a.txt"). The id keeps two saves of the same
// name apart: without it the second one would overwrite the first.
var mobileSaveTarget = regexp.MustCompile(`^(dl-[0-9a-z-]{8,64})/(.+)$`)

// MobileDownloadPath resolves a MobileDownloadPrefix reference to a file inside the app download directory.
// ok is false when path carries no prefix or the host is not a mobile shell.
func MobileDownloadPath(path string) (string, bool, error) {
	return mobileDownloadPath(path, runtime.GOOS, androidFilesDir, os.UserHomeDir)
}

func mobileDownloadPath(path, goos string, androidFiles func() (string, bool), userHome func() (string, error)) (string, bool, error) {
	name, found := strings.CutPrefix(path, MobileDownloadPrefix)
	if !found || (goos != "android" && goos != "ios") {
		return "", false, nil
	}
	name = strings.ReplaceAll(name, "\\", "/")
	folder := ""
	if match := mobileSaveTarget.FindStringSubmatch(name); match != nil {
		folder, name = match[1], match[2]
	}
	name = filepath.Base(name)
	if name == "" || name == "." || name == ".." || name == string(filepath.Separator) {
		name = "download"
	}
	dir, err := prepareMobileDownloadDir(goos, androidFiles, userHome)
	if err != nil {
		return "", true, err
	}
	if folder == "" {
		return filepath.Join(dir, name), true, nil
	}
	if goos == "ios" {
		// The Files app shows this folder, so a save gets a free name there instead of a folder of its own.
		path, err := visibleNames.resolve(folder, dir, name)
		return path, true, err
	}
	dir = filepath.Join(dir, folder)
	return filepath.Join(dir, name), true, os.MkdirAll(dir, 0o755)
}

// savedNames remembers the free name each save got, so that a retry or a resume finds its own file again.
type savedNames struct {
	mu    sync.Mutex
	paths map[string]string
}

var visibleNames = &savedNames{paths: map[string]string{}}

func (n *savedNames) resolve(id, dir, name string) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	key := id + "/" + name
	if path, ok := n.paths[key]; ok {
		return path, nil
	}
	taken := make(map[string]bool, len(n.paths))
	for _, path := range n.paths {
		taken[strings.ToLower(path)] = true
	}
	stem, extension := splitFileName(name)
	for i := 0; i < 10000; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, i, extension)
		}
		path := filepath.Join(dir, candidate)
		if taken[strings.ToLower(path)] {
			continue
		}
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			n.paths[key] = path
			return path, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fs.ErrExist
}

// splitFileName keeps a double extension together: "a.tar.gz" is "a" and ".tar.gz".
func splitFileName(name string) (stem, extension string) {
	extension = filepath.Ext(name)
	stem = strings.TrimSuffix(name, extension)
	if inner := filepath.Ext(stem); strings.EqualFold(inner, ".tar") {
		stem, extension = strings.TrimSuffix(stem, inner), inner+extension
	}
	if stem == "" {
		return name, ""
	}
	return stem, extension
}

// MobileDownloadDir resolves the bare MobileDownloadPrefix (no file name) to the app download directory. ok is false
// for every other value, a prefix followed by a name included, and when the host is not a mobile shell.
func MobileDownloadDir(path string) (string, bool, error) {
	return bareMobileDownloadDir(path, runtime.GOOS, androidFilesDir, os.UserHomeDir)
}

func bareMobileDownloadDir(path, goos string, androidFiles func() (string, bool), userHome func() (string, error)) (string, bool, error) {
	if path != MobileDownloadPrefix || (goos != "android" && goos != "ios") {
		return "", false, nil
	}
	dir, err := prepareMobileDownloadDir(goos, androidFiles, userHome)
	return dir, true, err
}

func prepareMobileDownloadDir(goos string, androidFiles func() (string, bool), userHome func() (string, error)) (string, error) {
	dir, err := mobileDownloadDir(goos, androidFiles, userHome)
	if err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0o755)
}

// androidSharedStorageRoot holds one shared storage volume per Android user id; it is a variable so tests can
// redirect it.
var androidSharedStorageRoot = "/storage/emulated"

// iOS keeps Documents visible in the Files app (UIFileSharingEnabled); Android uses the app-specific external
// directory, which needs no storage permission, and falls back to the private files directory.
func mobileDownloadDir(goos string, androidFiles func() (string, bool), userHome func() (string, error)) (string, error) {
	if goos == "android" {
		if filesDir, ok := androidFiles(); ok {
			user, pkg := androidUserAndPackage(filesDir)
			external := filepath.Join(androidSharedStorageRoot, user, "Android", "data", pkg, "files", "Download")
			if err := os.MkdirAll(external, 0o755); err == nil {
				return external, nil
			}
			return filepath.Join(filesDir, "Download"), nil
		}
	}
	home, err := userHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Documents"), nil
}

package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// MobileDownloadPrefix marks a local path the frontend cannot pick itself: the Wails mobile shells have no save dialog.
const MobileDownloadPrefix = "nexterm-mobile-download:"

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
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == ".." || name == string(filepath.Separator) {
		name = "download"
	}
	dir, err := prepareMobileDownloadDir(goos, androidFiles, userHome)
	if err != nil {
		return "", true, err
	}
	return filepath.Join(dir, name), true, nil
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

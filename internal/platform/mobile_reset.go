package platform

import (
	"os"
	"path/filepath"
	"runtime"
)

// IsMobile reports an Android, iOS or iPadOS build.
func IsMobile() bool { return runtime.GOOS == "android" || runtime.GOOS == "ios" }

// MobileErasePaths lists what an erase removes outside the data directory of a mobile app: temporary files, copies of
// picked and captured files, and downloads that exist only in the app's own folder. Files in the public Downloads
// folder and in the Files app (iOS Documents) belong to the user and are never listed. starting tells that no web view
// exists yet in this process, so the files of the web view can go too.
func MobileErasePaths(starting bool) []string {
	return mobileErasePaths(runtime.GOOS, starting, androidFilesDir, userHomeDir())
}

func mobileErasePaths(goos string, starting bool, androidFiles func() (string, bool), home string) []string {
	switch goos {
	case "android":
		// The Android app also asks the system to clear all of its data (WailsErase.java), which covers the web view
		// and the preferences; this list is what remains when the system refuses.
		filesDir, ok := androidFiles()
		if !ok {
			return nil
		}
		user, pkg := androidUserAndPackage(filesDir)
		cache := filepath.Join(filepath.Dir(filesDir), "cache")
		return []string{
			filepath.Join(filesDir, "tmp"),
			filepath.Join(filesDir, "Download"),
			androidCacheDir(filesDir),
			// The ledger of unfinished saves before it moved below the data directory.
			filepath.Join(filesDir, "pending-saves"),
			filepath.Join(androidSharedStorageRoot, user, "Android", "data", pkg, "files", "Download"),
			filepath.Join(cache, "wails-picker"),
			filepath.Join(cache, "captures"),
		}
	case "ios":
		if !filepath.IsAbs(home) || filepath.Clean(home) == string(filepath.Separator) {
			return nil
		}
		dirs := []string{filepath.Join(home, "tmp")}
		if starting {
			library := filepath.Join(home, "Library")
			dirs = append(dirs, filepath.Join(library, "Caches"), filepath.Join(library, "WebKit"), filepath.Join(library, "Cookies"))
		}
		// The system creates these folders with the app container and expects them to exist: only their content goes.
		var paths []string
		for _, dir := range dirs {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				paths = append(paths, filepath.Join(dir, entry.Name()))
			}
		}
		return paths
	}
	return nil
}

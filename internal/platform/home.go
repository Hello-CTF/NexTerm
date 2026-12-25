package platform

import (
	"os"
	"path/filepath"
	"runtime"
)

// KeepUserHome keeps the home directory of the user apart from the private folder of the app. Go resolves the home
// directory on Android to the shared storage (/sdcard) while HOME is unset, and the local files, "~" and saved paths
// mean that folder. Wails sets HOME to the private files directory before main; this takes it back and leaves only the
// caches there. Call it before anything reads the home directory.
func KeepUserHome() { keepUserHome(runtime.GOOS, androidFilesDir) }

func keepUserHome(goos string, androidFiles func() (string, bool)) {
	if goos != "android" {
		return
	}
	_ = os.Unsetenv("HOME")
	if filesDir, ok := androidFiles(); ok && os.Getenv("XDG_CACHE_HOME") == "" {
		_ = os.Setenv("XDG_CACHE_HOME", androidCacheDir(filesDir))
	}
}

// androidCacheDir is erased with the local data (MobileErasePaths).
func androidCacheDir(filesDir string) string { return filepath.Join(filesDir, ".cache") }

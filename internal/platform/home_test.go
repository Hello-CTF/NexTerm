package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeepUserHome(t *testing.T) {
	filesDir := filepath.Join(t.TempDir(), "files")
	files := func() (string, bool) { return filesDir, true }

	t.Setenv("HOME", filesDir)
	t.Setenv("XDG_CACHE_HOME", "")
	keepUserHome("linux", files)
	if os.Getenv("HOME") != filesDir || os.Getenv("XDG_CACHE_HOME") != "" {
		t.Fatal("the environment of a desktop changed")
	}

	keepUserHome("android", files)
	// Without HOME, Go answers /sdcard on Android.
	if home, set := os.LookupEnv("HOME"); set {
		t.Errorf("HOME = %q, so the local files open the private folder of the app", home)
	}
	if got, want := os.Getenv("XDG_CACHE_HOME"), filepath.Join(filesDir, ".cache"); got != want {
		t.Errorf("cache directory = %q, want %q", got, want)
	}
}

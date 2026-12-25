package platform

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestMobileErasePathsAndroid(t *testing.T) {
	previous := androidSharedStorageRoot
	androidSharedStorageRoot = t.TempDir()
	t.Cleanup(func() { androidSharedStorageRoot = previous })
	// A work profile: both the private and the shared storage paths carry the user id.
	filesDir := filepath.Join(t.TempDir(), "user", "10", "com.example.app", "files")
	paths := mobileErasePaths("android", true, func() (string, bool) { return filesDir, true }, "")

	download, _, err := mobileDownloadPath(MobileDownloadPrefix+"a.txt", "android", func() (string, bool) { return filesDir, true }, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		filepath.Dir(download),
		tempDir("android", "", "", func() (string, bool) { return filesDir, true }),
		filepath.Join(filepath.Dir(filesDir), "cache", "wails-picker"),
		filepath.Join(filepath.Dir(filesDir), "cache", "captures"),
		filepath.Join(filesDir, "pending-saves"),
		filepath.Join(filesDir, ".cache"),
	} {
		if !slices.Contains(paths, want) {
			t.Errorf("%s is not erased: %v", want, paths)
		}
	}
	if public := filepath.Join(androidSharedStorageRoot, "10", "Download"); slices.Contains(paths, public) {
		t.Error("the public Downloads folder must be kept")
	}
	if paths := mobileErasePaths("android", true, func() (string, bool) { return "", false }, ""); len(paths) != 0 {
		t.Errorf("paths without a known files directory = %v", paths)
	}
}

func TestMobileErasePathsIOS(t *testing.T) {
	home := t.TempDir()
	for _, file := range []string{
		"tmp/capture.jpg", "Documents/saved.txt", "Library/Caches/WebKit/blob", "Library/WebKit/WebsiteData/db",
		"Library/Cookies/Cookies.binarycookies", "Library/Preferences/app.plist",
	} {
		writeTestFile(t, filepath.Join(home, file))
	}
	if err := removeExtraPaths(mobileErasePaths("ios", false, nil, home)); err != nil {
		t.Fatal(err)
	}
	if got := dirNames(t, filepath.Join(home, "tmp")); len(got) != 0 {
		t.Errorf("tmp = %v", got)
	}
	// The web view is still open in the process that erases.
	if _, err := os.Stat(filepath.Join(home, "Library/WebKit/WebsiteData/db")); err != nil {
		t.Errorf("web view files removed under the running web view: %v", err)
	}
	if err := removeExtraPaths(mobileErasePaths("ios", true, nil, home)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"tmp", "Library/Caches", "Library/WebKit", "Library/Cookies"} {
		if got := dirNames(t, filepath.Join(home, dir)); len(got) != 0 {
			t.Errorf("%s = %v", dir, got)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "Documents/saved.txt")); err != nil {
		t.Errorf("a file the user saved was removed: %v", err)
	}
	// Without a container path the user directory is "/" on iOS.
	for _, bad := range []string{"", "/", "relative"} {
		if paths := mobileErasePaths("ios", true, nil, bad); len(paths) != 0 {
			t.Errorf("home %q lists %v", bad, paths)
		}
	}
	if paths := mobileErasePaths("linux", true, nil, home); len(paths) != 0 {
		t.Errorf("a desktop lists %v", paths)
	}
}

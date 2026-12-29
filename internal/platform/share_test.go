package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestValidateMobileDownloadFileInDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	file := filepath.Join(root, "report.zip")
	if err := os.WriteFile(file, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "dl-12345678", "nested.zip")
	if err := os.MkdirAll(filepath.Dir(nested), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	realFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ValidateMobileDownloadFileInDir(root, file)
	if err != nil || got != realFile {
		t.Fatalf("valid file: got %q, %v; want %q", got, err, realFile)
	}

	realNested, err := filepath.EvalSymlinks(nested)
	if err != nil {
		t.Fatal(err)
	}
	got, err = ValidateMobileDownloadFileInDir(root, nested)
	if err != nil || got != realNested {
		t.Fatalf("nested file: got %q, %v; want %q", got, err, realNested)
	}

	for _, bad := range []string{
		"",
		"relative.zip",
		root,
		filepath.Dir(nested),
		outsideFile,
		filepath.Join(root, "..", filepath.Base(outside), "secret.txt"),
	} {
		if _, err := ValidateMobileDownloadFileInDir(root, bad); !errors.Is(err, ErrOutsideMobileDownloads) {
			t.Fatalf("%q: err = %v, want ErrOutsideMobileDownloads", bad, err)
		}
	}

	missing := filepath.Join(root, "missing.zip")
	if _, err := ValidateMobileDownloadFileInDir(root, missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file: err = %v, want ErrNotExist", err)
	}

	if runtime.GOOS != "windows" {
		escape := filepath.Join(root, "escape.txt")
		if err := os.Symlink(outsideFile, escape); err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateMobileDownloadFileInDir(root, escape); !errors.Is(err, ErrOutsideMobileDownloads) {
			t.Fatalf("symlink escape: err = %v, want ErrOutsideMobileDownloads", err)
		}
	}
}

func TestValidateMobileDownloadFileByGOOS(t *testing.T) {
	home := t.TempDir()
	docs := filepath.Join(home, "Documents")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(docs, "archive.zip")
	if err := os.WriteFile(file, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	realFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}

	got, err := validateMobileDownloadFile(file, "ios",
		func() (string, bool) { return "", false },
		func() (string, error) { return home, nil })
	if err != nil || got != realFile {
		t.Fatalf("ios: got %q, %v; want %q", got, err, realFile)
	}

	for _, goos := range []string{"darwin", "linux", "windows"} {
		if _, err := validateMobileDownloadFile(file, goos,
			func() (string, bool) { return "", false },
			func() (string, error) { return home, nil }); !errors.Is(err, ErrOutsideMobileDownloads) {
			t.Fatalf("%s: err = %v, want ErrOutsideMobileDownloads", goos, err)
		}
	}
}

func TestShareFileUnsupportedHostReturnsFalse(t *testing.T) {
	if runtime.GOOS == "ios" {
		t.Skip("runs on non-iOS hosts")
	}
	if ShareFile("/tmp/anything.zip") {
		t.Fatal("ShareFile returned true on non-iOS host")
	}
}

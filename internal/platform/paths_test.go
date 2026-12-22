package platform

import (
	"path/filepath"
	"testing"
)

func TestDesktopDataDirDefaultsToConfigHome(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "user")
	want := filepath.Join(home, ".config", "nexterm")
	for _, goos := range []string{"darwin", "linux", "windows"} {
		got, err := desktopDataDir(goos, home)
		if err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		if got != want {
			t.Fatalf("%s = %q, want %q", goos, got, want)
		}
	}
	got, err := desktopDataDir("ios", home)
	if err != nil {
		t.Fatalf("ios: %v", err)
	}
	if want := filepath.Join(home, "Library", "Application Support", "nexterm"); got != want {
		t.Fatalf("ios = %q, want %q", got, want)
	}
	got, err = desktopDataDir("android", home)
	if err != nil {
		t.Fatalf("android: %v", err)
	}
	if want := filepath.Join(home, "nexterm"); got != want {
		t.Fatalf("android = %q, want %q", got, want)
	}
}

func TestDesktopDataDirRequiresHome(t *testing.T) {
	for _, goos := range []string{"darwin", "linux", "windows", "ios", "android"} {
		if _, err := desktopDataDir(goos, ""); err == nil {
			t.Fatalf("%s: expected error for empty home", goos)
		}
	}
}

func TestDesktopDataDirRejectsUnsupportedOS(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "user")
	if _, err := desktopDataDir("plan9", home); err == nil {
		t.Fatal("expected error for unsupported OS")
	}
}

func TestDesktopPathsOverrideWins(t *testing.T) {
	override := filepath.Join(string(filepath.Separator), "custom")
	got, err := DesktopPaths(override)
	if err != nil {
		t.Fatal(err)
	}
	if want := NewPaths(override); got != want {
		t.Fatalf("DesktopPaths(%q) = %+v, want %+v", override, got, want)
	}
}

func TestNewPathsDerivesLogsAndDatabaseUnderDataDir(t *testing.T) {
	dataDir := filepath.Join(string(filepath.Separator), "home", "user", ".config", "nexterm")
	got := NewPaths(dataDir)
	if got.LogDir != filepath.Join(dataDir, "logs") {
		t.Fatalf("LogDir = %q", got.LogDir)
	}
	if got.LogFile != filepath.Join(dataDir, "logs", "nexterm.log") {
		t.Fatalf("LogFile = %q", got.LogFile)
	}
	if got.DatabaseFile != filepath.Join(dataDir, "data.db") {
		t.Fatalf("DatabaseFile = %q", got.DatabaseFile)
	}
}

func TestServerDataDirPrecedence(t *testing.T) {
	workingDir := filepath.Join(string(filepath.Separator), "work")
	environment := map[string]string{"NEXTERM_DATA_DIR": filepath.Join(workingDir, "env")}
	getenv := func(key string) string { return environment[key] }
	for _, test := range []struct {
		name     string
		override string
		want     string
	}{
		{name: "flag", override: "/flag", want: "/flag"},
		{name: "environment", want: filepath.Join(workingDir, "env")},
		{name: "working directory", want: filepath.Join(workingDir, "data")},
	} {
		if test.name == "flag" || test.name == "environment" {
			getenv = func(key string) string { return environment[key] }
		} else {
			getenv = func(string) string { return "" }
		}
		got, err := serverDataDir(test.override, workingDir, getenv)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if got != test.want {
			t.Fatalf("%s = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestAndroidPrivateFilesDirFollowsTheAndroidUser(t *testing.T) {
	for uid, want := range map[int]string{
		10234:    "/data/data/com.example.nexterm/files",
		99999:    "/data/data/com.example.nexterm/files",
		1010234:  "/data/user/10/com.example.nexterm/files",
		15010234: "/data/user/150/com.example.nexterm/files",
	} {
		if got := androidPrivateFilesDir(uid, "com.example.nexterm"); got != want {
			t.Fatalf("uid %d = %q, want %q", uid, got, want)
		}
	}
}

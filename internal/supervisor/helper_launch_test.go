package supervisor

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func fixedLaunchPath(t *testing.T, on bool) {
	t.Helper()
	previous := helperFixedLaunchPath
	helperFixedLaunchPath = on
	t.Cleanup(func() { helperFixedLaunchPath = previous })
}

func installHelperContent(t *testing.T, stateDir, version, content string) StoredHelper {
	t.Helper()
	stored, err := InstallHelper(stateDir, storeSource(t, content), release(version))
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func fileContent(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestUpdatesLaunchTheHelperFromOnePath(t *testing.T) {
	fixedLaunchPath(t, true)
	stateDir := t.TempDir()
	first := installHelperContent(t, stateDir, "1.0.0", "first")
	launch := helperLaunchPath(stateDir, first.Path)
	if launch == first.Path || fileContent(t, launch) != "first" {
		t.Fatalf("launch path = %q with %q", launch, fileContent(t, launch))
	}
	second := installHelperContent(t, stateDir, "1.0.1", "second")
	if fileContent(t, launch) != "first" {
		t.Fatal("installing an update changed the running helper's file before it was started")
	}
	if again := helperLaunchPath(stateDir, second.Path); again != launch || fileContent(t, again) != "second" {
		t.Fatalf("the update launches from %q, want %q", again, launch)
	}
	if info, err := os.Stat(launch); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0) {
		t.Fatalf("launch file is not executable: %v %v", info, err)
	}
	if current, ok := CurrentStoredHelper(stateDir); !ok || current.Path != second.Path {
		t.Fatalf("the store no longer names its own file: %+v %v", current, ok)
	}
}

// A replacement that cannot start the new helper must bring back the old one, not the new content of the shared path.
func TestTheFormerHelperIsRestoredFromTheStoreFile(t *testing.T) {
	fixedLaunchPath(t, true)
	stateDir := t.TempDir()
	first := installHelperContent(t, stateDir, "1.0.0", "first")
	launch := helperLaunchPath(stateDir, first.Path)
	if err := os.Remove(first.Path); err != nil {
		t.Fatal(err)
	}
	source := helperStoreSource(stateDir, launch)
	second := installHelperContent(t, stateDir, "1.0.1", "second")
	helperLaunchPath(stateDir, second.Path)
	if _, err := os.Stat(source); err != nil {
		// The store keeps only the recorded previous helper, so the restored file has to survive an install.
		t.Fatalf("the former helper is gone: %v", err)
	}
	if source == launch || fileContent(t, helperLaunchPath(stateDir, source)) != "first" {
		t.Fatalf("restoring %q started other content", source)
	}
}

func TestOtherHelpersRunFromTheirOwnFile(t *testing.T) {
	stateDir := t.TempDir()
	stored := installHelperContent(t, stateDir, "1.0.0", "first")
	fixedLaunchPath(t, false)
	if got := helperLaunchPath(stateDir, stored.Path); got != stored.Path {
		t.Fatalf("launch path = %q without a fixed path", got)
	}
	fixedLaunchPath(t, true)
	outside := filepath.Join(t.TempDir(), "nexterm-agent")
	if err := os.WriteFile(outside, []byte("agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := helperLaunchPath(stateDir, outside); got != outside {
		t.Fatalf("a program outside the store launches from %q", got)
	}
	if got := helperStoreSource(stateDir, outside); got != outside {
		t.Fatalf("store source of a program outside the store = %q", got)
	}
}

func TestProcargsExecutable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nexterm-helper")
	if got, err := procargsExecutable([]byte("\x02\x00\x00\x00" + path + "\x00\x00\x00nexterm-helper\x00supervisor-helper\x00")); err != nil || got != path {
		t.Fatalf("executable = %q %v, want %q", got, err, path)
	}
	for _, record := range []string{"", "\x01\x00\x00\x00", "\x01\x00\x00\x00relative\x00", "\x01\x00\x00\x00" + path} {
		if got, err := procargsExecutable([]byte(record)); err == nil {
			t.Errorf("record %q gave %q", record, got)
		}
	}
}

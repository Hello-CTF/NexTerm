package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/platform"
)

const dataDirHolderEnv = "NEXTERM_TEST_DATA_DIR_HOLDER"

// runDataDirHolder is another app on dir: it locks the directory, leaves a child process behind, as the app does with
// its terminals and helpers, and ends when its input closes. The end of the process gives the lock up.
func runDataDirHolder(dir string) int {
	if noLock, err := claimDataDir(dir, dir, 0, 0); err != nil || noLock != nil {
		fmt.Println("error", err, noLock)
		return 1
	}
	// A lock that nothing refers to would be closed by the garbage collector.
	runtime.GC()
	runtime.GC()
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), dataDirHolderEnv+"=", restartWaitHelperEnv+"=1m")
	if err := child.Start(); err != nil {
		fmt.Println("error", err)
		return 1
	}
	fmt.Println("locked", child.Process.Pid)
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

type dataDirHolder struct {
	pid  int
	quit func()
	kill func()
}

func startDataDirHolder(t *testing.T, dir string) dataDirHolder {
	t.Helper()
	command := exec.Command(os.Args[0])
	command.Env = append(os.Environ(), dataDirHolderEnv+"="+dir)
	command.Stderr = os.Stderr
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	// A pipe of its own: Wait would close one from StdoutPipe while it is read.
	output, outputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stdout = outputWriter
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	_ = outputWriter.Close()
	exited := make(chan struct{})
	go func() { _ = command.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = command.Process.Kill()
		<-exited
		_ = output.Close()
	})
	line, _ := bufio.NewReader(output).ReadString('\n')
	childPID, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "locked ")))
	if err != nil {
		t.Fatalf("holder did not lock: %q", line)
	}
	t.Cleanup(func() {
		if child, err := os.FindProcess(childPID); err == nil {
			_ = child.Kill()
		}
	})
	return dataDirHolder{
		pid:  command.Process.Pid,
		quit: func() { _ = input.Close() },
		kill: func() { _ = command.Process.Kill(); <-exited },
	}
}

func claimForTest(t *testing.T, dir string, wait time.Duration) (noLock, err error) {
	t.Helper()
	noLock, err = claimDataDir(dir, dir, 0, wait)
	if unlock := dataDirUnlock; err == nil && unlock != nil {
		t.Cleanup(unlock)
	}
	return noLock, err
}

func writeEraseMarker(t *testing.T, dir string, pid int, created time.Time) {
	t.Helper()
	content := fmt.Sprintf("pid=%d\ncreated=%d\n", pid, created.Unix())
	if err := os.WriteFile(filepath.Join(dir, platform.LocalResetMarkerName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaimDataDirNeverErasesUnderARunningApp(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "data.db")
	writeEraseTestFile(t, database)
	holder := startDataDirHolder(t, dir)
	// An old request: the notes dialog of the app that asked for the erase can stay open for long.
	writeEraseMarker(t, dir, holder.pid, time.Now().Add(-time.Hour))

	if _, err := claimForTest(t, dir, 200*time.Millisecond); !errors.Is(err, errDataDirInUse) {
		t.Fatalf("a second app got the directory: %v", err)
	}
	if _, err := os.Stat(database); err != nil || !platform.LocalResetPending(dir) {
		t.Fatalf("erased under a running app: stat=%v pending=%v", err, platform.LocalResetPending(dir))
	}

	// A crash gives the lock up although a child of that app still runs.
	holder.kill()
	if noLock, err := claimForTest(t, dir, 10*time.Second); err != nil || noLock != nil {
		t.Fatalf("claim after a crash: noLock=%v err=%v", noLock, err)
	}
	if _, err := os.Stat(database); !os.IsNotExist(err) || platform.LocalResetPending(dir) {
		t.Fatalf("not erased: stat=%v pending=%v", err, platform.LocalResetPending(dir))
	}
	// The erase must leave the lock file, or the next app would lock another one.
	if _, err := lockDataDir(dir, 0); !errors.Is(err, errDataDirInUse) {
		t.Fatalf("a second lock after the erase: %v", err)
	}
}

func TestClaimDataDirWaitsForAnAppThatQuits(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "data.db")
	holder := startDataDirHolder(t, dir)
	writeEraseMarker(t, dir, holder.pid, time.Now())
	claimed := make(chan error, 1)
	go func() {
		_, err := claimDataDir(dir, dir, 0, 30*time.Second)
		claimed <- err
	}()
	select {
	case err := <-claimed:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	// The app that had the lock finished the erase and wrote new data, which must stay.
	if _, err := platform.ApplyLocalReset(dir); err != nil {
		t.Fatal(err)
	}
	writeEraseTestFile(t, database)
	holder.quit()
	if err := <-claimed; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dataDirUnlock)
	if _, err := os.Stat(database); err != nil {
		t.Fatalf("new data erased: %v", err)
	}
}

func TestClaimDataDirGoesOnWithoutLocks(t *testing.T) {
	dir := t.TempDir()
	// A directory of that name fails to open as a lock file, like a file system that has no locks.
	if err := os.Mkdir(filepath.Join(dir, platform.DesktopLockName), 0o700); err != nil {
		t.Fatal(err)
	}
	if noLock, err := claimForTest(t, dir, time.Minute); err != nil || noLock == nil {
		t.Fatalf("noLock=%v err=%v", noLock, err)
	}
}

func TestFinishPendingEraseWithoutALockWaitsForTheRequester(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "data.db")
	writeEraseTestFile(t, database)
	requester := startRestartWaitHelper(t, 500*time.Millisecond)
	writeEraseMarker(t, dir, requester.Process.Pid, time.Now())
	if err := finishPendingErase(dir, dir, 0, false); err != nil {
		t.Fatal(err)
	}
	if !waitForProcessExit(requester.Process.Pid, 0) {
		t.Fatal("erased while the app that asked for it still runs")
	}
	if _, err := os.Stat(database); !os.IsNotExist(err) {
		t.Fatalf("not erased: %v", err)
	}
}

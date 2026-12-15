package update

import (
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"os"
	"path/filepath"
	"strings"
)

const windowsBackupPrefix = ".nexterm-update-old-"

// installWindowsPayload moves the running executable out of the installer's
// destination, because Windows refuses to overwrite a mapped image. A
// successful backup remains until the next install sweeps it, since the running
// process still holds the old executable open.
func installWindowsPayload(executable string, install func() error) error {
	directory := filepath.Dir(executable)
	sweepWindowsBackups(directory)
	backup, err := os.MkdirTemp(directory, windowsBackupPrefix)
	if err != nil {
		return err
	}
	oldExecutable := filepath.Join(backup, filepath.Base(executable))
	if err := os.Rename(executable, oldExecutable); err != nil {
		_ = os.Remove(backup)
		return err
	}
	rollback := func(cause error) error {
		executableRemove := os.RemoveAll(executable)
		executableRestore := os.Rename(oldExecutable, executable)
		err := errors.Join(cause, executableRemove, executableRestore)
		if executableRestore == nil {
			_ = os.RemoveAll(backup)
		}
		return err
	}
	if err := install(); err != nil {
		return rollback(err)
	}
	info, err := os.Lstat(executable)
	if err != nil {
		return rollback(msg.Errorf("File unavailable after installation %s: %w", executable, err))
	}
	if !info.Mode().IsRegular() {
		return rollback(msg.Errorf("Invalid file type after installation %s", executable))
	}
	// Best effort only: a loaded Windows image cannot be deleted until it is
	// unmapped; sweepWindowsBackups removes it on a later install.
	_ = os.RemoveAll(backup)
	return nil
}

// sweepWindowsBackups removes backups left by earlier updates. Entries still
// mapped by a running process fail to delete and are retried next time.
func sweepWindowsBackups(directory string) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), windowsBackupPrefix) {
			_ = os.RemoveAll(filepath.Join(directory, entry.Name()))
		}
	}
}

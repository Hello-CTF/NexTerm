//go:build unix

package supervisor

import (
	"errors"
	"syscall"
)

// signalHelperProcess sends TERM, or KILL when force is set, to a helper the
// caller verified just before.
func signalHelperProcess(pid int, force bool) error {
	signal := syscall.SIGTERM
	if force {
		signal = syscall.SIGKILL
	}
	if err := syscall.Kill(pid, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

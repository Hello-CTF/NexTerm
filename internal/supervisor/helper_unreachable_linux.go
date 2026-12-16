//go:build linux

package supervisor

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// unreachableProcess signals a helper the caller verified just before,
// through a pidfd when the kernel allows one, so a reused pid is never hit.
type unreachableProcess struct {
	pid int
	fd  int
}

func openUnreachableHelper(pid int) (*unreachableProcess, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	switch {
	case errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM):
		// Kernels before 5.3 have no pidfd, and a seccomp or container
		// policy may forbid it.
		return &unreachableProcess{pid: pid, fd: -1}, nil
	case errors.Is(err, unix.ESRCH):
		return nil, ErrHelperChanged
	case err != nil:
		return nil, err
	}
	return &unreachableProcess{pid: pid, fd: fd}, nil
}

// signal sends TERM, or KILL when force is set.
func (p *unreachableProcess) signal(force bool) error {
	sig := unix.SIGTERM
	if force {
		sig = unix.SIGKILL
	}
	if p.fd < 0 {
		return ignoreGone(syscall.Kill(p.pid, sig))
	}
	return ignoreGone(unix.PidfdSendSignal(p.fd, sig, nil, 0))
}

func (p *unreachableProcess) close() {
	if p.fd >= 0 {
		_ = unix.Close(p.fd)
	}
}

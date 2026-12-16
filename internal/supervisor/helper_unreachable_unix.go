//go:build unix && !linux

package supervisor

import "syscall"

// unreachableProcess signals a helper the caller verified just before. These
// systems have no process handle, so it addresses the pid.
type unreachableProcess struct{ pid int }

func openUnreachableHelper(pid int) (*unreachableProcess, error) {
	return &unreachableProcess{pid: pid}, nil
}

// signal sends TERM, or KILL when force is set.
func (p *unreachableProcess) signal(force bool) error {
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	return ignoreGone(syscall.Kill(p.pid, sig))
}

func (p *unreachableProcess) close() {}

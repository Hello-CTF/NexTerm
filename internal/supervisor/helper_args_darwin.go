//go:build darwin

package supervisor

import "golang.org/x/sys/unix"

// helperProcessArgs returns the kern.procargs2 record of pid: the argument
// count, the executable path and the NUL-separated arguments.
func helperProcessArgs(pid int) ([]byte, error) {
	return unix.SysctlRaw("kern.procargs2", pid)
}

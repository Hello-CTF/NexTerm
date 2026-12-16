//go:build darwin

package supervisor

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// helperProcessStartTime is the process start time in microseconds since the
// epoch, which tells a reused pid from the original.
func helperProcessStartTime(pid int) (uint64, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	if int(info.Proc.P_pid) != pid {
		return 0, fmt.Errorf("%w: process %d not found", ErrUnavailable, pid)
	}
	start := info.Proc.P_starttime
	return uint64(start.Sec)*1_000_000 + uint64(start.Usec), nil
}

//go:build linux

package supervisor

import (
	"os"
	"strconv"
)

// helperProcessArgs returns the NUL-separated command line of pid.
func helperProcessArgs(pid int) ([]byte, error) {
	return os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
}

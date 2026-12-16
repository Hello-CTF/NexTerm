//go:build windows

package supervisor

import "fmt"

// signalHelperProcess is never reached on Windows: a named pipe exists while
// its helper runs, so no helper is unreachable there.
func signalHelperProcess(int, bool) error {
	return fmt.Errorf("%w: ending an unreachable helper", ErrUnsupported)
}

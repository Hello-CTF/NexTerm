//go:build windows

package supervisor

import "fmt"

// unreachableProcess is never used on Windows: a named pipe exists while its
// helper runs, so no helper is unreachable there.
type unreachableProcess struct{}

func openUnreachableHelper(int) (*unreachableProcess, error) {
	return nil, fmt.Errorf("%w: ending an unreachable helper", ErrUnsupported)
}

func (*unreachableProcess) signal(bool) error { return nil }

func (*unreachableProcess) close() {}

//go:build unix && !linux && !darwin

package supervisor

import "fmt"

// helperProcessStartTime is not read on these systems; consent then names
// the helper by pid, protocol and state directory only.
func helperProcessStartTime(int) (uint64, error) {
	return 0, fmt.Errorf("%w: process start time is not read on this platform", ErrUnsupported)
}

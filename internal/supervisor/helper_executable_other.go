//go:build unix && !linux && !darwin

package supervisor

import "fmt"

// helperProcessExecutable is unknown on these systems, so a failed
// replacement is reported without restarting the older helper.
func helperProcessExecutable(int) (string, error) {
	return "", fmt.Errorf("%w: the executable of a helper process is not readable on this platform", ErrUnsupported)
}

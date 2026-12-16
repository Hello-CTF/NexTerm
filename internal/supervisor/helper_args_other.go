//go:build !linux && !darwin

package supervisor

import "fmt"

// helperProcessArgs is not read on these systems; a helper is then known
// only by answering on its endpoint.
func helperProcessArgs(int) ([]byte, error) {
	return nil, fmt.Errorf("%w: process arguments are not read on this platform", ErrUnsupported)
}

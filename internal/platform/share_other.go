//go:build !ios

package platform

// ShareFile opens the native iOS share sheet for path; it is only implemented on iOS.
func ShareFile(string) bool { return false }

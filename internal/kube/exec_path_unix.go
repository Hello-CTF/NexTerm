//go:build !windows

package kube

import "os"

func envNameEqual(a, b string) bool { return a == b }

// findExecutable reports whether path is a regular file with an execute bit.
func findExecutable(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return "", false
	}
	return path, true
}

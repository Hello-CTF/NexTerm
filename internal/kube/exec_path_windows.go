//go:build windows

package kube

import (
	"os"
	"strings"
)

func envNameEqual(a, b string) bool { return strings.EqualFold(a, b) }

// findExecutable finds path as exec.LookPath does on Windows: as written when it has an extension, then with
// each PATHEXT extension.
func findExecutable(path string) (string, bool) {
	return findWithExtensions(path, pathExtensions(os.Getenv("PATHEXT")), isFile)
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

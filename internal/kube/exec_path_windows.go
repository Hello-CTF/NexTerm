//go:build windows

package kube

import (
	"os"
	"path/filepath"
	"strings"
)

func envNameEqual(a, b string) bool { return strings.EqualFold(a, b) }

// findExecutable tries path as written when it already has an executable extension, then with each PATHEXT
// extension, like exec.LookPath.
func findExecutable(path string) (string, bool) {
	extensions := pathExtensions()
	if ext := strings.ToLower(filepath.Ext(path)); ext != "" {
		for _, candidate := range extensions {
			if ext == candidate && isFile(path) {
				return path, true
			}
		}
	}
	for _, ext := range extensions {
		if candidate := path + ext; isFile(candidate) {
			return candidate, true
		}
	}
	return "", false
}

func pathExtensions() []string {
	value := os.Getenv("PATHEXT")
	if value == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	var extensions []string
	for _, ext := range strings.Split(strings.ToLower(value), ";") {
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		extensions = append(extensions, ext)
	}
	return extensions
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

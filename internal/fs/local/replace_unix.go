//go:build unix

package local

import (
	"os"
	"syscall"
)

func replaceFile(from, to string) error {
	return os.Rename(from, to)
}

// canReplace reports whether a new file can stand in for file: a rename would part it from its other names, and give
// it to this user.
func canReplace(file *os.File) bool {
	info, err := file.Stat()
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || (stat.Nlink == 1 && int(stat.Uid) == os.Geteuid())
}

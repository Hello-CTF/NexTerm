package atomicfile

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

func Write(path string, perm fs.FileMode, encode func(io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(perm); err != nil {
		temporary.Close()
		return err
	}
	if err := encode(temporary); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}

// SyncDir makes the names in dir durable, where the system can: a rename can be undone by a power loss until then.
func SyncDir(dir string) {
	if opened, err := os.Open(dir); err == nil {
		_ = opened.Sync()
		_ = opened.Close()
	}
}

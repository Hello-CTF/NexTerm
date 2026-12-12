package local

import (
	"context"
	"fmt"
	"io"
	"os"
)

// ReadRange returns up to maxBytes from offset plus the file's total size, so viewers and the editor's probe can read
// a local file without loading all of it.
func (f *FileSystem) ReadRange(ctx context.Context, path string, offset, maxBytes int64) ([]byte, int64, error) {
	if offset < 0 {
		return nil, 0, fmt.Errorf("read offset must not be negative")
	}
	if maxBytes <= 0 {
		return nil, 0, fmt.Errorf("maximum read size must be positive")
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	file, err := os.Open(real(path))
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if info.IsDir() {
		return nil, 0, fmt.Errorf("%s is a directory", path)
	}
	if offset >= info.Size() {
		return []byte{}, info.Size(), nil
	}
	data, err := io.ReadAll(io.NewSectionReader(file, offset, maxBytes))
	if err != nil {
		return nil, 0, err
	}
	return data, info.Size(), ctx.Err()
}

package helperbundle

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
)

// Store unpacks the helpers of a bundle on demand into its own private directory.
type Store struct {
	data string
	dir  string

	mu      sync.Mutex
	bundle  *Bundle
	cleaned bool
}

// NewStore serves the helpers of data from dir, which the store owns: anything else in it is removed.
func NewStore(data, dir string) *Store {
	return &Store{data: data, dir: dir}
}

// Helper returns the path and SHA-256 of a helper, unpacking it when it is not there yet or its content no longer
// matches the bundle. The first successful call removes what earlier app versions unpacked.
func (s *Store) Helper(name string) (path, sha256 string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bundle == nil {
		if s.bundle, err = Parse(s.data); err != nil {
			return "", "", err
		}
	}
	var wanted *Helper
	for index := range s.bundle.Index.Helpers {
		if s.bundle.Index.Helpers[index].Name == name {
			wanted = &s.bundle.Index.Helpers[index]
		}
	}
	if wanted == nil {
		return "", "", fmt.Errorf("%w: %s", ErrNotIncluded, name)
	}
	path = filepath.Join(s.dir, s.bundle.id, name)
	if !matches(path, *wanted) {
		content, err := s.bundle.helper(name)
		if err != nil {
			return "", "", err
		}
		err = atomicfile.Write(path, 0o600, func(w io.Writer) error {
			_, err := w.Write(content)
			return err
		})
		if err != nil {
			return "", "", err
		}
	}
	if !s.cleaned {
		s.cleaned = true
		s.clean()
	}
	return path, wanted.SHA256, nil
}

func matches(path string, helper Helper) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != helper.Size {
		return false
	}
	content, err := os.ReadFile(path)
	return err == nil && digest(content) == helper.SHA256
}

// clean removes other bundles' directories and the temporary files of an interrupted unpack. A leftover only takes
// space, so failures are ignored.
func (s *Store) clean() {
	entries, _ := os.ReadDir(s.dir)
	for _, entry := range entries {
		if entry.Name() != s.bundle.id {
			_ = os.RemoveAll(filepath.Join(s.dir, entry.Name()))
		}
	}
	current := filepath.Join(s.dir, s.bundle.id)
	entries, _ = os.ReadDir(current)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			_ = os.Remove(filepath.Join(current, entry.Name()))
		}
	}
}

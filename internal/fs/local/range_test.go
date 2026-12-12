package local

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadRange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.png")
	content := "0123456789"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	filesystem := New()
	for _, tc := range []struct {
		offset, max int64
		want        string
	}{{0, 1, "0"}, {2, 3, "234"}, {7, 10, "789"}, {10, 1, ""}, {50, 1, ""}} {
		data, size, err := filesystem.ReadRange(t.Context(), path, tc.offset, tc.max)
		if err != nil || string(data) != tc.want || size != int64(len(content)) {
			t.Fatalf("ReadRange(%d,%d) = %q, %d, %v; want %q", tc.offset, tc.max, data, size, err, tc.want)
		}
	}
	if _, _, err := filesystem.ReadRange(t.Context(), path, -1, 1); err == nil {
		t.Fatal("negative offset succeeded")
	}
	if _, _, err := filesystem.ReadRange(t.Context(), path, 0, 0); err == nil {
		t.Fatal("zero read size succeeded")
	}
	if _, _, err := filesystem.ReadRange(t.Context(), dir, 0, 1); err == nil {
		t.Fatal("directory read succeeded")
	}
	if _, _, err := filesystem.ReadRange(t.Context(), filepath.Join(dir, "missing"), 0, 1); !os.IsNotExist(err) {
		t.Fatalf("missing file error = %v, want not exist", err)
	}
}

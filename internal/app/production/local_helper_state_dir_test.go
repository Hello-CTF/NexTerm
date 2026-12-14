package production

import (
	"path/filepath"
	"testing"
)

func TestLocalHelperStateDirSharesOnlyWhenAskedTo(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if got, want := localHelperStateDir(ProductionConfig{DataDir: dataDir}), filepath.Join(dataDir, "durable", "supervisor"); got != want {
		t.Fatalf("isolated: %q, want %q", got, want)
	}

	shared := filepath.Join(t.TempDir(), "shared")
	if got := localHelperStateDir(ProductionConfig{DataDir: dataDir, SharedHelperStateDir: shared}); got != shared {
		t.Fatalf("shared: %q, want %q", got, shared)
	}
}

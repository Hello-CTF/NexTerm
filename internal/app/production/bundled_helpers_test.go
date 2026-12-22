package production

import (
	"errors"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
)

func TestOnlyMobileAppsReadHelpersFromTheApp(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		if newBundledHelpers(goos, t.TempDir()) != nil {
			t.Errorf("%s would ignore the helpers beside its executable", goos)
		}
	}
	for _, goos := range []string{"android", "ios"} {
		store := newBundledHelpers(goos, t.TempDir())
		if store == nil {
			t.Fatalf("%s has no helper source", goos)
		}
		if _, _, err := store.Helper("nexterm-helper-linux-amd64"); !errors.Is(err, helperbundle.ErrMissing) {
			t.Errorf("%s without a bundle: %v", goos, err)
		}
	}
}

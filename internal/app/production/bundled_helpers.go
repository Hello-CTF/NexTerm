package production

import (
	"path/filepath"

	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
)

// newBundledHelpers returns the SSH helpers carried inside the mobile apps, or nil where they are files beside the
// executable. A mobile build without them still gets a store, which reports that the app does not include them.
// helper-cache is one of platform.LocalDataEntries, so an erase removes the unpacked files.
func newBundledHelpers(goos, dataDir string) *helperbundle.Store {
	if goos != "android" && goos != "ios" {
		return nil
	}
	return helperbundle.NewStore(helperbundle.Embedded, filepath.Join(dataDir, "helper-cache", "bundled"))
}

//go:build darwin && !ios

package agent

import (
	"os"
	"path/filepath"
)

// probeFullDiskAccess opens the user's own privacy database, which only Full Disk Access allows. macOS refuses it at
// once instead of asking, unlike Desktop, Documents or Downloads. Nothing is read from the file.
func probeFullDiskAccess() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	file, err := os.Open(filepath.Join(home, "Library", "Application Support", "com.apple.TCC", "TCC.db"))
	if err == nil {
		_ = file.Close()
	}
	return fullDiskAccessFrom(err)
}

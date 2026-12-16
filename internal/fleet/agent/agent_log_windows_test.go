//go:build windows

package agent

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestProtectAgentLogDirAllowsOnlySystemAndTheUser(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	if err := protectAgentLogDir(dir); err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := descriptor.Control()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("DACL = %v, %v", dacl, err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 || dacl.AceCount != 2 {
		t.Fatalf("log directory DACL protected=%v aces=%d, want a protected DACL for SYSTEM and the user", control&windows.SE_DACL_PROTECTED != 0, dacl.AceCount)
	}
}

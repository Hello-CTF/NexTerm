//go:build windows

package update

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"golang.org/x/sys/windows/registry"
)

// applyInstall runs the NSIS silent install (/S; MUI2 pages are auto-skipped in silent mode).
// When the currently running exe is the install target, NSIS cannot overwrite the running executable,
// so loaded executable/runtime images are moved aside and restored on failure.
// Loose copies leave the original file alone and restart into the installed version.
//
// NSIS runs the verified copy by path while the handle it was hashed through stays open and denies writing,
// deleting and renaming it (see openVerifiedCopy), so the installer that runs is the one that was verified.
func (m *Manager) applyInstall(ctx context.Context, archive string, _ *os.File) (string, error) {
	target, inPlace := installTargetFor(m.ExePath, registeredInstallTarget(), defaultInstallDir(), canonicalExeName())
	if !inPlace {
		if err := runInstaller(ctx, archive); err != nil {
			return "", err
		}
		if _, err := os.Stat(target); err != nil {
			return "", userErrorf(UserErrorIO, msg.T("The new executable was not found after installation %s"), target)
		}
		return target, nil
	}
	executable := m.ExePath
	if err := installWindowsPayload(executable, func() error { return runInstaller(ctx, archive) }); err != nil {
		return "", userErrorf(UserErrorIO, msg.T("Failed to install the update file: %w"), err)
	}
	return executable, nil
}

// installBlocker reports nothing on Windows: the per-user NSIS installer always has a writable target.
func (m *Manager) installBlocker() string {
	return ""
}

func runInstaller(ctx context.Context, archive string) error {
	command := exec.CommandContext(ctx, archive, "/S")
	if output, err := command.CombinedOutput(); err != nil {
		return userErrorf(UserErrorIO, msg.T("NSIS silent install failed: %w (%s)"), err, output)
	}
	return nil
}

func canonicalExeName() string {
	return "nexterm-desktop-windows-" + runtime.GOARCH + ".exe"
}

func defaultInstallDir() string {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return ""
	}
	return filepath.Join(local, "Programs", "NexTerm")
}

func registeredInstallTarget() string {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\NexTerm`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer func() { _ = key.Close() }()
	dir, _, err := key.GetStringValue("InstallDir")
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, canonicalExeName())
}

// checkPackage accepts the installer as verified by its checksum: NSIS runs only when the user restarts.
func (m *Manager) checkPackage(context.Context, string) error {
	return nil
}

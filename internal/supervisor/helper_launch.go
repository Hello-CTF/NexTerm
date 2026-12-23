package supervisor

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// helperLaunchName is the file macOS runs the stored helper from. It has no digest and no helperStorePrefix, so the
// store of every release leaves it alone.
const helperLaunchName = "nexterm-helper"

// helperFixedLaunchPath is on where the system remembers permissions by program path. macOS records a grant (files,
// Full Disk Access, local network) for a path and a code requirement; the store names helpers by content, so without
// a fixed path every update would be a new program that has to be allowed again.
var helperFixedLaunchPath = runtime.GOOS == "darwin"

// helperLaunchPath returns the file to run for executable. A helper of the store of stateDir is copied to the fixed
// launch path first; anything else, and any failure, runs executable itself. Replacing the copy does not touch a
// helper that still runs from it, because the copy is a new file renamed into place.
func helperLaunchPath(stateDir, executable string) string {
	dir := filepath.Join(stateDir, helperStoreDir)
	if !helperFixedLaunchPath || filepath.Dir(executable) != dir || !strings.HasPrefix(filepath.Base(executable), helperStorePrefix) {
		return executable
	}
	target := filepath.Join(dir, helperLaunchName)
	if err := updateLaunchFile(stateDir, executable, target); err != nil {
		logHelperRequest(stateDir, "launch_path_fallback", "error", err.Error())
		return executable
	}
	return target
}

// updateLaunchFile holds the store lock, because an install by another program removes unfinished copies.
func updateLaunchFile(stateDir, executable, target string) error {
	unlock, err := lockHelperStore(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	digest, err := fileSHA256(executable)
	if err != nil {
		return err
	}
	if fileDigestOrEmpty(target) == digest {
		return nil
	}
	return copyHelperExecutable(filepath.Dir(target), executable, target, digest)
}

// helperStoreSource returns the store's own file of a helper that runs from the fixed launch path, whose content the
// next start replaces: a replacement that fails starts the previous helper again from it. The file is written again
// when the store no longer has it.
func helperStoreSource(stateDir, path string) string {
	dir := filepath.Join(stateDir, helperStoreDir)
	launch := filepath.Join(dir, helperLaunchName)
	if !helperFixedLaunchPath || !sameHelperFile(path, launch) {
		return path
	}
	unlock, err := lockHelperStore(stateDir)
	if err != nil {
		return path
	}
	defer unlock()
	digest, err := fileSHA256(launch)
	if err != nil {
		return path
	}
	source := filepath.Join(dir, storedHelperName(digest))
	if fileDigestOrEmpty(source) != digest && copyHelperExecutable(dir, launch, source, digest) != nil {
		return path
	}
	return source
}

// sameHelperFile compares by file, because the system reports a running program's path with links resolved
// (/private/var for /var).
func sameHelperFile(a, b string) bool {
	if a == b {
		return true
	}
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// procargsExecutable reads the executable path from a macOS kern.procargs2 record: a 32-bit argument count, then the
// path the program was started with, ended by a zero byte.
func procargsExecutable(record []byte) (string, error) {
	const countSize = 4
	if len(record) > countSize {
		if path, _, ended := bytes.Cut(record[countSize:], []byte{0}); ended && filepath.IsAbs(string(path)) {
			return string(path), nil
		}
	}
	return "", fmt.Errorf("%w: the helper process record names no absolute executable", ErrUnavailable)
}

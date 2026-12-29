package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ValidateMobileDownloadFile verifies that path resolves to a regular file strictly inside the app download directory
// on mobile hosts. It returns the symlink-resolved path or ErrOutsideMobileDownloads when the path is outside.
func ValidateMobileDownloadFile(path string) (string, error) {
	return validateMobileDownloadFile(path, runtime.GOOS, androidFilesDir, os.UserHomeDir)
}

func validateMobileDownloadFile(path, goos string, androidFiles func() (string, bool), userHome func() (string, error)) (string, error) {
	if goos != "ios" && goos != "android" {
		return "", ErrOutsideMobileDownloads
	}
	dir, err := mobileDownloadDir(goos, androidFiles, userHome)
	if err != nil {
		return "", err
	}
	return ValidateMobileDownloadFileInDir(dir, path)
}

// ValidateMobileDownloadFileInDir verifies that path resolves (after symlink evaluation) to a regular file strictly
// inside root.
func ValidateMobileDownloadFileInDir(root, path string) (string, error) {
	if root == "" || !filepath.IsAbs(root) || path == "" || !filepath.IsAbs(path) {
		return "", ErrOutsideMobileDownloads
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrOutsideMobileDownloads
		}
		return "", err
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realRoot, realPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", ErrOutsideMobileDownloads
	}
	info, err := os.Stat(realPath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file: %w", ErrOutsideMobileDownloads)
	}
	return realPath, nil
}

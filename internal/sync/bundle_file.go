package sync

import (
	"context"
	"os"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

const maxBundleFileBytes = 8 << 20

// mobileDownloadPath is a variable so tests can stand in for a mobile host.
var mobileDownloadPath = platform.MobileDownloadPath

type BundleFileRequest struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Password string `json:"password,omitempty"`
}

type BundleReadOptions struct {
	Password string `json:"password,omitempty"`
}

type BundleWriteOptions struct {
	Password string `json:"password,omitempty"`
}

type BundleWriteResult struct {
	Encrypted bool `json:"encrypted"`
}

func (s *Service) ReadBundleFileWithOptions(_ context.Context, path string, opts BundleReadOptions) (string, error) {
	if err := s.requireDesktop(); err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("The asset bundle path is empty"))
	}
	data, err := os.ReadFile(trimmed)
	if err != nil {
		return "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Unable to read the asset bundle file: %v", err))
	}
	if len(data) > maxBundleFileBytes+bundleHeaderSize+bundleGCMTagSize {
		return "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The asset bundle file exceeds %d MiB; read refused", maxBundleFileBytes>>20))
	}
	plaintext, err := decodeBundleContainer(data, opts.Password)
	if err != nil {
		return "", err
	}
	if len(plaintext) > maxBundleFileBytes {
		return "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The asset bundle content exceeds %d MiB; read refused", maxBundleFileBytes>>20))
	}
	return string(plaintext), nil
}

func (s *Service) WriteBundleFileWithOptions(_ context.Context, path string, content string, opts BundleWriteOptions) (*BundleWriteResult, error) {
	if err := s.requireDesktop(); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The asset bundle path is empty"))
	}
	if len(content) > maxBundleFileBytes {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The asset bundle content exceeds %d MiB; write refused", maxBundleFileBytes>>20))
	}
	data, err := encodeBundleContainer([]byte(content), opts.Password)
	if err != nil {
		return nil, err
	}
	if resolved, ok, err := mobileDownloadPath(trimmed); err != nil {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Unable to write the asset bundle file: %v", err))
	} else if ok {
		trimmed = resolved
	}
	if err := os.WriteFile(trimmed, data, 0o600); err != nil {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Unable to write the asset bundle file: %v", err))
	}
	if err := os.Chmod(trimmed, 0o600); err != nil {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Unable to set permissions on the asset bundle file: %v", err))
	}
	return &BundleWriteResult{Encrypted: opts.Password != ""}, nil
}

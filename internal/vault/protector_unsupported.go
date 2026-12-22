//go:build !windows && (!darwin || ios)

package vault

import (
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const systemProtectionAvailable = false

func systemProtect([]byte) ([]byte, error) {
	return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Unsupported operation: system-level passwordless protection is supported only on Windows / macOS"))
}

func systemUnprotect([]byte) ([]byte, error) {
	return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("Unsupported operation: system-level passwordless protection is supported only on Windows / macOS"))
}

// systemDiscard is a no-op: the protected blob is not kept in external storage.
func systemDiscard([]byte) error { return nil }

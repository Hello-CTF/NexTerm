//go:build windows

package vault

import (
	"runtime"
	"unsafe"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"golang.org/x/sys/windows"
)

const systemProtectionAvailable = true

func systemProtect(data []byte) ([]byte, error) {
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var output windows.DataBlob
	if err := windows.CryptProtectData(&input, nil, nil, 0, nil, 0, &output); err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.Sprintf("Encryption error: DPAPI protect failed: %s", err.Error()), err)
	}
	runtime.KeepAlive(data)
	defer func() { _, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(output.Data))) }()
	result := append([]byte(nil), unsafe.Slice(output.Data, output.Size)...)
	return result, nil
}

func systemUnprotect(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, ipc.NewError(ipc.CodeCrypto, msg.T("Encryption error: the DPAPI envelope is empty"))
	}
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var output windows.DataBlob
	if err := windows.CryptUnprotectData(&input, nil, nil, 0, nil, 0, &output); err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.Sprintf("Encryption error: DPAPI unprotect failed: %s", err.Error()), err)
	}
	runtime.KeepAlive(data)
	defer func() { _, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(output.Data))) }()
	result := append([]byte(nil), unsafe.Slice(output.Data, output.Size)...)
	return result, nil
}

// systemDiscard is a no-op: the protected blob is not kept in external storage.
func systemDiscard([]byte) error { return nil }

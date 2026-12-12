package winrm

import (
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/platform/psquote"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const MaxWriteBytes = 48 * 1024

func quoteLiteral(value string) string {
	return psquote.Quote(value)
}

func resolvePath(path string) string {
	return "$__nextermProvider=$null; $__nextermDrive=$null; $__nextermPath=$ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath(" + quoteLiteral(path) + ", [ref]$__nextermProvider, [ref]$__nextermDrive); if ($__nextermProvider.Name -ne 'FileSystem') { throw 'Path must use the FileSystem provider' }; "
}

func (f *FileSystem) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 {
		return nil, fmt.Errorf("read limit must not be negative")
	}
	script := "$ErrorActionPreference='Stop'; " + resolvePath(path) + fmt.Sprintf("$f=Get-Item -LiteralPath $__nextermPath; if ($f.PSIsContainer) { throw 'Path is a directory' }; if ($f.Length -gt %d) { throw 'File exceeds read limit' }; [Convert]::ToBase64String([IO.File]::ReadAllBytes($f.FullName))", maxBytes)
	output, err := f.execute(ctx, script)
	if err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(output)
	if err != nil {
		return nil, fmt.Errorf("decode WinRM file content: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds read limit (%d > %d bytes)", len(data), maxBytes)
	}
	return data, nil
}

// ReadRange returns up to maxBytes from offset plus the file's total size. The script prints "<size>:<base64>" so one
// round trip carries both.
func (f *FileSystem) ReadRange(ctx context.Context, path string, offset, maxBytes int64) ([]byte, int64, error) {
	if offset < 0 {
		return nil, 0, fmt.Errorf("read offset must not be negative")
	}
	if maxBytes <= 0 {
		return nil, 0, fmt.Errorf("maximum read size must be positive")
	}
	script := "$ErrorActionPreference='Stop'; " + resolvePath(path) + fmt.Sprintf("$f=Get-Item -LiteralPath $__nextermPath; if ($f.PSIsContainer) { throw 'Path is a directory' }; "+
		"$s=[IO.File]::Open($f.FullName,[IO.FileMode]::Open,[IO.FileAccess]::Read,[IO.FileShare]::ReadWrite); try { $n=$s.Length; $b=New-Object byte[] 0; "+
		"if (%d -lt $n) { [void]$s.Seek(%d,[IO.SeekOrigin]::Begin); $b=New-Object byte[] ([int][Math]::Min([int64]%d,$n-%d)); $r=0; while ($r -lt $b.Length) { $k=$s.Read($b,$r,$b.Length-$r); if ($k -le 0) { break }; $r+=$k }; if ($r -lt $b.Length) { [Array]::Resize([ref]$b,$r) } }; "+
		"[string]$n+':'+[Convert]::ToBase64String($b) } finally { $s.Dispose() }", offset, offset, maxBytes, offset)
	output, err := f.execute(ctx, script)
	if err != nil {
		return nil, 0, err
	}
	sizeText, encoded, ok := strings.Cut(output, ":")
	if !ok {
		return nil, 0, fmt.Errorf("unexpected WinRM range response")
	}
	size, err := strconv.ParseInt(sizeText, 10, 64)
	if err != nil || size < 0 {
		return nil, 0, fmt.Errorf("parse WinRM file size %q", sizeText)
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, 0, fmt.Errorf("decode WinRM file content: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, 0, fmt.Errorf("WinRM range read returned %d bytes, more than %d", len(data), maxBytes)
	}
	return data, size, nil
}

func (f *FileSystem) WriteFile(ctx context.Context, path string, data []byte, backup bool) error {
	if len(data) > MaxWriteBytes {
		return fmt.Errorf("WinRM write limit is %d bytes, got %d", MaxWriteBytes, len(data))
	}
	backupClause := ""
	if backup {
		backupClause = "if (Test-Path -LiteralPath $__nextermPath) { $__nextermBackup=$__nextermPath+'" + BackupSuffix + "'; Copy-Item -LiteralPath $__nextermPath -Destination $__nextermBackup -Force }; "
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	script := "$ErrorActionPreference='Stop'; " + resolvePath(path) + backupClause + "[IO.File]::WriteAllBytes($__nextermPath, [Convert]::FromBase64String('" + encoded + "'))"
	_, err := f.execute(ctx, script)
	return err
}

// CreateFile creates an empty file with FileMode.CreateNew, which the OS refuses atomically when the path exists.
func (f *FileSystem) CreateFile(ctx context.Context, path string) error {
	script := "$ErrorActionPreference='Stop'; " + resolvePath(path) +
		"if (Test-Path -LiteralPath $__nextermPath) { 'exists' } else { " +
		"try { [IO.File]::Open($__nextermPath,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::None).Close(); 'created' } " +
		"catch [IO.IOException] { if (Test-Path -LiteralPath $__nextermPath) { 'exists' } else { throw } } }"
	output, err := f.execute(ctx, script)
	if err != nil {
		return err
	}
	switch output {
	case "created":
		return nil
	case "exists":
		return fmt.Errorf("WinRM create %s: %w", path, fs.ErrExist)
	default:
		return fmt.Errorf("unexpected WinRM create response %q", output)
	}
}

func (f *FileSystem) OpenRead(ctx context.Context, _ string) (base.RemoteReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%w: WinRM streaming reads are unavailable; use ReadFile", base.ErrUnsupported)
}

func (f *FileSystem) OpenWrite(ctx context.Context, _ string, _ bool) (base.RemoteWriter, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%w: WinRM streaming writes are unavailable; use WriteFile with at most %d bytes", base.ErrUnsupported, MaxWriteBytes)
}

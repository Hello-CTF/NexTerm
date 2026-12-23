package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"path"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/deviceproto"
	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/fs/transfer"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const archiveExecTimeout = 10 * time.Minute

// How long a short lookup waits for the host. A host whose directory holds a dead mount, or shows a permission prompt
// nobody answers, never replies; a current server reports that itself after local.ReadStallTimeout, an older one stays
// silent. Transfers, checksums, archives and changes are not bounded here: they may run long, or are part of a transfer.
const (
	// answerTimeout bounds the silence of a host that answers at once or shows that it is still working.
	answerTimeout = fslocal.ReadStallTimeout + 5*time.Second
	// firstChunkTimeout bounds the silence before a listing's first byte. A current server sends an empty chunk at
	// once, an older one nothing until it has read the whole directory, which can rightly take long.
	firstChunkTimeout = 3 * time.Minute
	// connectTimeout is a last resort for opening the channel; its steps have shorter limits of their own.
	connectTimeout = 2 * time.Minute
)

// Options configures a FileSystem client.
type Options struct {
	// Dial opens the connection for one operation: a fleet bridge for a
	// device, a stream of the multiplexed exec channel for the helper.
	Dial func(ctx context.Context) (net.Conn, error)
	// Exec runs shell commands on the host for archives.
	Exec func(ctx context.Context, command string, options base.ExecOptions) (base.ExecResult, error)
	// Platform is the server's GOOS when known; empty means POSIX.
	Platform string
	// Channel names the channel for base.FileChannelReporter.
	Channel string
}

// FileSystem serves the base filesystem surface through one connection per
// operation; streaming operations and watches hold theirs until they end.
type FileSystem struct {
	dial     func(ctx context.Context) (net.Conn, error)
	exec     func(ctx context.Context, command string, options base.ExecOptions) (base.ExecResult, error)
	platform string
	channel  string
	// The limits are fields so tests can shorten them.
	answerTimeout, firstChunkTimeout, connectTimeout time.Duration
}

func NewFileSystem(options Options) *FileSystem {
	return &FileSystem{dial: options.Dial, exec: options.Exec, platform: options.Platform, channel: options.Channel,
		answerTimeout: answerTimeout, firstChunkTimeout: firstChunkTimeout, connectTimeout: connectTimeout}
}

// FileChannel names the channel serving this file system.
func (f *FileSystem) FileChannel() string {
	return f.channel
}

// capabilities derives the filesystem surface from the server platform rather than the server's reply, so
// agents that predate capability reporting get the same answer.
func (f *FileSystem) capabilities() base.FileCapabilities {
	// Archives are packed and unpacked by the server in Go; servers that
	// predate it fall back to tar through the shell on POSIX hosts.
	return fslocal.Capabilities(f.platform)
}

// client dials one operation bridge; done releases it.
func (f *FileSystem) client(ctx context.Context) (*deviceproto.Client, func(), error) {
	conn, err := f.dial(ctx)
	if err != nil {
		return nil, nil, err
	}
	return deviceproto.NewClient(conn), func() { _ = conn.Close() }, nil
}

// progressConn reports every received byte, so a long answer that keeps arriving is not taken for a silent host.
type progressConn struct {
	net.Conn
	progress func()
}

func (c progressConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.progress()
	}
	return n, err
}

// lookup runs one read-only request and gives up with a *base.NoAnswerError once the connected host stays silent, for
// first before anything arrived and for answerTimeout after that; the connection is closed then.
func lookup[T any](ctx context.Context, f *FileSystem, first time.Duration, request func(context.Context, *deviceproto.Client) (T, error)) (T, error) {
	return base.AwaitPhases(ctx, f.connectTimeout, false, func(ctx context.Context, wait func(time.Duration)) (T, error) {
		var zero T
		conn, err := f.dial(ctx)
		if err != nil {
			return zero, err
		}
		defer func() { _ = conn.Close() }()
		wait(first)
		return request(ctx, deviceproto.NewClient(progressConn{Conn: conn, progress: func() { wait(f.answerTimeout) }}))
	})
}

func (f *FileSystem) Roots(ctx context.Context) (base.FileSystemRoots, error) {
	roots, err := lookup(ctx, f, f.answerTimeout, func(ctx context.Context, client *deviceproto.Client) (base.FileSystemRoots, error) {
		return client.Roots(ctx)
	})
	if err != nil {
		return base.FileSystemRoots{}, err
	}
	roots.Capabilities = f.capabilities()
	return roots, nil
}

func (f *FileSystem) List(ctx context.Context, path string) ([]base.FileEntry, error) {
	entries, err := lookup(ctx, f, f.firstChunkTimeout, func(ctx context.Context, client *deviceproto.Client) ([]base.FileEntry, error) {
		return client.List(ctx, path)
	})
	if f.platform != "windows" {
		// Agents that predate the hidden flag still follow the POSIX dot convention.
		for index := range entries {
			entries[index].Hidden = entries[index].Hidden || base.DotHidden(entries[index].Name)
		}
	}
	return entries, err
}

func (f *FileSystem) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	client, done, err := f.client(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return client.ReadFile(ctx, path, maxBytes)
}

// ReadRange mirrors the SSH filesystem's range probe used by the file editor.
func (f *FileSystem) ReadRange(ctx context.Context, path string, offset, maxBytes int64) ([]byte, int64, error) {
	client, done, err := f.client(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer done()
	return client.ReadRange(ctx, path, offset, maxBytes)
}

func (f *FileSystem) WriteFile(ctx context.Context, path string, data []byte, backup bool) error {
	client, done, err := f.client(ctx)
	if err != nil {
		return err
	}
	defer done()
	return client.WriteFile(ctx, path, data, backup)
}

// CreateFile creates an empty file exclusively. An agent that predates FrameCreateFile rejects the frame, which is
// reported as unsupported so the caller never falls back to a truncating write.
func (f *FileSystem) CreateFile(ctx context.Context, path string) error {
	client, done, err := f.client(ctx)
	if err != nil {
		return err
	}
	defer done()
	err = client.CreateFile(ctx, path)
	// Never fall back to a truncating write: an old server cannot create safely.
	return f.unsupportedRequest(err, msg.T("creating files safely (without overwriting a file of the same name)"))
}

func (f *FileSystem) Mkdir(ctx context.Context, path string) error {
	client, done, err := f.client(ctx)
	if err != nil {
		return err
	}
	defer done()
	return client.Mkdir(ctx, path)
}

func (f *FileSystem) Rename(ctx context.Context, from, to string) error {
	client, done, err := f.client(ctx)
	if err != nil {
		return err
	}
	defer done()
	return client.Rename(ctx, from, to)
}

func (f *FileSystem) Delete(ctx context.Context, path string, isDir bool) error {
	client, done, err := f.client(ctx)
	if err != nil {
		return err
	}
	defer done()
	return client.Delete(ctx, path, isDir)
}

func (f *FileSystem) Chmod(ctx context.Context, path string, mode fs.FileMode) error {
	client, done, err := f.client(ctx)
	if err != nil {
		return err
	}
	defer done()
	return client.Chmod(ctx, path, mode)
}

func (f *FileSystem) Checksum(ctx context.Context, path, algorithm string) (string, error) {
	client, done, err := f.client(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	return client.Checksum(ctx, path, algorithm)
}

// PrefixChecksum computes the SHA-256 of a file on the host when length covers all of it; the protocol has no request
// for a part of a file.
func (f *FileSystem) PrefixChecksum(ctx context.Context, path string, length int64) (string, error) {
	size, err := f.Size(ctx, path)
	if err != nil {
		return "", err
	}
	if size != length {
		return "", base.ErrUnsupported
	}
	return f.Checksum(ctx, path, "sha256")
}

func (f *FileSystem) Exists(ctx context.Context, path string) (bool, error) {
	if _, err := f.Size(ctx, path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (f *FileSystem) Size(ctx context.Context, path string) (int64, error) {
	return lookup(ctx, f, f.answerTimeout, func(ctx context.Context, client *deviceproto.Client) (int64, error) {
		return client.Stat(ctx, path)
	})
}

func (f *FileSystem) OpenRead(ctx context.Context, path string) (base.RemoteReader, error) {
	conn, err := f.dial(ctx)
	if err != nil {
		return nil, err
	}
	return deviceproto.NewClient(conn).OpenRead(ctx, path)
}

func (f *FileSystem) OpenWrite(ctx context.Context, path string, appendMode bool) (base.RemoteWriter, error) {
	conn, err := f.dial(ctx)
	if err != nil {
		return nil, err
	}
	return deviceproto.NewClient(conn).OpenWrite(ctx, path, appendMode)
}

// Extract unpacks a tar archive into its own directory through the device
// shell (agents are linux/darwin, so POSIX sh and tar are present) and
// returns that directory; a non-zero tar exit surfaces its stderr.
func (f *FileSystem) extractWithShell(ctx context.Context, archivePath string) (string, error) {
	if archivePath == "" || strings.ContainsRune(archivePath, 0) {
		return "", fmt.Errorf("archive path is empty or contains NUL")
	}
	dir := path.Dir(archivePath)
	command := "tar -xf " + shellQuoteHome(archivePath) + " -C " + shellQuoteHome(dir)
	result, err := f.exec(ctx, command, base.ExecOptions{Timeout: archiveExecTimeout})
	if err != nil {
		return "", fmt.Errorf("extract device archive: %w", err)
	}
	if result.ExitCode == nil {
		return "", fmt.Errorf("extract device archive: %w", base.ErrExitStatusMissing)
	}
	if *result.ExitCode != 0 {
		message := strings.TrimSpace(result.Stderr + result.Stdout)
		return "", fmt.Errorf("extract device archive: remote command exited %d: %s", *result.ExitCode, message)
	}
	if result.Truncated {
		return "", fmt.Errorf("extract device archive: command output exceeded safety limit")
	}
	return dir, nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// shellQuoteHome expands a leading ~ through the shell's $HOME; a quoted tilde
// is never expanded, so the home prefix stays unquoted and adjacent to the
// quoted remainder.
func shellQuoteHome(path string) string {
	if path == "~" {
		return `"$HOME"`
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return `"$HOME"` + shellQuote("/"+rest)
	}
	return shellQuote(path)
}

// PackDownload tars a directory through the device shell into a random temp
// archive, downloads it through the regular transfer path, and removes the
// temp archive on both success and failure.
func (f *FileSystem) packDownloadWithShell(ctx context.Context, remotePath, localPath string, options transfer.Options) (int64, error) {
	parent, name, err := splitArchivePath(remotePath)
	if err != nil {
		return 0, err
	}
	var random [12]byte
	_, _ = rand.Read(random[:])
	temporary := "/tmp/nexterm-pack-" + hex.EncodeToString(random[:]) + ".tar.gz"
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = f.Delete(cleanupCtx, temporary, false)
	}()
	command := "umask 077 && tar -czf " + shellQuote(temporary) + " -C " + shellQuoteHome(parent) + " -- " + shellQuote(shellOperand(name))
	result, err := f.exec(ctx, command, base.ExecOptions{Timeout: archiveExecTimeout})
	if err != nil {
		return 0, fmt.Errorf("create device archive: %w", err)
	}
	if result.ExitCode == nil {
		return 0, fmt.Errorf("create device archive: %w", base.ErrExitStatusMissing)
	}
	if *result.ExitCode != 0 {
		message := strings.TrimSpace(result.Stderr + result.Stdout)
		return 0, fmt.Errorf("create device archive: remote command exited %d: %s", *result.ExitCode, message)
	}
	if result.Truncated {
		return 0, fmt.Errorf("create device archive: command output exceeded safety limit")
	}
	return fslocal.Download(ctx, f, temporary, localPath, fslocal.TransferOptions{
		MaxBytes: options.MaxBytes,
		Progress: func(progress fslocal.Progress) {
			if options.Progress != nil {
				options.Progress(transfer.Progress{Transferred: progress.Transferred, Total: progress.Total, Done: progress.Done})
			}
		},
	})
}

// splitArchivePath decomposes a pack source into a -C parent and an operand
// name; a ~ prefix is kept literal for later shell expansion by shellQuoteHome.
func splitArchivePath(remotePath string) (string, string, error) {
	if remotePath == "" || strings.ContainsRune(remotePath, 0) {
		return "", "", fmt.Errorf("remote path is empty or contains NUL")
	}
	cleaned := path.Clean(remotePath)
	if cleaned == "/" || cleaned == "~" {
		return cleaned, ".", nil
	}
	parent, name := path.Split(cleaned)
	if parent == "" {
		parent = "."
	} else {
		parent = strings.TrimSuffix(parent, "/")
		if parent == "" {
			parent = "/"
		}
	}
	if name == "" {
		return "", "", fmt.Errorf("remote path has no file name")
	}
	return parent, name, nil
}

func shellOperand(value string) string {
	if strings.HasPrefix(value, "-") {
		return "./" + value
	}
	return value
}

var (
	_ base.FileSystem          = (*FileSystem)(nil)
	_ base.FileCreator         = (*FileSystem)(nil)
	_ base.FileWatcher         = (*FileSystem)(nil)
	_ base.FileChannelReporter = (*FileSystem)(nil)
)

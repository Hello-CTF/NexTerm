package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fs/chunked"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const transferChunkSize = 256 * 1024

type Progress struct {
	TaskID      string `json:"taskId"`
	Transferred int64  `json:"transferred"`
	Total       int64  `json:"total"`
	Done        bool   `json:"done"`
	Error       string `json:"error,omitempty"`
}

type TransferOptions struct {
	// Resume continues what an earlier attempt left in Partial; without that the transfer starts from the beginning.
	Resume           bool
	TaskID           string
	ProgressInterval time.Duration
	Progress         func(Progress)
	// MaxBytes caps the size of a downloaded file; zero means unlimited. Download writes at most the size the
	// source reports, so a source larger than the cap is refused before anything is written.
	MaxBytes int64
	// Partial connects the attempts of one transfer. Without it an interrupted upload leaves nothing behind and a
	// download writes straight to its target.
	Partial *Partial
}

type localPathMapper interface {
	LocalPath(path string) string
}

type currentSizer interface {
	CurrentSize() (int64, error)
}

func Upload(ctx context.Context, localPath string, destination base.FileSystem, remotePath string, options TransferOptions) (transferred int64, err error) {
	var total int64
	defer func() {
		if err != nil && ctx.Err() == nil {
			reportTransferFailure(options, transferred, total, err)
		}
	}()
	if mapped, ok := destination.(localPathMapper); ok {
		if err := rejectSameFile(localPath, mapped.LocalPath(remotePath)); err != nil {
			return 0, err
		}
	}
	source, err := os.Open(localPath)
	if err != nil {
		return 0, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("upload source %s is not a regular file", localPath)
	}
	total = info.Size()
	identity := sourceIdentity{size: total, modTime: info.ModTime()}
	partial := options.Partial
	if partial == nil {
		partial = &Partial{}
	}
	var offset int64
	if partial.path != "" {
		if options.Resume && partial.source.same(identity) {
			offset, err = resumableUploadBytes(ctx, source, destination, partial.path, total)
			if err != nil {
				return partial.arrived, err
			}
		}
		if offset == 0 {
			removeStagedUpload(ctx, destination, partial.path)
			partial.path = ""
		}
	}
	if _, err := source.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	writePath := partial.path
	if writePath == "" {
		writePath = chunked.StagingPath(remotePath, ids.New(), "commit")
	}
	finished := false
	defer func() {
		switch {
		case finished:
			partial.path = ""
		case options.Partial != nil && ctx.Err() == nil && transferred >= resumableBytes:
			partial.path, partial.source, partial.arrived = writePath, identity, transferred
		default:
			partial.path = ""
			removeStagedUpload(ctx, destination, writePath)
		}
	}()
	target, err := openStagedUpload(ctx, destination, remotePath, writePath, offset)
	if err != nil {
		return offset, err
	}
	transferred, err = finishTransfer(ctx, source, target, offset, total, options)
	if err != nil {
		return transferred, err
	}
	if err := ctx.Err(); err != nil {
		return transferred, err
	}
	if offset > 0 {
		current, err := source.Stat()
		if err != nil {
			return transferred, err
		}
		if !identity.same(sourceIdentity{size: current.Size(), modTime: current.ModTime()}) {
			return transferred, errSourceChanged
		}
	}
	mode, err := chunked.TargetMode(ctx, destination, remotePath)
	if err != nil {
		return transferred, err
	}
	// The staged file was created with the default mode, so only a different one costs a request.
	if mode != chunked.DefaultUploadMode {
		if err := destination.Chmod(ctx, writePath, mode); err != nil && !errors.Is(err, base.ErrUnsupported) {
			return transferred, err
		}
	}
	if err := chunked.AtomicRename(ctx, destination, writePath, remotePath); err != nil {
		return transferred, err
	}
	finished = true
	reportTransferProgress(options, transferred, total, true)
	return transferred, nil
}

// openStagedUpload opens the staging file of an upload. The parent folder exists nearly always, so it is looked for
// and created only after the first attempt failed.
func openStagedUpload(ctx context.Context, destination base.FileSystem, remotePath, writePath string, offset int64) (base.RemoteWriter, error) {
	if offset > 0 {
		if opener, ok := destination.(offsetWriter); ok {
			return opener.OpenWriteAt(ctx, writePath, offset)
		}
		target, err := destination.OpenWrite(ctx, writePath, true)
		if err != nil {
			return nil, err
		}
		if err := verifyResumeOffset(target, offset); err != nil {
			_ = target.Close()
			return nil, err
		}
		return target, nil
	}
	target, err := destination.OpenWrite(ctx, writePath, false)
	if err == nil || ctx.Err() != nil {
		return target, err
	}
	if _, err := ensureRemoteDirs(ctx, destination, parentDir(remotePath)); err != nil {
		return nil, err
	}
	// Also when the folder exists by now: an upload next to this one may have created it in between.
	return destination.OpenWrite(ctx, writePath, false)
}

func removeStagedUpload(ctx context.Context, destination base.FileSystem, path string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = destination.Delete(cleanupCtx, path, false)
}

// EnsureRemoteDir creates the full chain for a remote directory path with
// single-level Mkdir calls. An existing directory is a no-op; a file occupying
// the target or any parent component keeps its Mkdir failure.
func EnsureRemoteDir(ctx context.Context, destination base.FileSystem, dir string) error {
	if dir == "" {
		return fmt.Errorf("remote directory path is empty")
	}
	trimmed := strings.TrimRight(dir, base.PathSeparators(dir))
	if trimmed == "" {
		return nil
	}
	existed, err := ensureRemoteDirs(ctx, destination, trimmed)
	if err != nil {
		return err
	}
	if !existed {
		return nil
	}
	return verifyRemoteDir(ctx, destination, trimmed)
}

func ensureRemoteDirs(ctx context.Context, destination base.FileSystem, dir string) (bool, error) {
	var missing []string
	for current := dir; current != ""; current = parentDir(current) {
		exists, err := destination.Exists(ctx, current)
		if err != nil {
			return false, err
		}
		if exists {
			break
		}
		missing = append(missing, current)
	}
	for index := len(missing) - 1; index >= 0; index-- {
		component := missing[index]
		if err := destination.Mkdir(ctx, component); err != nil {
			if exists, statErr := destination.Exists(ctx, component); statErr == nil && exists {
				continue
			}
			return false, err
		}
	}
	return dir != "" && len(missing) == 0, nil
}

func verifyRemoteDir(ctx context.Context, destination base.FileSystem, dir string) error {
	parent := parentDir(dir)
	if parent == "" {
		parent = "."
	}
	entries, err := destination.List(ctx, parent)
	if err != nil {
		return err
	}
	name := dir[strings.LastIndexAny(dir, base.PathSeparators(dir))+1:]
	for _, entry := range entries {
		if entry.Name != name {
			continue
		}
		if entry.Kind == base.FileDirectory || entry.Kind == base.FileSymlink {
			return nil
		}
		return fmt.Errorf("remote path %s exists and is not a directory", dir)
	}
	return nil
}

func parentDir(remotePath string) string {
	separators := base.PathSeparators(remotePath)
	trimmed := strings.TrimRight(remotePath, separators)
	if trimmed == "" {
		return ""
	}
	index := strings.LastIndexAny(trimmed, separators)
	if index < 0 {
		return ""
	}
	if index == 0 || trimmed[index-1] == ':' {
		return trimmed[:index+1]
	}
	return trimmed[:index]
}

func Download(ctx context.Context, source base.FileSystem, remotePath, localPath string, options TransferOptions) (transferred int64, err error) {
	var total int64
	defer func() {
		if err != nil && ctx.Err() == nil {
			reportTransferFailure(options, transferred, total, err)
		}
	}()
	destination := New()
	targetPath := destination.LocalPath(localPath)
	if mapped, ok := source.(localPathMapper); ok {
		if err := rejectSameFile(mapped.LocalPath(remotePath), targetPath); err != nil {
			return 0, err
		}
	}
	partial := options.Partial
	if partial == nil {
		partial = &Partial{InPlace: true}
	}
	remote, err := source.OpenRead(ctx, remotePath)
	if err != nil {
		return partial.arrived, err
	}
	defer func() { _ = remote.Close() }()
	total = remote.Size()
	if total < 0 {
		return 0, fmt.Errorf("download source %s has a negative size", remotePath)
	}
	if options.MaxBytes > 0 && total > options.MaxBytes {
		return 0, base.ErrTransferTooLarge
	}
	var identity sourceIdentity
	if options.Partial != nil {
		if identity, err = identifySource(ctx, source, remotePath, remote); err != nil {
			return partial.arrived, err
		}
	}
	var offset int64
	if partial.path != "" {
		if options.Resume && partial.source.same(identity) {
			offset, err = resumableDownloadBytes(ctx, source, remotePath, remote, partial.path, total)
			if err != nil {
				return partial.arrived, err
			}
		}
		if offset == 0 {
			partial.discardLocal()
			// The comparison may have read from the source.
			_ = remote.Close()
			if remote, err = source.OpenRead(ctx, remotePath); err != nil {
				return 0, err
			}
			if remote.Size() != total {
				return 0, errSourceChanged
			}
		}
	}
	staging := localStaging{path: targetPath}
	if !partial.InPlace {
		staging = stageDownload(targetPath)
	}
	if partial.path != "" {
		staging.path = partial.path
	}
	writePath := staging.path
	finished := false
	defer func() {
		switch {
		case finished:
			partial.path = ""
		case options.Partial != nil && transferred >= resumableBytes && !identity.modTime.IsZero():
			partial.path, partial.source, partial.arrived = writePath, identity, transferred
		default:
			partial.path = ""
			if writePath != targetPath {
				_ = os.Remove(writePath)
			}
		}
	}()
	local, err := destination.OpenWrite(ctx, writePath, offset > 0)
	if err != nil && staging.target != "" && offset == 0 && errors.Is(err, os.ErrPermission) {
		// A folder that takes no new file may still hold a file that can be written.
		staging, writePath = localStaging{path: targetPath}, targetPath
		local, err = destination.OpenWrite(ctx, writePath, false)
	}
	if err != nil {
		return offset, err
	}
	if err := verifyResumeOffset(local, offset); err != nil {
		_ = local.Close()
		return offset, err
	}
	transferred, err = finishTransfer(ctx, remote, local, offset, total, options)
	if err != nil {
		return transferred, err
	}
	if offset > 0 {
		current, err := currentSource(ctx, source, remotePath)
		if err != nil {
			return transferred, err
		}
		if !identity.same(current) {
			return transferred, errSourceChanged
		}
	}
	if err := staging.commit(); err != nil {
		return transferred, err
	}
	finished = true
	reportTransferProgress(options, transferred, total, true)
	return transferred, nil
}

func verifyResumeOffset(target base.RemoteWriter, offset int64) error {
	sizer, ok := target.(currentSizer)
	if !ok {
		return nil
	}
	size, err := sizer.CurrentSize()
	if err != nil {
		return err
	}
	if size != offset {
		return fmt.Errorf("resume offset changed: got %d bytes, expected %d", size, offset)
	}
	return nil
}

func finishTransfer(ctx context.Context, source io.Reader, target base.RemoteWriter, offset, total int64, options TransferOptions) (transferred int64, err error) {
	closed := false
	defer func() {
		if !closed {
			_ = target.Close()
		}
	}()
	transferred = offset
	if offset < 0 || total < 0 || offset > total {
		return transferred, fmt.Errorf("invalid transfer bounds %d..%d", offset, total)
	}
	interval := options.ProgressInterval
	if interval == 0 {
		interval = 200 * time.Millisecond
	}
	lastReport := time.Now()
	advance := func(position int64) {
		if options.Progress != nil && interval > 0 && time.Since(lastReport) >= interval {
			reportTransferProgress(options, position, total, false)
			lastReport = time.Now()
		}
	}
	if handled, copied, err := pipelinedCopy(ctx, source, target, offset, total, advance); handled {
		transferred = copied
		if err != nil {
			return transferred, err
		}
		return transferred, syncAndClose(target, &closed)
	}
	buffer := make([]byte, transferChunkSize)
	for transferred < total {
		if err := ctx.Err(); err != nil {
			return transferred, err
		}
		remaining := total - transferred
		chunk := buffer
		if int64(len(chunk)) > remaining {
			chunk = chunk[:remaining]
		}
		n, readErr := source.Read(chunk)
		if n < 0 || n > len(chunk) {
			return transferred, fmt.Errorf("invalid read count %d", n)
		}
		if n > 0 {
			written, writeErr := writeAll(target, chunk[:n])
			transferred += written
			if writeErr != nil {
				return transferred, writeErr
			}
			advance(transferred)
		}
		if errors.Is(readErr, io.EOF) {
			if transferred < total {
				return transferred, io.ErrUnexpectedEOF
			}
			break
		}
		if readErr != nil {
			return transferred, readErr
		}
		if n == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	return transferred, syncAndClose(target, &closed)
}

func syncAndClose(target base.RemoteWriter, closed *bool) error {
	if err := target.Sync(); err != nil {
		return err
	}
	*closed = true
	return target.Close()
}

func reportTransferProgress(options TransferOptions, transferred, total int64, done bool) {
	if options.Progress != nil {
		options.Progress(Progress{TaskID: options.TaskID, Transferred: transferred, Total: total, Done: done})
	}
}

func reportTransferFailure(options TransferOptions, transferred, total int64, err error) {
	if options.Progress != nil && err != nil {
		options.Progress(Progress{TaskID: options.TaskID, Transferred: transferred, Total: total, Done: true, Error: err.Error()})
	}
}

func writeAll(writer io.Writer, data []byte) (int64, error) {
	var written int64
	for len(data) > 0 {
		n, err := writer.Write(data)
		if n < 0 || n > len(data) {
			return written, fmt.Errorf("invalid write count %d", n)
		}
		if n > 0 {
			written += int64(n)
			data = data[n:]
		}
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func rejectSameFile(sourcePath, targetPath string) error {
	source, err := os.Stat(sourcePath)
	if err != nil {
		return err
	}
	target, err := os.Stat(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if os.SameFile(source, target) {
		return fmt.Errorf("source and destination refer to the same file")
	}
	return nil
}

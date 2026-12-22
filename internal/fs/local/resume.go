package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fs/chunked"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// resumableBytes is the least an interrupted transfer keeps: less than this is sent again sooner than it is checked.
const resumableBytes = 1 << 20

var errSourceChanged = msg.New("The source file changed during the transfer; start it again")

// Partial remembers, between the attempts of one transfer, the file that holds what has arrived and the source it
// came from. Attempts that share one must not overlap.
type Partial struct {
	// InPlace writes a download straight to its target, for targets nobody looks at before the transfer ends.
	// Otherwise it collects in a hidden file beside the target, which it replaces once complete.
	InPlace bool

	path    string
	source  sourceIdentity
	arrived int64
}

// Path is the file an interrupted transfer left behind, on the side it was writing to; empty when there is none.
func (p *Partial) Path() string { return p.path }

func (p *Partial) discardLocal() {
	if !p.InPlace {
		_ = os.Remove(p.path)
	}
	p.path = ""
}

// sourceIdentity tells whether a source is still the one an earlier attempt read.
type sourceIdentity struct {
	size    int64
	modTime time.Time
}

func (s sourceIdentity) same(other sourceIdentity) bool {
	return !s.modTime.IsZero() && s.size == other.size && s.modTime.Equal(other.modTime)
}

// prefixChecksummer computes the SHA-256 of the first length bytes of a file where the file is, without moving them
// here. Any error means the caller has to compare the bytes itself.
type prefixChecksummer interface {
	PrefixChecksum(ctx context.Context, path string, length int64) (string, error)
}

// offsetWriter opens an existing file for writing at an offset, dropping what follows. Unlike an append writer it may
// keep many writes in flight.
type offsetWriter interface {
	OpenWriteAt(ctx context.Context, path string, offset int64) (base.RemoteWriter, error)
}

type modTimeReader interface {
	ModTime() time.Time
}

// identifySource describes the file behind reader. The modification time stays zero, which rules a resume out, when it
// is not known and the file is too small to look it up.
func identifySource(ctx context.Context, filesystem base.FileSystem, path string, reader base.RemoteReader) (sourceIdentity, error) {
	identity := sourceIdentity{size: reader.Size()}
	if known, ok := reader.(modTimeReader); ok {
		identity.modTime = known.ModTime()
		return identity, nil
	}
	if identity.size < resumableBytes {
		return identity, nil
	}
	entry, available := sourceEntry(ctx, filesystem, path)
	if err := ctx.Err(); err != nil {
		return identity, err
	}
	if available && entry.Size == identity.size {
		identity.modTime = entry.ModTime
	}
	return identity, nil
}

func currentSource(ctx context.Context, filesystem base.FileSystem, path string) (sourceIdentity, error) {
	reader, err := filesystem.OpenRead(ctx, path)
	if err != nil {
		return sourceIdentity{}, err
	}
	defer reader.Close()
	return identifySource(ctx, filesystem, path, reader)
}

// sourceEntry finds path in the listing of its folder. A symbolic link is not reported: its time says nothing about
// the file it points to.
func sourceEntry(ctx context.Context, filesystem base.FileSystem, path string) (base.FileEntry, bool) {
	parent := parentDir(path)
	if parent == "" {
		parent = "."
	}
	entries, err := filesystem.List(ctx, parent)
	if err != nil {
		return base.FileEntry{}, false
	}
	name := path[strings.LastIndexAny(path, base.PathSeparators(path))+1:]
	for _, entry := range entries {
		if entry.Name == name {
			return entry, entry.Kind == base.FileFile
		}
	}
	return base.FileEntry{}, false
}

// inFlightBytes is more than a writer with concurrent requests has on its way at a time. That much at the end of a
// broken off upload can have holes, and is sent again.
const inFlightBytes = 4 << 20

// resumableUploadBytes returns how much of source is already in the staged file, or zero when that is gone or holds
// something else. An append writer continues only at the end of the file, and leaves no holes.
func resumableUploadBytes(ctx context.Context, source io.ReadSeeker, destination base.FileSystem, staged string, total int64) (int64, error) {
	size, err := destination.Size(ctx, staged)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if _, ok := destination.(offsetWriter); ok {
		size -= inFlightBytes
	}
	if size <= 0 || size > total {
		return 0, nil
	}
	if same, known, err := sameChecksum(ctx, destination, staged, source, size); err != nil {
		return 0, err
	} else if known {
		return resumeIf(same, size), nil
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	existing, err := destination.OpenRead(ctx, staged)
	if err != nil {
		return 0, err
	}
	defer existing.Close()
	same, err := samePrefix(ctx, source, existing, size)
	return resumeIf(same, size), err
}

// resumableDownloadBytes returns how much of the source the local file already holds, leaving remote at that offset, or
// zero when the file is gone or holds something else; remote is then anywhere.
func resumableDownloadBytes(ctx context.Context, source base.FileSystem, remotePath string, remote base.RemoteReader, staged string, total int64) (int64, error) {
	file, err := os.Open(staged)
	if err != nil {
		return 0, nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > total {
		return 0, nil
	}
	size := info.Size()
	if seeker, ok := remote.(io.Seeker); ok {
		same, known, err := sameChecksum(ctx, source, remotePath, file, size)
		if err != nil {
			return 0, err
		}
		if known {
			if !same {
				return 0, nil
			}
			_, err := seeker.Seek(size, io.SeekStart)
			return size, err
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
	}
	same, err := samePrefix(ctx, remote, file, size)
	return resumeIf(same, size), err
}

func resumeIf(same bool, size int64) int64 {
	if same {
		return size
	}
	return 0
}

// sameChecksum compares the first size bytes of a remote file with local ones by checksum. known is false when the
// remote side cannot compute it.
func sameChecksum(ctx context.Context, filesystem base.FileSystem, remotePath string, local io.Reader, size int64) (same, known bool, err error) {
	provider, ok := filesystem.(prefixChecksummer)
	if !ok {
		return false, false, nil
	}
	sum, err := provider.PrefixChecksum(ctx, remotePath, size)
	if err != nil {
		return false, false, ctx.Err()
	}
	digest := sha256.New()
	reader := &boundedReader{ctx: ctx, reader: local, limit: size, advance: func(int64) {}}
	if _, err := io.CopyBuffer(digest, reader, make([]byte, transferChunkSize)); err != nil {
		return false, false, err
	}
	return strings.EqualFold(sum, hex.EncodeToString(digest.Sum(nil))), true, nil
}

// samePrefix reads size bytes from both sides and reports whether they are equal.
func samePrefix(ctx context.Context, left, right io.Reader, size int64) (bool, error) {
	leftBuffer := make([]byte, transferChunkSize)
	rightBuffer := make([]byte, transferChunkSize)
	for remaining := size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		length := min(remaining, transferChunkSize)
		for _, side := range []struct {
			reader io.Reader
			buffer []byte
		}{{left, leftBuffer}, {right, rightBuffer}} {
			if _, err := io.ReadFull(side.reader, side.buffer[:length]); err != nil {
				if errors.Is(err, io.EOF) {
					err = io.ErrUnexpectedEOF
				}
				return false, err
			}
		}
		if !bytes.Equal(leftBuffer[:length], rightBuffer[:length]) {
			return false, nil
		}
		remaining -= length
	}
	return true, ctx.Err()
}

// localStaging is where a download collects before it replaces target; target is empty when it writes in place.
type localStaging struct {
	path   string
	target string
	mode   os.FileMode
}

// stageDownload plans a hidden file beside the target. Links are followed as a plain write would follow them, and a
// target that is no regular file (a device, a folder, a dangling link) is written, or refused, in place.
func stageDownload(target string) localStaging {
	inPlace := localStaging{path: target}
	info, err := os.Lstat(target)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			return inPlace
		}
		target = resolved
		info, err = os.Lstat(target)
		if err != nil {
			return inPlace
		}
	}
	staging := localStaging{path: chunked.StagingPath(target, ids.New(), "commit"), target: target}
	if err == nil {
		if !info.Mode().IsRegular() {
			return inPlace
		}
		staging.mode = info.Mode().Perm()
	}
	return staging
}

func (s localStaging) commit() error {
	if s.target == "" {
		return nil
	}
	if s.mode != 0 {
		if err := os.Chmod(s.path, s.mode); err != nil {
			return err
		}
	}
	return replaceFile(s.path, s.target)
}

// ReplaceFile runs write on a hidden file beside target and puts it in the place of target once write succeeded; what
// target held stays untouched until then.
func ReplaceFile(target string, write func(path string) error) error {
	staging := stageDownload(target)
	if err := write(staging.path); err != nil {
		if staging.target != "" {
			_ = os.Remove(staging.path)
		}
		return err
	}
	if err := staging.commit(); err != nil {
		_ = os.Remove(staging.path)
		return err
	}
	return nil
}

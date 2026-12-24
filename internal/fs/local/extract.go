package local

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ulikunitz/xz"

	"github.com/Hello-CTF/NexTerm/internal/fs/transfer"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// ErrUnsafeArchive reports an archive entry that would land outside the
// extraction directory or that extraction refuses, such as a hard link.
var ErrUnsafeArchive = errors.New("archive entry is unsafe to extract")

// Extract unpacks an archive next to it, into a directory named after it
// without the extension, like the remote tar and unzip commands do. Entries
// never land outside that directory: absolute paths, ".." segments, hard links
// and writes through a symbolic link are refused, and os.Root keeps every
// write inside even when another program swaps a directory for a link
// meanwhile. An .xz file the decoder cannot read, such as one with a filter
// for programs, reports base.ErrUnsupported.
func (f *FileSystem) Extract(ctx context.Context, archivePath string) (string, error) {
	source := real(archivePath)
	name := filepath.Base(source)
	baseName := transfer.StripArchiveExtension(name)
	if baseName == "" || baseName == "." || baseName == ".." || baseName == name {
		return "", fmt.Errorf("unsupported archive format %q", name)
	}
	target := filepath.Join(filepath.Dir(source), baseName)
	resultPath := path.Join(path.Dir(filepath.ToSlash(archivePath)), baseName)
	if strings.Contains(archivePath, `\`) {
		resultPath = filepath.Join(filepath.Dir(archivePath), baseName)
	}
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".zip") {
		return resultPath, extractInto(target, func(root *os.Root) error { return extractZip(ctx, source, root) })
	}
	file, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer file.Close()
	var reader io.Reader = file
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		compressed, err := gzip.NewReader(file)
		if err != nil {
			return "", err
		}
		defer compressed.Close()
		reader = compressed
	case strings.HasSuffix(lower, ".tar.bz2"), strings.HasSuffix(lower, ".tbz2"), strings.HasSuffix(lower, ".tbz"):
		reader = bzip2.NewReader(file)
	case strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"):
		info, err := file.Stat()
		if err != nil {
			return "", err
		}
		if reader, err = newXZReader(file, maxXZOutput(info.Size())); err != nil {
			return "", err
		}
	case strings.HasSuffix(lower, ".tar"):
	default:
		return "", fmt.Errorf("%w: %s", base.ErrUnsupported, name)
	}
	return resultPath, extractInto(target, func(root *os.Root) error { return extractTar(ctx, tar.NewReader(reader), root) })
}

func extractInto(target string, extract func(*os.Root) error) error {
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer root.Close()
	return extract(root)
}

func extractTar(ctx context.Context, archive *tar.Reader, root *os.Root) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		destination, err := extractionPath(header.Name)
		if err != nil {
			return err
		}
		if destination == "" {
			continue
		}
		mode := fs.FileMode(header.Mode).Perm()
		switch header.Typeflag {
		case tar.TypeDir:
			if err := mkdirInside(root, destination, mode|0o700); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := writeInside(root, destination, mode, archive); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := symlinkInside(root, destination, header.Linkname); err != nil {
				return err
			}
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
		default:
			return fmt.Errorf("%w: %s (type %c)", ErrUnsafeArchive, header.Name, header.Typeflag)
		}
	}
}

func extractZip(ctx context.Context, source string, root *os.Root) error {
	archive, err := zip.OpenReader(source)
	if err != nil {
		return err
	}
	defer archive.Close()
	for _, entry := range archive.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		destination, err := extractionPath(entry.Name)
		if err != nil {
			return err
		}
		if destination == "" {
			continue
		}
		mode := entry.Mode()
		switch {
		case mode.IsDir():
			if err := mkdirInside(root, destination, mode.Perm()|0o700); err != nil {
				return err
			}
		case mode&fs.ModeSymlink != 0:
			reader, err := entry.Open()
			if err != nil {
				return err
			}
			link, err := io.ReadAll(io.LimitReader(reader, 4096))
			_ = reader.Close()
			if err != nil {
				return err
			}
			if err := symlinkInside(root, destination, string(link)); err != nil {
				return err
			}
		case mode.IsRegular():
			reader, err := entry.Open()
			if err != nil {
				return err
			}
			err = writeInside(root, destination, mode.Perm(), reader)
			_ = reader.Close()
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: %s", ErrUnsafeArchive, entry.Name)
		}
	}
	return nil
}

// extractionPath maps an entry name to a path below the extraction directory,
// refusing absolute names and names that climb out of it; the archive's root
// entry maps to "".
func extractionPath(name string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	if strings.HasPrefix(name, "/") || filepath.IsAbs(name) || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("%w: absolute path %s", ErrUnsafeArchive, name)
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." {
			return "", fmt.Errorf("%w: %s climbs out of the target", ErrUnsafeArchive, name)
		}
	}
	cleaned := path.Clean(name)
	if cleaned == "." {
		return "", nil
	}
	return filepath.FromSlash(cleaned), nil
}

// checkParents refuses a destination whose parent directories include a
// symbolic link, so an entry cannot write through a link the archive created
// earlier.
func checkParents(root *os.Root, destination string) error {
	parent := filepath.Dir(destination)
	if parent == "." {
		return nil
	}
	current := ""
	for _, segment := range strings.Split(parent, string(filepath.Separator)) {
		current = filepath.Join(current, segment)
		info, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s goes through a symbolic link", ErrUnsafeArchive, destination)
		}
	}
	return nil
}

func isSymlink(root *os.Root, name string) bool {
	info, err := root.Lstat(name)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

func mkdirInside(root *os.Root, destination string, mode fs.FileMode) error {
	if destination == "." {
		return nil
	}
	if err := checkParents(root, destination); err != nil {
		return err
	}
	if isSymlink(root, destination) {
		return fmt.Errorf("%w: %s is a symbolic link", ErrUnsafeArchive, destination)
	}
	return root.MkdirAll(destination, mode)
}

func writeInside(root *os.Root, destination string, mode fs.FileMode, data io.Reader) error {
	if err := mkdirInside(root, filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	if isSymlink(root, destination) {
		// Replace the link itself, never the file it points to.
		if err := root.Remove(destination); err != nil {
			return err
		}
	}
	file, err := root.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode|0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, data)
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// symlinkInside creates a link only when its target stays inside the
// extraction directory: os.Root refuses to follow a link that leads out, but
// lets it be created.
func symlinkInside(root *os.Root, destination, link string) error {
	if err := mkdirInside(root, filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	absolute := filepath.IsAbs(link) || filepath.VolumeName(link) != "" || link != "" && os.IsPathSeparator(link[0])
	if absolute || !filepath.IsLocal(filepath.Join(filepath.Dir(destination), link)) {
		return fmt.Errorf("%w: link %s points outside the target", ErrUnsafeArchive, destination)
	}
	if _, err := root.Lstat(destination); err == nil {
		if err := root.Remove(destination); err != nil {
			return err
		}
	}
	return root.Symlink(link, destination)
}

const (
	// A small .xz file can unpack to thousands of times its size. An archive may always unpack to xzFreeOutput, and a
	// larger one to xzMaxRatio times its size, the most that gzip can reach.
	xzFreeOutput = 1 << 30
	xzMaxRatio   = 1032
)

func maxXZOutput(compressed int64) int64 {
	return max(xzFreeOutput, min(compressed, math.MaxInt64/xzMaxRatio)*xzMaxRatio)
}

// xzReader limits what an .xz file unpacks to.
type xzReader struct {
	source *xz.Reader
	limit  int64
	read   int64
}

func newXZReader(file io.Reader, limit int64) (io.Reader, error) {
	// The decoder reads single bytes.
	source, err := xz.NewReader(bufio.NewReaderSize(file, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", base.ErrUnsupported, err)
	}
	return &xzReader{source: source, limit: limit}, nil
}

func (r *xzReader) Read(p []byte) (int, error) {
	count, err := r.source.Read(p)
	if r.read == 0 && count == 0 && err != nil && !errors.Is(err, io.EOF) {
		// Nothing was unpacked yet, so the caller can still use the tar of the host.
		return 0, fmt.Errorf("%w: %w", base.ErrUnsupported, err)
	}
	r.read += int64(count)
	if r.read > r.limit {
		return 0, fmt.Errorf("%w: it unpacks to more than %d bytes", ErrUnsafeArchive, r.limit)
	}
	return count, err
}

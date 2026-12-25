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
	"runtime"
	"strings"
	"syscall"

	"github.com/ulikunitz/xz"

	"github.com/Hello-CTF/NexTerm/internal/fs/transfer"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// ErrUnsafeArchive reports an archive entry that would land outside the
// extraction directory or that extraction refuses, such as a device file.
var ErrUnsafeArchive = errors.New("archive entry is unsafe to extract")

// Extract unpacks an archive next to it, into a directory named after it
// without the extension, like the remote tar and unzip commands do. Entries
// never land outside that directory: absolute paths, ".." segments, links that
// lead out and writes through a symbolic link are refused, and os.Root keeps
// every write inside even when another program swaps a directory for a link
// meanwhile. A .tar.xz that is refused or that the decoder cannot read reports
// base.ErrUnsupported before anything is written: see checkXZ.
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
		archive, err := zip.OpenReader(source)
		if err != nil {
			return "", err
		}
		defer archive.Close()
		return resultPath, extractInto(target, func(root *os.Root) error { return extractZip(ctx, &archive.Reader, root) })
	}
	file, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	limit := maxOutput(info.Size())
	left := limit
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
		if left, err = checkXZ(ctx, file, limit); err != nil {
			return "", err
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		if reader, err = newXZReader(file, limit); err != nil {
			return "", err
		}
	case strings.HasSuffix(lower, ".tar"):
	default:
		return "", fmt.Errorf("%w: %s", base.ErrUnsupported, name)
	}
	return resultPath, extractTar(ctx, tar.NewReader(reader), target, left)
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

// extractTar unpacks an archive. left bounds what the copies of hard links may take, see hardLinkInside.
func extractTar(ctx context.Context, archive *tar.Reader, target string, left int64) error {
	// The first entry is read before the target is made, so a broken archive leaves no empty directory.
	header, err := archive.Next()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return extractInto(target, func(root *os.Root) error {
		for ; !errors.Is(err, io.EOF); header, err = archive.Next() {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := extractTarEntry(archive, header, root, &left); err != nil {
				return err
			}
		}
		return nil
	})
}

func extractTarEntry(archive *tar.Reader, header *tar.Header, root *os.Root, left *int64) error {
	destination, source, err := tarEntryPaths(header)
	if err != nil || destination == "" {
		return err
	}
	mode := fs.FileMode(header.Mode).Perm()
	switch header.Typeflag {
	case tar.TypeDir:
		return mkdirInside(root, destination, mode|0o700)
	case tar.TypeReg, tar.TypeRegA:
		return writeInside(root, destination, mode, archive)
	case tar.TypeSymlink:
		return symlinkInside(root, destination, header.Linkname)
	case tar.TypeLink:
		return hardLinkInside(root, destination, source, left)
	}
	return nil
}

// tarEntryPaths returns where an entry goes and, for a hard link, the file it
// links to, whose name counts from the root of the archive. It refuses what can
// be refused by the header alone.
func tarEntryPaths(header *tar.Header) (destination, source string, err error) {
	destination, err = extractionPath(header.Name)
	if err != nil || destination == "" {
		return "", "", err
	}
	switch header.Typeflag {
	case tar.TypeDir, tar.TypeReg, tar.TypeRegA, tar.TypeXGlobalHeader, tar.TypeXHeader:
	case tar.TypeSymlink:
		err = checkLinkTarget(destination, header.Linkname)
	case tar.TypeLink:
		if source, err = extractionPath(header.Linkname); err == nil && source == "" {
			err = fmt.Errorf("%w: %s is a hard link to a directory", ErrUnsafeArchive, destination)
		}
	default:
		err = fmt.Errorf("%w: %s (type %c)", ErrUnsafeArchive, header.Name, header.Typeflag)
	}
	return destination, source, err
}

func extractZip(ctx context.Context, archive *zip.Reader, root *os.Root) error {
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

func mkdirInside(root *os.Root, destination string, mode fs.FileMode) error {
	if destination == "." {
		return nil
	}
	if err := checkParents(root, destination); err != nil {
		return err
	}
	if info, err := root.Lstat(destination); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symbolic link", ErrUnsafeArchive, destination)
	}
	return root.MkdirAll(destination, mode)
}

// removeOld makes room for an entry, as tar does. Writing into the old file
// instead would change what a symbolic link points to, or every other name of a
// hard-linked file.
func removeOld(root *os.Root, destination string) error {
	info, err := root.Lstat(destination)
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	return root.Remove(destination)
}

func writeInside(root *os.Root, destination string, mode fs.FileMode, data io.Reader) error {
	if err := mkdirInside(root, filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	if err := removeOld(root, destination); err != nil {
		return err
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

// checkLinkTarget refuses a symbolic link that leads out of the extraction
// directory: os.Root does not follow such a link, but lets it be created.
func checkLinkTarget(destination, link string) error {
	absolute := filepath.IsAbs(link) || filepath.VolumeName(link) != "" || link != "" && os.IsPathSeparator(link[0])
	if absolute || !filepath.IsLocal(filepath.Join(filepath.Dir(destination), link)) {
		return fmt.Errorf("%w: link %s points outside the target", ErrUnsafeArchive, destination)
	}
	return nil
}

func symlinkInside(root *os.Root, destination, link string) error {
	if err := checkLinkTarget(destination, link); err != nil {
		return err
	}
	if err := mkdirInside(root, filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	if _, err := root.Lstat(destination); err == nil {
		if err := root.Remove(destination); err != nil {
			return err
		}
	}
	return root.Symlink(link, destination)
}

// Tests replace linkFile to act as a file system without hard links.
var linkFile = (*os.Root).Link

// hardLinkInside links to files only: a symbolic link that stays inside the
// extraction directory can lead out of it under a second name elsewhere.
//
// exFAT and the storage of Android have no hard links, so a link becomes a copy there. A link takes a few bytes of the
// archive and its copy the size of a file, so copies may take no more than left. That is known only while extracting,
// because a limit on links that do work would refuse archives that need no space.
func hardLinkInside(root *os.Root, destination, source string, left *int64) error {
	if err := checkParents(root, source); err != nil {
		return err
	}
	info, err := root.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is a hard link to %s, which is not a file", ErrUnsafeArchive, destination, source)
	}
	if err := mkdirInside(root, filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	// Names that differ only in case are one file on some systems, and making room for the link would delete it.
	if old, err := root.Lstat(destination); err == nil && os.SameFile(old, info) {
		return nil
	}
	if err := removeOld(root, destination); err != nil {
		return err
	}
	// A file with as many links as the storage allows (1024 on NTFS) is no reason for thousands of copies.
	if err := linkFile(root, source, destination); err == nil || tooManyLinks(err) {
		return err
	}
	if *left -= info.Size(); *left < 0 {
		return errTooLarge
	}
	file, err := root.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	return writeInside(root, destination, info.Mode().Perm(), file)
}

func tooManyLinks(err error) bool {
	const errorTooManyLinks = syscall.Errno(1142) // Windows; its syscall.EMLINK is a number made up by Go
	return errors.Is(err, syscall.EMLINK) || runtime.GOOS == "windows" && errors.Is(err, errorTooManyLinks)
}

const (
	// A small .xz file can unpack to thousands of times its size. An archive may always unpack to freeOutput, and a
	// larger one to maxRatio times its size, which is more than the format can reach (about 6700).
	// The copies of hard links may take as much in every kind of .tar.
	freeOutput = 1 << 30
	maxRatio   = 7000
)

func maxOutput(compressed int64) int64 {
	return max(freeOutput, min(compressed, math.MaxInt64/maxRatio)*maxRatio)
}

const (
	maxTarName = 4096
	// Long names compress so well that a small archive could fill the memory of the check.
	maxTarNames     = 64 << 20
	tarNameOverhead = 32
)

var (
	errTooLarge      = fmt.Errorf("%w: it unpacks to too much data", ErrUnsafeArchive)
	errTarNamesLarge = fmt.Errorf("%w: its file names are too long or too many", ErrUnsafeArchive)
)

// xzReader limits what an .xz file unpacks to.
type xzReader struct {
	source *xz.Reader
	left   int64
}

func newXZReader(file io.Reader, limit int64) (io.Reader, error) {
	// The decoder reads single bytes.
	source, err := xz.NewReader(bufio.NewReaderSize(file, 64<<10))
	if err != nil {
		return nil, err
	}
	return &xzReader{source: source, left: limit}, nil
}

func (r *xzReader) Read(p []byte) (int, error) {
	count, err := r.source.Read(p)
	if r.left -= int64(count); r.left < 0 {
		return 0, errTooLarge
	}
	return count, err
}

// checkXZ reads a whole .tar.xz before anything is written. The tar of a host
// unpacks archives that are refused here, such as the image of a system with
// absolute links, and callers use it on base.ErrUnsupported. It writes next to
// the archive, so a partly filled target directory would stay behind. It returns
// what is left of limit after the files.
func checkXZ(ctx context.Context, file io.Reader, limit int64) (left int64, err error) {
	reader, err := newXZReader(file, limit)
	if err == nil {
		left, err = checkTar(ctx, tar.NewReader(reader), limit)
	}
	if err == nil || ctx.Err() != nil || errors.Is(err, errTooLarge) || errors.Is(err, errTarNamesLarge) {
		return left, err
	}
	return 0, fmt.Errorf("%w: %w", base.ErrUnsupported, err)
}

// checkTar finds the entries that extraction into an empty directory refuses. Files count with the size they
// get on disk: a sparse one is larger there than in the archive.
func checkTar(ctx context.Context, archive *tar.Reader, limit int64) (int64, error) {
	left := limit
	links := map[string]bool{} // whether the name is a symbolic link; other files are false
	size := 0
	keep := func(name string, link bool) error {
		if _, known := links[name]; !known {
			if size += len(name) + tarNameOverhead; size > maxTarNames {
				return errTarNamesLarge
			}
			// The name can be a part of a PAX header of 1 MiB, which it would keep in memory.
			name = strings.Clone(name)
		}
		links[name] = link
		return nil
	}
	throughLink := func(name string) bool {
		for name != "." && !links[name] {
			name = filepath.Dir(name)
		}
		return name != "."
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return left, nil
		}
		if err != nil {
			return 0, err
		}
		if len(header.Name) > maxTarName || len(header.Linkname) > maxTarName {
			return 0, errTarNamesLarge
		}
		destination, source, err := tarEntryPaths(header)
		if err != nil {
			return 0, err
		}
		if destination == "" {
			continue
		}
		if throughLink(filepath.Dir(destination)) || header.Typeflag == tar.TypeDir && links[destination] {
			return 0, fmt.Errorf("%w: %s goes through a symbolic link", ErrUnsafeArchive, destination)
		}
		switch header.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
			if left -= header.Size; left < 0 {
				return 0, errTooLarge
			}
			err = keep(destination, false)
		case tar.TypeSymlink:
			err = keep(destination, true)
		case tar.TypeLink:
			if link, known := links[source]; !known || link || throughLink(filepath.Dir(source)) {
				return 0, fmt.Errorf("%w: %s is a hard link to %s, which is not a file of the archive", ErrUnsafeArchive, destination, source)
			}
			err = keep(destination, false)
		}
		if err != nil {
			return 0, err
		}
	}
}

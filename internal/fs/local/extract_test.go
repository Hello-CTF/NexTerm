package local

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/ulikunitz/xz"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type tarEntry struct {
	name     string
	typeflag byte
	body     string
	link     string
}

func writeTarGz(t *testing.T, path string, entries []tarEntry) {
	t.Helper()
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	writeTar(t, compressed, entries)
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func tarXZ(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	compressed, err := xz.NewWriter(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	writeTar(t, compressed, entries)
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func writeTar(t *testing.T, destination io.Writer, entries []tarEntry) {
	t.Helper()
	writer := tar.NewWriter(destination)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Typeflag: entry.typeflag, Mode: 0o644, Size: int64(len(entry.body)), Linkname: entry.link}
		if entry.typeflag == tar.TypeDir {
			header.Mode = 0o755
		}
		if entry.typeflag != tar.TypeReg {
			header.Size = 0
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if entry.typeflag == tar.TypeReg {
			if _, err := writer.Write([]byte(entry.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtractUnpacksIntoADirectoryNamedAfterTheArchive(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "site.tar.gz")
	writeTarGz(t, archive, []tarEntry{
		{name: "./", typeflag: tar.TypeDir},
		{name: "conf/", typeflag: tar.TypeDir},
		{name: "conf/app.yml", typeflag: tar.TypeReg, body: "port: 80"},
		{name: "current", typeflag: tar.TypeSymlink, link: "conf/app.yml"},
	})
	target, err := New().Extract(context.Background(), archive)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "site"); target != want {
		t.Fatalf("target = %q, want %q", target, want)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "site", "conf", "app.yml")); err != nil || string(data) != "port: 80" {
		t.Fatalf("content = %q, %v", data, err)
	}
	if runtime.GOOS != "windows" {
		if link, err := os.Readlink(filepath.Join(dir, "site", "current")); err != nil || link != "conf/app.yml" {
			t.Fatalf("link = %q, %v", link, err)
		}
	}
}

func TestExtractUnpacksZip(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "docs.zip")
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.Create("guide/readme.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New().Extract(context.Background(), archive); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "docs", "guide", "readme.txt")); err != nil || string(data) != "hello" {
		t.Fatalf("content = %q, %v", data, err)
	}
}

// Nothing in an archive may land outside its directory, whatever path or
// link trick an entry uses.
func TestExtractRefusesEntriesThatEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	for name, entries := range map[string][]tarEntry{
		"parent segment":       {{name: "../escaped.txt", typeflag: tar.TypeReg, body: "x"}},
		"nested parent":        {{name: "a/../../escaped.txt", typeflag: tar.TypeReg, body: "x"}},
		"absolute path":        {{name: "/tmp/escaped.txt", typeflag: tar.TypeReg, body: "x"}},
		"link outside":         {{name: "out", typeflag: tar.TypeSymlink, link: "../.."}},
		"absolute link":        {{name: "out", typeflag: tar.TypeSymlink, link: "/etc"}},
		"hard link outside":    {{name: "hard", typeflag: tar.TypeLink, link: "/etc/passwd"}},
		"hard link to parent":  {{name: "hard", typeflag: tar.TypeLink, link: "../evil.tar.gz"}},
		"hard link to a link":  {{name: "a/b/l", typeflag: tar.TypeSymlink, link: "../../x"}, {name: "l2", typeflag: tar.TypeLink, link: "a/b/l"}},
		"hard link by a link":  {{name: "a/f", typeflag: tar.TypeReg, body: "x"}, {name: "via", typeflag: tar.TypeSymlink, link: "a"}, {name: "hard", typeflag: tar.TypeLink, link: "via/f"}},
		"write through a link": {{name: "inside", typeflag: tar.TypeDir}, {name: "via", typeflag: tar.TypeSymlink, link: "inside"}, {name: "via/file.txt", typeflag: tar.TypeReg, body: "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			archive := filepath.Join(dir, "evil.tar.gz")
			writeTarGz(t, archive, entries)
			_, err := New().Extract(context.Background(), archive)
			if !errors.Is(err, ErrUnsafeArchive) {
				t.Fatalf("extract = %v, want it refused as unsafe", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "escaped.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("an entry landed outside the extraction directory")
			}
		})
	}
}

// Another program swaps a directory of the target for a link that leads out while the archive is unpacked. The check of the
// parents cannot see a swap that comes right after it, so the write itself must stay inside.
func TestExtractStaysInsideWhileADirectoryIsSwappedForALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	dir := t.TempDir()
	outside := t.TempDir()
	conf := filepath.Join(dir, "site", "conf")
	if err := os.MkdirAll(conf, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := make([]tarEntry, 500)
	for i := range entries {
		entries[i] = tarEntry{name: fmt.Sprintf("conf/file-%d", i), typeflag: tar.TypeReg, body: "x"}
	}
	archive := filepath.Join(dir, "site.tar.gz")
	writeTarGz(t, archive, entries)

	stop := make(chan struct{})
	swapped := make(chan struct{})
	go func() {
		defer close(swapped)
		aside := filepath.Join(dir, "aside")
		for {
			select {
			case <-stop:
				return
			default:
			}
			if os.Rename(conf, aside) == nil {
				_ = os.Symlink(outside, conf)
				_ = os.Remove(conf)
				_ = os.Rename(aside, conf)
			}
		}
	}()
	for range 200 {
		// A swap makes the extraction fail; only where the files land matters here.
		_, _ = New().Extract(context.Background(), archive)
	}
	close(stop)
	<-swapped
	if escaped, err := os.ReadDir(outside); err != nil || len(escaped) != 0 {
		t.Fatalf("%d entries landed outside the extraction directory, %v", len(escaped), err)
	}
}

func TestExtractReplacesFilesAndLinksOfAnEarlierRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	dir := t.TempDir()
	archive := filepath.Join(dir, "site.tar.gz")
	victim := filepath.Join(dir, "victim")
	for path, data := range map[string]string{victim: "keep", filepath.Join(dir, "site", "plain"): "a longer old text"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(victim, filepath.Join(dir, "site", "link")); err != nil {
		t.Fatal(err)
	}
	writeTarGz(t, archive, []tarEntry{
		{name: "plain", typeflag: tar.TypeReg, body: "new"},
		{name: "link", typeflag: tar.TypeReg, body: "new"},
	})
	if _, err := New().Extract(context.Background(), archive); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{victim: "keep", filepath.Join(dir, "site", "plain"): "new", filepath.Join(dir, "site", "link"): "new"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v; want %q", path, data, err, want)
		}
	}
}

func TestExtractUnpacksXZ(t *testing.T) {
	data := tarXZ(t, []tarEntry{{name: "conf/app.yml", typeflag: tar.TypeReg, body: "port: 80"}})
	for _, name := range []string{"site.tar.xz", "site.TXZ"} {
		dir := t.TempDir()
		archive := filepath.Join(dir, name)
		if err := os.WriteFile(archive, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New().Extract(context.Background(), archive); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "site", "conf", "app.yml")); err != nil || string(data) != "port: 80" {
			t.Fatalf("%s: content = %q, %v", name, data, err)
		}
	}
}

func TestExtractStopsAnXZThatUnpacksToTooMuch(t *testing.T) {
	data := tarXZ(t, []tarEntry{{name: "zeros", typeflag: tar.TypeReg, body: strings.Repeat("\x00", 4<<20)}})
	const limit = 1 << 20
	if _, err := checkXZ(context.Background(), bytes.NewReader(data), limit); !errors.Is(err, ErrUnsafeArchive) || errors.Is(err, base.ErrUnsupported) {
		t.Fatalf("check = %v, want it refused, and not handed to the tar of the host", err)
	}
	reader, err := newXZReader(bytes.NewReader(data), limit)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "bomb")
	if err := extractTar(context.Background(), tar.NewReader(reader), target, limit); !errors.Is(err, ErrUnsafeArchive) {
		t.Fatalf("extract = %v, want it refused", err)
	}
	if info, err := os.Stat(filepath.Join(target, "zeros")); err != nil || info.Size() > limit {
		t.Fatalf("unpacked file = %v, %v; want at most %d bytes", info, err, limit)
	}
	for compressed, want := range map[int64]int64{0: 1 << 30, int64(len(data)): 1 << 30, 100 << 20: 100 << 20 * 7000} {
		if got := maxOutput(compressed); got != want {
			t.Errorf("limit for %d compressed bytes = %d, want %d", compressed, got, want)
		}
	}
	if got := maxOutput(math.MaxInt64); got <= 0 {
		t.Errorf("limit for the largest size = %d", got)
	}
}

// Made with xz --x86 --lzma2: the decoder has no filters for programs, the tar of the host does.
const tarXZWithFilter = "/Td6WFoAAATm1rRGBMFhgFAEACEBFgAAAAAAALAKOWXgJ/8AWV0AMIuKh8QO8pek+HVAurlsr9ZvCzRhN9SEv8XqUTD+saqeLm4G78HCKq5Hfv1znk9hPPXfJlVrJSPnMLkYB7RBeyw/VPagCKnzLnDUM6Cl9H+maupO4AvIPgAAAAAAKMb0084kNxoAAX2AUAAAAPJ1Ag6xxGf7AgAAAAAEWVo="

func TestExtractReportsFormatsItCannotRead(t *testing.T) {
	dir := t.TempDir()
	filtered, err := base64.StdEncoding.DecodeString(tarXZWithFilter)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"no xz": []byte("xz"), "filter": filtered} {
		archive := filepath.Join(dir, "data.tar.xz")
		if err := os.WriteFile(archive, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New().Extract(context.Background(), archive); !errors.Is(err, base.ErrUnsupported) {
			t.Fatalf("%s: extract .tar.xz = %v, want unsupported so the caller can fall back", name, err)
		}
	}
}

func TestExtractCreatesHardLinks(t *testing.T) {
	entries := []tarEntry{
		{name: "./bin/gcc", typeflag: tar.TypeReg, body: "new"},
		{name: "./bin/cc", typeflag: tar.TypeLink, link: "./bin/gcc"},
		{name: "other", typeflag: tar.TypeReg, body: "other"},
	}
	for _, name := range []string{"tool.tar.gz", "tool.tar.xz"} {
		dir := t.TempDir()
		archive := filepath.Join(dir, name)
		writeTarGz(t, archive, entries)
		if strings.HasSuffix(name, ".xz") {
			if err := os.WriteFile(archive, tarXZ(t, entries), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// An earlier run linked two names that are separate files now: writing one must not change the other.
		target := filepath.Join(dir, "tool")
		if err := os.MkdirAll(filepath.Join(target, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "other"), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(target, "other"), filepath.Join(target, "bin", "gcc")); err != nil {
			t.Fatal(err)
		}
		if _, err := New().Extract(context.Background(), archive); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		first, err := os.Stat(filepath.Join(target, "bin", "gcc"))
		if err != nil {
			t.Fatal(err)
		}
		second, err := os.Stat(filepath.Join(target, "bin", "cc"))
		if err != nil || !os.SameFile(first, second) {
			t.Fatalf("%s: cc is not a link to gcc, %v", name, err)
		}
		if data, err := os.ReadFile(filepath.Join(target, "bin", "cc")); err != nil || string(data) != "new" {
			t.Fatalf("%s: cc = %q, %v", name, data, err)
		}
	}
}

// The tar of a host can unpack what is refused here, but only when nothing was written before.
func TestExtractWritesNothingOfARefusedXZ(t *testing.T) {
	first := tarEntry{name: "first", typeflag: tar.TypeReg, body: "x"}
	for name, entries := range map[string][]tarEntry{
		"absolute link":        {first, {name: "etc/mtab", typeflag: tar.TypeSymlink, link: "/proc/self/mounts"}},
		"write through a link": {first, {name: "usr/lib", typeflag: tar.TypeDir}, {name: "lib", typeflag: tar.TypeSymlink, link: "usr/lib"}, {name: "lib/a", typeflag: tar.TypeReg}},
		"directory on a link":  {first, {name: "lib", typeflag: tar.TypeSymlink, link: "usr"}, {name: "lib", typeflag: tar.TypeDir}},
		"hard link to a link":  {first, {name: "a/b/l", typeflag: tar.TypeSymlink, link: "../../x"}, {name: "l2", typeflag: tar.TypeLink, link: "a/b/l"}},
		"missing hard link":    {first, {name: "hard", typeflag: tar.TypeLink, link: "nowhere"}},
		"device":               {first, {name: "dev/null", typeflag: tar.TypeChar}},
	} {
		dir := t.TempDir()
		archive := filepath.Join(dir, "rootfs.tar.xz")
		if err := os.WriteFile(archive, tarXZ(t, entries), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New().Extract(context.Background(), archive); !errors.Is(err, base.ErrUnsupported) || !errors.Is(err, ErrUnsafeArchive) {
			t.Errorf("%s: extract = %v, want the fallback with the reason", name, err)
		}
		requireNoTarget(t, name, filepath.Join(dir, "rootfs"))
	}
}

func requireNoTarget(t *testing.T, name, target string) {
	t.Helper()
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: the target directory was made, %v", name, err)
	}
}

func TestExtractLeavesNoDirectoryForABrokenArchive(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.zip", "b.tar", "c.tar.bz2", "d.tar.xz", "e.tar.gz"} {
		archive := filepath.Join(dir, name)
		if err := os.WriteFile(archive, bytes.Repeat([]byte("broken "), 200), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New().Extract(context.Background(), archive); err == nil {
			t.Errorf("%s was extracted", name)
		}
		requireNoTarget(t, name, filepath.Join(dir, name[:1]))
	}
}

func TestCheckXZLimitsTheNamesItKeeps(t *testing.T) {
	many := make([]tarEntry, 0, maxTarNames/4000+1)
	for i := range cap(many) {
		many = append(many, tarEntry{name: strings.Repeat(strings.Repeat("d", 99)+"/", 40) + strconv.Itoa(i), typeflag: tar.TypeReg})
	}
	for name, entries := range map[string][]tarEntry{
		"long name": {{name: strings.Repeat("n", maxTarName+1), typeflag: tar.TypeReg}},
		"long link": {{name: "l", typeflag: tar.TypeSymlink, link: strings.Repeat("n", maxTarName+1)}},
		"many":      many,
	} {
		_, err := checkXZ(context.Background(), bytes.NewReader(tarXZ(t, entries)), freeOutput)
		if !errors.Is(err, ErrUnsafeArchive) || errors.Is(err, base.ErrUnsupported) {
			t.Errorf("%s: check = %v, want it refused, and not handed to the tar of the host", name, err)
		}
	}
}

func TestHardLinkWithoutHardLinks(t *testing.T) {
	link := linkFile
	t.Cleanup(func() { linkFile = link })
	calls := 0
	linkFile = func(*os.Root, string, string) error { calls++; return errors.ErrUnsupported }
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.WriteFile(filepath.Join(dir, "gcc"), []byte("tool"), 0o700); err != nil {
		t.Fatal(err)
	}
	left := int64(10)
	if err := hardLinkInside(root, filepath.Join("bin", "cc"), "gcc", &left); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dir, "bin", "cc")
	if data, err := os.ReadFile(copied); err != nil || string(data) != "tool" || calls != 1 {
		t.Fatalf("copy = %q, %v after %d links", data, err, calls)
	}
	if info, err := os.Stat(copied); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("copy = %v, %v", info, err)
	}

	// A second name of the same file stands for a name that differs only in case.
	if err := os.Link(filepath.Join(dir, "gcc"), filepath.Join(dir, "GCC-2")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if err := hardLinkInside(root, "GCC-2", "gcc", &left); err != nil || calls != 1 {
		t.Fatalf("link to the same file = %v after %d links, want nothing done", err, calls)
	}
}

func TestCopiesOfHardLinksAreLimited(t *testing.T) {
	link := linkFile
	t.Cleanup(func() { linkFile = link })
	entries := []tarEntry{{name: "a", typeflag: tar.TypeReg, body: strings.Repeat("a", 100)}}
	for i := range 5 {
		entries = append(entries, tarEntry{name: "link" + strconv.Itoa(i), typeflag: tar.TypeLink, link: "a"})
	}
	extract := func(limit int64) ([]string, error) {
		data := tarXZ(t, entries)
		left, err := checkXZ(t.Context(), bytes.NewReader(data), 1<<20)
		if err != nil || left != 1<<20-100 {
			t.Fatalf("left after the files = %d, %v", left, err)
		}
		reader, err := newXZReader(bytes.NewReader(data), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "links")
		err = extractTar(t.Context(), tar.NewReader(reader), target, limit)
		names, _ := filepath.Glob(filepath.Join(target, "link*"))
		return names, err
	}
	linkFile = func(*os.Root, string, string) error { return errors.ErrUnsupported }
	if names, err := extract(500); err != nil || len(names) != 5 {
		t.Fatalf("within the limit: %d copies, %v", len(names), err)
	}
	if names, err := extract(499); !errors.Is(err, errTooLarge) || len(names) != 4 {
		t.Fatalf("beyond the limit: %d copies, %v", len(names), err)
	}
	// A file has all the links the storage allows after the third.
	made := 0
	full := func(root *os.Root, source, destination string) error {
		if made++; made > 3 {
			return &os.LinkError{Op: "linkat", Err: syscall.EMLINK}
		}
		return link(root, source, destination)
	}
	linkFile = full
	if names, err := extract(200); err != nil || len(names) != 5 {
		t.Fatalf("more links than the storage allows: %d files, %v", len(names), err)
	}
	made, linkFile = 0, full
	if names, err := extract(199); !errors.Is(err, errTooLarge) || len(names) != 4 {
		t.Fatalf("copies beyond the limit after the links: %d files, %v", len(names), err)
	}
	linkFile = link
	if names, err := extract(0); err != nil || len(names) != 5 {
		t.Fatalf("links that work: %d, %v", len(names), err)
	}
}

// A sparse file takes a few bytes in the archive, and extraction writes its holes.
func TestSparseFilesCountWithTheirFullSize(t *testing.T) {
	var data bytes.Buffer
	writer := tar.NewWriter(&data)
	// tar.Writer refuses the names of the sparse records, which have no checksum.
	if err := writer.WriteHeader(&tar.Header{Name: "disk", Typeflag: tar.TypeReg, Mode: 0o600, Format: tar.FormatPAX, PAXRecords: map[string]string{
		"GNX.sparse.major": "0", "GNX.sparse.minor": "1", "GNX.sparse.numblocks": "1", "GNX.sparse.map": "0,0", "GNX.sparse.size": "2000000",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	compressed, err := xz.NewWriter(&archive)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = compressed.Write(bytes.ReplaceAll(data.Bytes(), []byte("GNX.sparse"), []byte("GNU.sparse")))
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := checkXZ(t.Context(), bytes.NewReader(archive.Bytes()), 2_000_000); err != nil || left != 0 {
		t.Fatalf("within the limit: %d left, %v", left, err)
	}
	if _, err := checkXZ(t.Context(), bytes.NewReader(archive.Bytes()), 1_999_999); !errors.Is(err, errTooLarge) {
		t.Fatalf("beyond the limit: %v", err)
	}
}

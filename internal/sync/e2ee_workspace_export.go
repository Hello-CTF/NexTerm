package sync

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

// workspaceExportPrefix starts the names of unfinished exports. They are not encrypted, so the next export into the same
// folder deletes what a killed app left behind.
const workspaceExportPrefix = ".nexterm-server-data-"

// keepWorkspaceExport puts a finished file where the user finds it, before anything counts as exported. On Android the
// file is still in a folder that only this app sees: it goes to the durable list from which the app, also after a
// restart, publishes files to the shared Downloads folder. Everywhere else, iOS with its visible Documents folder
// included, the file is at its place already. It is a variable so tests can stand in for an Android host.
var keepWorkspaceExport = func(path string) error {
	return keepExport(runtime.GOOS, platform.AndroidSaves(), path)
}

func keepExport(goos string, saves *platform.MobileSaves, path string) error {
	if goos != "android" {
		return nil
	}
	if saves == nil {
		return errors.New("the list of unpublished files is not available")
	}
	return saves.Ready(path, filepath.Base(path))
}

// freeExportPath returns a path next to the wanted one that no file has.
func freeExportPath(path string, now time.Time) string {
	extension := filepath.Ext(path)
	stem := strings.TrimSuffix(path, extension) + " " + now.Format("2006-01-02 15-04-05")
	for index := 1; ; index++ {
		candidate := stem + extension
		if index > 1 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, index, extension)
		}
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) || index == 1000 {
			return candidate
		}
	}
}

func workspaceFileError(err error) error {
	return ipc.WrapError(ipc.CodeBadParam, msg.Sprintf("Unable to save the export: %v", err), err)
}

// E2EEWorkspaceExport saves the open items to one zip file. Nothing is marked before the complete file was read back,
// compared and kept; an export that fails or is stopped leaves no file and marks nothing.
func (s *Service) E2EEWorkspaceExport(ctx context.Context, request E2EEWorkspaceExportRequest) (result E2EEWorkspaceExportResult, err error) {
	path := strings.TrimSpace(request.Path)
	if resolved, ok, err := mobileDownloadPath(path); err != nil {
		return result, workspaceFileError(err)
	} else if ok {
		path = resolved
	}
	if path == "" || !filepath.IsAbs(path) {
		return result, ipc.BadParam(msg.Errorf("The save path must be absolute"))
	}
	err = s.workspaceRun(ctx, func(ctx context.Context) error {
		if _, err := os.Lstat(path); err == nil {
			result.Suggested = freeExportPath(path, time.Now())
			return e2eeFail(E2EEReasonWorkspaceFileExists)
		}
		s.workspacing.report(E2EEWorkspaceReading, "", 0, 0)
		kinds, total, err := s.workspaceOpenKinds(ctx, E2EEWorkspaceExport, request.Kinds, request.Again)
		if err != nil || len(kinds) == 0 {
			return err
		}
		archive, err := newWorkspaceArchive(path)
		if err != nil {
			return workspaceFileError(err)
		}
		defer archive.discard()
		if result.Unavailable, err = s.fillWorkspaceArchive(ctx, archive, kinds, total, request.Again); err != nil || len(archive.items) == 0 {
			return err
		}
		s.workspacing.report(E2EEWorkspaceChecking, "", 0, 0)
		size, err := archive.finish(ctx)
		if errors.Is(err, os.ErrExist) {
			result.Suggested = freeExportPath(path, time.Now())
			return e2eeFail(E2EEReasonWorkspaceFileExists)
		}
		if err != nil {
			return err
		}
		if err := keepWorkspaceExport(path); err != nil {
			_ = os.Remove(path)
			return workspaceFileError(err)
		}
		// From here on the user has the file, whatever happens to the marks.
		result.Path, result.Bytes = path, size
		refs := make([]E2EEWorkspaceItemRef, 0, len(archive.items))
		for _, item := range archive.items {
			result.Saved += item.records
			if !item.exported {
				refs = append(refs, item.E2EEWorkspaceItemRef)
			}
		}
		// The server compares the content again: an item that changed while it was read stays open.
		result.Exported, _, err = s.settleItems(ctx, E2EEWorkspaceExported, refs)
		return err
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

func (s *Service) fillWorkspaceArchive(ctx context.Context, archive *workspaceArchive, kinds []E2EEWorkspaceEntry, total int64, again bool) (unavailable int64, err error) {
	done := int64(0)
	for _, kind := range kinds {
		var pages workspacePaging
		for after := ""; ; {
			var page E2EEWorkspacePageResponse
			if err := s.workspacePost(ctx, e2eeWorkspaceItemsPath, E2EEWorkspacePageRequest{Protocol: E2EEProtocolVersion, Kind: kind.Kind, After: after, OnlyOpen: !again}, &page); err != nil {
				return 0, err
			}
			if err := pages.follows(kind.Kind, after, page); err != nil {
				return 0, err
			}
			for _, item := range page.Items {
				if item.State != E2EEWorkspaceOpen && item.State != E2EEWorkspaceExported {
					continue
				}
				s.workspacing.report(E2EEWorkspaceSaving, kind.Kind, done, total)
				done += item.Records
				if item.Unavailable != "" {
					unavailable += item.Records
					continue
				}
				if err := s.archiveItem(ctx, archive, item.E2EEWorkspaceItem, workspaceKindNamed(kind.Kind).whole); err != nil {
					return 0, err
				}
				if archive.dropEmpty() {
					unavailable += item.Records
				}
			}
			if page.Next == "" {
				break
			}
			after = page.Next
		}
	}
	return unavailable, nil
}

func (s *Service) archiveItem(ctx context.Context, archive *workspaceArchive, item E2EEWorkspaceItem, whole bool) error {
	if err := archive.begin(item, whole); err != nil {
		return workspaceFileError(err)
	}
	for cursor, count := "", 0; ; count++ {
		var response E2EEWorkspaceReadResponse
		if err := s.workspacePost(ctx, e2eeWorkspaceExportPath, E2EEWorkspaceReadRequest{Protocol: E2EEProtocolVersion, Kind: item.Kind, ID: item.ID, Cursor: cursor}, &response); err != nil {
			return err
		}
		for _, part := range response.Parts {
			if err := archive.add(part); err != nil {
				return workspaceFileError(err)
			}
		}
		if response.Next == "" {
			break
		}
		if response.Next == cursor || count >= maxWorkspacePages {
			return e2eeFailBecause(E2EEReasonWorkspaceUnexpected, errors.New("the export does not end"))
		}
		cursor = response.Next
	}
	if err := archive.end(); err != nil {
		return workspaceFileError(err)
	}
	return nil
}

// dropEmpty takes the last item back when the server sent nothing for it: there is no copy then.
func (a *workspaceArchive) dropEmpty() bool {
	last := len(a.items) - 1
	if len(a.items[last].Files) > 0 {
		return false
	}
	a.items = a.items[:last]
	return true
}

type workspaceArchiveFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type workspaceArchiveItem struct {
	E2EEWorkspaceItemRef
	Name  string                 `json:"name"`
	Files []workspaceArchiveFile `json:"files"`

	records  int64
	exported bool // by an earlier export
}

// workspaceArchive writes a zip file next to its final place. manifest.json in it lists every item with its files.
type workspaceArchive struct {
	path   string
	file   *os.File
	writer *zip.Writer
	taken  map[string]bool
	items  []workspaceArchiveItem

	folder string
	part   *workspaceArchivePart
	// spooled are the files of the item that arrive while another one is written.
	spooled map[string]*os.File
	order   []string
}

type workspaceArchivePart struct {
	source string // the name the server gave
	name   string
	out    io.Writer
	sum    hash.Hash
	size   int64
}

func (p *workspaceArchivePart) Write(data []byte) (int, error) {
	n, err := p.out.Write(data)
	p.sum.Write(data[:n])
	p.size += int64(n)
	return n, err
}

func newWorkspaceArchive(path string) (*workspaceArchive, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && strings.HasPrefix(entry.Name(), workspaceExportPrefix) &&
				strings.HasSuffix(entry.Name(), platform.MobilePartSuffix) && time.Since(info.ModTime()) > time.Hour {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
	file, err := createExportPart(dir)
	if err != nil {
		return nil, err
	}
	return &workspaceArchive{path: path, file: file, writer: zip.NewWriter(file), taken: map[string]bool{"manifest.json": true}, spooled: map[string]*os.File{}}, nil
}

func createExportPart(dir string) (*os.File, error) {
	return os.CreateTemp(dir, workspaceExportPrefix+"*"+platform.MobilePartSuffix)
}

// discard deletes everything that is not the finished file.
func (a *workspaceArchive) discard() {
	a.dropSpools()
	if a.file != nil {
		_ = a.file.Close()
		_ = os.Remove(a.file.Name())
	}
}

func (a *workspaceArchive) dropSpools() {
	for _, spool := range a.spooled {
		_ = spool.Close()
		_ = os.Remove(spool.Name())
	}
	a.spooled, a.order = map[string]*os.File{}, nil
}

// archiveName makes one folder or file name of a text the server sent.
func archiveName(text string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || !unicode.IsPrint(r) || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, text)
	name = strings.TrimRight(name, ". ")
	for len(name) > 150 {
		runes := []rune(name)
		name = string(runes[:len(runes)-1])
	}
	if name == "" {
		return "_"
	}
	return name
}

// free returns a name nothing in the archive has yet, also not on a system that ignores case.
func (a *workspaceArchive) free(name string) string {
	extension := filepath.Ext(name)
	for index := 1; ; index++ {
		candidate := name
		if index > 1 {
			candidate = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, extension), index, extension)
		}
		if key := strings.ToLower(candidate); !a.taken[key] {
			a.taken[key] = true
			return candidate
		}
	}
}

func (a *workspaceArchive) begin(item E2EEWorkspaceItem, whole bool) error {
	a.folder, a.part = archiveName(item.Kind), nil
	if !whole {
		a.folder += "/" + archiveName(item.ID)
	}
	a.items = append(a.items, workspaceArchiveItem{E2EEWorkspaceItemRef: item.E2EEWorkspaceItemRef, Name: item.Name, Files: []workspaceArchiveFile{},
		records: item.Records, exported: item.State == E2EEWorkspaceExported})
	return nil
}

func (a *workspaceArchive) open(source string) (err error) {
	a.part = &workspaceArchivePart{source: source, name: a.free(a.folder + "/" + archiveName(source)), sum: sha256.New()}
	a.part.out, err = a.writer.CreateHeader(&zip.FileHeader{Name: a.part.name, Method: zip.Deflate, Modified: time.Now()})
	return err
}

func (a *workspaceArchive) close() {
	if a.part == nil {
		return
	}
	item := &a.items[len(a.items)-1]
	item.Files = append(item.Files, workspaceArchiveFile{Name: a.part.name, Bytes: a.part.size, SHA256: hex.EncodeToString(a.part.sum.Sum(nil))})
	a.part = nil
}

// add takes the next piece of a file. A zip file holds one file after the other, so the pieces of a second file wait in
// a file of their own.
func (a *workspaceArchive) add(part E2EEWorkspacePart) (err error) {
	if a.part == nil {
		if err := a.open(part.Name); err != nil {
			return err
		}
	}
	if a.part.source == part.Name {
		_, err = a.part.Write(part.Data)
		return err
	}
	spool := a.spooled[part.Name]
	if spool == nil {
		if spool, err = createExportPart(filepath.Dir(a.path)); err != nil {
			return err
		}
		a.spooled[part.Name], a.order = spool, append(a.order, part.Name)
	}
	_, err = spool.Write(part.Data)
	return err
}

func (a *workspaceArchive) end() error {
	a.close()
	for _, name := range a.order {
		spool := a.spooled[name]
		if _, err := spool.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := a.open(name); err != nil {
			return err
		}
		if _, err := io.Copy(a.part, spool); err != nil {
			return err
		}
		a.close()
	}
	a.dropSpools()
	return nil
}

// finish completes the file, reads it back from the disk and moves it to its place only when it holds exactly what was
// received.
func (a *workspaceArchive) finish(ctx context.Context) (size int64, err error) {
	manifest, err := json.MarshalIndent(map[string]any{"format": "nexterm-server-data", "version": 1, "items": a.items}, "", "  ")
	if err != nil {
		return 0, err
	}
	out, err := a.writer.Create("manifest.json")
	if err == nil {
		_, err = out.Write(manifest)
	}
	for _, step := range []func() error{a.writer.Close, a.file.Sync, a.file.Close} {
		if err == nil {
			err = step()
		}
	}
	if err != nil {
		return 0, workspaceFileError(err)
	}
	expected := map[string]workspaceArchiveFile{}
	for _, item := range a.items {
		for _, file := range item.Files {
			expected[file.Name] = file
		}
	}
	sum := sha256.Sum256(manifest)
	expected["manifest.json"] = workspaceArchiveFile{Name: "manifest.json", Bytes: int64(len(manifest)), SHA256: hex.EncodeToString(sum[:])}
	if err := checkWorkspaceArchive(ctx, a.file.Name(), expected); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, workspaceFileError(err)
	}
	info, err := os.Stat(a.file.Name())
	if err != nil {
		return 0, workspaceFileError(err)
	}
	// Taking the name first keeps a file that appeared meanwhile: it may hold the only copy of an earlier export.
	place, err := os.OpenFile(a.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, workspaceFileError(err)
	}
	if err = errors.Join(place.Close(), os.Rename(a.file.Name(), a.path)); err != nil {
		_ = os.Remove(a.path)
		return 0, workspaceFileError(err)
	}
	a.file = nil
	atomicfile.SyncDir(filepath.Dir(a.path))
	return info.Size(), nil
}

var errArchiveDiffers = errors.New("the saved file does not hold what was received")

func checkWorkspaceArchive(ctx context.Context, path string, expected map[string]workspaceArchiveFile) error {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	if len(reader.File) != len(expected) {
		return errArchiveDiffers
	}
	for _, file := range reader.File {
		want, ok := expected[file.Name]
		if !ok { // also the second file of one name
			return errArchiveDiffers
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		content, err := file.Open()
		if err != nil {
			return err
		}
		sum := sha256.New()
		size, err := io.Copy(sum, progressReader{content, ctx})
		_ = content.Close()
		if err != nil {
			return err
		}
		if size != want.Bytes || hex.EncodeToString(sum.Sum(nil)) != want.SHA256 {
			return errArchiveDiffers
		}
		delete(expected, file.Name)
	}
	if len(expected) != 0 {
		return errArchiveDiffers
	}
	return nil
}

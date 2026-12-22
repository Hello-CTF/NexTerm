package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	DefaultBlobTTL                  = 2 * time.Hour
	DefaultBlobSweepInterval        = 10 * time.Minute
	DefaultBlobMaxBytes       int64 = 256 << 20
	DefaultBlobPersistQuota   int64 = 1 << 30
	DefaultBlobStageQuota     int64 = 2 << 30
	DefaultBlobDownloadMax    int64 = 2 << 30
	DefaultBlobDiskMaxPercent       = 90.0
	blobCopyBuffer                  = 256 << 10
	blobMetaName                    = ".meta.json"
)

var blobTooLargeMessage = msg.T("The file exceeds the size limit; compress or split it and try again")

// DefaultBlobStageMaxEntries bounds how many staged entries one owner may hold at once, so empty
// reservations cannot exhaust inodes while the byte quota stays untouched.
const DefaultBlobStageMaxEntries = 1000

var (
	errBlobPersistQuota  = msg.New("The persistent storage quota is used up; free some space and try again")
	errBlobDiskThreshold = msg.New("Disk usage exceeds the threshold, so storage can no longer be persisted")
	errStagedNotFound    = msg.New("The staged file does not exist or has expired")
	errBlobStageQuota    = msg.New("Staging space is full. Wait for current transfers to finish or try again later")
	errBlobStageDisk     = msg.New("Server disk usage is above the threshold; files cannot be staged right now")
	errBlobStageUsage    = msg.New("Could not read staging space usage. Try again later")
	errBlobStageDir      = msg.New("The staging directory is unavailable. Try again later.")
)

type BlobStore struct {
	dataDir        string
	ttl            time.Duration
	sweepEvery     time.Duration
	maxBytes       int64
	persistQuota   int64
	persistMu      sync.Mutex
	stageQuota     int64
	downloadMax    int64
	stageEntries   int
	diskMaxPercent float64
	diskUsage      func(string) (float64, error)
	newID          func() string
	now            func() time.Time
	logger         *slog.Logger

	// stageMu serializes staging admission so a check and the reservation it grants are atomic; reservations holds
	// the byte budgets of staged writes still in flight, charged to their owner in place of the target's disk size.
	stageMu         sync.Mutex
	reservations    map[uint64]stageReservation
	nextReservation uint64

	// openAccess means the deployment shape has no request identity (auth=off/loopback listen/gateway);
	// staged entries without owner metadata are allowed through; account shapes keep false, and ownerless entries are never accessible.
	openAccess bool
}

type stagedBlob struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Bytes *int64 `json:"bytes,omitempty"`
}

type stageReservation struct {
	owner string
	path  string
	bytes int64
}

type blobMeta struct {
	OwnerID string `json:"owner_id"`
}

func NewBlobStore(dataDir string, logger *slog.Logger) *BlobStore {
	if logger == nil {
		logger = slog.Default()
	}
	store := &BlobStore{
		dataDir: dataDir, ttl: DefaultBlobTTL, sweepEvery: DefaultBlobSweepInterval,
		newID: ids.New, now: time.Now, logger: logger, diskUsage: diskUsageRate,
	}
	if maxBytes, err := ParseBlobMaxBytesEnv(os.Getenv); err != nil {
		logger.Warn("ignoring invalid blob limit override", "error", err)
	} else {
		store.maxBytes = maxBytes
	}
	if quota, err := ParseBlobPersistQuotaEnv(os.Getenv); err != nil {
		logger.Warn("ignoring invalid persist quota override", "error", err)
	} else {
		store.persistQuota = quota
	}
	if quota, err := ParseBlobStageQuotaEnv(os.Getenv); err != nil {
		logger.Warn("ignoring invalid staging quota override", "error", err)
	} else {
		store.stageQuota = quota
	}
	if limit, err := ParseBlobDownloadMaxBytesEnv(os.Getenv); err != nil {
		logger.Warn("ignoring invalid server-side staging write limit override", "error", err)
	} else {
		store.downloadMax = limit
	}
	if percent, err := ParseBlobDiskMaxPercentEnv(os.Getenv); err != nil {
		logger.Warn("ignoring invalid disk threshold override", "error", err)
	} else {
		store.diskMaxPercent = percent
	}
	return store
}

func ParseBlobMaxBytesEnv(getenv func(string) string) (int64, error) {
	return parseBlobByteEnv(getenv, "NEXTERM_BLOB_MAX_BYTES")
}

func ParseBlobPersistQuotaEnv(getenv func(string) string) (int64, error) {
	return parseBlobByteEnv(getenv, "NEXTERM_BLOB_PERSIST_MAX_BYTES")
}

// ParseBlobStageQuotaEnv reads the per-owner total of staged (non-persisted) files.
func ParseBlobStageQuotaEnv(getenv func(string) string) (int64, error) {
	return parseBlobByteEnv(getenv, "NEXTERM_BLOB_STAGE_MAX_BYTES")
}

// ParseBlobDownloadMaxBytesEnv reads the size cap of one file the server writes into staging on a browser's
// behalf: remote file and archive downloads, terminal recordings and log or recording exports.
func ParseBlobDownloadMaxBytesEnv(getenv func(string) string) (int64, error) {
	return parseBlobByteEnv(getenv, "NEXTERM_BLOB_DOWNLOAD_MAX_BYTES")
}

func ParseBlobDiskMaxPercentEnv(getenv func(string) string) (float64, error) {
	raw := getenv("NEXTERM_BLOB_DISK_MAX_PERCENT")
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value <= 0 || value > 100 {
		return 0, fmt.Errorf("NEXTERM_BLOB_DISK_MAX_PERCENT must be a number in (0, 100], got %q", raw)
	}
	return value, nil
}

func parseBlobByteEnv(getenv func(string) string, key string) (int64, error) {
	raw := getenv(key)
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", key, raw)
	}
	return value, nil
}

func (b *BlobStore) maxBlobBytes() int64 {
	if b.maxBytes > 0 {
		return b.maxBytes
	}
	return DefaultBlobMaxBytes
}

func (b *BlobStore) persistQuotaBytes() int64 {
	if b.persistQuota > 0 {
		return b.persistQuota
	}
	return DefaultBlobPersistQuota
}

func (b *BlobStore) stageQuotaBytes() int64 {
	if b.stageQuota > 0 {
		return b.stageQuota
	}
	return DefaultBlobStageQuota
}

func (b *BlobStore) downloadMaxBytes() int64 {
	if b.downloadMax > 0 {
		return b.downloadMax
	}
	return DefaultBlobDownloadMax
}

func (b *BlobStore) stageMaxEntries() int {
	if b.stageEntries > 0 {
		return b.stageEntries
	}
	return DefaultBlobStageMaxEntries
}

func (b *BlobStore) diskThresholdPercent() float64 {
	if b.diskMaxPercent > 0 {
		return b.diskMaxPercent
	}
	return DefaultBlobDiskMaxPercent
}

func (b *BlobStore) stageRoot() string { return filepath.Join(b.dataDir, "blobs") }
func (b *BlobStore) keepRoot() string  { return filepath.Join(b.dataDir, "files") }

func (b *BlobStore) Stage(w http.ResponseWriter, r *http.Request) {
	persist, err := optionalBool(r, "persist")
	if err != nil {
		http.Error(w, msg.T("The persist parameter is not a valid boolean"), http.StatusBadRequest)
		return
	}
	limit := b.maxBlobBytes()
	if r.ContentLength > limit {
		http.Error(w, blobTooLargeMessage, http.StatusRequestEntityTooLarge)
		return
	}
	if !persist {
		b.stageUpload(w, r, limit)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	root := b.stageRoot()
	if persist {
		b.persistMu.Lock()
		defer b.persistMu.Unlock()
		root = b.keepRoot()
		if err := b.checkPersistQuota(r.ContentLength); err != nil {
			if errors.Is(err, errBlobPersistQuota) {
				http.Error(w, errBlobPersistQuota.Error(), http.StatusInsufficientStorage)
				return
			}
			http.Error(w, msg.T("Failed to get persistent storage usage; try again later"), http.StatusInternalServerError)
			return
		}
		if err := b.checkDiskThreshold(); err != nil {
			if errors.Is(err, errBlobDiskThreshold) {
				http.Error(w, errBlobDiskThreshold.Error(), http.StatusInsufficientStorage)
				return
			}
			http.Error(w, msg.T("Failed to get disk usage. Try again later."), http.StatusInternalServerError)
			return
		}
	}
	dir, id, err := b.createItemDir(root)
	if err != nil {
		http.Error(w, msg.T("The staging directory is unavailable. Try again later."), http.StatusInternalServerError)
		return
	}
	if err := b.writeOwnerMeta(dir, r); err != nil {
		_ = os.RemoveAll(dir)
		http.Error(w, msg.T("Failed to write the staged file. Try again later."), http.StatusInternalServerError)
		return
	}
	name := SafeBlobName(r.URL.Query().Get("name"))
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = os.RemoveAll(dir)
		http.Error(w, msg.T("Failed to create the staged file. Try again later."), http.StatusInternalServerError)
		return
	}
	written, copyErr := io.CopyBuffer(file, r.Body, make([]byte, blobCopyBuffer))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.RemoveAll(dir)
		var maxBytesErr *http.MaxBytesError
		if errors.As(copyErr, &maxBytesErr) {
			http.Error(w, blobTooLargeMessage, http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, msg.T("Failed to write the staged file. Try again later."), http.StatusInternalServerError)
		return
	}
	if persist {
		if err := b.checkPersistQuotaAfterWrite(written); err != nil {
			_ = os.RemoveAll(dir)
			if errors.Is(err, errBlobPersistQuota) {
				http.Error(w, errBlobPersistQuota.Error(), http.StatusInsufficientStorage)
				return
			}
			http.Error(w, msg.T("Failed to get persistent storage usage; try again later"), http.StatusInternalServerError)
			return
		}
	}
	writeBlobJSON(w, stagedBlob{ID: id, Path: id + "/" + name, Bytes: &written})
}

// stageUpload stores a temporary (non-persisted) upload. The owner's quota is charged up front with the declared
// length, or with what the body may still grow to when the length is unknown, so concurrent uploads cannot
// together exceed the quota; the charge is released once the bytes are on disk or the upload failed.
func (b *BlobStore) stageUpload(w http.ResponseWriter, r *http.Request, limit int64) {
	name := SafeBlobName(r.URL.Query().Get("name"))
	dir, id, budget, release, err := b.admitStagedEntry(r, name, r.ContentLength, limit)
	if err != nil {
		writeStageError(w, err)
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, budget)
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = os.RemoveAll(dir)
		http.Error(w, msg.T("Failed to create the staged file. Try again later."), http.StatusInternalServerError)
		return
	}
	written, copyErr := io.CopyBuffer(file, r.Body, make([]byte, blobCopyBuffer))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.RemoveAll(dir)
		var maxBytesErr *http.MaxBytesError
		switch {
		case errors.As(copyErr, &maxBytesErr) && budget < limit:
			http.Error(w, errBlobStageQuota.Error(), http.StatusInsufficientStorage)
		case errors.As(copyErr, &maxBytesErr):
			http.Error(w, blobTooLargeMessage, http.StatusRequestEntityTooLarge)
		default:
			http.Error(w, msg.T("Failed to write the staged file. Try again later."), http.StatusInternalServerError)
		}
		return
	}
	writeBlobJSON(w, stagedBlob{ID: id, Path: id + "/" + name, Bytes: &written})
}

func (b *BlobStore) Reserve(w http.ResponseWriter, r *http.Request) {
	limit := b.maxBlobBytes()
	if r.ContentLength > limit {
		http.Error(w, blobTooLargeMessage, http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	name := SafeBlobName(r.URL.Query().Get("name"))
	dir, id, _, release, err := b.admitStagedEntry(r, name, 0, 0)
	if err != nil {
		writeStageError(w, err)
		return
	}
	release()
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = os.RemoveAll(dir)
		http.Error(w, msg.T("Unable to allocate storage for the file; try again later"), http.StatusInternalServerError)
		return
	}
	if err := file.Close(); err != nil {
		_ = os.RemoveAll(dir)
		http.Error(w, msg.T("Unable to allocate storage for the file; try again later"), http.StatusInternalServerError)
		return
	}
	writeBlobJSON(w, stagedBlob{ID: id, Path: id + "/" + name})
}

func (b *BlobStore) Download(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !ids.Valid(id) {
		http.Error(w, msg.T("The id parameter is invalid"), http.StatusBadRequest)
		return
	}
	path, err := findBlob(b.stageRoot(), id)
	if err != nil {
		http.Error(w, msg.T("The staged file does not exist or has expired"), http.StatusNotFound)
		return
	}
	if !b.canAccess(r, filepath.Dir(path)) {
		http.Error(w, msg.T("The staged file does not exist or has expired"), http.StatusNotFound)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		http.Error(w, msg.T("The staged file is unreadable"), http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, msg.T("The staged file is unreadable"), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", blobContentDisposition(filepath.Base(path)))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), file)
}

func (b *BlobStore) Delete(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !ids.Valid(id) {
		http.Error(w, msg.T("The id parameter is invalid"), http.StatusBadRequest)
		return
	}
	dir := filepath.Join(b.stageRoot(), id)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, msg.T("The staged file does not exist or has expired"), http.StatusNotFound)
		return
	}
	if err != nil || !info.IsDir() {
		http.Error(w, msg.T("The staged file does not exist or has expired"), http.StatusNotFound)
		return
	}
	if !b.canAccess(r, dir) {
		http.Error(w, msg.T("The staged file does not exist or has expired"), http.StatusNotFound)
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		http.Error(w, msg.T("Delete failed; try again later"), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (b *BlobStore) writeOwnerMeta(dir string, r *http.Request) error {
	identity := accountIdentityFrom(r.Context())
	if identity == nil {
		return nil
	}
	encoded, err := json.Marshal(blobMeta{OwnerID: identity.UserID})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, blobMetaName), encoded, 0o600)
}

// canAccess verifies the request identity owns the staged entry; entries without owner metadata are only allowed in
// deployment shapes with no request identity (openAccess). Denial and nonexistence both return 404, not leaking existence.
func (b *BlobStore) canAccess(r *http.Request, dir string) bool {
	identity := accountIdentityFrom(r.Context())
	userID := ""
	if identity != nil {
		userID = identity.UserID
	}
	return b.canAccessDir(dir, userID)
}

// canAccessDir is canAccess split into a per-identity equality check, shared by the HTTP surface and the IPC surface;
// an empty userID means no identity (gateway/auth=off), and only openAccess shapes allow ownerless entries.
func (b *BlobStore) canAccessDir(dir, userID string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, blobMetaName))
	if errors.Is(err, os.ErrNotExist) {
		return b.openAccess
	}
	if err != nil {
		return false
	}
	var meta blobMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return false
	}
	if meta.OwnerID == "" {
		return b.openAccess
	}
	return userID != "" && userID == meta.OwnerID
}

// ResolveStagedPath resolves the relative path (id/name) from a Stage/Reserve response to the staged file's server-side
// absolute path, letting server-side IPC (fs_upload/fs_download/terminal_record_start, etc.) locate browser-staged
// files; responses themselves carry no absolute path, and resolution happens only server-side. userID is the operating user
// injected by the ipc session, with the same ownership rule as the HTTP surface (the IPC surface has no role info, so a
// superadmin cannot resolve others' staging). persist entries are not under the staging root and cannot be resolved here.
// name must equal SafeBlobName(name) (the staged on-disk name); variants with different case, control characters, or leading
// dots are rejected, e.g. .META.JSON would collide with owner metadata on case-insensitive filesystems.
func (b *BlobStore) ResolveStagedPath(rel, userID string) (string, error) {
	id, name, found := strings.Cut(rel, "/")
	if !found || !ids.Valid(id) || name == "" || name != SafeBlobName(name) {
		return "", errStagedNotFound
	}
	dir := filepath.Join(b.stageRoot(), id)
	if !b.canAccessDir(dir, userID) {
		return "", errStagedNotFound
	}
	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errStagedNotFound
	}
	return path, nil
}

// ReserveStagedWrite grants the byte budget for a write the server makes into the staged file at path (as returned
// by ResolveStagedPath) on behalf of userID: the per-file cap, reduced to what is left of the owner's staging quota
// and, when size is positive, to that many bytes.
// The budget is held against the quota, in place of the file's own size, until release is called; release is
// idempotent, and afterwards the file counts with the size it actually reached. It fails with a user-facing error
// when the quota is used up or the disk is past its threshold.
func (b *BlobStore) ReserveStagedWrite(path, userID string, size int64) (int64, func(), error) {
	b.stageMu.Lock()
	defer b.stageMu.Unlock()
	if err := b.checkDiskThreshold(); err != nil {
		return 0, nil, stageError(err)
	}
	usage, _, err := b.chargedUsageLocked(userID, path)
	if err != nil {
		return 0, nil, errBlobStageUsage
	}
	remaining := b.stageQuotaBytes() - usage
	if remaining <= 0 {
		return 0, nil, errBlobStageQuota
	}
	budget := min(remaining, b.downloadMaxBytes())
	if size > 0 {
		budget = min(budget, size)
	}
	return budget, b.reserveLocked(userID, path, budget), nil
}

// admitStagedEntry creates a new staged entry for the request's owner when the entry count, the quota and the disk
// threshold allow it. incoming is the declared body length (zero or negative when unknown) and limit the per-upload
// cap; the returned budget is what the body may write, already charged to the owner until release is called.
func (b *BlobStore) admitStagedEntry(r *http.Request, name string, incoming, limit int64) (string, string, int64, func(), error) {
	owner := requestOwner(r)
	b.stageMu.Lock()
	defer b.stageMu.Unlock()
	usage, entries, err := b.chargedUsageLocked(owner, "")
	if err != nil {
		return "", "", 0, nil, errBlobStageUsage
	}
	remaining := b.stageQuotaBytes() - usage
	budget := limit
	if incoming > 0 {
		budget = incoming
	} else {
		budget = min(limit, remaining)
	}
	if entries >= b.stageMaxEntries() || remaining <= 0 || budget > remaining {
		return "", "", 0, nil, errBlobStageQuota
	}
	if err := b.checkDiskThreshold(); err != nil {
		return "", "", 0, nil, stageError(err)
	}
	dir, id, err := b.createItemDir(b.stageRoot())
	if err != nil {
		return "", "", 0, nil, errBlobStageDir
	}
	if err := b.writeOwnerMeta(dir, r); err != nil {
		_ = os.RemoveAll(dir)
		return "", "", 0, nil, errBlobStageDir
	}
	return dir, id, budget, b.reserveLocked(owner, filepath.Join(dir, name), budget), nil
}

// chargedUsageLocked is the owner's staged bytes on disk plus the budgets still reserved; a file with a live
// reservation, and the file at exclude, count through the reservation instead of their size. b.stageMu is held.
func (b *BlobStore) chargedUsageLocked(owner, exclude string) (int64, int, error) {
	skip := map[string]bool{}
	if exclude != "" {
		skip[exclude] = true
	}
	var reserved int64
	for _, reservation := range b.reservations {
		if reservation.owner == owner {
			skip[reservation.path] = true
			reserved += reservation.bytes
		}
	}
	usage, entries, err := b.stageUsage(owner, skip)
	return usage + reserved, entries, err
}

// reserveLocked records a budget and returns its idempotent release. b.stageMu is held.
func (b *BlobStore) reserveLocked(owner, path string, bytes int64) func() {
	if b.reservations == nil {
		b.reservations = map[uint64]stageReservation{}
	}
	b.nextReservation++
	key := b.nextReservation
	b.reservations[key] = stageReservation{owner: owner, path: path, bytes: bytes}
	var once sync.Once
	return func() {
		once.Do(func() {
			b.stageMu.Lock()
			delete(b.reservations, key)
			b.stageMu.Unlock()
		})
	}
}

// reservedDirs lists the staged entry directories with a write still in flight; the sweeper leaves them alone.
func (b *BlobStore) reservedDirs() map[string]bool {
	b.stageMu.Lock()
	defer b.stageMu.Unlock()
	dirs := make(map[string]bool, len(b.reservations))
	for _, reservation := range b.reservations {
		dirs[filepath.Dir(reservation.path)] = true
	}
	return dirs
}

func stageError(err error) error {
	if errors.Is(err, errBlobDiskThreshold) {
		return errBlobStageDisk
	}
	return errBlobStageUsage
}

func writeStageError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBlobStageUsage) || errors.Is(err, errBlobStageDir) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Error(w, err.Error(), http.StatusInsufficientStorage)
}

// stageUsage sums the staged files and counts the staged entries owned by owner (empty for entries without owner
// metadata), skipping the files in skip. Entries removed concurrently by Delete or the sweeper are ignored.
func (b *BlobStore) stageUsage(owner string, skip map[string]bool) (int64, int, error) {
	root := b.stageRoot()
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	var usage int64
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		entryOwner, ok := stagedOwner(dir)
		if !ok || entryOwner != owner {
			continue
		}
		files, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, 0, err
		}
		count++
		for _, file := range files {
			if !file.Type().IsRegular() || file.Name() == blobMetaName {
				continue
			}
			if skip[filepath.Join(dir, file.Name())] {
				continue
			}
			info, err := file.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return 0, 0, err
			}
			usage += info.Size()
		}
	}
	return usage, count, nil
}

// stagedOwner reads the owner recorded for a staged entry; entries without metadata belong to the empty owner.
// ok is false when the metadata is unreadable, so such an entry is not charged to anyone.
func stagedOwner(dir string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, blobMetaName))
	if errors.Is(err, os.ErrNotExist) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	var meta blobMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", false
	}
	return meta.OwnerID, true
}

func requestOwner(r *http.Request) string {
	if identity := accountIdentityFrom(r.Context()); identity != nil {
		return identity.UserID
	}
	return ""
}

func (b *BlobStore) createItemDir(root string) (string, string, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", "", err
	}
	for range 3 {
		id := b.newID()
		if !ids.Valid(id) {
			return "", "", fmt.Errorf("invalid generated blob id")
		}
		dir := filepath.Join(root, id)
		err := os.Mkdir(dir, 0o700)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return dir, id, err
	}
	return "", "", fmt.Errorf("blob id collision")
}

func (b *BlobStore) checkPersistQuota(incoming int64) error {
	usage, err := b.persistUsage()
	if err != nil {
		return err
	}
	quota := b.persistQuotaBytes()
	if usage >= quota || incoming > 0 && usage+incoming > quota {
		return errBlobPersistQuota
	}
	return nil
}

func (b *BlobStore) checkPersistQuotaAfterWrite(written int64) error {
	usage, err := b.persistUsage()
	if err != nil {
		return err
	}
	quota := b.persistQuotaBytes()
	if written > quota || usage > quota {
		return errBlobPersistQuota
	}
	return nil
}

func (b *BlobStore) checkDiskThreshold() error {
	if err := os.MkdirAll(b.dataDir, 0o700); err != nil {
		return err
	}
	usage, err := b.diskUsage(b.dataDir)
	if err != nil {
		return err
	}
	if usage*100 >= b.diskThresholdPercent() {
		return errBlobDiskThreshold
	}
	return nil
}

func (b *BlobStore) persistUsage() (int64, error) {
	var usage int64
	err := filepath.WalkDir(b.keepRoot(), func(_ string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || entry.Name() == blobMetaName {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		usage += info.Size()
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	return usage, err
}

func SafeBlobName(raw string) string {
	if index := strings.LastIndexAny(raw, `/\`); index >= 0 {
		raw = raw[index+1:]
	}
	raw = strings.TrimSpace(raw)
	cleaned := strings.Map(func(char rune) rune {
		if char == 0 || unicode.IsControl(char) {
			return '_'
		}
		return char
	}, raw)
	cleaned = strings.TrimSpace(strings.TrimLeft(cleaned, "."))
	if cleaned == "" {
		return "blob"
	}
	runes := []rune(cleaned)
	if len(runes) > 120 {
		runes = runes[:120]
	}
	for len(string(runes)) > 240 {
		runes = runes[:len(runes)-1]
	}
	return string(runes)
}

func findBlob(root, id string) (string, error) {
	entries, err := os.ReadDir(filepath.Join(root, id))
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() == blobMetaName {
			continue
		}
		if entry.Type().IsRegular() {
			return filepath.Join(root, id, entry.Name()), nil
		}
	}
	return "", os.ErrNotExist
}

func (b *BlobStore) SweepOnce(ctx context.Context) (int, error) {
	root := b.stageRoot()
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	now := b.now()
	removed := 0
	busy := b.reservedDirs()
	var errs []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		dir := filepath.Join(root, entry.Name())
		if busy[dir] {
			continue
		}
		modified, err := newestModTime(dir, entry)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		age := now.Sub(modified)
		if age < 0 || age <= b.ttl {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// newestModTime is the latest modification of a staged entry: its directory or any file in it, so a file that is
// still being written keeps its entry alive.
func newestModTime(dir string, entry os.DirEntry) (time.Time, error) {
	info, err := entry.Info()
	if err != nil {
		return time.Time{}, err
	}
	newest := info.ModTime()
	if !entry.IsDir() {
		return newest, nil
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, err
	}
	for _, file := range files {
		fileInfo, err := file.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return time.Time{}, err
		}
		if fileInfo.ModTime().After(newest) {
			newest = fileInfo.ModTime()
		}
	}
	return newest, nil
}

func (b *BlobStore) RunSweeper(ctx context.Context) {
	interval := b.sweepEvery
	if interval <= 0 {
		interval = DefaultBlobSweepInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			removed, err := b.SweepOnce(ctx)
			if err != nil && !errors.Is(err, context.Canceled) {
				b.logger.Warn("blob sweep failed", "error", err)
			}
			if removed > 0 {
				b.logger.Info("expired staged blobs removed", "count", removed)
			}
		}
	}
}

func optionalBool(r *http.Request, name string) (bool, error) {
	value := r.URL.Query().Get(name)
	if value == "" {
		return false, nil
	}
	return strconv.ParseBool(value)
}

func writeBlobJSON(w http.ResponseWriter, blob stagedBlob) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		OK   bool       `json:"ok"`
		Data stagedBlob `json:"data"`
	}{OK: true, Data: blob})
}

func blobContentDisposition(name string) string {
	var encoded strings.Builder
	for _, value := range []byte(name) {
		if value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || strings.ContainsRune("-._~", rune(value)) {
			encoded.WriteByte(value)
		} else {
			_, _ = fmt.Fprintf(&encoded, "%%%02X", value)
		}
	}
	return "attachment; filename*=UTF-8''" + encoded.String()
}

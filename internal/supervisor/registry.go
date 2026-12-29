package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
)

const (
	sessionsDirName = "sessions"
	entryName       = "session.json"
	// recordingName is the single recording file of a protocol 2 helper's
	// session; loading the registry removes a session directory that holds one.
	recordingName = "output.raw"
	versionsName  = "versions"
)

type renameRecord struct {
	ExpectedMetadataRevision uint64 `json:"expected_metadata_revision"`
	Title                    string `json:"title"`
	ResultTitle              string `json:"result_title"`
	ResultMetadataRevision   uint64 `json:"result_metadata_revision"`
	ResultTitleChangedAt     int64  `json:"result_title_changed_at,omitempty"`
	Conflict                 bool   `json:"conflict,omitempty"`
}

type registryEntry struct {
	ID               string                  `json:"id"`
	CreatedAt        time.Time               `json:"created_at"`
	Incarnation      string                  `json:"incarnation"`
	Attempt          string                  `json:"attempt,omitempty"`
	Title            string                  `json:"title,omitempty"`
	MetadataRevision uint64                  `json:"metadata_revision,omitempty"`
	TitleChangedAt   int64                   `json:"title_changed_at,omitempty"`
	RenameRequests   map[string]renameRecord `json:"rename_requests,omitempty"`
	Cols             uint32                  `json:"cols"`
	Rows             uint32                  `json:"rows"`
	Command          []string                `json:"command,omitempty"`
	Dir              string                  `json:"dir,omitempty"`
	Running          bool                    `json:"running"`
	ExitCode         *int                    `json:"exit_code,omitempty"`
	Signal           string                  `json:"signal,omitempty"`
	FinishedAt       *time.Time              `json:"finished_at,omitempty"`
	HistoryLimit     uint64                  `json:"history_limit,omitempty"`
}

func (e registryEntry) info() Info {
	info := Info{
		ID:               e.ID,
		CreatedAt:        e.CreatedAt,
		Incarnation:      e.Incarnation,
		Title:            e.Title,
		MetadataRevision: e.MetadataRevision,
		TitleChangedAt:   e.TitleChangedAt,
		Cols:             e.Cols,
		Rows:             e.Rows,
		Dead:             !e.Running,
		ExitCode:         e.ExitCode,
		Signal:           e.Signal,
	}
	if e.FinishedAt != nil {
		finished := *e.FinishedAt
		info.FinishedAt = &finished
	}
	return info
}

func (s *Session) canonicalInfo() Info {
	return s.canonicalInfoWith(listOptions{})
}

func (s *Session) canonicalInfoWith(options listOptions) Info {
	s.mu.RLock()
	defer s.mu.RUnlock()
	info := s.entry.info()
	info.Generation = s.supervisor.generation
	s.historyInfo(&info)
	info.State = s.stateInfoLocked(options.Events, options.EventsAfter)
	if s.state != nil {
		info.WindowTitle = s.state.windowTitle()
	}
	info.Cwd = s.cwd
	info.Activity = s.activityLocked()
	return info
}

func (s *Supervisor) listCanonical(ctx context.Context) ([]Info, error) {
	return s.listCanonicalWith(ctx, listOptions{})
}

// listCanonicalWith lists the PTY sessions; with options.Events each state
// carries the retained events after options.EventsAfter, trimmed so the
// reply fits one frame.
func (s *Supervisor) listCanonicalWith(ctx context.Context, options listOptions) ([]Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.exec != nil {
			continue
		}
		sessions = append(sessions, session)
	}
	s.mu.Unlock()
	infos := make([]Info, 0, len(sessions))
	for _, session := range sessions {
		infos = append(infos, session.canonicalInfoWith(options))
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].ID < infos[j].ID })
	if options.Events {
		trimListEvents(infos, listEventBudget)
	}
	return infos, nil
}

// attachFrom attaches to id. expected, when set, must match the session's
// identity; expectGeneration, when set, must be this helper's generation.
func (s *Supervisor) attachFrom(ctx context.Context, id string, options AttachOptions, expected *Identity, expectGeneration string) (*Attachment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer s.idLocks.lock(id)()
	if err := s.checkGeneration(expectGeneration); err != nil {
		return nil, fmt.Errorf("%w (session %s)", err, id)
	}
	session, err := s.resolveSession(id)
	if err != nil {
		return nil, err
	}
	if expected != nil && !sameIdentity(*expected, session.Identity()) {
		return nil, fmt.Errorf("%w: %s", ErrIdentity, id)
	}
	return session.attach(options)
}

// readHistory reads recorded output of id without attaching; expected is
// required.
func (s *Supervisor) readHistory(ctx context.Context, id string, before uint64, maxBytes int, expected Identity, expectGeneration string) (HistoryChunk, error) {
	if err := ctx.Err(); err != nil {
		return HistoryChunk{}, err
	}
	if err := s.checkGeneration(expectGeneration); err != nil {
		return HistoryChunk{}, fmt.Errorf("%w (session %s)", err, id)
	}
	session, err := s.resolveSession(id)
	if err != nil {
		return HistoryChunk{}, err
	}
	if !sameIdentity(expected, session.Identity()) {
		return HistoryChunk{}, fmt.Errorf("%w: %s", ErrIdentity, id)
	}
	return session.readHistory(before, maxBytes)
}

func (s *Supervisor) Rename(ctx context.Context, request RenameRequest) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	if !ids.Valid(request.RequestID) || !ids.Valid(request.Incarnation) || strings.ContainsRune(request.Title, 0) {
		return Info{}, fmt.Errorf("%w: invalid rename request", ErrInvalidInput)
	}
	defer s.idLocks.lock(request.ID)()
	session, err := s.resolveSession(request.ID)
	if err != nil {
		return Info{}, err
	}
	if session.Identity().Incarnation != request.Incarnation {
		return Info{}, fmt.Errorf("%w: %s", ErrIdentity, request.ID)
	}

	session.mu.Lock()
	current := session.entry.info()
	if record, exists := session.entry.RenameRequests[request.RequestID]; exists {
		session.mu.Unlock()
		if record.ExpectedMetadataRevision != request.ExpectedMetadataRevision || record.Title != request.Title {
			return Info{}, fmt.Errorf("%w: request ID was already used for another rename", ErrInvalidInput)
		}
		current.Title = record.ResultTitle
		current.MetadataRevision = record.ResultMetadataRevision
		current.TitleChangedAt = record.ResultTitleChangedAt
		if record.Conflict {
			return Info{}, &MetadataConflictError{Current: current}
		}
		return current, nil
	}

	updated := session.entry
	record := renameRecord{
		ExpectedMetadataRevision: request.ExpectedMetadataRevision,
		Title:                    request.Title,
		ResultTitle:              current.Title,
		ResultMetadataRevision:   current.MetadataRevision,
		ResultTitleChangedAt:     current.TitleChangedAt,
	}
	if request.ExpectedMetadataRevision != current.MetadataRevision {
		record.Conflict = true
		updated = storeRenameRecord(updated, request.RequestID, record)
		if err := writeEntry(sessionsRoot(s.stateDir), updated); err != nil {
			session.mu.Unlock()
			return Info{}, err
		}
		session.entry.Title = updated.Title
		session.entry.MetadataRevision = updated.MetadataRevision
		session.entry.RenameRequests = updated.RenameRequests
		session.mu.Unlock()
		return Info{}, &MetadataConflictError{Current: current}
	}

	updated.Title = request.Title
	updated.TitleChangedAt = request.TitleChangedAt
	if updated.TitleChangedAt <= current.TitleChangedAt {
		updated.TitleChangedAt = current.TitleChangedAt + 1
	}
	updated.MetadataRevision++
	record.ResultTitle = updated.Title
	record.ResultMetadataRevision = updated.MetadataRevision
	record.ResultTitleChangedAt = updated.TitleChangedAt
	updated = storeRenameRecord(updated, request.RequestID, record)
	if err := writeEntry(sessionsRoot(s.stateDir), updated); err != nil {
		session.mu.Unlock()
		return Info{}, err
	}
	session.entry.Title = updated.Title
	session.entry.MetadataRevision = updated.MetadataRevision
	session.entry.TitleChangedAt = updated.TitleChangedAt
	session.entry.RenameRequests = updated.RenameRequests
	info := updated.info()
	session.mu.Unlock()
	session.notifyMetadata()
	return info, nil
}

func storeRenameRecord(entry registryEntry, requestID string, record renameRecord) registryEntry {
	requests := make(map[string]renameRecord, len(entry.RenameRequests)+1)
	for id, current := range entry.RenameRequests {
		requests[id] = current
	}
	requests[requestID] = record
	entry.RenameRequests = requests
	return entry
}

func sessionsRoot(stateDir string) string {
	return filepath.Join(stateDir, sessionsDirName)
}

func sessionDir(stateDir, id string) string {
	return filepath.Join(sessionsRoot(stateDir), id)
}

func entryPath(stateDir, id string) string {
	return filepath.Join(sessionDir(stateDir, id), entryName)
}

func versionsPath(stateDir, id string) string {
	return filepath.Join(sessionDir(stateDir, id), versionsName)
}

func tombstonePath(stateDir, id string) string {
	return filepath.Join(sessionsRoot(stateDir), id+".delete")
}

// errDamagedEntry marks an entry that was read but does not describe its session. Entries are written without a
// sync, because every resize writes one, so a power cut can leave them empty or partly written.
var errDamagedEntry = errors.New("registry entry is damaged")

func loadRegistry(stateDir string) (map[string]registryEntry, error) {
	root := sessionsRoot(stateDir)
	entries := make(map[string]registryEntry)
	dirents, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read supervisor registry: %w", err)
	}
	for _, dirent := range dirents {
		if !dirent.IsDir() {
			continue
		}
		id := dirent.Name()
		if !ids.Valid(id) {
			continue
		}
		if protocol2Recording(root, id) {
			// A session a protocol 2 helper recorded cannot be served; its
			// directory is removed with the entry it may hold.
			if err := removeRegistryArtifacts(root, id); err != nil {
				return nil, err
			}
			continue
		}
		entry, err := readEntry(root, id)
		if errors.Is(err, errDamagedEntry) {
			// The session cannot be served, but its recording is the user's: leave the directory as it is.
			slog.Warn("skipped a terminal session with a damaged registry entry", "session", id, "error", err)
			continue
		}
		if errors.Is(err, os.ErrNotExist) {
			if err := removeRegistryArtifacts(root, id); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if entry.Running {
			// The helper that ran it is gone, so it has exited.
			entry.Running = false
			entry.ExitCode = nil
			entry.Signal = ""
			finished := time.Now()
			entry.FinishedAt = &finished
			if err := writeEntry(root, entry); err != nil {
				return nil, err
			}
		}
		entries[id] = entry
	}
	return entries, nil
}

// protocol2Recording reports whether the session directory holds the single
// output.raw recording of a protocol 2 helper.
func protocol2Recording(root, id string) bool {
	info, err := os.Lstat(filepath.Join(root, id, recordingName))
	return err == nil && info.Mode().IsRegular()
}

func readEntry(root, id string) (registryEntry, error) {
	data, err := os.ReadFile(filepath.Join(root, id, entryName))
	if err != nil {
		return registryEntry{}, err
	}
	var entry registryEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return registryEntry{}, fmt.Errorf("parse supervisor registry entry for %s: %w: %w", id, errDamagedEntry, err)
	}
	if entry.ID != id {
		return registryEntry{}, fmt.Errorf("%w: supervisor registry entry ID %q does not match directory %q", errDamagedEntry, entry.ID, id)
	}
	return entry, nil
}

func writeEntry(root string, entry registryEntry) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode supervisor registry entry for %s: %w", entry.ID, err)
	}
	path := filepath.Join(root, entry.ID, entryName)
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return fmt.Errorf("write supervisor registry entry for %s: %w", entry.ID, err)
	}
	if err := os.Rename(temp, path); err != nil {
		return fmt.Errorf("commit supervisor registry entry for %s: %w", entry.ID, err)
	}
	return nil
}

func removeRegistryArtifacts(root, id string) error {
	if !ids.Valid(id) {
		return fmt.Errorf("%w: invalid supervisor session ID", ErrInvalidInput)
	}
	original := filepath.Join(root, id)
	tombstone := filepath.Join(root, id+".delete")
	if _, err := os.Lstat(tombstone); err == nil {
		if err := os.RemoveAll(tombstone); err != nil {
			return fmt.Errorf("remove prior supervisor tombstone for %s: %w", id, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect supervisor tombstone for %s: %w", id, err)
	}
	if err := os.Rename(original, tombstone); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("quarantine supervisor artifacts for %s: %w", id, err)
	}
	if err := os.RemoveAll(tombstone); err != nil {
		return fmt.Errorf("remove supervisor tombstone for %s: %w", id, err)
	}
	for _, path := range []string{original, tombstone} {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("supervisor artifact path remains: %s", id)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("verify supervisor artifact cleanup for %s: %w", id, err)
		}
	}
	return nil
}

func openRecording(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: open supervisor recording: %v", ErrUnavailable, err)
	}
	if err := privateRegularFile(info); err != nil {
		return nil, fmt.Errorf("%w: supervisor recording is not a private regular file", ErrUnavailable)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: open supervisor recording: %v", ErrUnavailable, err)
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, fmt.Errorf("%w: supervisor recording changed while opening", ErrUnavailable)
	}
	return file, nil
}

// checkGeneration rejects a request meant for another helper process. An
// empty expectation is accepted only where the protocol allows one.
func (s *Supervisor) checkGeneration(expected string) error {
	if expected != "" && expected != s.generation {
		return fmt.Errorf("%w: expected helper generation %s, this helper is %s", ErrGenerationMismatch, expected, s.generation)
	}
	return nil
}

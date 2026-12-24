package sync

import (
	"cmp"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// E2EEProtocolVersion is the protocol of /sync/e2ee, which is independent of the ordinary sync protocol.
const E2EEProtocolVersion = 1

const e2eePathPrefix = "/sync/e2ee/"

// E2EEManifest is one manifest with its version, which is also the cursor for the next page.
type E2EEManifest struct {
	Version  int64  `json:"version"`
	Manifest []byte `json:"manifest"`
}

type E2EEStateRequest struct {
	Protocol             int   `json:"protocol"`
	KnownLogLength       int64 `json:"known_log_length"`
	KnownManifestVersion int64 `json:"known_manifest_version"`
}

// E2EEStateResponse is one page. While LogMore or ManifestsMore is set, the client asks again after the entries it has,
// and follows the manifests against the complete log.
type E2EEStateResponse struct {
	Protocol        int    `json:"protocol"`
	Mode            string `json:"mode"`
	Generation      int64  `json:"generation"`
	LogLength       int64  `json:"log_length"`
	ManifestVersion int64  `json:"manifest_version"`
	MaxSeq          int64  `json:"max_seq"`
	// ResetTokenHash lets a device keep the value beside its pin. After a restore from a backup that predates a new
	// account key, the device has to send it again, and the key itself is not on any device.
	ResetTokenHash string         `json:"reset_token_hash"`
	Log            [][]byte       `json:"log"`
	LogMore        bool           `json:"log_more"`
	Manifests      []E2EEManifest `json:"manifests"`
	ManifestsMore  bool           `json:"manifests_more"`
	// SessionID is the asking session, which the client's statement names.
	SessionID string `json:"session_id,omitempty"`
	// SessionMember is the member the server links the asking session to; see E2EESession.
	SessionMember *string `json:"session_member,omitempty"`
}

type E2EEIDsRequest struct {
	Protocol   int   `json:"protocol"`
	Generation int64 `json:"generation"`
}

type E2EEIDsResponse struct {
	Protocol        int       `json:"protocol"`
	Generation      int64     `json:"generation"`
	Entries         []IDEntry `json:"entries"`
	ManifestVersion int64     `json:"manifest_version"`
	MaxSeq          int64     `json:"max_seq"`
}

type E2EEPullRequest struct {
	Protocol   int      `json:"protocol"`
	Generation int64    `json:"generation"`
	SinceSeq   int64    `json:"since_seq"`
	IDs        []string `json:"ids,omitempty"`
	MaxBytes   int64    `json:"max_bytes,omitempty"`
}

type E2EEPullResponse struct {
	Protocol        int             `json:"protocol"`
	Generation      int64           `json:"generation"`
	Objects         []WireObjectSeq `json:"objects"`
	ManifestVersion int64           `json:"manifest_version"`
	MaxSeq          int64           `json:"max_seq"`
	NextSeq         int64           `json:"next_seq"`
	CursorDone      bool            `json:"cursor_done"`
}

type E2EECommitRequest struct {
	Protocol       int          `json:"protocol"`
	Generation     int64        `json:"generation"`
	Log            [][]byte     `json:"log,omitempty"`
	Manifest       []byte       `json:"manifest,omitempty"`
	Objects        []WireObject `json:"objects,omitempty"`
	Deletes        []string     `json:"deletes,omitempty"`
	ResetTokenHash string       `json:"reset_token_hash,omitempty"`
	Restore        bool         `json:"restore,omitempty"`
}

type E2EECommitResponse struct {
	Protocol        int   `json:"protocol"`
	LogLength       int64 `json:"log_length"`
	ManifestVersion int64 `json:"manifest_version"`
	MaxSeq          int64 `json:"max_seq"`
	Applied         int   `json:"applied"`
	Skipped         int   `json:"skipped"`
	Deleted         int   `json:"deleted"`
}

// E2EEWaitRequest names what the client has seen. Without KnownMode a change of the mode is noticed only while the
// request waits.
type E2EEWaitRequest struct {
	Protocol             int    `json:"protocol"`
	KnownLogLength       int64  `json:"known_log_length"`
	KnownManifestVersion int64  `json:"known_manifest_version"`
	KnownMode            string `json:"known_mode,omitempty"`
	TimeoutMS            int64  `json:"timeout_ms,omitempty"`
}

type E2EEWaitResponse struct {
	Protocol        int    `json:"protocol"`
	Mode            string `json:"mode"`
	Generation      int64  `json:"generation"`
	LogLength       int64  `json:"log_length"`
	ManifestVersion int64  `json:"manifest_version"`
	Changed         bool   `json:"changed"`
}

// serveE2EE answers the encrypted object protocol. Like the ordinary handler it never logs ids, blobs or device names.
func (h *ObjectHandler) serveE2EE(w http.ResponseWriter, r *http.Request, userID string) {
	action := r.URL.Path[len(e2eePathPrefix):]
	if strings.HasPrefix(action, "switch/") {
		h.serveE2EESwitch(w, r, userID, action)
		return
	}
	if strings.HasPrefix(action, "workspace/") {
		h.serveE2EEWorkspace(w, r, userID, action)
		return
	}
	switch action {
	case "state":
		h.serveE2EEState(w, r, userID)
	case "ids":
		h.serveE2EEIDs(w, r, userID)
	case "pull":
		h.serveE2EEPull(w, r, userID)
	case "commit":
		h.serveE2EECommit(w, r, userID)
	case "wait":
		h.serveE2EEWait(w, r, userID)
	case "session":
		h.serveE2EESession(w, r, userID)
	default:
		http.NotFound(w, r)
	}
}

func e2eeProtocolOK(w http.ResponseWriter, got int) bool {
	if got == E2EEProtocolVersion {
		return true
	}
	writeSyncError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeUnsupported, msg.Sprintf(
		"Encrypted sync protocol mismatch: this device uses protocol %d and the server supports protocol %d. Install the same NexTerm version on both.",
		got, E2EEProtocolVersion)))
	return false
}

func (h *ObjectHandler) e2eeFailed(w http.ResponseWriter, action, userID string, err error) {
	h.logger.Warn("encrypted sync "+action+" failed", "user", userID, "error", err)
	status := syncErrorStatus(err)
	if errors.Is(err, errE2EEConflict) {
		status = http.StatusConflict
	}
	writeSyncError(w, status, err)
}

func (h *ObjectHandler) serveE2EEState(w http.ResponseWriter, r *http.Request, userID string) {
	var request E2EEStateRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	state, err := h.e2ee.state(r.Context(), userID, request.KnownLogLength, request.KnownManifestVersion)
	if err != nil {
		h.e2eeFailed(w, "state", userID, err)
		return
	}
	sessionID := e2eeSessionFrom(r.Context()).ID
	member, err := h.e2ee.sessionMember(r.Context(), userID, sessionID)
	if err != nil {
		h.e2eeFailed(w, "state", userID, err)
		return
	}
	writeSyncJSON(w, http.StatusOK, E2EEStateResponse{SessionID: sessionID, SessionMember: member, Protocol: E2EEProtocolVersion, Mode: state.Mode, Generation: state.Generation,
		LogLength: state.LogLength, ManifestVersion: state.ManifestVersion, MaxSeq: state.MaxSeq, ResetTokenHash: state.ResetToken,
		Log: state.Log, LogMore: state.LogMore, Manifests: state.Manifests, ManifestsMore: state.ManifestsMore})
}

func (h *ObjectHandler) serveE2EEIDs(w http.ResponseWriter, r *http.Request, userID string) {
	var request E2EEIDsRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	refs, manifestVersion, maxSeq, err := h.e2ee.ids(r.Context(), userID, request.Generation)
	if err != nil {
		h.e2eeFailed(w, "ids", userID, err)
		return
	}
	entries := make([]IDEntry, 0, len(refs))
	for id, ref := range refs {
		entries = append(entries, IDEntry{ID: id, Seq: ref.seq, BlobHash: hex.EncodeToString(ref.hash[:])})
	}
	slices.SortFunc(entries, func(a, b IDEntry) int { return cmp.Compare(a.Seq, b.Seq) })
	h.logger.Info("encrypted sync ids", "user", userID, "entries", len(entries), "max_seq", maxSeq)
	writeSyncJSON(w, http.StatusOK, E2EEIDsResponse{Protocol: E2EEProtocolVersion, Generation: request.Generation,
		Entries: entries, ManifestVersion: manifestVersion, MaxSeq: maxSeq})
}

func (h *ObjectHandler) serveE2EEPull(w http.ResponseWriter, r *http.Request, userID string) {
	var request E2EEPullRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	pulled, err := h.e2ee.pull(r.Context(), userID, request.Generation, request.SinceSeq, request.IDs, request.MaxBytes)
	if err != nil {
		h.e2eeFailed(w, "pull", userID, err)
		return
	}
	if len(pulled.Objects) > 0 {
		h.logger.Info("encrypted sync pull", "user", userID, "since_seq", request.SinceSeq, "returned", len(pulled.Objects),
			"next_seq", pulled.NextSeq, "cursor_done", pulled.CursorDone)
	}
	writeSyncJSON(w, http.StatusOK, E2EEPullResponse{Protocol: E2EEProtocolVersion, Generation: request.Generation, Objects: pulled.Objects,
		ManifestVersion: pulled.ManifestVersion, MaxSeq: pulled.MaxSeq, NextSeq: pulled.NextSeq, CursorDone: pulled.CursorDone})
}

func (h *ObjectHandler) serveE2EECommit(w http.ResponseWriter, r *http.Request, userID string) {
	var request E2EECommitRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	session := e2eeSessionFrom(r.Context())
	result, err := h.e2ee.commit(r.Context(), userID, e2eeCommit{SessionID: session.ID, Generation: request.Generation, Log: request.Log, Manifest: request.Manifest,
		Objects: request.Objects, Deletes: request.Deletes, ResetTokenHash: request.ResetTokenHash, Restore: request.Restore})
	if err != nil {
		h.e2eeFailed(w, "commit", userID, err)
		return
	}
	h.logger.Info("encrypted sync commit", "user", userID, "log_entries", len(request.Log), "received", len(request.Objects),
		"applied", result.Applied, "skipped", result.Skipped, "deleted", result.Deleted, "max_seq", result.MaxSeq, "restore", request.Restore)
	if session.Committed != nil && !result.Membership.empty() {
		session.Committed(result.Membership)
	}
	notifyHeadChanged(userID)
	_ = ipc.Emit(r.Context(), h.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: userID})
	writeSyncJSON(w, http.StatusOK, E2EECommitResponse{Protocol: E2EEProtocolVersion, LogLength: result.LogLength,
		ManifestVersion: result.ManifestVersion, MaxSeq: result.MaxSeq, Applied: result.Applied, Skipped: result.Skipped, Deleted: result.Deleted})
}

// serveE2EEWait answers as soon as the log, the manifest, the mode or the generation changes, or when the timeout passes.
func (h *ObjectHandler) serveE2EEWait(w http.ResponseWriter, r *http.Request, userID string) {
	var request E2EEWaitRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	timeout := time.Duration(request.TimeoutMS) * time.Millisecond
	if request.TimeoutMS <= 0 || request.TimeoutMS > maxHeadWait.Milliseconds() {
		timeout = maxHeadWait
	}
	timeout = max(timeout, minHeadWait)
	// Register before the first read so a commit between the read and the wait is not missed.
	changed, stop := watchHead(userID)
	defer stop()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	recheck := time.NewTicker(headWaitRecheck)
	defer recheck.Stop()
	var first *e2eePosition
	for {
		position, err := h.e2ee.position(r.Context(), userID)
		if err != nil {
			if r.Context().Err() == nil {
				h.e2eeFailed(w, "wait", userID, err)
			}
			return
		}
		if first == nil {
			first = &e2eePosition{Mode: cmp.Or(request.KnownMode, position.Mode), Generation: position.Generation}
		}
		response := E2EEWaitResponse{Protocol: E2EEProtocolVersion, Mode: position.Mode, Generation: position.Generation,
			LogLength: position.LogLength, ManifestVersion: position.ManifestVersion,
			Changed: position.LogLength != request.KnownLogLength || position.ManifestVersion != request.KnownManifestVersion ||
				position.Mode != first.Mode || position.Generation != first.Generation}
		if response.Changed {
			writeSyncJSON(w, http.StatusOK, response)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			writeSyncJSON(w, http.StatusOK, response)
			return
		case <-changed:
		case <-recheck.C:
		}
	}
}

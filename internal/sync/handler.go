package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"gorm.io/gorm"
)

// WithUserID/UserIDFromContext delegate to the same implementation in the ipc package: /rpc (account session) and /sync/v2 share the same identity key.
func WithUserID(ctx context.Context, userID string) context.Context {
	return ipc.WithUserID(ctx, userID)
}

func UserIDFromContext(ctx context.Context) (string, bool) {
	return ipc.UserIDFromContext(ctx)
}

type PushRequest struct {
	Protocol  int          `json:"protocol"`
	KnownHead string       `json:"known_head"`
	Objects   []WireObject `json:"objects"`
}

type PushResponse struct {
	Protocol int    `json:"protocol"`
	Head     string `json:"head"`
	MaxSeq   int64  `json:"max_seq"`
	Applied  int    `json:"applied"`
	Skipped  int    `json:"skipped"`
}

type PullRequest struct {
	Protocol int      `json:"protocol"`
	SinceSeq int64    `json:"since_seq"`
	IDs      []string `json:"ids,omitempty"`
	MaxBytes int64    `json:"max_bytes,omitempty"`
}

type PullResponse struct {
	Protocol   int             `json:"protocol"`
	Objects    []WireObjectSeq `json:"objects"`
	Head       string          `json:"head"`
	MaxSeq     int64           `json:"max_seq"`
	NextSeq    int64           `json:"next_seq"`
	CursorDone bool            `json:"cursor_done"`
}

type IDsRequest struct {
	Protocol  int    `json:"protocol"`
	KnownHead string `json:"known_head,omitempty"`
}

type IDsResponse struct {
	Protocol  int       `json:"protocol"`
	Entries   []IDEntry `json:"entries"`
	Head      string    `json:"head"`
	MaxSeq    int64     `json:"max_seq"`
	Unchanged bool      `json:"unchanged,omitempty"`
}

type DeleteRequest struct {
	Protocol  int    `json:"protocol"`
	KnownHead string `json:"known_head"`
	ID        string `json:"id"`
	BlobHash  string `json:"blob_hash"`
}

type DeleteResponse struct {
	Protocol int    `json:"protocol"`
	Head     string `json:"head"`
	MaxSeq   int64  `json:"max_seq"`
	Deleted  bool   `json:"deleted"`
}

// ObjectHandler is the HTTP entry of the server-side blind store: it only recognizes the session identity, never interprets object content, and never records object details.
type ObjectHandler struct {
	store  *objectStore
	e2ee   *e2eeStore
	logger *slog.Logger
	events ipc.Emitter
	// workspace is nil without an engine, which reads the data of the browser workspace.
	workspace *workspaceServer
}

func NewObjectHandler(db *gorm.DB, logger *slog.Logger) *ObjectHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &ObjectHandler{store: newObjectStore(db), e2ee: newE2EEStore(db), logger: logger}
}

func (h *ObjectHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(protocolHeader, strconv.Itoa(ProtocolVersion))
	w.Header().Add("Vary", "Accept-Encoding")
	buffered := newSyncResponseWriter(w, acceptsGzip(r))
	defer buffered.Close()
	w = buffered
	userID, ok := UserIDFromContext(r.Context())
	if !ok || userID == "" {
		writeSyncError(w, http.StatusUnauthorized, ipc.NewError(ipc.CodeForbidden, msg.T("The session is invalid or missing; sign in again")))
		return
	}
	if strings.HasPrefix(r.URL.Path, e2eePathPrefix) {
		w.Header().Del(protocolHeader)
		h.serveE2EE(w, r, userID)
		return
	}
	switch r.URL.Path {
	case "/sync/v2/push":
		h.servePush(w, r, userID)
	case "/sync/v2/pull":
		h.servePull(w, r, userID)
	case "/sync/v2/ids":
		h.serveIDs(w, r, userID)
	case "/sync/v2/delete":
		h.serveDelete(w, r, userID)
	case "/sync/v2/wait":
		h.serveWait(w, r, userID)
	default:
		http.NotFound(w, r)
	}
}

func (h *ObjectHandler) serveDelete(w http.ResponseWriter, r *http.Request, userID string) {
	var request DeleteRequest
	if !decodeSyncRequest(w, r, &request) {
		return
	}
	if request.Protocol != ProtocolVersion {
		writeSyncError(w, http.StatusBadRequest, protocolMismatchError(request.Protocol))
		return
	}
	head, maxSeq, err := h.store.deleteObject(r.Context(), userID, request.ID, request.KnownHead, request.BlobHash)
	if errors.Is(err, errHeadMismatch) {
		writeSyncError(w, http.StatusConflict, ipc.NewError(ipc.CodeForbidden,
			msg.T("The server data has changed. Fetch the sync manifest again before confirming the clear.")))
		return
	}
	if err != nil {
		h.logger.Warn("sync delete failed", "user", userID, "error", err)
		writeSyncError(w, syncErrorStatus(err), err)
		return
	}
	h.logger.Info("sync delete", "user", userID, "max_seq", maxSeq)
	notifyHeadChanged(userID)
	_ = ipc.Emit(r.Context(), h.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: userID})
	writeSyncJSON(w, http.StatusOK, DeleteResponse{Protocol: ProtocolVersion, Head: head, MaxSeq: maxSeq, Deleted: true})
}

func (h *ObjectHandler) servePush(w http.ResponseWriter, r *http.Request, userID string) {
	var request PushRequest
	if !decodeSyncRequest(w, r, &request) {
		return
	}
	if request.Protocol != ProtocolVersion {
		err := protocolMismatchError(request.Protocol)
		h.logger.Warn("sync push failed", "user", userID, "error", err)
		writeSyncError(w, http.StatusBadRequest, err)
		return
	}
	applied, skipped, head, maxSeq, err := h.store.push(r.Context(), userID, request.KnownHead, request.Objects)
	if errors.Is(err, errHeadMismatch) {
		h.logger.Warn("sync push head conflict", "user", userID, "known_head", shortSyncHead(request.KnownHead))
		writeSyncError(w, http.StatusConflict, ipc.NewError(ipc.CodeForbidden,
			msg.T("The server-side sync state has changed: another device updated or rolled back the data. Pull and merge first, then push the local changes.")))
		return
	}
	if err != nil {
		h.logger.Warn("sync push failed", "user", userID, "error", err)
		writeSyncError(w, syncErrorStatus(err), err)
		return
	}
	h.logger.Info("sync push", "user", userID, "received", len(request.Objects), "applied", applied, "skipped", skipped, "max_seq", maxSeq)
	if applied > 0 {
		notifyHeadChanged(userID)
		_ = ipc.Emit(r.Context(), h.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: userID})
	}
	writeSyncJSON(w, http.StatusOK, PushResponse{
		Protocol: ProtocolVersion, Head: head, MaxSeq: maxSeq, Applied: applied, Skipped: skipped,
	})
}

func (h *ObjectHandler) servePull(w http.ResponseWriter, r *http.Request, userID string) {
	var request PullRequest
	if !decodeSyncRequest(w, r, &request) {
		return
	}
	if request.Protocol != ProtocolVersion {
		err := protocolMismatchError(request.Protocol)
		h.logger.Warn("sync pull failed", "user", userID, "error", err)
		writeSyncError(w, http.StatusBadRequest, err)
		return
	}
	objects, head, maxSeq, nextSeq, cursorDone, err := h.store.pull(r.Context(), userID, request.SinceSeq, request.IDs, request.MaxBytes)
	if err != nil {
		h.logger.Warn("sync pull failed", "user", userID, "error", err)
		writeSyncError(w, syncErrorStatus(err), err)
		return
	}
	if !h.stillOrdinary(w, r, userID) {
		return
	}
	if len(objects) > 0 {
		h.logger.Info("sync pull", "user", userID, "since_seq", request.SinceSeq, "returned", len(objects), "next_seq", nextSeq, "cursor_done", cursorDone)
	}
	writeSyncJSON(w, http.StatusOK, PullResponse{
		Protocol: ProtocolVersion, Objects: objects, Head: head, MaxSeq: maxSeq, NextSeq: nextSeq, CursorDone: cursorDone,
	})
}

func (h *ObjectHandler) serveIDs(w http.ResponseWriter, r *http.Request, userID string) {
	var request IDsRequest
	if !decodeSyncRequest(w, r, &request) {
		return
	}
	if request.Protocol != ProtocolVersion {
		err := protocolMismatchError(request.Protocol)
		h.logger.Warn("sync ids failed", "user", userID, "error", err)
		writeSyncError(w, http.StatusBadRequest, err)
		return
	}
	head, err := h.store.currentHead(r.Context(), userID)
	if err != nil {
		h.logger.Warn("sync ids failed", "user", userID, "error", err)
		writeSyncError(w, syncErrorStatus(err), err)
		return
	}
	maxSeq, err := h.store.maxSeq(r.Context(), userID)
	if err != nil {
		h.logger.Warn("sync ids failed", "user", userID, "error", err)
		writeSyncError(w, syncErrorStatus(err), err)
		return
	}
	if request.KnownHead != "" && request.KnownHead == head {
		if !h.stillOrdinary(w, r, userID) {
			return
		}
		writeSyncJSON(w, http.StatusOK, IDsResponse{Protocol: ProtocolVersion, Head: head, MaxSeq: maxSeq, Unchanged: true})
		return
	}
	entries, head, maxSeq, err := h.store.idList(r.Context(), userID)
	if err != nil {
		h.logger.Warn("sync ids failed", "user", userID, "error", err)
		writeSyncError(w, syncErrorStatus(err), err)
		return
	}
	if !h.stillOrdinary(w, r, userID) {
		return
	}
	h.logger.Info("sync ids", "user", userID, "entries", len(entries), "max_seq", maxSeq)
	writeSyncJSON(w, http.StatusOK, IDsResponse{
		Protocol: ProtocolVersion, Entries: entries, Head: head, MaxSeq: maxSeq,
	})
}

// stillOrdinary answers with the refusal and returns false for an encrypted account. It runs after the reads of an
// answer, so an account that is switched meanwhile never sends a partly cleared object list as a complete one.
func (h *ObjectHandler) stillOrdinary(w http.ResponseWriter, r *http.Request, userID string) bool {
	if err := h.store.requireOrdinary(r.Context(), h.store.db, userID, false); err != nil {
		writeSyncError(w, syncErrorStatus(err), err)
		return false
	}
	return true
}

// shortSyncHead keeps only the first 8 characters of the sync head for log correlation; the full head never goes into logs.
func shortSyncHead(head string) string {
	if len(head) > 8 {
		return head[:8]
	}
	return head
}

func decodeSyncRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	body := r.Body
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		compressed, err := gzip.NewReader(body)
		if err != nil {
			writeSyncError(w, http.StatusBadRequest, ipc.BadParam(msg.Errorf("The request body is not valid gzip data: %w", err)))
			return false
		}
		defer compressed.Close()
		body = compressed
	}
	r.Body = http.MaxBytesReader(w, body, maxSyncObjectBytes*2)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeSyncError(w, http.StatusBadRequest, ipc.BadParam(msg.Errorf("The request body is not valid JSON: %w", err)))
		return false
	}
	return true
}

func acceptsGzip(r *http.Request) bool {
	for _, value := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		parts := strings.Split(value, ";")
		if !strings.EqualFold(strings.TrimSpace(parts[0]), "gzip") {
			continue
		}
		accepted := true
		for _, parameter := range parts[1:] {
			keyValue := strings.SplitN(strings.TrimSpace(parameter), "=", 2)
			if len(keyValue) != 2 || !strings.EqualFold(keyValue[0], "q") {
				continue
			}
			quality, err := strconv.ParseFloat(keyValue[1], 64)
			if err != nil || quality <= 0 {
				accepted = false
			}
		}
		if accepted {
			return true
		}
	}
	return false
}

type syncResponseWriter struct {
	parent     http.ResponseWriter
	acceptGzip bool
	status     int
	body       bytes.Buffer
}

func newSyncResponseWriter(parent http.ResponseWriter, acceptGzip bool) *syncResponseWriter {
	return &syncResponseWriter{parent: parent, acceptGzip: acceptGzip, status: http.StatusOK}
}

func (w *syncResponseWriter) Header() http.Header {
	return w.parent.Header()
}

func (w *syncResponseWriter) WriteHeader(status int) {
	w.status = status
}

func (w *syncResponseWriter) Write(payload []byte) (int, error) {
	return w.body.Write(payload)
}

func (w *syncResponseWriter) Close() error {
	raw := w.body.Bytes()
	if w.acceptGzip && len(raw) >= 1024 {
		var compressed bytes.Buffer
		compressor := gzip.NewWriter(&compressed)
		if _, err := compressor.Write(raw); err != nil {
			_ = compressor.Close()
			return err
		}
		if err := compressor.Close(); err != nil {
			return err
		}
		if compressed.Len() < len(raw) {
			w.parent.Header().Set("Content-Encoding", "gzip")
			w.parent.WriteHeader(w.status)
			_, err := w.parent.Write(compressed.Bytes())
			return err
		}
	}
	w.parent.WriteHeader(w.status)
	_, err := w.parent.Write(raw)
	return err
}

func syncErrorStatus(err error) int {
	normalized := ipc.NormalizeError(err)
	switch normalized.Code {
	case ipc.CodeBadParam, ipc.CodeUnsupported:
		return http.StatusBadRequest
	case ipc.CodeForbidden:
		return http.StatusForbidden
	case ipc.CodeNotFound:
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

func writeSyncJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeSyncError(w http.ResponseWriter, status int, err error) {
	writeSyncJSON(w, status, ipc.Failure(ipc.NormalizeError(err)))
}

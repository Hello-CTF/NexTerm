package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/transcriptshare"
)

// Transcript share links: an account uploads an encrypted terminal history replay and gets a time-limited public
// link. Management lives under /share/transcripts (account session, CSRF on writes); the public side is
// GET /share/replay/{token}, which serves the SPA, and GET /share/replay/{token}/data, which serves the ciphertext.
// The decryption key stays in the link's fragment and never reaches the server.

// transcriptSweepInterval is how often expired and revoked replay ciphertext is deleted.
const transcriptSweepInterval = 10 * time.Minute

type transcriptLinkView struct {
	ID             string `json:"id"`
	OwnerID        string `json:"owner_id"`
	TranscriptID   string `json:"transcript_id"`
	Label          string `json:"label,omitempty"`
	Size           int64  `json:"size"`
	CreatedAt      int64  `json:"created_at"`
	ExpiresAt      int64  `json:"expires_at"`
	RevokedAt      int64  `json:"revoked_at,omitempty"`
	LastAccessedAt int64  `json:"last_accessed_at,omitempty"`
}

func newTranscriptLinkView(link *sharing.TranscriptLink) transcriptLinkView {
	return transcriptLinkView{
		ID: link.ID, OwnerID: link.OwnerID, TranscriptID: link.TranscriptID, Label: link.Label, Size: link.Size,
		CreatedAt: link.CreatedAt, ExpiresAt: link.ExpiresAt, RevokedAt: link.RevokedAt, LastAccessedAt: link.LastAccessedAt,
	}
}

func (s *Server) transcriptSharesEnabled() bool {
	return !s.options.SyncOnly && s.previews != nil && s.previews.TranscriptSharesEnabled()
}

// mountTranscriptShareRoutes mounts the account-side management routes.
func (s *Server) mountTranscriptShareRoutes(mux *http.ServeMux) {
	if !s.transcriptSharesEnabled() {
		return
	}
	mux.Handle("GET /share/transcripts", s.accountGuard(s.requireAccountSession(http.HandlerFunc(s.serveTranscriptLinkList))))
	mux.Handle("POST /share/transcripts", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(http.HandlerFunc(s.serveTranscriptLinkCreate)))))
	mux.Handle("POST /share/transcripts/{id}/revoke", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(http.HandlerFunc(s.serveTranscriptLinkRevoke)))))
}

// mountTranscriptReplayRoutes mounts the public replay page and its ciphertext.
func (s *Server) mountTranscriptReplayRoutes(mux *http.ServeMux, page http.Handler) {
	if !s.transcriptSharesEnabled() {
		return
	}
	mux.HandleFunc("GET /share/replay/{token}", func(w http.ResponseWriter, r *http.Request) {
		servePreviewPage(page, w, r)
	})
	mux.HandleFunc("GET /share/replay/{token}/data", s.serveTranscriptReplayData)
}

// startTranscriptSweep runs the replay ciphertext sweeper until the returned stop function is called.
func (s *Server) startTranscriptSweep() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(transcriptSweepInterval)
		defer ticker.Stop()
		for {
			if err := s.previews.SweepTranscriptShares(ctx); err != nil && ctx.Err() == nil && s.logger != nil {
				s.logger.Warn("transcript share sweep failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// serveTranscriptLinkCreate handles POST /share/transcripts?transcript_id=&ttl_ms=&label=: the body is the encrypted
// replay envelope (application/octet-stream, at most transcriptshare.MaxEnvelopeBytes). The response is the only one
// carrying the token.
func (s *Server) serveTranscriptLinkCreate(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > transcriptshare.MaxEnvelopeBytes {
		writeAccountError(w, http.StatusRequestEntityTooLarge, sharing.ErrTranscriptTooLarge)
		return
	}
	values := r.URL.Query()
	ttlMS := int64(0)
	if raw := values.Get("ttl_ms"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("Invalid share validity format")))
			return
		}
		ttlMS = parsed
	}
	r.Body = http.MaxBytesReader(w, r.Body, transcriptshare.MaxEnvelopeBytes+1)
	link, token, err := s.previews.CreateTranscriptLink(r.Context(), accountIdentityFrom(r.Context()),
		values.Get("transcript_id"), values.Get("label"), time.Duration(ttlMS)*time.Millisecond, r.Body)
	if errors.Is(err, sharing.ErrTranscriptTooLarge) {
		writeAccountError(w, http.StatusRequestEntityTooLarge, sharing.ErrTranscriptTooLarge)
		return
	}
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, struct {
		transcriptLinkView
		Token string `json:"token"`
	}{transcriptLinkView: newTranscriptLinkView(link), Token: token})
}

func (s *Server) serveTranscriptLinkList(w http.ResponseWriter, r *http.Request) {
	links, err := s.previews.ListTranscriptLinks(r.Context(), accountIdentityFrom(r.Context()), r.URL.Query().Get("transcript_id"))
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	views := make([]transcriptLinkView, 0, len(links))
	for _, link := range links {
		views = append(views, newTranscriptLinkView(link))
	}
	writeAccountJSON(w, http.StatusOK, map[string][]transcriptLinkView{"links": views})
}

func (s *Server) serveTranscriptLinkRevoke(w http.ResponseWriter, r *http.Request) {
	if err := s.previews.RevokeTranscriptLink(r.Context(), accountIdentityFrom(r.Context()), r.PathValue("id")); err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// serveTranscriptReplayData serves a link's ciphertext to anyone holding the token, throttled per client address
// like preview links: only unknown tokens count toward the backoff. An unknown token answers 404, a revoked or
// expired link 410, and neither says more than that.
func (s *Server) serveTranscriptReplayData(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := "replay-resolve|" + clientIP(r)
	if !s.previewResolve.Allow(key) {
		writeAccountError(w, http.StatusTooManyRequests, ipc.NewError(ipc.CodeForbidden, msg.T("Too many attempts; try again later")))
		return
	}
	replay, err := s.previews.OpenTranscriptReplay(r.Context(), r.PathValue("token"))
	switch {
	case err == nil:
		s.previewResolve.RecordSuccess(key)
	case errors.Is(err, sharing.ErrTokenNotFound):
		s.previewResolve.RecordFailure(key)
		writeAccountError(w, http.StatusNotFound, ipc.NewError(ipc.CodeNotFound, msg.T("The share link is invalid")))
		return
	case errors.Is(err, sharing.ErrTranscriptLinkRevoked):
		writeAccountError(w, http.StatusGone, ipc.NewError(ipc.CodeNotFound, msg.T("The share link has been revoked")))
		return
	case errors.Is(err, sharing.ErrTranscriptLinkExpired):
		writeAccountError(w, http.StatusGone, ipc.NewError(ipc.CodeNotFound, msg.T("The share link has expired")))
		return
	default:
		writeAccountError(w, http.StatusInternalServerError, ipc.NewError(ipc.CodeInternal, msg.T("The share is temporarily unavailable")))
		return
	}
	defer replay.File.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(replay.Size, 10))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, replay.File)
}

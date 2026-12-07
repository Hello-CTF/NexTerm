package sharing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"github.com/Hello-CTF/NexTerm/internal/transcriptshare"
	"gorm.io/gorm"
)

// Transcript share links publish one terminal history as a replay anyone with the link can watch until it expires.
// The client encrypts the replay (internal/transcriptshare) and keeps the key in the link's URL fragment, so the
// server stores and serves only ciphertext. The ciphertext lives in a file per link under the transcript share
// directory rather than in the database: a replay may be tens of MiB, more than MySQL's default max_allowed_packet,
// and keeping it out of the rows keeps every supported backend on the same path.

const (
	auditKindTranscriptCreate = "share_transcript_create"
	auditKindTranscriptRevoke = "share_transcript_revoke"
	auditKindTranscriptAccess = "share_transcript_access"

	defaultTranscriptLinkTTL = 24 * time.Hour
	maxTranscriptLabelRunes  = 120

	// transcriptOrphanGrace keeps a file the sweeper finds without a row for this long, so a create still between
	// writing its file and committing its row is never swept.
	transcriptOrphanGrace = time.Hour
	// transcriptRowRetention is how long rows of ended links stay listed after they expire or are revoked.
	transcriptRowRetention = 7 * 24 * time.Hour

	transcriptUploadPrefix = ".upload-"
)

var (
	ErrTranscriptLinkRevoked = ipc.NewError(ipc.CodeForbidden, "分享链接已撤销")
	ErrTranscriptLinkExpired = ipc.NewError(ipc.CodeForbidden, "分享链接已过期")
	// ErrTranscriptTooLarge rejects a replay over transcriptshare.MaxEnvelopeBytes.
	ErrTranscriptTooLarge = ipc.NewError(ipc.CodeBadParam, fmt.Sprintf("回放内容加密后超过 %d MiB 上限，无法分享", transcriptshare.MaxEnvelopeBytes>>20))
	// ErrTranscriptSharesDisabled means the server has no transcript share directory.
	ErrTranscriptSharesDisabled = ipc.NewError(ipc.CodeUnsupported, "该服务器未启用终端历史分享")
)

// WithTranscriptStore enables transcript share links, keeping their ciphertext under dir.
func WithTranscriptStore(dir string) Option {
	return func(s *Service) {
		s.transcriptDir = dir
	}
}

// TranscriptSharesEnabled reports whether the service stores transcript share links.
func (s *Service) TranscriptSharesEnabled() bool { return s.transcriptDir != "" }

// TranscriptLink is the owner's view of a transcript share link; it never carries the token or the key.
type TranscriptLink struct {
	ID             string
	OwnerID        string
	TranscriptID   string
	Label          string
	Size           int64
	CreatedAt      int64
	ExpiresAt      int64
	RevokedAt      int64
	LastAccessedAt int64
}

func newTranscriptLink(row *store.ShareTranscriptLink) *TranscriptLink {
	link := &TranscriptLink{
		ID: row.ID, OwnerID: row.OwnerID, TranscriptID: row.TranscriptID, Label: row.Label, Size: row.Size,
		CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt,
	}
	if row.RevokedAt != nil {
		link.RevokedAt = *row.RevokedAt
	}
	if row.LastAccessedAt != nil {
		link.LastAccessedAt = *row.LastAccessedAt
	}
	return link
}

type transcriptAuditPayload struct {
	Action       string `json:"action"`
	ShareID      string `json:"share_id,omitempty"`
	TranscriptID string `json:"transcript_id,omitempty"`
	OwnerID      string `json:"owner_id,omitempty"`
	Requester    string `json:"requester"`
	Outcome      string `json:"outcome"`
	Reason       string `json:"reason,omitempty"`
	Size         int64  `json:"size,omitempty"`
}

func (s *Service) transcriptPath(id string) string {
	return filepath.Join(s.transcriptDir, id)
}

// CreateTranscriptLink stores the encrypted replay read from body (at most transcriptshare.MaxEnvelopeBytes) and
// creates its link. The raw token is returned only here; the row and its create audit commit in one transaction, and
// the file is removed again when they do not.
func (s *Service) CreateTranscriptLink(ctx context.Context, identity *account.Identity, transcriptID, label string, ttl time.Duration, body io.Reader) (*TranscriptLink, string, error) {
	if !s.TranscriptSharesEnabled() {
		return nil, "", ErrTranscriptSharesDisabled
	}
	if err := store.EnsureID(transcriptID); err != nil {
		return nil, "", err
	}
	label = strings.TrimSpace(label)
	if !utf8.ValidString(label) || utf8.RuneCountInString(label) > maxTranscriptLabelRunes {
		return nil, "", ipc.BadParam(fmt.Errorf("分享标签不能超过 %d 个字符", maxTranscriptLabelRunes))
	}
	ttl, err := normalizeTTL(ttl, defaultTranscriptLinkTTL)
	if err != nil {
		return nil, "", err
	}
	token, err := randomSecret(linkTokenBytes)
	if err != nil {
		return nil, "", err
	}
	id := ids.New()
	size, err := s.storeTranscriptFile(id, body)
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	row := store.ShareTranscriptLink{
		ID: id, OwnerID: identity.UserID, TranscriptID: transcriptID, Label: label,
		TokenHash: hashSecret(token), Size: size, CreatedAt: now, ExpiresAt: now + ttl.Milliseconds(),
	}
	payload := transcriptAuditPayload{
		Action: "create", ShareID: id, TranscriptID: transcriptID, OwnerID: identity.UserID,
		Requester: identity.UserID, Outcome: "allow", Size: size,
	}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := query.Use(tx).ShareTranscriptLink.WithContext(ctx).Create(&row); err != nil {
			return dbError(err)
		}
		return s.writeTranscriptAudit(ctx, tx, auditKindTranscriptCreate, payload)
	}); err != nil {
		_ = os.Remove(s.transcriptPath(id))
		return nil, "", err
	}
	return newTranscriptLink(&row), token, nil
}

// storeTranscriptFile writes body to the link's file through a temporary file, rejecting an empty body, a body
// that is not a transcript share envelope, and one over the size cap.
func (s *Service) storeTranscriptFile(id string, body io.Reader) (int64, error) {
	if err := os.MkdirAll(s.transcriptDir, 0o700); err != nil {
		return 0, ipc.WrapError(ipc.CodeInternal, "无法保存分享内容", err)
	}
	file, err := os.CreateTemp(s.transcriptDir, transcriptUploadPrefix+"*")
	if err != nil {
		return 0, ipc.WrapError(ipc.CodeInternal, "无法保存分享内容", err)
	}
	temporary := file.Name()
	keep := false
	defer func() {
		if !keep {
			_ = file.Close()
			_ = os.Remove(temporary)
		}
	}()
	head := make([]byte, 5)
	read, err := io.ReadFull(body, head)
	if err != nil || !bytes.Equal(head[:4], []byte("NXRS")) || head[4] != transcriptshare.Version {
		if read == 0 && errors.Is(err, io.EOF) {
			return 0, ipc.BadParam(errors.New("分享内容为空"))
		}
		return 0, ipc.BadParam(errors.New("分享内容格式不正确"))
	}
	if _, err := file.Write(head); err != nil {
		return 0, ipc.WrapError(ipc.CodeInternal, "无法保存分享内容", err)
	}
	copied, err := io.Copy(file, io.LimitReader(body, transcriptshare.MaxEnvelopeBytes-int64(len(head))+1))
	size := int64(len(head)) + copied
	if err != nil {
		return 0, ipc.WrapError(ipc.CodeBadParam, "分享内容上传中断", err)
	}
	if size > transcriptshare.MaxEnvelopeBytes {
		return 0, ErrTranscriptTooLarge
	}
	if err := file.Sync(); err != nil {
		return 0, ipc.WrapError(ipc.CodeInternal, "无法保存分享内容", err)
	}
	if err := file.Close(); err != nil {
		return 0, ipc.WrapError(ipc.CodeInternal, "无法保存分享内容", err)
	}
	if err := os.Rename(temporary, s.transcriptPath(id)); err != nil {
		return 0, ipc.WrapError(ipc.CodeInternal, "无法保存分享内容", err)
	}
	keep = true
	return size, nil
}

func (s *Service) writeTranscriptAudit(ctx context.Context, tx *gorm.DB, kind string, payload transcriptAuditPayload) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ipc.WrapError(ipc.CodeInternal, "数据编码失败: "+err.Error(), err)
	}
	row := store.AuditRow{TS: s.now(), Source: auditSourceSharing, Kind: kind, PayloadJSON: string(encoded), OwnerID: ipc.OwnerID(ctx)}
	if err := query.Use(tx).AuditRow.WithContext(ctx).Create(&row); err != nil {
		return dbError(err)
	}
	return nil
}

// ListTranscriptLinks returns the owner's transcript share links, only those of transcriptID when it is set.
func (s *Service) ListTranscriptLinks(ctx context.Context, identity *account.Identity, transcriptID string) ([]*TranscriptLink, error) {
	links := query.Use(s.db).ShareTranscriptLink
	scoped := links.WithContext(ctx).Where(links.OwnerID.Eq(identity.UserID))
	if transcriptID != "" {
		scoped = scoped.Where(links.TranscriptID.Eq(transcriptID))
	}
	rows, err := scoped.Order(links.CreatedAt, links.ID).Find()
	if err != nil {
		return nil, dbError(err)
	}
	result := make([]*TranscriptLink, 0, len(rows))
	for _, row := range rows {
		result = append(result, newTranscriptLink(row))
	}
	return result, nil
}

// RevokeTranscriptLink revokes the owner's link and deletes its ciphertext; revoking again is not an error.
func (s *Service) RevokeTranscriptLink(ctx context.Context, identity *account.Identity, linkID string) error {
	links := query.Use(s.db).ShareTranscriptLink
	row, err := links.WithContext(ctx).Where(links.ID.Eq(linkID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ipc.NewError(ipc.CodeNotFound, "分享链接不存在")
	}
	if err != nil {
		return dbError(err)
	}
	payload := transcriptAuditPayload{
		Action: "revoke", ShareID: linkID, TranscriptID: row.TranscriptID, OwnerID: row.OwnerID,
		Requester: identity.UserID, Outcome: "allow",
	}
	if row.OwnerID != identity.UserID {
		payload.Outcome, payload.Reason = "deny", "not_owner"
	}
	if err := s.writeTranscriptAudit(ctx, s.db, auditKindTranscriptRevoke, payload); err != nil {
		return err
	}
	if row.OwnerID != identity.UserID {
		// A link of another account is reported like a missing one.
		return ipc.NewError(ipc.CodeNotFound, "分享链接不存在")
	}
	if _, err := links.WithContext(ctx).Where(links.ID.Eq(linkID), links.RevokedAt.IsNull()).UpdateColumns(map[string]any{"revoked_at": s.now()}); err != nil {
		return dbError(err)
	}
	if s.TranscriptSharesEnabled() {
		if err := os.Remove(s.transcriptPath(linkID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ipc.WrapError(ipc.CodeInternal, "无法删除分享内容", err)
		}
	}
	return nil
}

// TranscriptReplay is an open replay ciphertext; the caller closes it.
type TranscriptReplay struct {
	File      *os.File
	Size      int64
	ExpiresAt int64
}

// OpenTranscriptReplay exchanges a public token for the replay ciphertext. A missing token returns ErrTokenNotFound,
// a revoked or expired link ErrTranscriptLinkRevoked or ErrTranscriptLinkExpired; every decision is audited.
func (s *Service) OpenTranscriptReplay(ctx context.Context, token string) (*TranscriptReplay, error) {
	if !s.TranscriptSharesEnabled() {
		return nil, ErrTokenNotFound
	}
	links := query.Use(s.db).ShareTranscriptLink
	row, err := links.WithContext(ctx).Where(links.TokenHash.Eq(hashSecret(token))).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err := s.writeTranscriptAudit(ctx, s.db, auditKindTranscriptAccess, transcriptAuditPayload{Action: "access", Outcome: "deny", Reason: "not_found"}); err != nil {
			return nil, err
		}
		return nil, ErrTokenNotFound
	}
	if err != nil {
		return nil, dbError(err)
	}
	payload := transcriptAuditPayload{Action: "access", ShareID: row.ID, TranscriptID: row.TranscriptID, OwnerID: row.OwnerID, Outcome: "deny"}
	deny := func(reason string, decision error) (*TranscriptReplay, error) {
		payload.Reason = reason
		if err := s.writeTranscriptAudit(ctx, s.db, auditKindTranscriptAccess, payload); err != nil {
			return nil, err
		}
		return nil, decision
	}
	switch {
	case row.RevokedAt != nil:
		return deny("revoked", ErrTranscriptLinkRevoked)
	case s.now() >= row.ExpiresAt:
		return deny("expired", ErrTranscriptLinkExpired)
	}
	file, err := os.Open(s.transcriptPath(row.ID))
	if errors.Is(err, os.ErrNotExist) {
		return deny("content_missing", ErrTranscriptLinkExpired)
	}
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeInternal, "无法读取分享内容", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, ipc.WrapError(ipc.CodeInternal, "无法读取分享内容", err)
	}
	if _, err := links.WithContext(ctx).Where(links.ID.Eq(row.ID)).UpdateColumns(map[string]any{"last_accessed_at": s.now()}); err != nil {
		_ = file.Close()
		return nil, dbError(err)
	}
	payload.Outcome = "allow"
	if err := s.writeTranscriptAudit(ctx, s.db, auditKindTranscriptAccess, payload); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &TranscriptReplay{File: file, Size: info.Size(), ExpiresAt: row.ExpiresAt}, nil
}

// SweepTranscriptShares deletes the ciphertext of expired and revoked links, files without a link (an account
// deletion cascades rows only) and interrupted uploads, then drops rows that ended over transcriptRowRetention ago.
func (s *Service) SweepTranscriptShares(ctx context.Context) error {
	if !s.TranscriptSharesEnabled() {
		return nil
	}
	now := s.now()
	entries, err := os.ReadDir(s.transcriptDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	links := query.Use(s.db).ShareTranscriptLink
	var errs []error
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		old := now-info.ModTime().UnixMilli() >= transcriptOrphanGrace.Milliseconds()
		remove := false
		switch {
		case strings.HasPrefix(name, transcriptUploadPrefix):
			remove = old
		case !ids.Valid(name):
			continue
		default:
			row, err := links.WithContext(ctx).Where(links.ID.Eq(name)).First()
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				remove = old
			case err != nil:
				errs = append(errs, dbError(err))
			default:
				remove = row.RevokedAt != nil || now >= row.ExpiresAt
			}
		}
		if remove {
			if err := os.Remove(filepath.Join(s.transcriptDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	cutoff := now - transcriptRowRetention.Milliseconds()
	if _, err := links.WithContext(ctx).Where(links.ExpiresAt.Lt(cutoff)).Delete(); err != nil {
		errs = append(errs, dbError(err))
	}
	if _, err := links.WithContext(ctx).Where(links.RevokedAt.Lt(cutoff)).Delete(); err != nil {
		errs = append(errs, dbError(err))
	}
	return errors.Join(errs...)
}

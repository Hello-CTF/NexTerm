package sharing

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

const (
	auditKindPreviewCreate = "share_preview_create"
	auditKindPreviewRevoke = "share_preview_revoke"
	auditKindPreviewAccess = "share_preview_access"
	auditKindPreviewInput  = "share_preview_input"
)

// Denial-reason sentinels for preview links: the subscribe channel maps termination reasons to deliverable error codes from these,
// without matching message text.
var (
	ErrPreviewInvalid = ipc.NewError(ipc.CodeForbidden, msg.T("The share link is invalid"))
	ErrPreviewRevoked = ipc.NewError(ipc.CodeForbidden, msg.T("The share link has been revoked"))
	ErrPreviewExpired = ipc.NewError(ipc.CodeForbidden, msg.T("The share link has expired"))
	// ErrPreviewOwnerEncrypted refuses a link whose owner turned on end-to-end encryption: this server would render
	// the terminal. The link row stays.
	ErrPreviewOwnerEncrypted = ipc.NewError(ipc.CodeForbidden, msg.T("This share link is not available because the account that shared it is end-to-end encrypted"))
)

// PreviewLink is a remote preview link: it binds one terminal
// tab in the server-side session Manager (session_id is the tab ID); whoever holds the link anonymously opens a view and sees the current screen and subsequent
// live output; read-only by default, input is allowed only when write is explicitly enabled at creation.
type PreviewLink struct {
	ID        string
	OwnerID   string
	SessionID string
	// DeviceID marks a link to a durable device terminal the server holds itself (SessionID is the durable ID).
	DeviceID       string
	Permission     Permission
	CreatedAt      int64
	ExpiresAt      int64
	RevokedAt      int64
	LastAccessedAt int64
}

// PreviewGrant is the snapshot of a preview authorization: after verification it is handed to the subscribe channel, binding the preview ID,
// tab, permission, and expiry. It carries no device (previews do not go through the device agent).
type PreviewGrant struct {
	ShareID    string     `json:"share_id"`
	SessionID  string     `json:"session_id"`
	DeviceID   string     `json:"device_id,omitempty"`
	OwnerID    string     `json:"owner_id"`
	Permission Permission `json:"permission"`
	ExpiresAt  int64      `json:"expires_at"`
	// ViewerID and ViewerName identify the connection holding the grant (set by the preview server, carried through
	// revalidation) and name the requester in input audits. ViewerName is the viewer's untrusted display name.
	ViewerID   string `json:"viewer_id,omitempty"`
	ViewerName string `json:"viewer_name,omitempty"`
}

// previewPermission normalizes the stored permission level to the protocol's two levels: only a strict read_write
// match allows writes; empty or unknown levels are always treated as read-only.
func previewPermission(raw string) Permission {
	if Permission(raw) == PermissionReadWrite {
		return PermissionReadWrite
	}
	return PermissionRead
}

// CreatePreviewLink creates a preview link for one server-hosted terminal tab. Read-only by default;
// read_write is granted only when write is explicitly true. The raw token is returned only in this response; only its hash is stored.
// Tab ownership and existence are verified by the caller (the HTTP route). The link row and the create audit commit in the same
// transaction: an audit write failure rolls back everything, leaving no anonymous link without an audit.
func (s *Service) CreatePreviewLink(ctx context.Context, identity *account.Identity, sessionID string, write bool, ttl time.Duration) (*PreviewLink, string, error) {
	return s.createPreviewLink(ctx, identity, "", sessionID, write, ttl)
}

// CreateDevicePreviewLink is CreatePreviewLink for durable terminal durableID of device deviceID, which the server
// holds itself (the caller verified the device and the tab): the link remembers the device so the server can attach
// to the terminal again when a viewer arrives after a restart.
func (s *Service) CreateDevicePreviewLink(ctx context.Context, identity *account.Identity, deviceID, durableID string, write bool, ttl time.Duration) (*PreviewLink, string, error) {
	if deviceID == "" {
		return nil, "", ipc.BadParam(msg.New("Device ID is required"))
	}
	return s.createPreviewLink(ctx, identity, deviceID, durableID, write, ttl)
}

func (s *Service) createPreviewLink(ctx context.Context, identity *account.Identity, deviceID, sessionID string, write bool, ttl time.Duration) (*PreviewLink, string, error) {
	if sessionID == "" {
		return nil, "", ipc.BadParam(msg.New("The session ID cannot be empty"))
	}
	ttl, err := normalizeTTL(ttl, defaultLinkTTL)
	if err != nil {
		return nil, "", err
	}
	token, err := randomSecret(linkTokenBytes)
	if err != nil {
		return nil, "", err
	}
	permission := permissionFor(write)
	now := s.now()
	link := &PreviewLink{
		ID:         ids.New(),
		OwnerID:    identity.UserID,
		SessionID:  sessionID,
		DeviceID:   deviceID,
		Permission: permission,
		CreatedAt:  now,
		ExpiresAt:  now + ttl.Milliseconds(),
	}
	row := store.SharePreviewLink{
		ID: link.ID, OwnerID: link.OwnerID, SessionID: link.SessionID, DeviceID: link.DeviceID,
		TokenHash: hashSecret(token), Permission: string(link.Permission), CreatedAt: link.CreatedAt, ExpiresAt: link.ExpiresAt,
	}
	payload := auditPayload{
		Action: "create", ShareID: link.ID, SessionID: sessionID,
		OwnerID: link.OwnerID, Requester: identity.UserID, Outcome: "allow", Permission: string(permission),
	}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := store.QueryOn(s.db, tx, s.q.SharePreviewLink.WithContext(ctx)).Create(&row); err != nil {
			return dbError(err)
		}
		return s.writeAuditTx(ctx, tx, auditKindPreviewCreate, payload)
	}); err != nil {
		return nil, "", err
	}
	return link, token, nil
}

// writeAuditTx writes an audit row inside a transaction, in the same row format as writeAudit; on failure it returns an error
// and the surrounding transaction rolls back all writes.
func (s *Service) writeAuditTx(ctx context.Context, tx *gorm.DB, kind string, payload auditPayload) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ipc.WrapError(ipc.CodeInternal, msg.Sprintf("Data encoding failed: %s", err.Error()), err)
	}
	row := store.AuditRow{TS: s.now(), Source: auditSourceSharing, Kind: kind, PayloadJSON: string(encoded), OwnerID: ipc.OwnerID(ctx)}
	if err := store.QueryOn(s.db, tx, s.q.AuditRow.WithContext(ctx)).Create(&row); err != nil {
		return dbError(err)
	}
	return nil
}

// ResolvePreview exchanges a public token for an authorization snapshot; invalid, expired, or revoked cases are all denied
// with an audit record, without distinguishing invalid from nonexistent.
func (s *Service) ResolvePreview(ctx context.Context, token string) (*PreviewGrant, error) {
	sharePreviewLink := s.q.SharePreviewLink
	row, err := sharePreviewLink.WithContext(ctx).Where(sharePreviewLink.TokenHash.Eq(hashSecret(token))).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if auditErr := s.audit(ctx, auditKindPreviewAccess, auditPayload{Action: "access", Requester: "", Outcome: "deny", Reason: "not_found"}); auditErr != nil {
			return nil, auditErr
		}
		return nil, ErrTokenNotFound
	}
	if err != nil {
		return nil, dbError(err)
	}
	link := PreviewLink{
		ID: row.ID, OwnerID: row.OwnerID, SessionID: row.SessionID, DeviceID: row.DeviceID,
		Permission: previewPermission(row.Permission), ExpiresAt: row.ExpiresAt,
	}
	deny := func(reason string, err error) (*PreviewGrant, error) {
		if auditErr := s.audit(ctx, auditKindPreviewAccess, auditPayload{
			Action: "access", ShareID: link.ID, SessionID: link.SessionID,
			OwnerID: link.OwnerID, Requester: "", Outcome: "deny", Reason: reason, Permission: string(link.Permission),
		}); auditErr != nil {
			return nil, auditErr
		}
		return nil, err
	}
	switch {
	case row.RevokedAt != nil:
		return deny("revoked", ErrPreviewRevoked)
	case s.now() >= link.ExpiresAt:
		return deny("expired", ErrPreviewExpired)
	}
	if err := s.accounts.RefuseEncrypted(ctx, link.OwnerID); errors.Is(err, account.ErrE2EEServerClosed) {
		return deny("owner_encrypted", ErrPreviewOwnerEncrypted)
	} else if err != nil {
		return nil, err
	}
	if _, err := sharePreviewLink.WithContext(ctx).Where(sharePreviewLink.ID.Eq(link.ID)).UpdateColumns(map[string]any{"last_accessed_at": s.now()}); err != nil {
		return nil, dbError(err)
	}
	if err := s.audit(ctx, auditKindPreviewAccess, auditPayload{
		Action: "access", ShareID: link.ID, SessionID: link.SessionID,
		OwnerID: link.OwnerID, Requester: "", Outcome: "allow", Permission: string(link.Permission),
	}); err != nil {
		return nil, err
	}
	return &PreviewGrant{
		ShareID:    link.ID,
		SessionID:  link.SessionID,
		DeviceID:   link.DeviceID,
		OwnerID:    link.OwnerID,
		Permission: link.Permission,
		ExpiresAt:  link.ExpiresAt,
	}, nil
}

// revalidatePreview is the internal implementation of RevalidatePreview; it additionally returns a machine-readable denial
// reason ("not_found"/"revoked"/"expired") for the input path to write audits.
func (s *Service) revalidatePreview(ctx context.Context, grant *PreviewGrant) (*PreviewGrant, string, error) {
	if grant == nil || grant.ShareID == "" {
		return nil, "not_found", ErrPreviewInvalid
	}
	sharePreviewLink := s.q.SharePreviewLink
	row, err := sharePreviewLink.WithContext(ctx).Where(sharePreviewLink.ID.Eq(grant.ShareID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, "not_found", ErrPreviewInvalid
	}
	if err != nil {
		return nil, "", dbError(err)
	}
	switch {
	case row.SessionID != grant.SessionID:
		return nil, "not_found", ErrPreviewInvalid
	case row.RevokedAt != nil:
		return nil, "revoked", ErrPreviewRevoked
	case s.now() >= row.ExpiresAt:
		return nil, "expired", ErrPreviewExpired
	}
	if err := s.accounts.RefuseEncrypted(ctx, row.OwnerID); errors.Is(err, account.ErrE2EEServerClosed) {
		return nil, "owner_encrypted", ErrPreviewOwnerEncrypted
	} else if err != nil {
		return nil, "", err
	}
	refreshed := *grant
	refreshed.Permission = previewPermission(row.Permission)
	refreshed.ExpiresAt = row.ExpiresAt
	return &refreshed, "", nil
}

// RevalidatePreview re-reads the preview authorization from the current row: revoked, expired, or missing rows are denied; it returns
// the refreshed authorization (permission and expiry follow the current row, and permission shrinkage takes effect immediately), for the subscribe channel's
// periodic recheck, never trusting the snapshot from issuance.
func (s *Service) RevalidatePreview(ctx context.Context, grant *PreviewGrant) (*PreviewGrant, error) {
	refreshed, _, err := s.revalidatePreview(ctx, grant)
	return refreshed, err
}

// RevalidatePreviewInput is the server-side enforcement point of the preview input path: every input is re-read from the current row
// (revocation/expiry/binding) and required to be read_write, never trusting the authorization snapshot from issuance; permission shrinkage
// takes effect immediately; every decision (allow or deny) is written to the audit log (aggregated by session/time window, see
// auditInputAggregated).
func (s *Service) RevalidatePreviewInput(ctx context.Context, grant *PreviewGrant) (*PreviewGrant, error) {
	refreshed, reason, err := s.revalidatePreview(ctx, grant)
	if err == nil && !refreshed.Permission.AllowsWrite() {
		reason = "read_only"
		err = ipc.NewError(ipc.CodeForbidden, msg.T("The share link is read-only"))
	}
	payload := auditPayload{Action: "input", Requester: "", Outcome: "deny", Reason: reason}
	if grant != nil {
		payload.ShareID = grant.ShareID
		payload.SessionID = grant.SessionID
		payload.OwnerID = grant.OwnerID
		payload.Permission = string(grant.Permission)
		payload.ViewerID = grant.ViewerID
		payload.ViewerName = grant.ViewerName
	}
	if err == nil {
		payload.Outcome = "allow"
		payload.Reason = ""
		payload.Permission = string(refreshed.Permission)
	}
	if auditErr := s.auditInputAggregated(ctx, auditKindPreviewInput, payload); auditErr != nil {
		return nil, auditErr
	}
	if err != nil {
		return nil, err
	}
	return refreshed, nil
}

// FlushPreviewInputAudit writes the input audits a departing viewer's aggregation window still holds back; the preview
// server calls it when the viewer's connection ends. A viewer without held-back events writes nothing.
func (s *Service) FlushPreviewInputAudit(ctx context.Context, grant *PreviewGrant) error {
	if grant == nil {
		return nil
	}
	return s.flushInputAudit(ctx, auditKindPreviewInput, grant.SessionID, grant.ViewerID)
}

// RevokePreviewLink revokes a preview link; the owner may do this, and repeated revocation
// does not error. Every decision is recorded in an audit entry carrying the share_id.
func (s *Service) RevokePreviewLink(ctx context.Context, identity *account.Identity, linkID string) error {
	sharePreviewLink := s.q.SharePreviewLink
	row, err := sharePreviewLink.WithContext(ctx).Where(sharePreviewLink.ID.Eq(linkID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ipc.NewError(ipc.CodeNotFound, msg.T("The share link does not exist"))
	}
	if err != nil {
		return dbError(err)
	}
	outcome, reason := "allow", ""
	var decision error
	if row.OwnerID != identity.UserID {
		outcome, reason = "deny", "not_owner"
		decision = ipc.NewError(ipc.CodeForbidden, msg.T("The share link does not belong to this user"))
	}
	if auditErr := s.audit(ctx, auditKindPreviewRevoke, auditPayload{
		Action: "revoke", ShareID: linkID, SessionID: row.SessionID,
		OwnerID: row.OwnerID, Requester: identity.UserID, Outcome: outcome, Reason: reason,
	}); auditErr != nil {
		return auditErr
	}
	if decision != nil {
		return decision
	}
	if _, err := sharePreviewLink.WithContext(ctx).Where(sharePreviewLink.ID.Eq(linkID), sharePreviewLink.RevokedAt.IsNull()).UpdateColumns(map[string]any{"revoked_at": s.now()}); err != nil {
		return dbError(err)
	}
	return nil
}

// ListPreviewLinks returns the preview links created by the owner; only the owner can see them.
// Token hashes are not included.
func (s *Service) ListPreviewLinks(ctx context.Context, identity *account.Identity) ([]*PreviewLink, error) {
	sharePreviewLink := s.q.SharePreviewLink
	rows, err := sharePreviewLink.WithContext(ctx).
		Where(sharePreviewLink.OwnerID.Eq(identity.UserID)).
		Order(sharePreviewLink.CreatedAt, sharePreviewLink.ID).
		Find()
	if err != nil {
		return nil, dbError(err)
	}
	links := make([]*PreviewLink, 0, len(rows))
	for _, row := range rows {
		link := &PreviewLink{
			ID: row.ID, OwnerID: row.OwnerID, SessionID: row.SessionID, DeviceID: row.DeviceID,
			Permission: previewPermission(row.Permission),
			CreatedAt:  row.CreatedAt, ExpiresAt: row.ExpiresAt,
		}
		if row.RevokedAt != nil {
			link.RevokedAt = *row.RevokedAt
		}
		if row.LastAccessedAt != nil {
			link.LastAccessedAt = *row.LastAccessedAt
		}
		links = append(links, link)
	}
	return links, nil
}

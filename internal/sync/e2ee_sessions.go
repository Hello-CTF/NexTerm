package sync

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The server links a login session to a member of the key log, so that removing the member ends its sessions. The link
// needs the member's signature over this very session (e2ee.State.SignSession), so nobody without the keys of a member can
// claim to be one. A client can stay silent, though, and a member could sign for somebody else. The link therefore decides
// which sessions end and which may answer approval requests, never about keys or data.

// E2EESession is the login session behind a request to the encrypted object protocol.
type E2EESession struct {
	ID string
	// Committed is called after a commit that changed members or the account key, before its answer is sent.
	Committed func(E2EEMembership)
	// Switch lets the request turn encryption on or off; nil refuses that.
	Switch *E2EESwitchAuthority
}

// E2EEMembership says what a commit changed besides objects. Members are named by their ids.
type E2EEMembership struct {
	Added       []string
	Removed     []string
	ReplacedKey bool
	// EndedSessions were revoked in the same transaction. The caller has to end what still runs for them.
	EndedSessions []string
}

func (m E2EEMembership) empty() bool {
	return len(m.Added)+len(m.Removed) == 0 && !m.ReplacedKey
}

type e2eeSessionKey struct{}

// WithE2EESession names the authenticated session of a request to an ObjectHandler.
func WithE2EESession(ctx context.Context, session E2EESession) context.Context {
	return context.WithValue(ctx, e2eeSessionKey{}, session)
}

func e2eeSessionFrom(ctx context.Context) E2EESession {
	session, _ := ctx.Value(e2eeSessionKey{}).(E2EESession)
	return session
}

func memberIDs(state *e2ee.State) []string {
	ids := []string{}
	for _, member := range state.Members() {
		ids = append(ids, member.ID())
	}
	return ids
}

func membershipChange(before, after *e2ee.State, replacedKey bool) E2EEMembership {
	old, now := memberIDs(before), memberIDs(after)
	missing := func(from, in []string) []string {
		return slices.DeleteFunc(slices.Clone(from), func(id string) bool { return slices.Contains(in, id) })
	}
	return E2EEMembership{Added: missing(now, old), Removed: missing(old, now), ReplacedKey: replacedKey}
}

// settleSessions ends the sessions of the members a commit removed. A removal together with a new account key is that of a lost device: then every session
// without a remaining member ends, because one of them may belong to the lost device without the server knowing it.
// The caller holds the account's lock.
func (o *e2eeStore) settleSessions(ctx context.Context, tx *gorm.DB, userID, sessionID string, after *e2ee.State, change *E2EEMembership) error {
	session := o.q.UserSession
	if len(change.Removed) == 0 {
		return nil
	}
	rows, err := store.QueryOn(o.db, tx, session.WithContext(ctx)).Select(session.ID, session.E2EEMember).
		Where(session.UserID.Eq(userID), session.RevokedAt.IsNull(), session.ID.Neq(sessionID)).Find()
	if err != nil {
		return err
	}
	remaining := memberIDs(after)
	for _, row := range rows {
		if slices.Contains(change.Removed, row.E2EEMember) || change.ReplacedKey && !slices.Contains(remaining, row.E2EEMember) {
			change.EndedSessions = append(change.EndedSessions, row.ID)
		}
	}
	for ids := range slices.Chunk(change.EndedSessions, e2eeReadBatchRows) {
		if _, err := store.QueryOn(o.db, tx, session.WithContext(ctx)).Where(session.UserID.Eq(userID), session.ID.In(ids...), session.RevokedAt.IsNull()).
			UpdateColumns(map[string]any{"revoked_at": o.now().UnixMilli()}); err != nil {
			return err
		}
	}
	return nil
}

// nameSession links a session to the member that signed for it. The lock orders it with a removal: either the member is gone
// already and the statement is refused, or the removal finds the link and ends the session.
func (o *e2eeStore) nameSession(ctx context.Context, userID, sessionID, member string, signature []byte) error {
	return o.transaction(ctx, func(tx *gorm.DB) error {
		state := o.q.UserE2EE
		row, err := e2eeAvailable(store.QueryOn(o.db, tx, state.WithContext(ctx)).
			Clauses(clause.Locking{Strength: "UPDATE"}).Where(state.UserID.Eq(userID)).First())
		if err != nil {
			return err
		}
		log, err := o.openLog(ctx, tx, row)
		if err != nil {
			return err
		}
		if !log.VerifySession(member, userID, sessionID, signature) {
			return ipc.NewError(ipc.CodeForbidden, msg.T("This device is not part of the end-to-end encrypted account."))
		}
		session := o.q.UserSession
		_, err = store.QueryOn(o.db, tx, session.WithContext(ctx)).
			Where(session.ID.Eq(sessionID), session.UserID.Eq(userID), session.RevokedAt.IsNull(), session.E2EEMember.Neq(member)).
			UpdateColumns(map[string]any{"e2ee_member": member})
		return err
	})
}

// sessionMember returns what a session is linked to, or nil without a session.
func (o *e2eeStore) sessionMember(ctx context.Context, userID, sessionID string) (*string, error) {
	if sessionID == "" {
		return nil, nil
	}
	session := o.q.UserSession
	row, err := session.WithContext(ctx).Select(session.E2EEMember).Where(session.ID.Eq(sessionID), session.UserID.Eq(userID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, syncDBError(err)
	}
	return &row.E2EEMember, nil
}

// nameSession tells the server which member this device is when the server links the session to another one or to none.
// Sync does not depend on it, so a failure only means that the next round tries again.
func (a *encryptedAccount) nameSession(ctx context.Context, sessionID string, linked *string) error {
	id := a.device.device.ID()
	if sessionID == "" || linked == nil || *linked == id {
		return nil
	}
	signature, err := a.device.state.SignSession(a.device.device, a.userID, sessionID)
	if err != nil {
		a.engine.logger.Warn("sync session not linked to this device", "error", err)
		return nil
	}
	var response E2EESessionResponse
	if err := e2eePost(ctx, a.client, "session", E2EESessionRequest{Protocol: E2EEProtocolVersion, Member: id, Signature: signature}, &response); isSessionNotNative(err) && a.client.renewal.Load() == renewalOpen && a.client.recentFailure() == nil {
		return err
	} else if err != nil {
		a.engine.logger.Warn("sync session not linked to this device", "error", err)
	}
	return nil
}

type E2EESessionRequest struct {
	Protocol int    `json:"protocol"`
	Member   string `json:"member"`
	// Signature is the member's e2ee.State.SignSession over this session.
	Signature []byte `json:"signature"`
}

type E2EESessionResponse struct {
	Protocol int `json:"protocol"`
}

func (r *E2EESessionResponse) e2eeProtocol() int { return r.Protocol }

func (h *ObjectHandler) serveE2EESession(w http.ResponseWriter, r *http.Request, userID string) {
	var request E2EESessionRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	session := e2eeSessionFrom(r.Context())
	if session.ID == "" {
		http.NotFound(w, r)
		return
	}
	if err := h.e2ee.nameSession(r.Context(), userID, session.ID, request.Member, request.Signature); err != nil {
		h.e2eeFailed(w, "session", userID, err)
		return
	}
	writeSyncJSON(w, http.StatusOK, E2EESessionResponse{Protocol: E2EEProtocolVersion})
}

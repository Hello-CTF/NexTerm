package account

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

// Device approval requests of an encrypted account. The server only relays: it stores each message once, for the login
// session whose turn it is, and shows it to the other side. It cannot tell a genuine message from a forged one, and the
// devices do not trust it: internal/e2ee authenticates every message. What the rules here give is order, a short life
// and a bound on how much a session can store.

const (
	// E2EERequestCode is a new device that waits for a member to pick it from the list, with short codes to compare.
	E2EERequestCode = "code"
	// E2EERequestJoinerShown is a new device that shows a QR code, E2EERequestMemberShown a member that does.
	E2EERequestJoinerShown = "joiner_shown"
	E2EERequestMemberShown = "member_shown"

	E2EERequestOpen      = "open"
	E2EERequestJoined    = "joined"
	E2EERequestOffered   = "offered"
	E2EERequestRevealed  = "revealed"
	E2EERequestApproved  = "approved"
	E2EERequestRefused   = "refused"
	E2EERequestCancelled = "cancelled"
	// E2EERequestExpired is reported, never stored.
	E2EERequestExpired = "expired"

	E2EERequestTTL = 5 * time.Minute
	// E2EERequestGrace lets the two sides finish a request that was answered in time, so that a new device does not
	// become a member without learning it.
	E2EERequestGrace = store.E2EERequestGrace

	// The limits for devices that ask to be approved and for approved devices that show a code are separate: whoever only
	// knows the password can use up the first, but never keeps an approved device from showing its code.
	maxE2EERequests     = 8
	maxE2EERequestBytes = 8 << 10
	e2eeRequestIDBytes  = 16
)

var (
	// ErrE2EERequestGone answers an unknown, expired or closed request, or one of another account.
	ErrE2EERequestGone = ipc.NewError(ipc.CodeNotFound, msg.T("This approval request has expired or does not exist. Start again on the new device."))
	// ErrE2EERequestUsed answers a message that is not the next one, or not this session's turn.
	ErrE2EERequestUsed = ipc.NewError(ipc.CodeForbidden, msg.T("This approval request was already used. Start again on the new device."))
	// ErrE2EERequestMember refuses a session that is not linked to a device of the key log.
	ErrE2EERequestMember = ipc.NewError(ipc.CodeForbidden, msg.T("Only an approved device of this account can do this."))
	// ErrE2EERequestLimit answers one request too many.
	ErrE2EERequestLimit = ipc.NewError(ipc.CodeForbidden, msg.T("Too many devices are waiting for approval. Try again in a few minutes."))
)

// e2eeRequestStep is one message of an exchange.
type e2eeRequestStep struct {
	from, to string
	// maker is set when the session that made the request writes the message, and not the one that answers it.
	maker  bool
	column string
	field  func(*store.UserE2EERequest) []byte
}

var (
	e2eePayload = func(r *store.UserE2EERequest) []byte { return r.Payload }
	e2eeOffer   = func(r *store.UserE2EERequest) []byte { return r.Offer }
	e2eeReveal  = func(r *store.UserE2EERequest) []byte { return r.Reveal }
	e2eeReply   = func(r *store.UserE2EERequest) []byte { return r.Reply }
)

var e2eeRequestSteps = map[string]map[string]e2eeRequestStep{
	E2EERequestCode: {
		"offer":   {from: E2EERequestOpen, to: E2EERequestOffered, column: "offer", field: e2eeOffer},
		"reveal":  {from: E2EERequestOffered, to: E2EERequestRevealed, maker: true, column: "reveal", field: e2eeReveal},
		"approve": {from: E2EERequestRevealed, to: E2EERequestApproved, column: "reply", field: e2eeReply},
	},
	E2EERequestJoinerShown: {
		"approve": {from: E2EERequestOpen, to: E2EERequestApproved, column: "reply", field: e2eeReply},
	},
	E2EERequestMemberShown: {
		"join":    {from: E2EERequestOpen, to: E2EERequestJoined, column: "payload", field: e2eePayload},
		"approve": {from: E2EERequestJoined, to: E2EERequestApproved, maker: true, column: "reply", field: e2eeReply},
	},
}

// E2EERequest is a request as one session may see it. Offer, Reveal and Reply are empty for a session that takes no
// part.
type E2EERequest struct {
	ID, Kind, State               string
	Payload, Offer, Reveal, Reply []byte
	Mine                          bool
	// Label is what the new device calls itself; ClientName and Platform are what its sign-in said.
	Label, ClientName, Origin, Platform string
	CreatedAt                           int64
	ExpiresIn                           time.Duration
}

func (a *Accounts) e2eeRequestView(row *store.UserE2EERequest, sessionID string) *E2EERequest {
	now := a.now()
	view := &E2EERequest{ID: row.ID, Kind: row.Kind, State: row.State, Label: row.Label, Payload: row.Payload, Mine: row.SessionID == sessionID,
		CreatedAt: row.CreatedAt, ExpiresIn: time.Duration(max(row.ExpiresAt-now, 0)) * time.Millisecond}
	if view.Mine || row.PeerSessionID == sessionID {
		view.Offer, view.Reveal, view.Reply = row.Offer, row.Reveal, row.Reply
	}
	if e2eeRequestRunning(row.State) && now >= e2eeRequestDeadline(row) {
		view.State = E2EERequestExpired
	}
	return view
}

func e2eeRequestRunning(state string) bool {
	return state != E2EERequestApproved && state != E2EERequestRefused && state != E2EERequestCancelled
}

func e2eeRequestDeadline(row *store.UserE2EERequest) int64 {
	if row.State == E2EERequestOpen {
		return row.ExpiresAt
	}
	return row.ExpiresAt + E2EERequestGrace.Milliseconds()
}

// checkE2EERequests refuses a session that may not take part in approvals. mode is read under the caller's rules.
func checkE2EERequests(identity *Identity, mode E2EEMode) error {
	switch {
	case !mode.Encrypted():
		return ipc.NewError(ipc.CodeForbidden, msg.T("This account is not end-to-end encrypted."))
	case !identity.NativeApp:
		return ErrE2EEServerClosed
	case mode != E2EEActive:
		return ipc.NewError(ipc.CodeForbidden, msg.T("The end-to-end encryption of this account is being changed. Try again later."))
	}
	return nil
}

// changeE2EERequests runs a write on the account's requests. The lock on user_e2ee orders the writes of one account.
func (a *Accounts) changeE2EERequests(ctx context.Context, identity *Identity, fn func(tx *gorm.DB) error) error {
	err := a.withBusyRetry(ctx, func() error {
		return a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			mode, err := a.E2EEModeTx(ctx, tx, identity.UserID)
			if err != nil {
				return err
			}
			if err := checkE2EERequests(identity, mode); err != nil {
				return err
			}
			return fn(tx)
		})
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (a *Accounts) findE2EERequest(ctx context.Context, db *gorm.DB, userID, id string) (*store.UserE2EERequest, error) {
	request := a.q.UserE2EERequest
	row, err := store.QueryOn(a.db, db, request.WithContext(ctx)).Where(request.ID.Eq(id), request.UserID.Eq(userID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrE2EERequestGone
	}
	return row, err
}

func validE2EERequestID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == e2eeRequestIDBytes && hex.EncodeToString(raw) == id
}

// CreateE2EERequest opens a request. The device chooses the id, because its first message already covers it. A session
// has one request at a time: a new one takes the place of the last. Only an approved device shows a code as a member.
// label is the name of a device that waits in the list; the caller has checked it. admit is asked once, for a valid
// request that is not a repetition.
func (a *Accounts) CreateE2EERequest(ctx context.Context, identity *Identity, id, kind, label string, message []byte, admit func() bool) (*E2EERequest, error) {
	if _, known := e2eeRequestSteps[kind]; !known || !validE2EERequestID(id) || len(message) > maxE2EERequestBytes || (len(message) == 0) != (kind == E2EERequestMemberShown) || label != "" && kind != E2EERequestCode {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The approval request is invalid"))
	}
	now := a.now()
	row := store.UserE2EERequest{ID: id, UserID: identity.UserID, Kind: kind, Label: label, SessionID: identity.SessionID, Payload: append([]byte{}, message...),
		State: E2EERequestOpen, CreatedAt: now, ExpiresAt: now + E2EERequestTTL.Milliseconds()}
	admitted := false
	err := a.changeE2EERequests(ctx, identity, func(tx *gorm.DB) error {
		if kind == E2EERequestMemberShown {
			if err := a.requireE2EEMember(ctx, tx, identity); err != nil {
				return err
			}
		}
		request := a.q.UserE2EERequest
		known, err := store.QueryOn(a.db, tx, request.WithContext(ctx)).Where(request.ID.Eq(id)).First()
		if err == nil {
			// Of a member's code the payload is the answer, which may already be there.
			sameMessage := kind == E2EERequestMemberShown || bytes.Equal(known.Payload, row.Payload)
			if known.UserID == row.UserID && known.SessionID == row.SessionID && known.Kind == kind && sameMessage {
				row = *known // the answer to the first attempt was lost
				return nil
			}
			return ErrE2EERequestUsed
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if admitted = admitted || admit(); !admitted {
			return ErrE2EERequestLimit
		}
		if _, err := store.QueryOn(a.db, tx, request.WithContext(ctx)).Where(request.UserID.Eq(row.UserID), request.SessionID.Eq(row.SessionID)).Delete(); err != nil {
			return err
		}
		if _, err := store.QueryOn(a.db, tx, request.WithContext(ctx)).Where(request.UserID.Eq(row.UserID), request.ExpiresAt.Lte(now-E2EERequestGrace.Milliseconds())).Delete(); err != nil {
			return err
		}
		sameSide := request.Kind.Eq(E2EERequestMemberShown)
		if kind != E2EERequestMemberShown {
			sameSide = request.Kind.Neq(E2EERequestMemberShown)
		}
		waiting, err := store.QueryOn(a.db, tx, request.WithContext(ctx)).Where(request.UserID.Eq(row.UserID), sameSide).Count()
		if err != nil {
			return err
		}
		if waiting >= maxE2EERequests {
			return ErrE2EERequestLimit
		}
		return store.QueryOn(a.db, tx, request.WithContext(ctx)).Create(&row)
	})
	if err != nil {
		return nil, err
	}
	return a.e2eeRequestView(&row, identity.SessionID), nil
}

// E2EERequest returns one request to a session of its account.
func (a *Accounts) E2EERequest(ctx context.Context, identity *Identity, id string) (*E2EERequest, error) {
	if err := a.RequireE2EEApp(ctx, identity); err != nil {
		return nil, err
	}
	row, err := a.findE2EERequest(ctx, a.db, identity.UserID, id)
	if err != nil {
		return nil, dbError(err)
	}
	return a.e2eeRequestView(row, identity.SessionID), nil
}

// RequireE2EEApp refuses every session but that of a native app of an encrypted account that is not being changed.
func (a *Accounts) RequireE2EEApp(ctx context.Context, identity *Identity) error {
	if identity == nil {
		return ErrE2EEServerClosed
	}
	mode, err := a.E2EEMode(ctx, identity.UserID)
	if err != nil {
		return err
	}
	return checkE2EERequests(identity, mode)
}

// E2EERequests lists the other sessions that wait to be picked, oldest first, with what they said about themselves at
// sign-in. Requests made with a QR code are not listed: only the code leads to them.
func (a *Accounts) E2EERequests(ctx context.Context, identity *Identity) ([]*E2EERequest, error) {
	if err := a.RequireE2EEApp(ctx, identity); err != nil {
		return nil, err
	}
	request := a.q.UserE2EERequest
	rows, err := request.WithContext(ctx).Where(request.UserID.Eq(identity.UserID), request.Kind.Eq(E2EERequestCode),
		request.State.Eq(E2EERequestOpen), request.ExpiresAt.Gt(a.now()), request.SessionID.Neq(identity.SessionID)).
		Order(request.CreatedAt, request.ID).Find()
	if err != nil {
		return nil, dbError(err)
	}
	sessions, err := a.ListUserSessions(ctx, identity.UserID)
	if err != nil {
		return nil, err
	}
	live := make(map[string]SessionInfo, len(sessions))
	for _, session := range sessions {
		live[session.ID] = session
	}
	result := []*E2EERequest{}
	for _, row := range rows {
		if session, ok := live[row.SessionID]; ok {
			view := a.e2eeRequestView(row, identity.SessionID)
			view.ClientName, view.Origin, view.Platform = session.ClientName, session.Origin, session.Platform
			result = append(result, view)
		}
	}
	return result, nil
}

// AnswerE2EERequest stores the next message of a request. The same message again succeeds, for a lost answer, also when
// the other device has moved on since.
func (a *Accounts) AnswerE2EERequest(ctx context.Context, identity *Identity, id, step string, message []byte) (*E2EERequest, error) {
	if len(message) == 0 || len(message) > maxE2EERequestBytes {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The approval request is invalid"))
	}
	var view *E2EERequest
	err := a.changeE2EERequests(ctx, identity, func(tx *gorm.DB) error {
		row, err := a.findE2EERequest(ctx, tx, identity.UserID, id)
		if err != nil {
			return err
		}
		next, known := e2eeRequestSteps[row.Kind][step]
		if !known {
			return ipc.NewError(ipc.CodeBadParam, msg.T("The approval request is invalid"))
		}
		maker := row.SessionID == identity.SessionID
		if maker != next.maker || !maker && row.PeerSessionID != "" && row.PeerSessionID != identity.SessionID {
			return ErrE2EERequestUsed
		}
		if !maker && row.Kind != E2EERequestMemberShown {
			if err := a.requireE2EEMember(ctx, tx, identity); err != nil {
				return err
			}
		}
		if bytes.Equal(next.field(row), message) {
			view = a.e2eeRequestView(row, identity.SessionID)
			return nil
		}
		if a.now() >= e2eeRequestDeadline(row) || row.State == E2EERequestRefused || row.State == E2EERequestCancelled {
			return ErrE2EERequestGone
		}
		if row.State != next.from {
			return ErrE2EERequestUsed
		}
		// The request ends with the session that made it.
		if live, err := a.liveSession(ctx, tx, identity.UserID, row.SessionID); err != nil {
			return err
		} else if !live {
			return ErrE2EERequestGone
		}
		update := map[string]any{"state": next.to, next.column: message}
		if !maker {
			update["peer_session_id"] = identity.SessionID
		}
		request := a.q.UserE2EERequest
		changed, err := store.QueryOn(a.db, tx, request.WithContext(ctx)).
			Where(request.ID.Eq(id), request.UserID.Eq(identity.UserID), request.State.Eq(next.from), request.PeerSessionID.Eq(row.PeerSessionID)).
			UpdateColumns(update)
		if err != nil {
			return err
		}
		if changed.RowsAffected != 1 {
			return ErrE2EERequestUsed
		}
		if row, err = a.findE2EERequest(ctx, tx, identity.UserID, id); err != nil {
			return err
		}
		view = a.e2eeRequestView(row, identity.SessionID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// requireE2EEMember refuses a session that no device has signed for; see UserSession.E2EEMember. Removing a device ends
// its sessions, so a link is always one to a current member.
func (a *Accounts) requireE2EEMember(ctx context.Context, tx *gorm.DB, identity *Identity) error {
	session := a.q.UserSession
	count, err := store.QueryOn(a.db, tx, session.WithContext(ctx)).Where(session.ID.Eq(identity.SessionID), session.UserID.Eq(identity.UserID),
		session.RevokedAt.IsNull(), session.E2EEMember.Neq("")).Count()
	if err == nil && count == 0 {
		return ErrE2EERequestMember
	}
	return err
}

func (a *Accounts) liveSession(ctx context.Context, tx *gorm.DB, userID, sessionID string) (bool, error) {
	session, now := a.q.UserSession, a.now()
	count, err := store.QueryOn(a.db, tx, session.WithContext(ctx)).Where(session.ID.Eq(sessionID), session.UserID.Eq(userID),
		session.RevokedAt.IsNull(), session.ExpiresAt.Gt(now), session.CreatedAt.Gt(now-SessionAbsoluteTTL.Milliseconds())).Count()
	return count == 1, err
}

// CloseE2EERequest ends a request: the session that made it cancels it, an approved device refuses it. Once a session has
// answered, only that one may. Closing a request that is already over changes nothing.
func (a *Accounts) CloseE2EERequest(ctx context.Context, identity *Identity, id string) error {
	return a.changeE2EERequests(ctx, identity, func(tx *gorm.DB) error {
		row, err := a.findE2EERequest(ctx, tx, identity.UserID, id)
		if err != nil {
			return err
		}
		state := E2EERequestRefused
		if row.SessionID == identity.SessionID {
			state = E2EERequestCancelled
		} else if row.PeerSessionID != "" && row.PeerSessionID != identity.SessionID {
			return ErrE2EERequestUsed
		} else if row.PeerSessionID == "" {
			if err := a.requireE2EEMember(ctx, tx, identity); err != nil {
				return err
			}
		}
		if !e2eeRequestRunning(row.State) {
			return nil
		}
		request := a.q.UserE2EERequest
		_, err = store.QueryOn(a.db, tx, request.WithContext(ctx)).Where(request.ID.Eq(id), request.UserID.Eq(identity.UserID)).
			UpdateColumns(map[string]any{"state": state})
		return err
	})
}

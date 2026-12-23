package server

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// Routes for approving a device of an end-to-end encrypted account. They relay messages the server cannot read; see
// internal/account/e2ee_request.go for the rules.

// The requests one session opens and those of the whole account are bounded. The account's limit is higher, so that one
// session cannot use it up. Nothing is a failure here, so there is no backoff.
var (
	approvalSessionPolicy = account.ThrottlePolicy{Window: time.Minute, WindowLimit: 10}
	approvalAccountPolicy = account.ThrottlePolicy{Window: time.Minute, WindowLimit: 60}
)

type approvalRequestView struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	State string `json:"state"`
	// Mine is set for the session that made the request.
	Mine    bool   `json:"mine"`
	Payload []byte `json:"payload,omitempty"`
	Offer   []byte `json:"offer,omitempty"`
	Reveal  []byte `json:"reveal,omitempty"`
	Reply   []byte `json:"reply,omitempty"`
	// Label is the name the new device gave itself, Name and Platform what its session said at sign-in, and Origin the
	// address the server saw. Nothing proves any of them.
	Label     string `json:"label,omitempty"`
	Name      string `json:"name,omitempty"`
	Platform  string `json:"platform,omitempty"`
	Origin    string `json:"origin,omitempty"`
	CreatedAt int64  `json:"created_at"`
	// ExpiresInMS is a duration, so that a wrong clock on a device does not matter.
	ExpiresInMS int64 `json:"expires_in_ms"`
}

func newApprovalRequestView(request *account.E2EERequest) approvalRequestView {
	return approvalRequestView{ID: request.ID, Kind: request.Kind, State: request.State, Mine: request.Mine, Payload: request.Payload,
		Offer: request.Offer, Reveal: request.Reveal, Reply: request.Reply, Label: request.Label, Name: request.ClientName, Platform: request.Platform, Origin: request.Origin,
		CreatedAt: request.CreatedAt, ExpiresInMS: request.ExpiresIn.Milliseconds()}
}

func (s *Server) requireNativeSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.accounts.RequireE2EEApp(r.Context(), accountIdentityFrom(r.Context())); err != nil {
			writeAccountFailure(w, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) mountApprovalRoutes(session, sessionCSRF func(string, http.HandlerFunc)) {
	native := func(handler http.HandlerFunc) http.HandlerFunc { return s.requireNativeSession(handler).ServeHTTP }
	sessionCSRF("POST /auth/e2ee/requests", native(s.serveApprovalCreate))
	session("GET /auth/e2ee/requests", native(s.serveApprovalList))
	session("GET /auth/e2ee/requests/{id}", native(s.serveApprovalGet))
	sessionCSRF("POST /auth/e2ee/requests/{id}", native(s.serveApprovalAnswer))
	sessionCSRF("DELETE /auth/e2ee/requests/{id}", native(s.serveApprovalClose))
}

func writeApprovalFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, account.ErrE2EERequestUsed):
		writeAccountError(w, http.StatusConflict, account.ErrE2EERequestUsed)
	case errors.Is(err, account.ErrE2EERequestLimit):
		writeAccountError(w, http.StatusTooManyRequests, account.ErrE2EERequestLimit)
	case errors.Is(err, account.ErrE2EERequestMember):
		// Its own status: the app states which device it is and asks again.
		writeAccountError(w, http.StatusPreconditionFailed, account.ErrE2EERequestMember)
	default:
		writeAccountFailure(w, err)
	}
}

func (s *Server) serveApprovalCreate(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	var body struct {
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		Label   string `json:"label"`
		Message []byte `json:"message"`
	}
	if err := decodeAccountJSON(w, r, &body); err != nil {
		writeAccountFailure(w, err)
		return
	}
	if body.Label != "" && !syncservice.ValidDeviceLabel(body.Label) {
		writeAccountFailure(w, ipc.NewError(ipc.CodeBadParam, msg.T("The approval request is invalid")))
		return
	}
	request, err := s.accounts.CreateE2EERequest(r.Context(), identity, body.ID, body.Kind, body.Label, body.Message, func() bool {
		if !s.accountThrottle.approvalSession.Allow(identity.SessionID) {
			return false
		}
		// Devices that show a code as members have an account limit of their own.
		return s.accountThrottle.approvalAccount.Allow(fmt.Sprint(identity.UserID, "|", body.Kind == account.E2EERequestMemberShown))
	})
	if err != nil {
		writeApprovalFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, newApprovalRequestView(request))
}

func (s *Server) serveApprovalList(w http.ResponseWriter, r *http.Request) {
	requests, err := s.accounts.E2EERequests(r.Context(), accountIdentityFrom(r.Context()))
	if err != nil {
		writeApprovalFailure(w, err)
		return
	}
	views := make([]approvalRequestView, 0, len(requests))
	for _, request := range requests {
		views = append(views, newApprovalRequestView(request))
	}
	writeAccountJSON(w, http.StatusOK, map[string][]approvalRequestView{"requests": views})
}

func (s *Server) serveApprovalGet(w http.ResponseWriter, r *http.Request) {
	request, err := s.accounts.E2EERequest(r.Context(), accountIdentityFrom(r.Context()), r.PathValue("id"))
	if err != nil {
		writeApprovalFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, newApprovalRequestView(request))
}

func (s *Server) serveApprovalAnswer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Step    string `json:"step"`
		Message []byte `json:"message"`
	}
	if err := decodeAccountJSON(w, r, &body); err != nil {
		writeAccountFailure(w, err)
		return
	}
	request, err := s.accounts.AnswerE2EERequest(r.Context(), accountIdentityFrom(r.Context()), r.PathValue("id"), body.Step, body.Message)
	if err != nil {
		writeApprovalFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, newApprovalRequestView(request))
}

func (s *Server) serveApprovalClose(w http.ResponseWriter, r *http.Request) {
	if err := s.accounts.CloseE2EERequest(r.Context(), accountIdentityFrom(r.Context()), r.PathValue("id")); err != nil {
		writeApprovalFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// membershipChanged finishes a commit that changed the devices or the account key of an encrypted account: it ends what
// still runs for the sessions the commit revoked, and writes the audit records. The key log names devices by their
// ids; labels and keys are left out of the records.
func (s *Server) membershipChanged(r *http.Request, identity *account.Identity, change syncservice.E2EEMembership) {
	if len(change.EndedSessions) > 0 {
		s.accounts.SessionsEnded(identity.UserID)
		for _, sessionID := range change.EndedSessions {
			// The sessions are revoked already, as after an expiry, so this is the deferred cleanup.
			s.cleanupAccount(r.Context(), identity.UserID, sessionID, sessionID)
			s.closeAccountConnections(sessionID)
		}
	}
	for _, member := range change.Added {
		s.auditSelf(r, identity.UserID, "e2ee_device_add", map[string]any{"session_id": identity.SessionID, "member_id": member})
	}
	for _, member := range change.Removed {
		s.auditSelf(r, identity.UserID, "e2ee_device_remove", map[string]any{
			"session_id": identity.SessionID, "member_id": member, "sessions_ended": len(change.EndedSessions)})
	}
	if change.ReplacedKey {
		s.auditSelf(r, identity.UserID, "e2ee_key_replace", map[string]any{"session_id": identity.SessionID})
	}
}

package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	core "github.com/Hello-CTF/NexTerm/internal/app"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

type accountUserView struct {
	ID                 string        `json:"id"`
	Username           string        `json:"username"`
	DisplayName        string        `json:"display_name"`
	Role               account.Role  `json:"role"`
	State              account.State `json:"state"`
	MustChangePassword bool          `json:"must_change_password"`
	MFAEnabled         bool          `json:"mfa_enabled"`
	CreatedAt          int64         `json:"created_at"`
	UpdatedAt          int64         `json:"updated_at"`
	LastLoginAt        int64         `json:"last_login_at"`
	// Deleting marks an account whose deletion has not finished; its state stays disabled for older clients.
	Deleting bool `json:"deleting,omitempty"`
	// E2EEMode is an account.E2EEMode, sent in the list of the administrator only.
	E2EEMode account.E2EEMode `json:"e2ee_mode,omitempty"`
}

func newAccountUserView(user *account.User) accountUserView {
	return accountUserView{
		ID: user.ID, Username: user.Username, DisplayName: user.DisplayName,
		Role: user.Role, State: user.State, MustChangePassword: user.MustChangePassword,
		CreatedAt: user.CreatedAt, UpdatedAt: user.UpdatedAt, LastLoginAt: user.LastLoginAt, Deleting: user.Deleting,
	}
}

type dekEnvelopeRequest struct {
	DEKEnvelope      []byte `json:"dek_envelope"`
	KDFSalt          []byte `json:"kdf_salt"`
	KDFParams        string `json:"kdf_params"`
	RecoveryEnvelope []byte `json:"recovery_envelope"`
	RecoveryHash     string `json:"recovery_hash"`
}

func (request *dekEnvelopeRequest) toEnvelopes() *vault.UserDEKEnvelopes {
	return &vault.UserDEKEnvelopes{
		DEKEnvelope:      request.DEKEnvelope,
		KDFSalt:          request.KDFSalt,
		KDFParams:        request.KDFParams,
		RecoveryEnvelope: request.RecoveryEnvelope,
		RecoveryHash:     request.RecoveryHash,
	}
}

// validate is called before any account write, avoiding a half-initialized state from missing envelopes.
func (request *dekEnvelopeRequest) validate() error {
	if len(request.DEKEnvelope) == 0 || len(request.KDFSalt) == 0 || request.KDFParams == "" ||
		len(request.RecoveryEnvelope) == 0 || request.RecoveryHash == "" {
		return ipc.NewError(ipc.CodeBadParam, msg.T("Argument error: the data key wrapping fields are incomplete"))
	}
	return nil
}

type accountDeviceView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt int64  `json:"last_seen_at"`
	RevokedAt  int64  `json:"revoked_at"`
}

type accountSessionInfoView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Origin     string `json:"origin"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt int64  `json:"last_seen_at"`
	ExpiresAt  int64  `json:"expires_at"`
	Current    bool   `json:"current"`
	NativeApp  bool   `json:"native_app,omitempty"`
	Platform   string `json:"platform,omitempty"`
	E2EEMember string `json:"e2ee_member,omitempty"`
}

func writeAccountJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAccountError(w http.ResponseWriter, status int, err *ipc.Error) {
	writeAccountJSON(w, status, ipc.Failure(err))
}

// writeThrottled refuses an attempt that has to wait. The seconds are 0 when the wait ended in the meantime.
func writeThrottled(w http.ResponseWriter, seconds int, text string) {
	refused := ipc.NewError(ipc.CodeForbidden, text)
	if seconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		refused = refused.WithDetail(map[string]any{"reason": "throttled", "retry_after": seconds})
	}
	writeAccountError(w, http.StatusTooManyRequests, refused)
}

func waitSeconds(wait time.Duration) int { return int((max(wait, 0) + time.Second - 1) / time.Second) }

func signInThrottledText(seconds int) string {
	switch {
	case seconds <= 0:
		return msg.T("Too many sign-in attempts. Try again later.")
	case seconds > 120:
		return msg.Sprintf("Too many sign-in attempts. Try again in %d min.", (seconds+59)/60)
	}
	return msg.Sprintf("Too many sign-in attempts. Try again in %d s.", seconds)
}

func writeAccountFailure(w http.ResponseWriter, err error) {
	normalized := ipc.NormalizeError(err)
	writeAccountError(w, accountErrorStatus(normalized), normalized)
}

func accountErrorStatus(err *ipc.Error) int {
	switch err.Code {
	case ipc.CodeBadParam:
		return http.StatusBadRequest
	case ipc.CodeForbidden, ipc.CodeMFAEnrollmentRequired:
		return http.StatusForbidden
	case ipc.CodeNotFound:
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

func decodeAccountJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAccountBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return ipc.BadParam(msg.Errorf("The request body is not valid JSON: %w", err))
	}
	return nil
}

type adminRoute struct {
	name         string
	pattern      string
	csrfRequired bool
	handler      http.HandlerFunc
}

func (s *Server) adminRoutes() []adminRoute {
	return []adminRoute{
		{name: "list_users", pattern: "GET /admin/users", handler: s.serveAdminUserList},
		{name: "get_settings", pattern: "GET /admin/settings", handler: s.serveAdminSettingsGet},
		{name: "create_user", pattern: "POST /admin/users", csrfRequired: true, handler: s.serveAdminUserCreate},
		{name: "disable_user", pattern: "POST /admin/users/{id}/disable", csrfRequired: true, handler: s.serveAdminUserDisable},
		{name: "reset_user", pattern: "POST /admin/users/{id}/reset", csrfRequired: true, handler: s.serveAdminUserReset},
		{name: "delete_user", pattern: "DELETE /admin/users/{id}", csrfRequired: true, handler: s.serveAdminUserDelete},
		{name: "put_settings", pattern: "PUT /admin/settings", csrfRequired: true, handler: s.serveAdminSettingsPut},
		{name: "get_preferences", pattern: "GET /admin/preferences", handler: s.serveAdminPreferencesGet},
		{name: "put_preferences", pattern: "PUT /admin/preferences", csrfRequired: true, handler: s.serveAdminPreferencesPut},
		{name: "list_mcp_tokens", pattern: "GET /admin/mcp/tokens", handler: s.serveAdminMCPTokens},
		{name: "revoke_mcp_token", pattern: "DELETE /admin/mcp/tokens/{id}", csrfRequired: true, handler: s.serveAdminMCPTokenRevoke},
	}
}

func (s *Server) mountAdminRoutes(mux *routeMux) {
	for _, route := range s.adminRoutes() {
		inner := route.handler
		if route.csrfRequired {
			inner = s.auditAdminRoute(route.name, inner)
		}
		handler := s.requireSuperadmin(inner)
		if route.csrfRequired {
			handler = s.requireAccountCSRF(handler)
		}
		mux.Handle(route.pattern, s.accountGuard(s.requireAccountSession(handler)))
	}
}

func (s *Server) mountAccountRoutes(mux *routeMux) {
	if s.accounts == nil {
		return
	}
	public := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, s.accountGuard(handler))
	}
	session := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, s.accountGuard(s.requireAccountSession(handler)))
	}
	sessionCSRF := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(handler))))
	}

	public("GET /auth/status", s.serveAccountStatus)
	public("POST /auth/init", s.serveAccountInit)
	public("POST /auth/platform-session", s.servePlatformSession)
	public("POST /auth/login", s.serveAccountLogin)
	public("POST /auth/totp/login", s.serveAccountTOTPLogin)
	public("POST /auth/register", s.serveAccountRegister)
	public("POST /auth/recovery/reset", s.serveAccountRecoveryReset)
	public("POST /auth/e2ee/reset", s.serveAccountE2EEReset)

	session("GET /auth/me", s.serveAccountMe)
	session("GET /auth/dek", s.serveAccountDEKGet)
	session("GET /auth/sessions", s.serveAccountSessionList)
	session("GET /auth/devices", s.serveAccountDeviceList)
	session("GET /auth/totp", s.serveAccountTOTPStatus)
	sessionCSRF("POST /auth/logout", s.serveAccountLogout)
	sessionCSRF("POST /auth/logout-all", s.serveAccountLogoutAll)
	sessionCSRF("DELETE /auth/sessions/{id}", s.serveAccountSessionRevoke)
	sessionCSRF("POST /auth/password", s.serveAccountPasswordChange)
	sessionCSRF("POST /auth/dek", s.serveAccountDEKUpload)
	sessionCSRF("POST /auth/totp/setup", s.serveAccountTOTPSetup)
	sessionCSRF("POST /auth/totp/confirm", s.serveAccountTOTPConfirm)
	sessionCSRF("DELETE /auth/totp", s.serveAccountTOTPDisable)
	sessionCSRF("DELETE /auth/devices/{id}", s.serveAccountDeviceRevoke)
	s.mountApprovalRoutes(session, sessionCSRF)

	s.mountAdminRoutes(mux)

	if !s.options.SyncOnly && s.previews != nil && s.spectator != nil {
		session("GET /share/previews", s.servePreviewLinkList)
		sessionCSRF("POST /share/previews", s.servePreviewLinkCreate)
		sessionCSRF("POST /share/previews/{id}/revoke", s.servePreviewLinkRevoke)
		sessionCSRF("GET /share/previews/device-owner", s.serveDeviceOwner)
		if s.remoteSessions != nil {
			sessionCSRF("POST /share/remote-sessions", s.serveRemoteSessionCreate)
			sessionCSRF("GET /share/remote-sessions/{id}/feed", s.serveRemoteSessionFeed)
			sessionCSRF("DELETE /share/remote-sessions/{id}", s.serveRemoteSessionDelete)
		}
	}

	s.mountTranscriptShareRoutes(mux)
	s.mountPreferenceRoutes(mux)
}

type accountStatusView struct {
	Initialized      bool   `json:"initialized"`
	RegistrationOpen bool   `json:"registration_open"`
	Auth             string `json:"auth"`
	// E2EE is the version of end-to-end encrypted accounts this server supports; older servers do not send it.
	E2EE int `json:"e2ee"`
}

const e2eeSupportVersion = 1

// effectiveAuthMode reports the effective access-control mode, not the configured value: loopback mode listening on a
// non-loopback address equals on (consistent with authRequired derivation and the README), and the browser side
// uses it to decide whether anonymous is allowed.
func (s *Server) effectiveAuthMode() string {
	if s.options.Auth == AuthLoopback && !core.LoopbackListen(s.options.Listen) {
		return AuthOn
	}
	return s.options.Auth
}

func (s *Server) serveAccountStatus(w http.ResponseWriter, r *http.Request) {
	users, err := s.accounts.CountUsers(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	registration, err := s.accounts.RegistrationEnabled(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, accountStatusView{Initialized: users > 0, RegistrationOpen: registration, Auth: s.effectiveAuthMode(), E2EE: e2eeSupportVersion})
}

type accountInitRequest struct {
	Code     string `json:"code"`
	Username string `json:"username"`
	Password string `json:"password"`
	dekEnvelopeRequest
}

type accountSessionView struct {
	User      accountUserView `json:"user"`
	CSRFToken string          `json:"csrf_token"`
	// SessionTag identifies the login session without revealing its ID, so a
	// client can tell a refreshed CSRF token for the same session from a new
	// session.
	SessionTag string `json:"session_tag"`
	// MFARequired delivers the mfa_required policy with the session, letting the frontend gate unbound sessions into forced binding.
	MFARequired bool `json:"mfa_required"`
	// E2EEMode is sent only for an end-to-end encrypted account, so nothing changes for ordinary ones.
	E2EEMode string `json:"e2ee_mode,omitempty"`
}

func (s *Server) newAccountSessionView(r *http.Request, user *account.User, sessionID string) (accountSessionView, error) {
	view := newAccountUserView(user)
	enabled, err := s.accounts.TOTPEnabled(r.Context(), user.ID)
	if err != nil {
		return accountSessionView{}, err
	}
	required, err := s.accounts.MFARequired(r.Context())
	if err != nil {
		return accountSessionView{}, err
	}
	view.MFAEnabled = enabled
	csrfToken, err := s.accounts.CSRFToken(sessionID)
	if err != nil {
		return accountSessionView{}, err
	}
	session := accountSessionView{User: view, CSRFToken: csrfToken, SessionTag: accountSessionTag(sessionID), MFARequired: required}
	mode, err := s.accounts.E2EEMode(r.Context(), user.ID)
	if err != nil {
		return accountSessionView{}, err
	}
	if mode.Encrypted() {
		session.E2EEMode = string(mode)
	}
	return session, nil
}

// accountSessionTag is a one-way tag of the session ID. Unlike the CSRF token
// it does not depend on a server key, so it stays the same when that key
// changes.
func accountSessionTag(sessionID string) string {
	digest := sha256.Sum256([]byte("nexterm-session-tag\x00" + sessionID))
	return hex.EncodeToString(digest[:16])
}

// accountLoginGate, when non-nil, runs after a successful Authenticate and
// before the epoch capture, outside the revocation lock. Tests use it to
// interpose a password change mid-login.
var accountLoginGate func(ctx context.Context, user *account.User)

// SetAccountLoginGateForTest installs accountLoginGate and returns a restore
// function. It exists for tests only.
func SetAccountLoginGateForTest(gate func(ctx context.Context, user *account.User)) (restore func()) {
	previous := accountLoginGate
	accountLoginGate = gate
	return func() { accountLoginGate = previous }
}

// writeAccountSession issues the session under the caller-held revocation lock
// (the account async-boundary mutex). The epoch re-check fails the issuance
// closed when a revocation, password change, reset, or disable committed after
// the caller captured the generation at the authentication boundary. It
// returns the issued session ID, or "" when no session was issued.
func (s *Server) writeAccountSession(w http.ResponseWriter, r *http.Request, user *account.User, deviceID string, epoch uint64) string {
	if !s.accounts.CheckEpoch(user.ID, epoch) {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("The account status has changed. Sign in again.")))
		return ""
	}
	// Every way to a session ends here, so no sign-in route can skip this check.
	if err := s.refuseE2EELogin(r, user.ID); err != nil {
		writeAccountFailure(w, err)
		return ""
	}
	// Stamp the login first so a store error leaves no orphaned session behind.
	if err := s.accounts.RecordLogin(r.Context(), user); err != nil {
		writeAccountFailure(w, err)
		return ""
	}
	token, session, err := s.accounts.IssueSessionWithMetadata(r.Context(), user.ID, deviceID, account.SessionMetadata{
		ClientName: sessionClientName(r), Origin: clientIP(r), NativeApp: declaresNativeApp(r), Platform: sessionPlatform(r),
	})
	if err != nil {
		writeAccountFailure(w, err)
		return ""
	}
	s.setLoginDeviceCookie(w, r, user)
	view, err := s.newAccountSessionView(r, user, session.ID)
	if err != nil {
		writeAccountFailure(w, err)
		return ""
	}
	s.setSessionCookie(w, r, token)
	writeAccountJSON(w, http.StatusOK, view)
	return session.ID
}

func (s *Server) serveAccountInit(w http.ResponseWriter, r *http.Request) {
	// In platform-managed mode there is no code to consume: the account is created automatically by the first request arriving through the gateway.
	if s.options.Auth == AuthPlatform {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("Platform-managed mode is active (--auth=platform): accounts are created automatically from the platform sign-in, and no initialization code is needed")))
		return
	}
	var request accountInitRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	if err := request.dekEnvelopeRequest.validate(); err != nil {
		writeAccountFailure(w, err)
		return
	}
	key := ipThrottleKey(r, "init")
	if !s.accountThrottle.init.Allow(key) {
		writeAccountError(w, http.StatusTooManyRequests, ipc.NewError(ipc.CodeForbidden, msg.T("Too many attempts; try again later")))
		return
	}
	user, err := s.accounts.InitSuperadminWithEnvelopes(r.Context(), request.Code, request.Username, request.Password, request.toEnvelopes())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.accountThrottle.init.RecordSuccess(key)
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	s.writeAccountSession(w, r, user, "", s.accounts.Epoch(user.ID))
}

// servePlatformSession upgrades a request that "already passed the front gateway's auth" into a real account session.
//
// The trust root of platform mode is the gateway-injected request header (NEXTERM_GATEWAY_AUTH): reaching here means the platform
// has already completed login authentication. But that header only says "passed the gate", not "who it is", so a reserved
// single-owner account is kept here - the first such request creates it and issues a session, and subsequent opens reuse it.
// The user neither copies an init code nor needs a password.
func (s *Server) servePlatformSession(w http.ResponseWriter, r *http.Request) {
	if s.options.Auth != AuthPlatform {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("The current deployment is not in platform-managed mode")))
		return
	}
	if !syncservice.GatewayAuthorized(r, s.gatewayAuthKey) {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("Missing gateway credentials. Access from the platform entry point.")))
		return
	}
	// An existing valid session is reused, avoiding a new session row on every refresh.
	if token, ok := sessionCookie(r); ok {
		if identity, err := s.accounts.ValidateSession(r.Context(), token); err == nil {
			if user, err := s.accounts.GetUser(r.Context(), identity.UserID); err == nil {
				view, err := s.newAccountSessionView(r, user, identity.SessionID)
				if err != nil {
					writeAccountFailure(w, err)
					return
				}
				writeAccountJSON(w, http.StatusOK, view)
				return
			}
		}
	}
	owner, err := s.accounts.EnsurePlatformOwner(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	s.writeAccountSession(w, r, owner, "", s.accounts.Epoch(owner.ID))
}

type accountLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	DeviceID string `json:"device_id"`
}

func (s *Server) serveAccountLogin(w http.ResponseWriter, r *http.Request) {
	var request accountLoginRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	name := nameLimit{throttle: s.accountThrottle.login, keys: []string{loginThrottleKey(r, request.Username)}, known: s.loginDeviceKnown(r, request.Username)}
	ipKey := ipThrottleKey(r, "login-ip")
	userKey := loginUserThrottleKey(request.Username)
	// Every bucket is checked before any spends an attempt, so a request one
	// bucket refuses costs the others nothing. A client holding a login device
	// token for this account is exempt from the per-username backoff, which
	// only exists to slow guessing spread over many addresses, and from the
	// shared overflow guards of full tables; its own guards still apply.
	var admitted bool
	if name.known {
		admitted = s.accountThrottle.loginIP.PeekOwn(ipKey) && name.peek()
	} else {
		admitted = s.accountThrottle.loginIP.Peek(ipKey) && name.peek() && s.accountThrottle.loginUser.Peek(userKey)
	}
	if admitted {
		name.findAccount(s, r, request.Username)
		admitted = name.peek()
	}
	if admitted && name.known {
		admitted = s.accountThrottle.loginIP.AllowOwn(ipKey) && name.allow()
	} else if admitted {
		admitted = s.accountThrottle.loginIP.Allow(ipKey) && name.allow()
	}
	if !admitted {
		s.metrics.login(loginStepPassword, loginThrottled)
		wait := max(s.accountThrottle.loginIP.WaitOwn(ipKey), name.wait())
		if !name.known {
			wait = max(s.accountThrottle.loginIP.Wait(ipKey), name.wait(), s.accountThrottle.loginUser.Wait(userKey))
		}
		writeThrottled(w, waitSeconds(wait), signInThrottledText(waitSeconds(wait)))
		return
	}
	// The password hash is verified outside the revocation lock so slow key
	// derivation does not serialize every login with revocations. The lock is
	// taken afterwards and the account is re-read: a password change, reset or
	// disable that landed after verification fails the login closed, and one
	// that lands after the epoch capture fails the issuance epoch check.
	authenticated, err := s.accounts.Authenticate(r.Context(), request.Username, request.Password)
	if err != nil {
		if ipc.NormalizeError(err).Code != ipc.CodeForbidden {
			name.refund() // the server failed, which says nothing about the password
		} else if name.wrongPassword(request.Password) {
			s.accountThrottle.loginIP.RecordFailure(ipKey)
			s.accountThrottle.loginUser.RecordFailure(userKey)
		}
		s.metrics.login(loginStepPassword, passwordLoginResult(err))
		writeAccountFailure(w, err)
		s.auditPasswordLoginFailure(r, request.Username, err)
		return
	}
	if accountLoginGate != nil {
		accountLoginGate(r.Context(), authenticated)
	}
	epoch := s.accounts.Epoch(authenticated.ID)
	audits := s.newAuditQueue(r)
	defer audits.flush()
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	user, err := s.accounts.ConfirmAuthenticated(r.Context(), authenticated)
	if err != nil {
		s.metrics.login(loginStepPassword, loginError)
		writeAccountFailure(w, err)
		return
	}
	if err := s.refuseE2EELogin(r, user.ID); err != nil {
		// Released clients repeat a refused login about once a minute for ever.
		// Give back the attempt it spent, so old devices do not use up the
		// window of updated ones behind the same address, but do not record a
		// success: that would clear the failure streak of somebody guessing
		// from that address, and for an account with MFA disarm the password
		// step before the second factor passed. It is not a failure either and
		// is not audited; the login metric counts it.
		if errors.Is(err, account.ErrE2EEAccount) {
			name.refund()
			s.accountThrottle.loginIP.Refund(ipKey)
		}
		s.metrics.login(loginStepPassword, loginErrorResult(err))
		writeAccountFailure(w, err)
		return
	}
	mfaEnabled, err := s.accounts.TOTPEnabled(r.Context(), user.ID)
	if err != nil {
		s.metrics.login(loginStepPassword, loginError)
		writeAccountFailure(w, err)
		return
	}
	if mfaEnabled {
		// The password-step throttle stays armed until the second factor passes.
		ticket, expiresAt := s.mfaTickets.issue(user.ID, request.DeviceID, name.success, epoch)
		if ticket == "" {
			writeAccountError(w, http.StatusInternalServerError, ipc.NewError(ipc.CodeInternal, msg.T("Failed to issue the sign-in ticket")))
			return
		}
		s.metrics.login(loginStepPassword, loginMFARequired)
		writeAccountJSON(w, http.StatusOK, accountMFABeginView{MFARequired: true, Ticket: ticket, ExpiresAt: expiresAt.UnixMilli()})
		return
	}
	// The per-username streak is left alone: one success must not let an
	// attacker who shares the account's name restart guessing.
	name.success()
	s.metrics.login(loginStepPassword, loginSuccess)
	audits.loginSuccess(user.ID, s.writeAccountSession(w, r, user, request.DeviceID, epoch), "password")
}

type accountRegisterRequest struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	dekEnvelopeRequest
}

func (s *Server) serveAccountRegister(w http.ResponseWriter, r *http.Request) {
	var request accountRegisterRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	if err := request.dekEnvelopeRequest.validate(); err != nil {
		writeAccountFailure(w, err)
		return
	}
	key := ipThrottleKey(r, "register")
	if !s.accountThrottle.register.Allow(key) {
		writeAccountError(w, http.StatusTooManyRequests, ipc.NewError(ipc.CodeForbidden, msg.T("Too many attempts; try again later")))
		return
	}
	registration, err := s.accounts.RegistrationEnabled(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	if !registration {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("Registration is closed. Contact the super administrator to add an account.")))
		return
	}
	user, err := s.accounts.CreateUserWithEnvelopes(r.Context(), request.Username, request.DisplayName, request.Password, request.toEnvelopes())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.accountThrottle.register.RecordSuccess(key)
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	s.writeAccountSession(w, r, user, "", s.accounts.Epoch(user.ID))
}

type accountRecoveryResetRequest struct {
	Username    string `json:"username"`
	RecoveryKey string `json:"recovery_key"`
	NewPassword string `json:"new_password"`
	dekEnvelopeRequest
}

// admitRecovery admits one recovery reset, or answers the request. The limit per address bounds requests that keep
// changing the name.
func (s *Server) admitRecovery(w http.ResponseWriter, r *http.Request, username string) (*nameLimit, bool) {
	limit := &nameLimit{throttle: s.accountThrottle.recovery, keys: []string{recoveryThrottleKey(r, username)}}
	address := s.accountThrottle.recoveryIP
	ipKey := ipThrottleKey(r, "recovery-ip")
	if address.Peek(ipKey) && limit.peek() {
		limit.findAccount(s, r, username)
		if limit.peek() && address.Allow(ipKey) && limit.allow() {
			return limit, true
		}
	}
	seconds := waitSeconds(max(address.Wait(ipKey), limit.wait()))
	writeThrottled(w, seconds, syncservice.ThrottledText(seconds))
	return nil, false
}

func (s *Server) recoveryFailed(r *http.Request, limit *nameLimit) {
	limit.failure()
	s.accountThrottle.recoveryIP.RecordFailure(ipThrottleKey(r, "recovery-ip"))
}

func (s *Server) serveAccountRecoveryReset(w http.ResponseWriter, r *http.Request) {
	var request accountRecoveryResetRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	limit, ok := s.admitRecovery(w, r, request.Username)
	if !ok {
		return
	}
	// Derive the new password hash before the revocation lock, as login does;
	// the commit re-verifies the recovery key under the lock.
	reset, err := s.accounts.PrepareRecoveryReset(r.Context(), request.Username, request.RecoveryKey, request.NewPassword, request.toEnvelopes())
	if err != nil {
		s.recoveryFailed(r, limit)
		writeAccountFailure(w, forClient(r, err))
		return
	}
	// Serialize with logins and envelope uploads: the recovery reset revokes
	// sessions and bumps the account epoch as one atomic generation change.
	audits := s.newAuditQueue(r)
	defer audits.flush()
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	if err := s.accounts.CommitRecoveryReset(r.Context(), reset); err != nil {
		s.recoveryFailed(r, limit)
		writeAccountFailure(w, forClient(r, err))
		return
	}
	limit.success()
	s.finishPasswordReset(r, audits, request.Username, map[string]any{})
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// finishPasswordReset ends what a committed reset invalidates beyond the sessions: the second-factor lock, MCP
// tokens and live connections. It requires accountRevocationMu.
func (s *Server) finishPasswordReset(r *http.Request, audits *auditQueue, username string, payload map[string]any) {
	user, err := s.accounts.GetUserByUsername(r.Context(), username)
	if err != nil || user == nil {
		return
	}
	s.unlockMFA(r, user.ID, "recovery_reset", "")
	payload["mcp_tokens_revoked"] = s.revokeMCPTokens(r.Context(), user.ID)
	audits.self(user.ID, "password_recovery_reset", payload)
	s.closeUserConnections(user.ID, "")
}

type accountE2EEResetRequest struct {
	Username    string `json:"username"`
	ResetToken  string `json:"reset_token"`
	NewPassword string `json:"new_password"`
}

// serveAccountE2EEReset sets a new password for the holder of the account key of an encrypted account. The token is
// derived from that key and opens no data; the ciphertext, mode and second factor stay.
func (s *Server) serveAccountE2EEReset(w http.ResponseWriter, r *http.Request) {
	var request accountE2EEResetRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	limit, ok := s.admitRecovery(w, r, request.Username)
	if !ok {
		return
	}
	reset, err := s.accounts.PrepareE2EEReset(r.Context(), request.Username, request.ResetToken, request.NewPassword)
	if err != nil {
		s.recoveryFailed(r, limit)
		writeAccountFailure(w, err)
		return
	}
	audits := s.newAuditQueue(r)
	defer audits.flush()
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	if err := s.accounts.CommitE2EEReset(r.Context(), reset); err != nil {
		s.recoveryFailed(r, limit)
		writeAccountFailure(w, err)
		return
	}
	limit.success()
	s.finishPasswordReset(r, audits, request.Username, map[string]any{"method": "account_key"})
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func newAccountDeviceView(device *account.Device) accountDeviceView {
	return accountDeviceView{
		ID: device.ID, Name: device.Name, Kind: device.Kind,
		CreatedAt: device.CreatedAt, LastSeenAt: device.LastSeenAt, RevokedAt: device.RevokedAt,
	}
}

func (s *Server) serveAccountMe(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	user, err := s.accounts.GetUser(r.Context(), identity.UserID)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	view, err := s.newAccountSessionView(r, user, identity.SessionID)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, view)
}

func (s *Server) serveAccountLogout(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	err := func() error {
		s.accountRevocationMu.Lock()
		defer s.accountRevocationMu.Unlock()
		commit, rollback, prepareErr := s.prepareAccountCleanup(r.Context(), identity.UserID, identity.SessionID)
		if prepareErr != nil {
			// The snapshot read failed: abort without revoking so the user can
			// retry the whole logout with the same event id once it recovers.
			rollback()
			return prepareErr
		}
		if err := s.accounts.RevokeSession(r.Context(), identity.SessionID); err != nil {
			rollback()
			return err
		}
		commit(identity.SessionID)
		return nil
	}()
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.auditSelf(r, identity.UserID, "logout", map[string]any{"session_id": identity.SessionID})
	s.closeAccountConnections(identity.SessionID)
	s.clearSessionCookie(w, r)
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) serveAccountLogoutAll(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	sessionIDs, err := func() ([]string, error) {
		s.accountRevocationMu.Lock()
		defer s.accountRevocationMu.Unlock()
		var commit func(...string)
		rollback := func() {}
		// The prepare failure aborts the revocation transaction itself: no
		// session is revoked, and the whole logout-all retries with the same
		// event id once the snapshot read recovers.
		sessionIDs, err := s.revokeUserSessions(r.Context(), identity.UserID, "", func() error {
			var prepareErr error
			// The prefixed key is normalized back to this session ID by the
			// cleanup generation-bound read; keep the two in sync.
			commit, rollback, prepareErr = s.prepareAccountCleanup(r.Context(), identity.UserID, "logout-all:"+identity.SessionID)
			return prepareErr
		})
		if err != nil {
			rollback()
			return nil, err
		}
		if commit != nil {
			commit(sessionIDs...)
		}
		return sessionIDs, nil
	}()
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.auditSelf(r, identity.UserID, "logout_all", map[string]any{"session_id": identity.SessionID, "revoked": len(sessionIDs)})
	for _, sessionID := range sessionIDs {
		s.closeAccountConnections(sessionID)
	}
	s.clearSessionCookie(w, r)
	writeAccountJSON(w, http.StatusOK, map[string]int64{"revoked": int64(len(sessionIDs))})
}

func (s *Server) serveAccountSessionList(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	sessions, err := s.accounts.ListUserSessions(r.Context(), identity.UserID)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	views := make([]accountSessionInfoView, 0, len(sessions))
	for _, session := range sessions {
		name := session.ClientName
		if name == "" {
			name = session.DeviceName
		}
		if name == "" {
			name = msg.T("Unrecognized session")
		}
		origin := session.Origin
		if origin == "" {
			origin = msg.T("Unknown source")
		}
		views = append(views, accountSessionInfoView{
			ID: session.ID, Name: name, Origin: origin,
			DeviceID: session.DeviceID, DeviceName: session.DeviceName,
			CreatedAt: session.CreatedAt, LastSeenAt: session.LastSeenAt, ExpiresAt: session.ExpiresAt,
			Current: session.ID == identity.SessionID, NativeApp: session.NativeApp, Platform: session.Platform, E2EEMember: session.E2EEMember,
		})
	}
	writeAccountJSON(w, http.StatusOK, map[string][]accountSessionInfoView{"sessions": views})
}

func (s *Server) serveAccountSessionRevoke(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	sessionID := r.PathValue("id")
	err := func() error {
		s.accountRevocationMu.Lock()
		defer s.accountRevocationMu.Unlock()
		commit, rollback, prepareErr := s.prepareAccountCleanup(r.Context(), identity.UserID, sessionID)
		if prepareErr != nil {
			// The snapshot read failed: abort without revoking so the revoke
			// retries with the same event id once the read recovers.
			rollback()
			return prepareErr
		}
		if err := s.accounts.RevokeUserSession(r.Context(), identity.UserID, sessionID); err != nil {
			rollback()
			return err
		}
		commit(sessionID)
		return nil
	}()
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.auditSelf(r, identity.UserID, "session_revoke", map[string]any{"session_id": sessionID, "current": sessionID == identity.SessionID})
	s.closeAccountConnections(sessionID)
	if sessionID == identity.SessionID {
		s.clearSessionCookie(w, r)
	}
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) cleanupAccount(ctx context.Context, ownerID, cleanupID string, sessionIDs ...string) {
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	s.cleanupAccountLocked(ctx, ownerID, cleanupID, sessionIDs...)
}

func (s *Server) cleanupAccountLocked(ctx context.Context, ownerID, cleanupID string, sessionIDs ...string) {
	if s.accountCleanup == nil || ownerID == "" || cleanupID == "" {
		return
	}
	// The deferred (natural-expiry) path records a snapshot read failure as an
	// error instead of treating the cleanup as done; the event stays absent so
	// the next revalidation of the same session retries it.
	if err := s.accountCleanup(context.WithoutCancel(ctx), ownerID, cleanupID, sessionIDs...); err != nil {
		s.logger.Error("account cleanup failed; same-event retry remains available", "owner", ownerID, "event", cleanupID, "error", err)
	}
}

func (s *Server) prepareAccountCleanup(ctx context.Context, ownerID, cleanupID string) (func(...string), func(), error) {
	if s.accountCleanupPrepare == nil {
		return func(...string) {}, func() {}, nil
	}
	return s.accountCleanupPrepare(context.WithoutCancel(ctx), ownerID, cleanupID)
}

// closeUserConnections ends the live connections of a user's login sessions other than exceptSession, for
// revocations that do not enumerate session ids. Only services that implement CloseAccountUser take part.
func (s *Server) closeUserConnections(userID, exceptSession string) {
	s.sockets.closeUser(userID, exceptSession)
	if closer, ok := s.accountConnections.(interface{ CloseAccountUser(string, string) }); ok {
		closer.CloseAccountUser(userID, exceptSession)
	}
}

// closeDeviceConnections ends the live connections of a user's login sessions bound to a revoked login device.
// Only services that implement CloseAccountDevice take part; the others rely on their periodic session recheck.
func (s *Server) closeDeviceConnections(userID, deviceID string) {
	s.sockets.closeDevice(userID, deviceID)
	if closer, ok := s.accountConnections.(interface{ CloseAccountDevice(string, string) }); ok {
		closer.CloseAccountDevice(userID, deviceID)
	}
}

func (s *Server) closeAccountConnections(sessionID string) {
	s.sockets.closeSession(sessionID)
	if s.accountConnections == nil {
		return
	}
	if err := s.accountConnections.CloseAccountSession(sessionID); err != nil {
		s.logger.Warn("close revoked account database connections", "error", err)
	}
}

type accountPasswordChangeRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
	dekEnvelopeRequest
}

func (s *Server) serveAccountPasswordChange(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	var request accountPasswordChangeRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	// Verify the old password and derive the new hash before the revocation
	// lock, as login does; the commit applies only if the hash is unchanged.
	change, err := s.accounts.PreparePasswordChange(r.Context(), identity.UserID, request.OldPassword, request.NewPassword, request.toEnvelopes())
	if err != nil {
		writeAccountFailure(w, forClient(r, err))
		return
	}
	// Serialize with logins and envelope uploads: the password change revokes
	// sessions and bumps the account epoch as one atomic generation change.
	audits := s.newAuditQueue(r)
	defer audits.flush()
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	if err := s.accounts.CommitPasswordChange(r.Context(), change, identity.SessionID); err != nil {
		writeAccountFailure(w, forClient(r, err))
		return
	}
	s.unlockMFA(r, identity.UserID, "password_change", "")
	revoked := s.revokeMCPTokens(r.Context(), identity.UserID)
	audits.self(identity.UserID, "password_change", map[string]any{"session_id": identity.SessionID, "mcp_tokens_revoked": revoked})
	s.closeUserConnections(identity.UserID, identity.SessionID)
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type accountDEKView struct {
	DEKEnvelope      []byte `json:"dek_envelope"`
	KDFSalt          []byte `json:"kdf_salt"`
	KDFParams        string `json:"kdf_params"`
	RecoveryEnvelope []byte `json:"recovery_envelope"`
	RecoveryHash     string `json:"recovery_hash"`
}

// serveAccountDEKGet returns only encrypted envelopes; the plaintext DEK never leaves the server (the server does not hold it).
// The epoch re-check fails closed when a revocation or reset committed while the request was in flight.
func (s *Server) serveAccountDEKGet(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	epoch := s.accounts.Epoch(identity.UserID)
	envelopes, err := s.accounts.GetUserDEKEnvelopes(r.Context(), identity.UserID)
	if err != nil {
		writeAccountFailure(w, forClient(r, err))
		return
	}
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	if !s.accounts.CheckEpoch(identity.UserID, epoch) {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, sessionReloginMessage))
		return
	}
	writeAccountJSON(w, http.StatusOK, accountDEKView{
		DEKEnvelope:      envelopes.DEKEnvelope,
		KDFSalt:          envelopes.KDFSalt,
		KDFParams:        envelopes.KDFParams,
		RecoveryEnvelope: envelopes.RecoveryEnvelope,
		RecoveryHash:     envelopes.RecoveryHash,
	})
}

// serveAccountDEKUpload lets users created by an admin upload their initial envelope after first login; overwriting an existing one is refused.
// The epoch re-check under the revocation lock stops an in-flight upload from resurrecting
// envelope material after a concurrent reset or revocation deleted it.
func (s *Server) serveAccountDEKUpload(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	epoch := s.accounts.Epoch(identity.UserID)
	var request dekEnvelopeRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	if !s.accounts.CheckEpoch(identity.UserID, epoch) {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, sessionReloginMessage))
		return
	}
	err := s.accounts.InsertUserDEKEnvelopes(r.Context(), identity.UserID, request.toEnvelopes())
	if err != nil {
		if errors.Is(err, account.ErrDEKEnvelopesExist) {
			writeAccountError(w, http.StatusConflict, ipc.NewError(ipc.CodeBadParam, msg.T("The data key already exists; no need to upload it again")))
			return
		}
		writeAccountFailure(w, forClient(r, err))
		return
	}
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) serveAccountDeviceList(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	devices, err := s.accounts.ListDevices(r.Context(), identity.UserID)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	views := make([]accountDeviceView, 0, len(devices))
	for _, device := range devices {
		views = append(views, newAccountDeviceView(device))
	}
	writeAccountJSON(w, http.StatusOK, map[string][]accountDeviceView{"devices": views})
}

func (s *Server) serveAccountDeviceRevoke(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	// Serialize with logins and envelope uploads: the device revoke bumps the
	// account epoch as part of the same generation change.
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	if err := s.accounts.RevokeDevice(r.Context(), identity.UserID, r.PathValue("id")); err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.closeDeviceConnections(identity.UserID, r.PathValue("id"))
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) serveAdminUserList(w http.ResponseWriter, r *http.Request) {
	users, err := s.accounts.ListUsers(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	mfaEnabled, err := s.accounts.TOTPEnabledMap(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	modes, err := s.accounts.E2EEModes(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	views := make([]accountUserView, 0, len(users))
	for _, user := range users {
		view := newAccountUserView(user)
		view.MFAEnabled = mfaEnabled[user.ID]
		view.E2EEMode = cmp.Or(modes[user.ID], account.E2EEOrdinary)
		views = append(views, view)
	}
	writeAccountJSON(w, http.StatusOK, map[string][]accountUserView{"users": views})
}

type accountAdminCreateRequest struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
}

func (s *Server) serveAdminUserCreate(w http.ResponseWriter, r *http.Request) {
	var request accountAdminCreateRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	user, err := s.accounts.CreateUser(r.Context(), request.Username, request.DisplayName, request.Password)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	fields := []string{"username", "password"}
	if request.DisplayName != "" {
		fields = append(fields, "display_name")
	}
	noteAdminAudit(r, user.ID, fields...)
	writeAccountJSON(w, http.StatusOK, map[string]accountUserView{"user": newAccountUserView(user)})
}

func (s *Server) serveAdminUserDisable(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	target := r.PathValue("id")
	if target == identity.UserID {
		writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("You cannot disable the account you are signed in with")))
		return
	}
	// Serialize with logins and envelope uploads: the disable revokes sessions
	// and bumps the account epoch as one atomic generation change.
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	if err := s.accounts.SetUserDisabled(r.Context(), target, true); err != nil {
		writeAccountFailure(w, err)
		return
	}
	noteAdminAudit(r, target, "state")
	if s.revokeMCPTokens(r.Context(), target) > 0 {
		noteAdminAudit(r, target, "mcp_tokens")
	}
	s.closeUserConnections(target, "")
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) serveAdminUserReset(w http.ResponseWriter, r *http.Request) {
	// Serialize with logins and envelope uploads: the admin reset deletes the key
	// material of an ordinary account and bumps the account epoch as one atomic generation change.
	s.accountRevocationMu.Lock()
	defer s.accountRevocationMu.Unlock()
	keptEncrypted, err := s.accounts.AdminResetUserKeeping(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	adminID := ""
	if identity := accountIdentityFrom(r.Context()); identity != nil {
		adminID = identity.UserID
	}
	s.unlockMFA(r, r.PathValue("id"), "admin_reset", adminID)
	noteAdminAudit(r, r.PathValue("id"), "state", "must_change_password", "totp", "sessions")
	if keptEncrypted {
		noteAdminAuditDetail(r, "encrypted_data_kept", true)
	} else {
		noteAdminAudit(r, r.PathValue("id"), "data_key")
	}
	if s.revokeMCPTokens(r.Context(), r.PathValue("id")) > 0 {
		noteAdminAudit(r, r.PathValue("id"), "mcp_tokens")
	}
	s.closeUserConnections(r.PathValue("id"), "")
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true, "encrypted_data_kept": keptEncrypted})
}

// accountAdminDeleteView reports a completed deletion; Warnings lists the cleanup steps that did not finish.
type accountAdminDeleteView struct {
	OK       bool     `json:"ok"`
	Warnings []string `json:"warnings"`
}

// serveAdminUserDelete irreversibly deletes an account and everything it owns on the server. Under the
// revocation lock the account is disabled with its sessions revoked (the only reversible step; its blocked
// listeners kick its devices while their rows still exist) and its live connections, batches and runbooks
// end. Outside the lock, so a slow host or upload cannot stall every login, its remaining terminals and
// forwards stop; the purge transaction then runs under the lock again, is repeated once for rows a late
// writer added, and finally the account's staged and persisted blobs go. A failure after the disable leaves
// the account disabled and pending deletion and is audited; the list shows it as being deleted, the
// administrator can retry, and the next server start resumes it.
func (s *Server) serveAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	target := r.PathValue("id")
	if identity == nil || target == identity.UserID {
		writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("You cannot delete the account you are signed in with")))
		return
	}
	ctx := context.WithoutCancel(r.Context())
	err := func() error {
		s.accountRevocationMu.Lock()
		defer s.accountRevocationMu.Unlock()
		commit, rollback, err := s.prepareAccountCleanup(ctx, target, "delete:"+target)
		if err != nil {
			rollback()
			return err
		}
		if _, err := s.accounts.BeginDeleteUser(ctx, target, identity.UserID); err != nil {
			rollback()
			return err
		}
		commit()
		return nil
	}()
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.closeUserConnections(target, "")
	if s.mfaLock != nil {
		s.mfaLock.clear(target)
	}
	warnings, err := s.finishAccountDeletion(ctx, target)
	if err != nil {
		s.auditAuth(r, identity.UserID, "admin_delete_user_incomplete", map[string]any{
			"actor_id": identity.UserID, "route": "delete_user", "target_user_id": target, "fields": []string{"state", "sessions"},
		})
		writeAccountFailure(w, err)
		return
	}
	noteAdminAudit(r, target, "account", "data")
	writeAccountJSON(w, http.StatusOK, accountAdminDeleteView{OK: true, Warnings: warnings})
}

// finishAccountDeletion runs every step after BeginDeleteUser: it stops the account's live state, purges
// its rows except the account row, removes its blobs and finally removes the account row. The row and its
// pending-deletion mark go last, so a crash at any earlier step leaves the deletion for the next start to
// resume, files included. The returned warnings name cleanup steps that did not finish; an error means a
// purge transaction failed and the account stays pending deletion for a retry or the next start.
func (s *Server) finishAccountDeletion(ctx context.Context, target string) ([]string, error) {
	warnings := []string{}
	if s.accountPurge != nil {
		if err := s.accountPurge(ctx, target); err != nil {
			s.logger.Warn("stop live state of deleted account", "user", target, "error", err)
			warnings = append(warnings, msg.T("Some terminal sessions or port forwards did not stop cleanly"))
		}
	}
	purge := func(step func(context.Context, string) error) error {
		s.accountRevocationMu.Lock()
		defer s.accountRevocationMu.Unlock()
		return step(ctx, target)
	}
	if err := purge(s.accounts.PurgeUserData); err != nil {
		s.logger.Error("purge deleted account", "user", target, "error", err)
		return nil, err
	}
	if s.blobStore != nil {
		if removed, err := s.blobStore.PurgeOwner(target); err != nil {
			s.logger.Warn("remove files of deleted account", "user", target, "removed", removed, "error", err)
			warnings = append(warnings, msg.T("Some staged or persisted files on the server could not be deleted; check the data directory"))
		}
	}
	// Writers admitted before the disable may land rows after the first purge commits; the purge is
	// idempotent, so this final sweep removes those along with the account row. It is best effort: owner
	// columns carry no foreign key to the account, so a writer later still can leave orphan rows.
	if err := purge(s.accounts.PurgeUser); err != nil {
		s.logger.Error("purge deleted account", "user", target, "error", err)
		return nil, err
	}
	return warnings, nil
}

// ResumeAccountDeletions finishes the deletions a crash or failed purge left pending, so an account an
// administrator deleted never lingers as a disabled account, and records each as the administrator's
// admin_delete_user, marked resumed. Call it once at startup before serving.
func (s *Server) ResumeAccountDeletions(ctx context.Context) error {
	if s.accounts == nil {
		return nil
	}
	pending, err := s.accounts.PendingDeletions(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range pending {
		target := entry.UserID
		// The same live-state cleanup the delete handler runs around its disable: anything the account
		// started since this process came up (batches, runbooks, device sessions) stops before the purge.
		s.accountRevocationMu.Lock()
		commit, rollback, err := s.prepareAccountCleanup(ctx, target, "delete:"+target)
		if err != nil {
			rollback()
		} else {
			commit()
		}
		s.accountRevocationMu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("prepare cleanup of deleted account %s: %w", target, err))
			continue
		}
		warnings, err := s.finishAccountDeletion(ctx, target)
		if err != nil {
			errs = append(errs, fmt.Errorf("resume deletion of account %s: %w", target, err))
			continue
		}
		s.logger.Info("resumed account deletion", "user", target)
		s.auditResumedDeletion(ctx, entry, warnings)
	}
	return errors.Join(errs...)
}

// auditResumedDeletion writes the admin_delete_user record the interrupted request could not, owned by
// the administrator who started the deletion. There is no request, so it carries no client address.
func (s *Server) auditResumedDeletion(ctx context.Context, entry account.PendingDeletion, warnings []string) {
	if s.audit == nil {
		return
	}
	payload := map[string]any{
		"actor_id": entry.ActorID, "route": "delete_user", "target_user_id": entry.UserID,
		"fields": []string{"account", "data"}, "resumed": true,
	}
	if len(warnings) > 0 {
		payload["warnings"] = warnings
	}
	auditCtx, cancel := context.WithTimeout(ipc.WithUserID(context.WithoutCancel(ctx), entry.ActorID), 5*time.Second)
	defer cancel()
	if err := s.audit(auditCtx, authAuditSource, "admin_delete_user", payload); err != nil {
		s.logger.Warn("write account audit record", "kind", "admin_delete_user", "error", err)
	}
}

type accountAdminSettingsView struct {
	RegistrationOpen bool `json:"registration_open"`
	MFARequired      bool `json:"mfa_required"`
	// MCPAvailable reports whether this server can serve MCP clients at all; MCPEnabled is the administrator's switch.
	MCPAvailable bool `json:"mcp_available"`
	MCPEnabled   bool `json:"mcp_enabled"`
	// E2EEAllowed lets accounts turn on end-to-end encryption; it does not touch the ones that have it.
	E2EEAllowed bool `json:"e2ee_allowed"`
	// ForwardPrivateTargets lets remote forwards reach private network addresses from the server.
	ForwardPrivateTargets bool `json:"forward_private_targets"`
	// ForwardDeniedTargets lists further addresses and CIDRs that no connection from the server may reach: remote
	// forwards and the connections the server opens for accounts.
	ForwardDeniedTargets []string `json:"forward_denied_targets"`
	// EgressServerHost lets the connections the server opens for accounts reach loopback and the server's addresses.
	EgressServerHost bool `json:"egress_server_host"`
	// EgressPrivateTargets lets those connections reach private network addresses.
	EgressPrivateTargets bool `json:"egress_private_targets"`
	// EgressUnresolvedViaProxy lets a name the server cannot resolve go to the operator's proxy.
	EgressUnresolvedViaProxy bool `json:"egress_unresolved_via_proxy"`
	// EgressPinProxyTargets sends HTTPS requests through the operator's proxy to the checked address.
	EgressPinProxyTargets bool `json:"egress_pin_proxy_targets"`
}

// accountAdminSettingsPutRequest uses pointers to distinguish "not carried" (keep unchanged) from "empty string" (clear).
type accountAdminSettingsPutRequest struct {
	RegistrationOpen         bool      `json:"registration_open"`
	MFARequired              *bool     `json:"mfa_required"`
	MCPEnabled               *bool     `json:"mcp_enabled"`
	E2EEAllowed              *bool     `json:"e2ee_allowed"`
	ForwardPrivateTargets    *bool     `json:"forward_private_targets"`
	ForwardDeniedTargets     *[]string `json:"forward_denied_targets"`
	EgressServerHost         *bool     `json:"egress_server_host"`
	EgressPrivateTargets     *bool     `json:"egress_private_targets"`
	EgressUnresolvedViaProxy *bool     `json:"egress_unresolved_via_proxy"`
	EgressPinProxyTargets    *bool     `json:"egress_pin_proxy_targets"`
}

func (s *Server) serveAdminSettingsGet(w http.ResponseWriter, r *http.Request) {
	registration, err := s.accounts.RegistrationEnabled(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	mfaRequired, err := s.accounts.MFARequired(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	mcpEnabled, err := s.accounts.MCPEnabled(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	e2eeForbidden, err := s.accounts.E2EEForbidden(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	forwardPrivate, err := s.accounts.ForwardPrivateTargetsAllowed(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	forwardDenied, err := s.accounts.ForwardDeniedTargets(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	egressServerHost, err := s.accounts.EgressServerHostAllowed(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	egressPrivate, err := s.accounts.EgressPrivateTargetsAllowed(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	egressUnresolved, err := s.accounts.EgressUnresolvedViaProxyAllowed(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	egressPin, err := s.accounts.EgressPinProxyTargets(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, accountAdminSettingsView{
		RegistrationOpen: registration, MFARequired: mfaRequired, MCPAvailable: s.mcp != nil, MCPEnabled: mcpEnabled, E2EEAllowed: !e2eeForbidden,
		ForwardPrivateTargets: forwardPrivate, ForwardDeniedTargets: forwardDenied,
		EgressServerHost: egressServerHost, EgressPrivateTargets: egressPrivate, EgressUnresolvedViaProxy: egressUnresolved,
		EgressPinProxyTargets: egressPin,
	})
}

func (s *Server) serveAdminSettingsPut(w http.ResponseWriter, r *http.Request) {
	var request accountAdminSettingsPutRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	// The refused forward targets are validated before anything is written.
	var forwardDenied []string
	if request.ForwardDeniedTargets != nil {
		normalized, err := account.NormalizeForwardDeniedTargets(*request.ForwardDeniedTargets)
		if err != nil {
			writeAccountFailure(w, err)
			return
		}
		forwardDenied = normalized
	}
	// Only the field names whose value changes are recorded; a failed read
	// counts the submitted field as changed.
	if current, err := s.accounts.RegistrationEnabled(r.Context()); err != nil || current != request.RegistrationOpen {
		noteAdminAudit(r, "", "registration_open")
	}
	if request.MFARequired != nil {
		if current, err := s.accounts.MFARequired(r.Context()); err != nil || current != *request.MFARequired {
			noteAdminAudit(r, "", "mfa_required")
		}
		if err := s.accounts.SetMFARequired(r.Context(), *request.MFARequired); err != nil {
			writeAccountFailure(w, err)
			return
		}
		if *request.MFARequired {
			s.closeMCPWithoutTOTP(r.Context())
		}
	}
	if request.MCPEnabled != nil {
		current, err := s.accounts.MCPEnabled(r.Context())
		if err != nil || current != *request.MCPEnabled {
			noteAdminAudit(r, "", "mcp_enabled")
		}
		if err := s.accounts.SetMCPEnabled(r.Context(), *request.MCPEnabled); err != nil {
			writeAccountFailure(w, err)
			return
		}
		// Turning MCP off ends the sessions and calls in flight; new requests are refused by the switch.
		if !*request.MCPEnabled && s.mcp != nil {
			s.mcp.CloseAll()
		}
	}
	if request.E2EEAllowed != nil {
		if forbidden, err := s.accounts.E2EEForbidden(r.Context()); err != nil || forbidden == *request.E2EEAllowed {
			noteAdminAudit(r, "", "e2ee_allowed")
		}
		if err := s.accounts.SetE2EEForbidden(r.Context(), !*request.E2EEAllowed); err != nil {
			writeAccountFailure(w, err)
			return
		}
	}
	// Once a forward target setting is written, running remote forwards are checked again even if a later write of
	// this request fails, so a target refused now loses its open connections.
	// The connections the server opens for accounts read the new settings at once; their open connections stay.
	forwardTargetsWritten, egressTargetsWritten := false, false
	defer func() {
		if forwardTargetsWritten && s.forwardTargetsChanged != nil {
			s.forwardTargetsChanged()
		}
		if egressTargetsWritten && s.egressTargetsChanged != nil {
			s.egressTargetsChanged()
		}
	}()
	if request.ForwardPrivateTargets != nil {
		if current, err := s.accounts.ForwardPrivateTargetsAllowed(r.Context()); err != nil || current != *request.ForwardPrivateTargets {
			noteAdminAudit(r, "", "forward_private_targets")
		}
		forwardTargetsWritten = true
		if err := s.accounts.SetForwardPrivateTargetsAllowed(r.Context(), *request.ForwardPrivateTargets); err != nil {
			writeAccountFailure(w, err)
			return
		}
	}
	if request.ForwardDeniedTargets != nil {
		if current, err := s.accounts.ForwardDeniedTargets(r.Context()); err != nil || !slices.Equal(current, forwardDenied) {
			noteAdminAudit(r, "", "forward_denied_targets")
		}
		forwardTargetsWritten, egressTargetsWritten = true, true
		if _, err := s.accounts.SetForwardDeniedTargets(r.Context(), forwardDenied); err != nil {
			writeAccountFailure(w, err)
			return
		}
	}
	if request.EgressServerHost != nil {
		if current, err := s.accounts.EgressServerHostAllowed(r.Context()); err != nil || current != *request.EgressServerHost {
			noteAdminAudit(r, "", "egress_server_host")
		}
		egressTargetsWritten = true
		if err := s.accounts.SetEgressServerHostAllowed(r.Context(), *request.EgressServerHost); err != nil {
			writeAccountFailure(w, err)
			return
		}
	}
	if request.EgressPrivateTargets != nil {
		if current, err := s.accounts.EgressPrivateTargetsAllowed(r.Context()); err != nil || current != *request.EgressPrivateTargets {
			noteAdminAudit(r, "", "egress_private_targets")
		}
		egressTargetsWritten = true
		if err := s.accounts.SetEgressPrivateTargetsAllowed(r.Context(), *request.EgressPrivateTargets); err != nil {
			writeAccountFailure(w, err)
			return
		}
	}
	if request.EgressUnresolvedViaProxy != nil {
		if current, err := s.accounts.EgressUnresolvedViaProxyAllowed(r.Context()); err != nil || current != *request.EgressUnresolvedViaProxy {
			noteAdminAudit(r, "", "egress_unresolved_via_proxy")
		}
		egressTargetsWritten = true
		if err := s.accounts.SetEgressUnresolvedViaProxyAllowed(r.Context(), *request.EgressUnresolvedViaProxy); err != nil {
			writeAccountFailure(w, err)
			return
		}
	}
	if request.EgressPinProxyTargets != nil {
		if current, err := s.accounts.EgressPinProxyTargets(r.Context()); err != nil || current != *request.EgressPinProxyTargets {
			noteAdminAudit(r, "", "egress_pin_proxy_targets")
		}
		egressTargetsWritten = true
		if err := s.accounts.SetEgressPinProxyTargets(r.Context(), *request.EgressPinProxyTargets); err != nil {
			writeAccountFailure(w, err)
			return
		}
	}
	if err := s.accounts.SetRegistrationEnabled(r.Context(), request.RegistrationOpen); err != nil {
		writeAccountFailure(w, err)
		return
	}
	s.serveAdminSettingsGet(w, r)
}

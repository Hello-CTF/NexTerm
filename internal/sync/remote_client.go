package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netproxy"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// Session cookie and CSRF header are wire constants agreed with the internal/server account routes.
const (
	sessionCookieName = "nexterm_session"
	// loginDeviceCookieName carries the signed login device token that lets a known client skip the per-username login backoff.
	loginDeviceCookieName = "nexterm_login_device"
	csrfHeaderName        = "X-NexTerm-CSRF"
	// accountStateResetRequired is the wire constant for the account view user.state (internal/account StateResetRequired).
	accountStateResetRequired = "reset_required"
)

// errSessionExpired means the server-side session is no longer valid; the client must re-login with the saved password.
var errSessionExpired = errors.New("sync session expired")

type remoteClient struct {
	base     string
	insecure bool
	proxy    netproxy.Manual
	// e2ee declares support for end-to-end encrypted accounts at sign-in.
	e2ee bool
	// authMu guards the mutable session credentials: concurrent remoteCalls share one client, and me() refreshes the CSRF token in place.
	authMu      stdsync.RWMutex
	cookieToken string
	csrfToken   string
	// deviceToken is the login device token; it outlives the session cookie across logout and expiry.
	deviceToken string
	// mode is the end-to-end encryption mode the server last named for the account, empty for an ordinary one.
	mode string
	// userID is the account the last sign-in answer named.
	userID string
	// encrypted says that the client belongs to an encrypted session.
	encrypted atomic.Bool
	// renewal says what became of signing in again for a sessionNotNative refusal.
	renewal atomic.Int32
	// unrenewed is the last failure to renew the session that says nothing about the password.
	unrenewed atomic.Pointer[renewalFailure]
	// clock compares the clock of this device with the time of the last valid uncached answer.
	clock atomic.Pointer[clockReading]
}

// recordClock updates the server clock reading from a successful, uncached HTTP response. Error responses (>=400) and
// cached responses (with an Age header) are ignored so proxy/error clocks cannot poison the reading.
func (c *remoteClient) recordClock(response *http.Response) {
	if response == nil || response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusBadRequest {
		return
	}
	if len(response.Header.Values("Age")) > 0 {
		return
	}
	if sent, err := http.ParseTime(response.Header.Get("Date")); err == nil {
		c.clock.Store(&clockReading{known: true, ahead: time.Since(sent)})
	}
}

func (c *remoteClient) clockReading() clockReading {
	if reading := c.clock.Load(); reading != nil {
		return *reading
	}
	return clockReading{}
}

type renewalFailure struct {
	at  time.Time
	err error
}

// renewalPause is the time between two attempts after such a failure. All devices of a user renew their sessions right
// after the upgrade of the server, which limits sign-ins.
const renewalPause = time.Minute

// recentFailure returns the failure within renewalPause, if any.
func (c *remoteClient) recentFailure() *renewalFailure {
	if failure := c.unrenewed.Load(); failure != nil && time.Since(failure.at) < renewalPause {
		return failure
	}
	return nil
}

// errSignInLater marks an answer to a sign-in that says nothing about the password: too many attempts, or an error of
// the server or of something in front of it.
var errSignInLater = errors.New("sync: the server does not take sign-ins now")

// signInWait is errSignInLater with the time the server names.
type signInWait struct{ seconds int }

const (
	// signInWaitDefault is for servers up to 2.0, which name no time.
	signInWaitDefault = 60
	// signInWaitMax is the longest wait of a server for a sign-in.
	signInWaitMax = 3600
)

func (w *signInWait) Error() string        { return errSignInLater.Error() }
func (w *signInWait) Is(target error) bool { return target == errSignInLater }

// errWrongPassword marks the clear answer that the user name or password is wrong.
var errWrongPassword = errors.New("sync: the server does not accept the password")

const (
	// renewalOpen: not tried for this session.
	renewalOpen int32 = iota
	// renewalDone: this session is the result, so another refusal has a different reason.
	renewalDone
	// renewalNeedsUser: the saved password is not enough.
	renewalNeedsUser
)

// sessionNotNative is the refusal of a session that the server does not know as one of a native app, because it was
// issued by a server up to 2.0, which did not record it. Signing in again solves it; see Engine.renewSession.
type sessionNotNative struct{ error }

func (e *sessionNotNative) Unwrap() error { return e.error }

func isSessionNotNative(err error) bool {
	var refused *sessionNotNative
	return errors.As(err, &refused)
}

// errWebPage marks an answer that was a web page instead of data. A server up to 2.0 answers an unknown GET so.
var errWebPage = errors.New("sync: the answer is a web page")

func (c *remoteClient) sessionTokens() (cookie, csrf string) {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	return c.cookieToken, c.csrfToken
}

func (c *remoteClient) cookieValue() string {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	return c.cookieToken
}

func (c *remoteClient) setSessionTokens(cookie, csrf string) {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	c.cookieToken = cookie
	c.csrfToken = csrf
}

func (c *remoteClient) deviceTokenValue() string {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	return c.deviceToken
}

func (c *remoteClient) setDeviceToken(token string) {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	c.deviceToken = token
}

// RemoteConfig holds the remote account connection parameters needed for one sync.
type RemoteConfig struct {
	URL      string
	Username string
	Password string
	Insecure bool
	Proxy    netproxy.Manual
}

func newRemoteClient(config RemoteConfig) (*remoteClient, error) {
	base, err := normalizeBase(config.URL)
	if err != nil {
		return nil, err
	}
	proxy, err := config.Proxy.Normalize()
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
	}
	return &remoteClient{base: base, insecure: config.Insecure, proxy: proxy}, nil
}

type accountSessionView struct {
	User struct {
		ID                 string `json:"id"`
		Username           string `json:"username"`
		State              string `json:"state"`
		MustChangePassword bool   `json:"must_change_password"`
	} `json:"user"`
	CSRFToken string `json:"csrf_token"`
	E2EEMode  string `json:"e2ee_mode"`
}

// loginOutcome classifies the /auth/login 200 response: an established session (optionally with forced password change) or an MFA challenge.
// The MFA challenge carries no session cookie; the ticket is exchanged for a formal session via /auth/totp/login.
type loginOutcome struct {
	established   bool
	resetRequired bool
	mfaTicket     string
	mfaExpiresAt  int64
}

// setClientHeaders says at sign-in what kind of client this is. X-NexTerm-Client is "desktop" for every native app,
// phones included: servers up to 2.0 know no other one. They ignore the platform.
func setClientHeaders(request *http.Request) {
	request.Header.Set("X-NexTerm-Client", "desktop")
	request.Header.Set("X-NexTerm-Platform", runtime.GOOS)
}

func (c *remoteClient) login(ctx context.Context, username, password string) (*loginOutcome, error) {
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the sign-in request"), err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/auth/login", bytes.NewReader(body))
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeBadParam, msg.T("The sync link is invalid"), err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	setClientHeaders(request)
	if c.e2ee {
		request.Header.Set(e2eeSupportHeader, "1")
	}
	if deviceToken := c.deviceTokenValue(); deviceToken != "" {
		request.AddCookie(&http.Cookie{Name: loginDeviceCookieName, Value: deviceToken})
	}
	response, err := c.httpClient().Do(request)
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeDisconnected, msg.Sprintf("Unable to connect to the remote sync service: %s", err.Error()), err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, accountRouteError(response)
	}
	var view struct {
		accountSessionView
		Ticket    string `json:"ticket"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := json.NewDecoder(response.Body).Decode(&view); err != nil {
		return nil, ipc.WrapError(ipc.CodeInternal, msg.T("The remote sign-in response has an invalid structure"), err)
	}
	if view.Ticket != "" {
		return &loginOutcome{mfaTicket: view.Ticket, mfaExpiresAt: view.ExpiresAt}, nil
	}
	if err := c.holdSession(response, view.accountSessionView); err != nil {
		return nil, err
	}
	return &loginOutcome{
		established:   true,
		resetRequired: view.User.State == accountStateResetRequired || view.User.MustChangePassword,
	}, nil
}

// loginTOTP exchanges the MFA challenge ticket + a TOTP code (or a one-time recovery code) for a formal session.
func (c *remoteClient) loginTOTP(ctx context.Context, ticket, code string) error {
	body, err := json.Marshal(map[string]string{"ticket": ticket, "code": code})
	if err != nil {
		return ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the sign-in request"), err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/auth/totp/login", bytes.NewReader(body))
	if err != nil {
		return ipc.WrapError(ipc.CodeBadParam, msg.T("The sync link is invalid"), err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	setClientHeaders(request)
	if c.e2ee {
		request.Header.Set(e2eeSupportHeader, "1")
	}
	response, err := c.httpClient().Do(request)
	if err != nil {
		return ipc.WrapError(ipc.CodeDisconnected, msg.Sprintf("Unable to connect to the remote sync service: %s", err.Error()), err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return accountRouteError(response)
	}
	var session accountSessionView
	if err := json.NewDecoder(response.Body).Decode(&session); err != nil {
		return ipc.WrapError(ipc.CodeInternal, msg.T("The remote sign-in response has an invalid structure"), err)
	}
	return c.holdSession(response, session)
}

// holdSession takes the login response's session cookie, login device token, CSRF token and account mode into memory.
func (c *remoteClient) holdSession(response *http.Response, session accountSessionView) error {
	cookie := ""
	deviceToken := ""
	hasDeviceToken := false
	for _, candidate := range response.Cookies() {
		switch candidate.Name {
		case sessionCookieName:
			cookie = candidate.Value
		case loginDeviceCookieName:
			if candidate.Value != "" && candidate.MaxAge >= 0 {
				deviceToken = candidate.Value
				hasDeviceToken = true
			}
		}
	}
	if cookie == "" {
		return ipc.NewError(ipc.CodeInternal, msg.T("The remote sign-in response is missing the session cookie"))
	}
	c.authMu.Lock()
	if hasDeviceToken {
		c.deviceToken = deviceToken
	}
	c.cookieToken = cookie
	c.csrfToken, c.mode, c.userID = session.CSRFToken, session.E2EEMode, session.User.ID
	c.authMu.Unlock()
	return nil
}

func (c *remoteClient) me(ctx context.Context) (string, error) {
	var session accountSessionView
	if err := c.get(ctx, "/auth/me", &session); err != nil {
		return "", err
	}
	if session.User.ID == "" {
		return "", ipc.NewError(ipc.CodeInternal, msg.T("The remote session response is missing the user ID"))
	}
	c.authMu.Lock()
	c.csrfToken, c.mode = session.CSRFToken, session.E2EEMode
	c.authMu.Unlock()
	return session.User.ID, nil
}

func (c *remoteClient) dekEnvelopes(ctx context.Context) (*vault.UserDEKEnvelopes, error) {
	var view struct {
		DEKEnvelope      []byte `json:"dek_envelope"`
		KDFSalt          []byte `json:"kdf_salt"`
		KDFParams        string `json:"kdf_params"`
		RecoveryEnvelope []byte `json:"recovery_envelope"`
		RecoveryHash     string `json:"recovery_hash"`
	}
	if err := c.get(ctx, "/auth/dek", &view); err != nil {
		return nil, err
	}
	return &vault.UserDEKEnvelopes{
		DEKEnvelope: view.DEKEnvelope, KDFSalt: view.KDFSalt, KDFParams: view.KDFParams,
		RecoveryEnvelope: view.RecoveryEnvelope, RecoveryHash: view.RecoveryHash,
	}, nil
}

func (c *remoteClient) push(ctx context.Context, knownHead string, objects []WireObject) (*PushResponse, error) {
	var response PushResponse
	status, rpcErr, err := c.syncPost(ctx, "/sync/v2/push", PushRequest{Protocol: ProtocolVersion, KnownHead: knownHead, Objects: objects}, &response, true)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &response, nil
	case http.StatusUnauthorized:
		return nil, errSessionExpired
	case http.StatusConflict:
		return nil, errHeadMismatch
	default:
		return nil, remoteStatusError(status, rpcErr)
	}
}

func (c *remoteClient) deleteObject(ctx context.Context, knownHead, id, blobHash string) (*DeleteResponse, error) {
	var response DeleteResponse
	status, rpcErr, err := c.syncPost(ctx, "/sync/v2/delete", DeleteRequest{
		Protocol: ProtocolVersion, KnownHead: knownHead, ID: id, BlobHash: blobHash,
	}, &response, true)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &response, nil
	case http.StatusUnauthorized:
		return nil, errSessionExpired
	case http.StatusConflict:
		return nil, errHeadMismatch
	default:
		return nil, remoteStatusError(status, rpcErr)
	}
}

func (c *remoteClient) pull(ctx context.Context, sinceSeq int64, ids []string, maxBytes int64) (*PullResponse, error) {
	var response PullResponse
	status, rpcErr, err := c.syncPost(ctx, "/sync/v2/pull", PullRequest{
		Protocol: ProtocolVersion, SinceSeq: sinceSeq, IDs: ids, MaxBytes: maxBytes,
	}, &response, false)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &response, nil
	case http.StatusUnauthorized:
		return nil, errSessionExpired
	default:
		return nil, remoteStatusError(status, rpcErr)
	}
}

func (c *remoteClient) ids(ctx context.Context, knownHead ...string) (*IDsResponse, error) {
	var response IDsResponse
	request := IDsRequest{Protocol: ProtocolVersion}
	if len(knownHead) > 0 {
		request.KnownHead = knownHead[0]
	}
	status, rpcErr, err := c.syncPost(ctx, "/sync/v2/ids", request, &response, false)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &response, nil
	case http.StatusUnauthorized:
		return nil, errSessionExpired
	default:
		return nil, remoteStatusError(status, rpcErr)
	}
}

// wait blocks until the server head differs from knownHead or the server's
// wait timeout passes.
func (c *remoteClient) wait(ctx context.Context, knownHead string) (*WaitResponse, error) {
	var response WaitResponse
	status, rpcErr, err := c.syncPost(ctx, "/sync/v2/wait", WaitRequest{Protocol: ProtocolVersion, KnownHead: knownHead}, &response, false)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &response, nil
	case http.StatusUnauthorized:
		return nil, errSessionExpired
	default:
		return nil, remoteStatusError(status, rpcErr)
	}
}

func (c *remoteClient) get(ctx context.Context, path string, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return ipc.WrapError(ipc.CodeBadParam, msg.T("The sync link is invalid"), err)
	}
	status, rpcErr, err := c.do(request, out, false)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return errSessionExpired
	default:
		return remoteStatusError(status, rpcErr)
	}
}

// request executes a JSON request with any method and preserves the HTTP status, same semantics as do:
// err covers transport-level failures only; business failures return status code + rpcErr. Write requests automatically carry the CSRF header.
func (c *remoteClient) request(ctx context.Context, method, path string, payload, out any) (int, *ipc.Error, error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the remote request"), err)
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, nil, ipc.WrapError(ipc.CodeBadParam, msg.T("The sync link is invalid"), err)
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Accept", "application/json")
	return c.do(request, out, true)
}

// api is the unified exit for typed remote methods: 200 decodes success, 401 goes to the caller's re-login flow,
// other statuses map to ipc.Error.
func (c *remoteClient) api(ctx context.Context, method, path string, payload, out any) error {
	status, rpcErr, err := c.request(ctx, method, path, payload, out)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return errSessionExpired
	default:
		return remoteAPIError(status, rpcErr)
	}
}

// remoteAPIError maps failures of remote account/fleet/sharing routes to ipc.Error:
// server-issued rpcErr codes pass through verbatim (their message is already the final user-facing text),
// otherwise failures are classified by status code.
func remoteAPIError(status int, rpcErr *ipc.Error) error {
	if rpcErr != nil {
		return ipc.NewError(rpcErr.Code, rpcErr.Message)
	}
	switch {
	case status == http.StatusBadRequest:
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The remote service rejected the request parameters (HTTP %d)", status))
	case status == http.StatusForbidden || status == http.StatusTooManyRequests:
		return ipc.NewError(ipc.CodeForbidden, msg.Sprintf("The remote service rejected the request (HTTP %d)", status))
	case status == http.StatusNotFound:
		return ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The remote resource does not exist or the feature is not enabled (HTTP %d)", status))
	case status >= http.StatusInternalServerError:
		return ipc.NewError(ipc.CodeDisconnected, msg.Sprintf("The remote service is temporarily unavailable (HTTP %d)", status))
	default:
		return ipc.NewError(ipc.CodeInternal, msg.Sprintf("The remote service returned HTTP %d", status))
	}
}

// syncResponse is implemented by every /sync/v2 response; the reported protocol is checked on success.
type syncResponse interface {
	syncProtocol() int
}

func (r *PushResponse) syncProtocol() int   { return r.Protocol }
func (r *DeleteResponse) syncProtocol() int { return r.Protocol }
func (r *PullResponse) syncProtocol() int   { return r.Protocol }
func (r *IDsResponse) syncProtocol() int    { return r.Protocol }
func (r *WaitResponse) syncProtocol() int   { return r.Protocol }

// syncPost performs the protocol handshake of one /sync/v2 request: a rejection with CodeUnsupported (the only
// code these endpoints use for a protocol mismatch) and a success reporting
// another protocol both become a visible incompatibility error instead of a generic remote failure.
func (c *remoteClient) syncPost(ctx context.Context, path string, payload any, out syncResponse, csrf bool) (int, *ipc.Error, error) {
	status, header, rpcErr, err := c.postWithHeader(ctx, path, payload, out, csrf)
	if err != nil {
		return status, rpcErr, err
	}
	if status == http.StatusBadRequest && rpcErr != nil && rpcErr.Code == ipc.CodeUnsupported {
		if err := remoteProtocolError(header); err != nil {
			return status, rpcErr, err
		}
	}
	if status == http.StatusOK {
		if err := responseProtocolError(out.syncProtocol()); err != nil {
			return status, nil, err
		}
	}
	return status, rpcErr, nil
}

func (c *remoteClient) post(ctx context.Context, path string, payload, out any, csrf bool) (int, *ipc.Error, error) {
	status, _, rpcErr, err := c.postWithHeader(ctx, path, payload, out, csrf)
	return status, rpcErr, err
}

func (c *remoteClient) postWithHeader(ctx context.Context, path string, payload, out any, csrf bool) (int, http.Header, *ipc.Error, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, nil, ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the sync request"), err)
	}
	wireBody := body
	contentEncoding := ""
	if len(body) >= 1024 {
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		if _, err := writer.Write(body); err != nil {
			return 0, nil, nil, ipc.WrapError(ipc.CodeInternal, msg.T("Unable to compress the sync request"), err)
		}
		if err := writer.Close(); err != nil {
			return 0, nil, nil, ipc.WrapError(ipc.CodeInternal, msg.T("Unable to compress the sync request"), err)
		}
		if compressed.Len() < len(body) {
			wireBody = compressed.Bytes()
			contentEncoding = "gzip"
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(wireBody))
	if err != nil {
		return 0, nil, nil, ipc.WrapError(ipc.CodeBadParam, msg.T("The sync link is invalid"), err)
	}
	// Uploaded parts count as progress too: a slow upload is not a stuck round.
	request.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(progressReader{bytes.NewReader(wireBody), ctx}), nil
	}
	request.Body, _ = request.GetBody()
	if contentEncoding != "" {
		request.Header.Set("Content-Encoding", contentEncoding)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	return c.doWithHeader(request, out, csrf)
}

// do executes the request and preserves the HTTP status: err covers transport-level failures only; business failures return status code + rpcErr,
// so semantic statuses like 409 reach the caller's mapping logic (e.g. errHeadMismatch).
func (c *remoteClient) do(request *http.Request, out any, csrf bool) (int, *ipc.Error, error) {
	status, _, rpcErr, err := c.doWithHeader(request, out, csrf)
	return status, rpcErr, err
}

// doWithHeader sends the request once more after a CSRF rejection: the server
// rejects before running the handler, so the retry has no duplicate effects. The
// token is re-read from /auth/me because it changes when the server's CSRF
// key does (an upgrade or a restart without a key file), while the session
// stays valid.
func (c *remoteClient) doWithHeader(request *http.Request, out any, csrf bool) (int, http.Header, *ipc.Error, error) {
	status, header, rpcErr, err := c.doOnce(request, out, csrf)
	if err != nil || !csrf || !isCSRFRejection(status, rpcErr) || (request.Body != nil && request.GetBody == nil) {
		return status, header, rpcErr, err
	}
	if _, meErr := c.me(request.Context()); meErr != nil {
		return status, header, rpcErr, nil
	}
	retry := request.Clone(request.Context())
	retry.Header.Del("Cookie")
	if request.GetBody != nil {
		body, bodyErr := request.GetBody()
		if bodyErr != nil {
			return status, header, rpcErr, nil
		}
		retry.Body = body
	}
	return c.doOnce(retry, out, csrf)
}

// isCSRFRejection matches the server's CSRF failure, whose message keeps the
// "CSRF" keyword for clients to detect.
func isCSRFRejection(status int, rpcErr *ipc.Error) bool {
	return status == http.StatusForbidden && rpcErr != nil && rpcErr.Code == ipc.CodeForbidden && strings.Contains(rpcErr.Message, "CSRF")
}

func (c *remoteClient) doOnce(request *http.Request, out any, csrf bool) (int, http.Header, *ipc.Error, error) {
	cookie, csrfToken := c.sessionTokens()
	if cookie != "" {
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
	}
	if csrf && csrfToken != "" {
		request.Header.Set(csrfHeaderName, csrfToken)
	}
	response, err := c.httpClient().Do(request)
	if err != nil {
		return 0, nil, nil, ipc.WrapError(ipc.CodeDisconnected, msg.Sprintf("Unable to connect to the remote sync service: %s", err.Error()), err)
	}
	defer response.Body.Close()
	c.recordClock(response)
	raw, err := io.ReadAll(io.LimitReader(progressReader{response.Body, request.Context()}, maxPullWireBytes+(1<<20)+1))
	if err != nil {
		return 0, nil, nil, ipc.WrapError(ipc.CodeDisconnected, msg.T("Failed to read the remote sync response"), err)
	}
	if response.StatusCode != http.StatusOK {
		var failure struct {
			Error *ipc.Error `json:"error"`
		}
		if err := json.Unmarshal(raw, &failure); err == nil && failure.Error != nil {
			if detail, ok := failure.Error.Detail.(map[string]any); ok && response.StatusCode == http.StatusForbidden && detail["reason"] == account.SessionNotNative {
				return 0, nil, nil, &sessionNotNative{ipc.NewError(failure.Error.Code, failure.Error.Message)}
			}
			return response.StatusCode, response.Header, failure.Error, nil
		}
		return response.StatusCode, response.Header, nil, nil
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			if mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type")); mediaType == "text/html" {
				err = errors.Join(errWebPage, err)
			}
			return 0, nil, nil, ipc.WrapError(ipc.CodeInternal, invalidResponseMessage(response.Header.Get("Content-Type")), err)
		}
	}
	return response.StatusCode, response.Header, nil, nil
}

// invalidResponseMessage names what came back instead of JSON. A web page
// means the request reached a web page (a proxy page or a wrong address)
// rather than the server's API.
func invalidResponseMessage(contentType string) string {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch {
	case mediaType == "text/html":
		return msg.T("Invalid remote sync response: the server returned a web page instead of API data. The request may have been intercepted by a reverse proxy, or the address may be wrong.")
	case mediaType != "" && mediaType != "application/json":
		return msg.Sprintf("The remote sync response has an invalid data structure (Content-Type: %s)", mediaType)
	default:
		return msg.T("The remote sync response has an invalid data structure")
	}
}

func remoteStatusError(status int, rpcErr *ipc.Error) error {
	if rpcErr != nil {
		return ipc.NewError(rpcErr.Code, msg.Sprintf("Remote sync failed: %s", rpcErr.Message))
	}
	return ipc.NewError(ipc.CodeInternal, msg.Sprintf("The remote sync service returned HTTP %d", status))
}

func accountRouteError(response *http.Response) error {
	var cause error
	if response.StatusCode == http.StatusTooManyRequests {
		cause = &signInWait{seconds: signInWaitDefault}
		if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 {
			cause = &signInWait{seconds: min(seconds, signInWaitMax)}
		}
	} else if response.StatusCode >= http.StatusInternalServerError {
		cause = errSignInLater
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return ipc.WrapError(ipc.CodeDisconnected, msg.T("Failed to read the remote sign-in response"), err)
	}
	var failure struct {
		Error *ipc.Error `json:"error"`
	}
	if err := json.Unmarshal(raw, &failure); err == nil && failure.Error != nil {
		if wrong := account.ErrWrongCredentials; response.StatusCode == http.StatusForbidden && failure.Error.Code == wrong.Code && failure.Error.Message == wrong.Message {
			cause = errWrongPassword
		}
		if wait, ok := cause.(*signInWait); ok {
			if seconds := retryAfter(failure.Error); seconds > 0 {
				wait.seconds = min(seconds, signInWaitMax)
			}
		}
		return ipc.WrapError(failure.Error.Code, msg.Sprintf("Remote sign-in failed: %s", failure.Error.Message), cause)
	}
	return ipc.WrapError(ipc.CodeForbidden, msg.T("Remote sign-in failed"), cause)
}

func normalizeBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", ipc.WrapError(ipc.CodeBadParam, msg.T("The sync link URL is invalid"), err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("A sync link must explicitly use http:// or https:// and include a host name"))
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("A sync link cannot contain user info, query parameters or a fragment"))
	}
	parsed.Scheme = scheme
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	if scheme == "http" && !isLocalOrPrivate(parsed.Hostname()) {
		return "", ipc.NewError(ipc.CodeForbidden, msg.T("A public address must use HTTPS; sync passphrases and credentials cannot be sent over plain HTTP"))
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func isLocalOrPrivate(hostname string) bool {
	hostname = strings.ToLower(strings.TrimSuffix(hostname, "."))
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") || strings.HasSuffix(hostname, ".local") {
		return true
	}
	address, err := netip.ParseAddr(hostname)
	if err != nil {
		return false
	}
	address = address.Unmap()
	return address.IsLoopback() || address.IsPrivate() || address.IsLinkLocalUnicast()
}

// Sync HTTP clients are cached and reused by insecure: the Transport holds a connection pool; creating one per request would exhaust ports and lose keep-alive.
var secureSyncHTTPClient, insecureSyncHTTPClient atomic.Pointer[http.Client]

func init() {
	secureSyncHTTPClient.Store(mustSyncHTTPClient(false))
	insecureSyncHTTPClient.Store(mustSyncHTTPClient(true))
}

func syncHTTPClient(insecure bool) *http.Client {
	if insecure {
		return insecureSyncHTTPClient.Load()
	}
	return secureSyncHTTPClient.Load()
}

// renewSyncHTTPClients makes later requests open new connections: a shared HTTP/2 connection that died while the
// device slept would otherwise take the retry too. Requests in flight keep theirs.
func renewSyncHTTPClients() {
	secureSyncHTTPClient.Swap(mustSyncHTTPClient(false)).CloseIdleConnections()
	insecureSyncHTTPClient.Swap(mustSyncHTTPClient(true)).CloseIdleConnections()
	proxiedSyncHTTPClients.Lock()
	defer proxiedSyncHTTPClients.Unlock()
	for key, client := range proxiedSyncHTTPClients.clients {
		client.CloseIdleConnections()
		delete(proxiedSyncHTTPClients.clients, key)
	}
}

// progressReader counts the reads that returned data.
type progressReader struct {
	io.Reader
	ctx context.Context
}

func (r progressReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	if n > 0 {
		noteProgress(r.ctx)
	}
	return n, err
}

type proxiedClientKey struct {
	insecure bool
	proxy    netproxy.Manual
}

// proxiedSyncHTTPClients holds the clients of the manual proxy in use. A
// changed proxy replaces the earlier entries, so a dropped proxy password does
// not stay in memory.
var proxiedSyncHTTPClients = struct {
	stdsync.Mutex
	clients map[proxiedClientKey]*http.Client
}{clients: map[proxiedClientKey]*http.Client{}}

// httpClient returns the client of this connection: the shared direct client,
// or the one routed through its manual proxy. A proxy that cannot be applied
// fails every request instead of silently connecting directly.
func (c *remoteClient) httpClient() *http.Client {
	if !c.proxy.Enabled() {
		return syncHTTPClient(c.insecure)
	}
	key := proxiedClientKey{insecure: c.insecure, proxy: c.proxy}
	proxiedSyncHTTPClients.Lock()
	defer proxiedSyncHTTPClients.Unlock()
	if client, ok := proxiedSyncHTTPClients.clients[key]; ok {
		return client
	}
	client, err := newSyncHTTPClient(c.insecure, c.proxy)
	if err != nil {
		return &http.Client{Transport: failingTransport{err: ipc.WrapError(ipc.CodeBadParam, err.Error(), err)}}
	}
	for other, stale := range proxiedSyncHTTPClients.clients {
		if other.proxy != key.proxy {
			stale.CloseIdleConnections()
			delete(proxiedSyncHTTPClients.clients, other)
		}
	}
	proxiedSyncHTTPClients.clients[key] = client
	return client
}

type failingTransport struct{ err error }

func (t failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }

func mustSyncHTTPClient(insecure bool) *http.Client {
	client, err := newSyncHTTPClient(insecure, netproxy.Manual{})
	if err != nil {
		panic(err)
	}
	return client
}

func newSyncHTTPClient(insecure bool, proxy netproxy.Manual) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = dialer.DialContext
	transport.TLSHandshakeTimeout = 10 * time.Second
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	} else {
		transport.TLSClientConfig = transport.TLSClientConfig.Clone()
	}
	transport.TLSClientConfig.InsecureSkipVerify = insecure
	if err := proxy.Apply(transport, dialer); err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: transport,
		Timeout:   120 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

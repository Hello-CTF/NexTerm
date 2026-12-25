package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/realip"
)

const (
	sessionCookieName = "nexterm_session"
	// loginDeviceCookieName marks a client that completed a login; it only
	// exempts the client from the per-username login backoff.
	loginDeviceCookieName = "nexterm_login_device"
	loginDeviceCookiePath = "/auth"
	loginDeviceCookieTTL  = 180 * 24 * time.Hour
	csrfHeaderName        = "X-NexTerm-CSRF"
	// e2eeHeaderName with the value 1 says that the client supports end-to-end encrypted accounts. It is a
	// compatibility hint that lets such an account sign in and grants nothing else.
	e2eeHeaderName = "X-NexTerm-E2EE"
	maxAccountBody = 64 << 10

	// Session and CSRF failures uniformly give the next step (refresh or re-login); wording stays consistent across server and fleet.
	// The CSRF text must keep the "CSRF" keyword: the frontend isCsrfRejection (src/ipc/commands.ts, webFiles.ts) relies on it to detect and auto-refresh/retry.
)

var csrfRefreshMessage = msg.T("CSRF check failed: the page has expired; refresh and try again")

var sessionReloginMessage = msg.T("The session is invalid or missing; sign in again")

type accountIdentityContextKey struct{}

func withAccountIdentity(ctx context.Context, identity *account.Identity) context.Context {
	return context.WithValue(ctx, accountIdentityContextKey{}, identity)
}

func accountIdentityFrom(ctx context.Context) *account.Identity {
	identity, _ := ctx.Value(accountIdentityContextKey{}).(*account.Identity)
	return identity
}

// accountCSRFSafeEqual checks the session's CSRF token; the derivation is
// shared with the fleet routes through account.Accounts.
func (s *Server) accountCSRFSafeEqual(sessionID, presented string) bool {
	return s.accounts != nil && s.accounts.CSRFValid(sessionID, presented)
}

func sessionCookie(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return cookie.Value, true
}

func (s *Server) requestTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	forwardedProto := r.Header.Values("X-Forwarded-Proto")
	if len(forwardedProto) != 1 || forwardedProto[0] != "https" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return s.realIP.Trusted(addr)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	cookie := &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.requestTLS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(account.SessionAbsoluteTTL / time.Second),
	}
	http.SetCookie(w, cookie)
}

func (s *Server) setLoginDeviceCookie(w http.ResponseWriter, r *http.Request, user *account.User) {
	token, err := s.accounts.LoginDeviceToken(user, loginDeviceCookieTTL)
	if err != nil {
		s.logger.Warn("login device token issue failed", "error", err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     loginDeviceCookieName,
		Value:    token,
		Path:     loginDeviceCookiePath,
		HttpOnly: true,
		Secure:   s.requestTLS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(loginDeviceCookieTTL / time.Second),
	})
}

func (s *Server) loginDeviceKnown(r *http.Request, username string) bool {
	cookie, err := r.Cookie(loginDeviceCookieName)
	if err != nil {
		return false
	}
	id := s.accounts.LoginDeviceUser(cookie.Value, username)
	if id == "" {
		return false
	}
	// An old database can hold a second account under another spelling of the name.
	user, err := s.accounts.GetUserByUsername(r.Context(), username)
	return err == nil && user.ID == id
}

// refuseE2EELogin returns the refusal for a client that does not support encryption signing in to an encrypted
// account. The mode comes from the database; call it only after the password or ticket proved the account, because
// the answer reveals the mode.
func (s *Server) refuseE2EELogin(r *http.Request, userID string) error {
	if r.Header.Get(e2eeHeaderName) == "1" {
		return nil
	}
	mode, err := s.accounts.E2EEMode(r.Context(), userID)
	if err != nil {
		return err
	}
	if mode.Encrypted() {
		return forClient(r, account.ErrE2EEAccount)
	}
	return nil
}

// forClient chooses the text of ErrE2EEAccount: a page of an older version that is still open in a browser is not helped
// by an update of this device. It decides about nothing else, so what the request says about itself is enough.
func forClient(r *http.Request, err error) error {
	client := strings.ToLower(strings.TrimSpace(r.Header.Get("X-NexTerm-Client")))
	browser := client == "browser" || client == "mobile" || client == "" && strings.HasPrefix(r.UserAgent(), "Mozilla/")
	if browser && errors.Is(err, account.ErrE2EEAccount) {
		return account.ErrE2EEAccountBrowser
	}
	return err
}

func loginErrorResult(err error) string {
	if errors.Is(err, account.ErrE2EEAccount) {
		return loginRefused
	}
	return loginError
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.requestTLS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

func clientIP(r *http.Request) string {
	return realip.FromRequest(r)
}

// declaresNativeApp reports whether the client says it is a native app. The desktop and mobile apps send "desktop";
// the web page sends "browser", or "mobile" on a phone. Unlike sessionClientName it does not guess from the user
// agent.
func declaresNativeApp(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-NexTerm-Client")), "desktop")
}

// sessionPlatform is the operating system a native app names in a header of its own, next to X-NexTerm-Client, which
// stays "desktop" for all of them because servers up to 2.0 know no other native app.
func sessionPlatform(r *http.Request) string {
	if !declaresNativeApp(r) {
		return ""
	}
	return account.SessionPlatform(r.Header.Get("X-NexTerm-Platform"))
}

func sessionClientName(r *http.Request) string {
	if platform := sessionPlatform(r); platform == "android" || platform == "ios" {
		return msg.T("NexTerm mobile")
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("X-NexTerm-Client"))) {
	case "desktop":
		return msg.T("NexTerm desktop")
	case "browser":
		return msg.T("Browser")
	case "mobile":
		return msg.T("NexTerm mobile")
	}
	userAgent := strings.ToLower(r.UserAgent())
	switch {
	case strings.Contains(userAgent, "nexterm") || strings.Contains(userAgent, "wails"):
		return msg.T("NexTerm desktop")
	case strings.Contains(userAgent, "edg/"):
		return "Microsoft Edge"
	case strings.Contains(userAgent, "chrome/") || strings.Contains(userAgent, "chromium/"):
		return msg.T("Chrome browser")
	case strings.Contains(userAgent, "firefox/"):
		return msg.T("Firefox browser")
	case strings.Contains(userAgent, "safari/"):
		return msg.T("Safari browser")
	case userAgent != "":
		return msg.T("Browser or client")
	default:
		return msg.T("Unrecognized session")
	}
}

// throttleAddress is the client address throttles key on. IPv6 clients are
// grouped by /64, the smallest prefix a single site usually holds, so one
// host cannot rotate through its prefix to get fresh buckets.
func throttleAddress(r *http.Request) string {
	ip := clientIP(r)
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is6() || addr.Is4In6() {
		return ip
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return prefix.String()
}

func loginThrottleKey(r *http.Request, username string) string {
	return "login|" + account.LoginName(username) + "|" + throttleAddress(r)
}

func loginUserThrottleKey(username string) string {
	return "login-user|" + account.LoginName(username)
}

func recoveryThrottleKey(r *http.Request, username string) string {
	return "recovery|" + account.LoginName(username) + "|" + throttleAddress(r)
}

func ipThrottleKey(r *http.Request, scope string) string {
	return scope + "|" + throttleAddress(r)
}

// accountGuard resolves the session cookie into a server-derived identity.
// Missing or invalid cookies both pass through anonymously; session requirements are enforced by requireAccountSession,
// so an expired cookie cannot block re-login on public routes such as login.
func (s *Server) accountGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.accountClosed() {
			writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.Code("accounts_off"), msg.T("Shared workspace mode is active (account sign-in is not enabled), so account features are unavailable")))
			return
		}
		if token, ok := sessionCookie(r); ok {
			if identity, err := s.accounts.ValidateSession(r.Context(), token); err == nil {
				if err := s.bindOwnerCall(r.Context(), identity); err != nil {
					writeAccountFailure(w, err)
					return
				}
				r = r.WithContext(withAccountIdentity(r.Context(), identity))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// resetRequiredAllowedPaths lists the only routes a reset_required session may use before completing the password reset.
var resetRequiredAllowedPaths = map[string]bool{
	"/auth/me":         true,
	"/auth/password":   true,
	"/auth/dek":        true,
	"/auth/logout":     true,
	"/auth/logout-all": true,
}

func resetRequiredLocked(r *http.Request) bool {
	identity := accountIdentityFrom(r.Context())
	return identity != nil && identity.State == account.StateResetRequired && !resetRequiredAllowedPaths[r.URL.Path]
}

// mfaEnrollAllowedPaths lists the only routes an unbound session may use under the mfa_required policy before completing TOTP binding.
var mfaEnrollAllowedPaths = map[string]bool{
	"/auth/me":           true,
	"/auth/totp":         true,
	"/auth/totp/setup":   true,
	"/auth/totp/confirm": true,
	"/auth/logout":       true,
	"/auth/logout-all":   true,
}

// mfaEnrollLocked enforces the mfa_required semantics: unbound sessions get 403 on everything except the routes needed for binding.
func (s *Server) mfaEnrollLocked(r *http.Request) (bool, error) {
	if mfaEnrollAllowedPaths[r.URL.Path] {
		return false, nil
	}
	return s.mfaEnrollmentLockedFor(r, accountIdentityFrom(r.Context()))
}

// requireAccountSession requires a session identity already resolved by accountGuard.
// reset_required sessions are limited to the routes needed to complete the reset, everything else is 403;
// unbound sessions under the mfa_required policy are limited to the routes needed to complete TOTP binding, everything else is 403.
func (s *Server) requireAccountSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if accountIdentityFrom(r.Context()) == nil {
			writeAccountError(w, http.StatusUnauthorized, ipc.NewError(ipc.CodeForbidden, sessionReloginMessage))
			return
		}
		if resetRequiredLocked(r) {
			writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("Complete the password reset first")))
			return
		}
		locked, err := s.mfaEnrollLocked(r)
		if err != nil {
			writeAccountFailure(w, err)
			return
		}
		if locked {
			writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeMFAEnrollmentRequired, mfaEnrollLockedMessage))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireSuperadmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := accountIdentityFrom(r.Context())
		if identity == nil || identity.Role != account.RoleSuperadmin {
			writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("Super administrator permission is required")))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAccountCSRF verifies that state-changing requests of a cookie session carry the CSRF token bound to the session.
func (s *Server) requireAccountCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := accountIdentityFrom(r.Context())
		if identity == nil {
			writeAccountError(w, http.StatusUnauthorized, ipc.NewError(ipc.CodeForbidden, sessionReloginMessage))
			return
		}
		if !s.accountCSRFSafeEqual(identity.SessionID, r.Header.Get(csrfHeaderName)) {
			s.logger.Warn("account csrf rejected", "path", r.URL.Path, "remote", clientIP(r))
			writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, csrfRefreshMessage))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) accountClosed() bool {
	return s.options.Auth == AuthOff
}

// ValidateAuthOffBounds enforces the --auth=off hard boundary: startup is refused as long as any user account exists.
// off is only allowed to map to a local shared workspace; it must not run implicitly degraded on a database with an account system.
func ValidateAuthOffBounds(ctx context.Context, accounts *account.Accounts) error {
	count, err := accounts.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return msg.Errorf("--auth=off refused to start: the database already has %d user accounts; use --auth=on or clear the account data", count)
	}
	return nil
}

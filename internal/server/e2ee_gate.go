package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
)

// The server holds no key of an end-to-end encrypted account, so every route that would let it see the account's
// content is closed. encryptedGate decides in one place, before any handler and whatever that handler uses to
// authenticate: a route without an entry in routePolicies is closed, so a new one stays closed until somebody
// decides about it (TestEveryRouteHasAnEncryptionPolicy).

type routePolicy int

const (
	// routeClosed refuses every login session of an encrypted account.
	routeClosed routePolicy = iota
	// routeNative refuses its login sessions except those of native apps.
	routeNative
	// routeOpen lets an encrypted account in.
	routeOpen
	// routeOwnCredential is authorized by a token, link or device credential whose owner decides, not the login
	// cookie that may come along; the handler, or the service behind it, asks for the owner's mode where it matters.
	routeOwnCredential
)

// openRoutePrefixes are whole areas that exist for encrypted accounts or refuse them on their own.
var openRoutePrefixes = []string{"/auth/e2ee/", "/sync/e2ee/", "/sync/v2/", "/admin/"}

var routePolicies = map[string]routePolicy{
	"/":            routeOpen, // the web app's static files
	"GET /healthz": routeOpen,
	"GET /livez":   routeOpen,

	"GET /auth/status":            routeOpen,
	"POST /auth/init":             routeOpen,
	"POST /auth/platform-session": routeOpen,
	"POST /auth/login":            routeOpen,
	"POST /auth/totp/login":       routeOpen,
	"POST /auth/register":         routeOpen,
	"POST /auth/recovery/reset":   routeOpen,
	"GET /auth/me":                routeOpen,
	"POST /auth/logout":           routeOpen,
	"POST /auth/logout-all":       routeOpen,
	"GET /auth/sessions":          routeOpen,
	"DELETE /auth/sessions/{id}":  routeOpen,
	"POST /auth/password":         routeOpen,
	"GET /auth/totp":              routeOpen,
	"POST /auth/totp/setup":       routeOpen,
	"POST /auth/totp/confirm":     routeOpen,
	"DELETE /auth/totp":           routeOpen,
	"GET /auth/devices":           routeOpen,
	"DELETE /auth/devices/{id}":   routeOpen,
	// Refuse an encrypted account on their own, with the text that asks for an update.
	"GET /auth/dek":  routeOpen,
	"POST /auth/dek": routeOpen,

	// Approving devices needs keys that only native apps hold. The entries win over the open prefix; the handlers
	// check the session once more.
	"POST /auth/e2ee/requests":            routeNative,
	"GET /auth/e2ee/requests":             routeNative,
	"GET /auth/e2ee/requests/{id}":        routeNative,
	"POST /auth/e2ee/requests/{id}":       routeNative,
	"DELETE /auth/e2ee/requests/{id}":     routeNative,
	"POST /sync/e2ee/session":             routeNative,
	"POST /sync/e2ee/switch/begin":        routeNative,
	"POST /sync/e2ee/switch/stage":        routeNative,
	"POST /sync/e2ee/switch/commit":       routeNative,
	"POST /sync/e2ee/switch/disable":      routeNative,
	"POST /sync/e2ee/workspace/status":    routeNative,
	"POST /sync/e2ee/workspace/inventory": routeNative,
	"POST /sync/e2ee/workspace/items":     routeNative,
	"POST /sync/e2ee/workspace/export":    routeNative,
	"POST /sync/e2ee/workspace/settle":    routeNative,
	"POST /sync/e2ee/workspace/delete":    routeNative,

	"GET /auth/preferences": routeClosed,
	"PUT /auth/preferences": routeClosed,

	"POST /rpc":                routeClosed,
	"POST /sync/rpc":           routeClosed,
	"GET /ws/events":           routeClosed,
	"GET /ws/channel/{id}":     routeClosed,
	"GET /ws/remotedesktop":    routeClosed,
	"POST /files/blob":         routeClosed,
	"GET /files/blob":          routeClosed,
	"DELETE /files/blob":       routeClosed,
	"POST /files/blob/reserve": routeClosed,

	// The server renders and stores what these show, or holds the terminal itself.
	"GET /share/previews":                      routeClosed,
	"POST /share/previews":                     routeClosed,
	"POST /share/previews/{id}/revoke":         routeClosed,
	"GET /share/previews/device-owner":         routeClosed,
	"POST /share/remote-sessions":              routeClosed,
	"GET /share/remote-sessions/{id}/feed":     routeClosed,
	"DELETE /share/remote-sessions/{id}":       routeClosed,
	"GET /share/transcripts":                   routeOpen, // names links and holds no content: a share can always be ended
	"POST /share/transcripts":                  routeClosed,
	"POST /share/transcripts/{id}/revoke":      routeOpen,
	"GET /share/preview/{token}":               routeOwnCredential, // sharing.Service checks the link's owner
	"GET /share/replay/{token}":                routeOwnCredential, // static page
	"GET /share/replay/{token}/data":           routeOwnCredential, // ciphertext; the key is in the URL fragment
	"/mcp":                                     routeOwnCredential, // mcpAccountCheck checks the token's owner
	"POST /device/enroll":                      routeOwnCredential,
	"POST /agent/sync":                         routeOwnCredential,
	"POST /agent/current-url":                  routeOwnCredential,
	"GET /ws/device":                           routeOwnCredential,
	"GET /agent/p2p/config":                    routeOwnCredential,
	"POST /agent/p2p/key":                      routeOwnCredential,
	"POST /agent/p2p/audit":                    routeOwnCredential,
	"GET /relay/ws":                            routeOwnCredential, // fleetserver.authenticateRelayClient checks the session
	"GET /relay/config":                        routeNative,
	"POST /device/enroll-codes":                routeNative,
	"GET /fleet/devices":                       routeNative,
	"POST /fleet/devices/{id}/revoke":          routeNative,
	"POST /fleet/devices/{id}/autostart":       routeNative,
	"GET /fleet/devices/{id}/metrics":          routeNative,
	"GET /fleet/devices/{id}/bridge":           routeNative,
	"GET /fleet/sessions":                      routeNative,
	"GET /fleet/alerts":                        routeNative,
	"POST /fleet/alerts/ack":                   routeNative,
	"GET /fleet/base-urls":                     routeNative,
	"PUT /fleet/base-urls":                     routeNative,
	"GET /fleet/p2p/config":                    routeNative,
	"POST /fleet/devices/{id}/p2p/grant":       routeNative,
	"POST /share/host-shares":                  routeNative,
	"GET /share/host-shares":                   routeNative,
	"POST /share/host-shares/{id}/revoke":      routeNative,
	"GET /share/devices/{id}/terminal":         routeNative,
	"GET /fleet/devices/{id}/alert-settings":   routeNative,
	"PUT /fleet/devices/{id}/alert-settings":   routeNative,
	"POST /fleet/devices/{id}/terminal-access": routeNative,
	"POST /fleet/devices/{id}/p2p/key/confirm": routeNative,
}

// routePolicyFor returns the policy of a mux pattern and whether somebody decided about it.
func routePolicyFor(pattern string) (routePolicy, bool) {
	if policy, ok := routePolicies[pattern]; ok {
		return policy, true
	}
	path := pattern[strings.IndexByte(pattern, '/'):]
	for _, prefix := range openRoutePrefixes {
		if strings.HasPrefix(path, prefix) {
			return routeOpen, true
		}
	}
	return routeClosed, false
}

// routeMux is a ServeMux that remembers its patterns, so a test can walk them.
type routeMux struct {
	*http.ServeMux
	patterns []string
}

func newRouteMux() *routeMux { return &routeMux{ServeMux: http.NewServeMux()} }

func (m *routeMux) Handle(pattern string, handler http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, handler)
}

func (m *routeMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(handler))
}

func (s *Server) encryptedGate(mux *routeMux) http.Handler {
	if s.accounts == nil || s.accountClosed() {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		policy := routeOpen
		if pattern != "" {
			policy, _ = routePolicyFor(pattern)
		}
		if policy == routeOpen || policy == routeOwnCredential {
			mux.ServeHTTP(w, r)
			return
		}
		// Taken before the mode is read: a stop after this point makes bindOwnerCall read it again.
		call := s.ownerCalls.begin()
		if token, ok := sessionCookie(r); ok {
			closure, err := s.accounts.SessionClosure(r.Context(), token)
			if err == nil && closure == account.SessionClosed || closure == account.SessionNativeOnly && policy != routeNative {
				err = account.ErrE2EEServerClosed
				if closure == account.SessionClosed && policy == routeNative {
					err = account.ForNativeSessions(account.ErrE2EEServerClosed)
				}
			}
			if err != nil {
				r.Pattern = pattern
				w.Header().Set("Cache-Control", "no-store")
				writeAccountFailure(w, err)
				return
			}
		}
		ctx, cancel := context.WithCancel(context.WithValue(r.Context(), ownerCallKey{}, call))
		call.cancel = cancel
		defer cancel()
		defer s.ownerCalls.end(call)
		inner := r.WithContext(ctx)
		mux.ServeHTTP(w, inner)
		r.Pattern = inner.Pattern
	})
}

type ownerCallKey struct{}

// ownerCall is one request to a route an encrypted account may not use, WebSockets included.
type ownerCall struct {
	since  uint64
	owner  string
	cancel context.CancelFunc
}

// ownerCalls tracks the running requests per account, so that stopping an account can end them, and counts the stops,
// so that a request admitted just before one is checked again when it registers.
type ownerCalls struct {
	mu      sync.Mutex
	stops   uint64
	stopped map[string]uint64
	calls   map[string]map[*ownerCall]struct{}
}

func (c *ownerCalls) begin() *ownerCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &ownerCall{since: c.stops}
}

// bind registers the call under its account and reports whether the account was stopped since the call began.
func (c *ownerCalls) bind(call *ownerCall, owner string) (stopped bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if call.owner == "" {
		call.owner = owner
		if c.calls == nil {
			c.calls = map[string]map[*ownerCall]struct{}{}
		}
		if c.calls[owner] == nil {
			c.calls[owner] = map[*ownerCall]struct{}{}
		}
		c.calls[owner][call] = struct{}{}
	}
	return c.stopped[owner] > call.since
}

func (c *ownerCalls) end(call *ownerCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.calls[call.owner], call)
	if len(c.calls[call.owner]) == 0 {
		delete(c.calls, call.owner)
	}
}

// markStopped counts a stop of the account. self is the request that asks for it, or nil: it goes on afterwards, so the
// stop neither ends it nor waits for it.
func (c *ownerCalls) markStopped(owner string, self *ownerCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stops++
	if c.stopped == nil {
		c.stopped = map[string]uint64{}
	}
	c.stopped[owner] = c.stops
	if self != nil && self.owner == owner {
		self.since = c.stops
	}
}

func (c *ownerCalls) cancelOwner(owner string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for call := range c.calls[owner] {
		if call.since < c.stopped[owner] {
			call.cancel()
		}
	}
}

// count returns the account's running requests from before its last stop. Later ones passed the gate again: they are
// those of native apps.
func (c *ownerCalls) count(owner string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for call := range c.calls[owner] {
		if call.since < c.stopped[owner] {
			count++
		}
	}
	return count
}

// drain waits until the account has no running request, at most for timeout, and returns how many are left.
func (c *ownerCalls) drain(ctx context.Context, owner string, timeout time.Duration) int {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		left := c.count(owner)
		if left == 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			return left
		case <-ticker.C:
		}
	}
}

// bindOwnerCall registers the request under the account it authenticated as. Every place that turns a login cookie
// into an identity calls it and refuses the request on an error.
func (s *Server) bindOwnerCall(ctx context.Context, identity *account.Identity) error {
	call, ok := ctx.Value(ownerCallKey{}).(*ownerCall)
	if !ok || identity == nil {
		return nil
	}
	if s.ownerCalls.bind(call, identity.UserID) {
		return s.accounts.RefuseEncrypted(ctx, identity.UserID)
	}
	return nil
}

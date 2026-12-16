package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// DialFunc dials one connection.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// DialContext calls d, so a DialFunc serves where a dialer interface is expected.
func (d DialFunc) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d(ctx, network, address)
}

// Egress applies the multi-user server's outbound connection policy to the connections the server opens itself for an
// account: telnet, databases, remote desktops, SSH and its proxies, Kubernetes, AI providers and the other services
// that dial a target the account chose. A hop through a jump host or device is reached from that host, not from the
// server, and is not checked. A nil *Egress is the desktop and mobile app, and every method then behaves as before.
//
// The settings apply to new connections, including reconnects; open connections stay open when they change.
type Egress struct {
	guard  *Guard
	report func(error)
	// who is the account For bound, for a client that outlives the request it was built for.
	who caller
}

// NewEgress returns the server's policy. report receives the detail of a refused name, which the account does not see.
func NewEgress(config Config, report func(error)) *Egress {
	return &Egress{guard: New(config), report: report}
}

// InvalidateSettings makes the next connection read the administrator's settings again.
func (e *Egress) InvalidateSettings() {
	if e != nil {
		e.guard.InvalidateSettings()
	}
}

// For returns the policy bound to the account ctx carries, and its role, for a client built once and used by later
// requests whose context may not carry the account, such as an AI provider or speech client. Its lookups count
// against that account's limit; a context that carries an account still takes precedence. A nil Egress returns nil.
func (e *Egress) For(ctx context.Context) *Egress {
	if e == nil {
		return nil
	}
	bound := *e
	bound.who = e.merge(callerOf(ctx))
	return &bound
}

// merge fills what c lacks from the account the policy is bound to.
func (e *Egress) merge(c caller) caller {
	if e == nil {
		return c
	}
	if c.owner == "" {
		c.owner = e.who.owner
	}
	if c.role == "" {
		c.role = e.who.role
	}
	return c
}

// caller is the account a connection is opened for, kept for the connections a pool or transport opens later with a
// context that no longer carries it.
type caller struct {
	owner string
	role  string
}

func callerOf(ctx context.Context) caller {
	role, _ := ipc.RoleFromContext(ctx)
	return caller{owner: ipc.OwnerID(ctx), role: role}
}

// callerContext gives ctx the lookup slot of the account and its role, preferring what ctx carries itself.
func (e *Egress) callerContext(ctx context.Context, c caller) context.Context {
	c = e.merge(c)
	owner := c.owner
	if current := ipc.OwnerID(ctx); current != "" {
		owner = current
	}
	if _, ok := ipc.RoleFromContext(ctx); !ok && c.role != "" {
		ctx = ipc.WithRole(ctx, c.role)
	}
	return WithOwner(ctx, owner)
}

// Check returns the account's error when host may not be dialed from the server. It suits a target the server only
// names to another component, such as a Kerberos KDC; a connection the server opens should go through Dialer.
func (e *Egress) Check(ctx context.Context, host string) error {
	if e == nil {
		return nil
	}
	ctx = e.callerContext(ctx, caller{})
	if _, err := e.guard.Check(ctx, host); err != nil {
		return e.UserError(ctx, err)
	}
	return nil
}

// Resolve is Check that also returns the addresses that passed, for a target the server names to a component that
// dials on its own: handing it these IP literals keeps it from resolving the name again to something else.
func (e *Egress) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx = e.callerContext(ctx, caller{})
	addrs, err := e.guard.Check(ctx, host)
	if err != nil {
		return nil, e.UserError(ctx, err)
	}
	return addrs, nil
}

// Dialer wraps dial so every connection is checked and goes to an address that passed. The owner of ctx is kept for
// the lookup limits of later connections, such as a pool's reconnects, whose context does not carry it. A nil dial
// uses a plain net.Dialer; a nil Egress returns dial unchanged, nil included.
func (e *Egress) Dialer(ctx context.Context, dial DialFunc) DialFunc {
	if e == nil {
		return dial
	}
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	who := e.merge(callerOf(ctx))
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		ctx = e.callerContext(ctx, who)
		if !strings.HasPrefix(network, "tcp") && !strings.HasPrefix(network, "udp") {
			// A unix socket would be a file on the server itself.
			return nil, e.UserError(ctx, &Error{Host: address, Reason: ReasonReserved})
		}
		conn, _, err := e.guard.DialCheckedWith(ctx, dial, network, address)
		if err != nil {
			return nil, e.UserError(ctx, err)
		}
		return conn, nil
	}
}

// GuardTransport routes every connection of an HTTP transport through the policy, so a redirect to a refused target
// fails too; see OperatorProxy for a transport whose proxy is the operator's. A nil Egress leaves it unchanged.
func (e *Egress) GuardTransport(ctx context.Context, transport *http.Transport, operatorProxy bool) {
	if e == nil {
		return
	}
	if !operatorProxy {
		transport.DialContext = e.Dialer(ctx, transport.DialContext)
		return
	}
	transport.Proxy, transport.DialContext = e.OperatorProxy(ctx, transport.Proxy, transport.DialContext)
}

// CheckDatagram judges the destination of a datagram the server sends itself, such as a Wake-on-LAN packet. The
// limited broadcast address reaches the server's own networks and counts as a private network address, as a subnet's
// broadcast address does by its range.
func (e *Egress) CheckDatagram(ctx context.Context, addr netip.Addr) error {
	if e == nil {
		return nil
	}
	ctx = e.callerContext(ctx, caller{})
	if Normalize(addr) != limitedBroadcast {
		return e.CheckAddr(ctx, addr)
	}
	settings, err := e.guard.currentSettings(ctx)
	if err != nil {
		return e.UserError(ctx, &Error{Host: addr.String(), Reason: ReasonCheckFailed, Literal: true, Err: err})
	}
	if settings.AllowPrivate {
		return nil
	}
	return e.UserError(ctx, &Error{Host: addr.String(), Addr: addr, Reason: ReasonPrivate, Literal: true})
}

// CheckAddr returns the account's error when addr may not be reached from the server.
func (e *Egress) CheckAddr(ctx context.Context, addr netip.Addr) error {
	if e == nil {
		return nil
	}
	ctx = e.callerContext(ctx, caller{})
	if err := e.guard.CheckAddr(ctx, addr); err != nil {
		return e.UserError(ctx, err)
	}
	return nil
}

// ProxyFunc chooses the proxy of a request, as http.Transport.Proxy does.
type ProxyFunc func(*http.Request) (*url.URL, error)

// OperatorProxy returns a proxy function and a dialer for an HTTP client whose proxy is the operator's, such as the
// environment's proxy. A request that goes direct is dialed through the policy. A request that goes through the
// operator's proxy has its host checked first and the connection to the proxy is not checked: the proxy resolves and
// dials the host, so the address it reaches is not pinned. A name this server cannot resolve is refused unless the
// administrator lets such names through to the proxy. A nil Egress returns both unchanged.
func (e *Egress) OperatorProxy(ctx context.Context, proxy ProxyFunc, dial DialFunc) (ProxyFunc, DialFunc) {
	if e == nil {
		return proxy, dial
	}
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	guarded := e.Dialer(ctx, dial)
	if proxy == nil {
		return nil, guarded
	}
	who := e.merge(callerOf(ctx))
	var proxies sync.Map
	checkedProxy := func(request *http.Request) (*url.URL, error) {
		proxyURL, err := proxy(request)
		if err != nil {
			return proxyURL, err
		}
		ctx := e.callerContext(request.Context(), who)
		if proxyURL == nil {
			// A direct request to the operator's proxy address would skip the check in the dialer.
			if _, operator := proxies.Load(proxyAddress(request.URL)); operator {
				return nil, e.Check(ctx, request.URL.Hostname())
			}
			return nil, nil
		}
		if _, err := e.guard.Check(ctx, request.URL.Hostname()); err != nil {
			// The proxy resolves the host, possibly where this server cannot, such as an internal name; the
			// administrator decides whether a name that does not resolve here may go to it.
			var guardErr *Error
			if !errors.As(err, &guardErr) || guardErr.Reason != ReasonUnresolved {
				return nil, e.UserError(ctx, err)
			}
			settings, settingsErr := e.guard.currentSettings(ctx)
			if settingsErr != nil || !settings.AllowUnresolvedViaProxy {
				return nil, e.UserError(ctx, err)
			}
		}
		proxies.Store(proxyAddress(proxyURL), struct{}{})
		return proxyURL, nil
	}
	checkedDial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, operator := proxies.Load(address); operator {
			return dial(ctx, network, address)
		}
		return guarded(ctx, network, address)
	}
	return checkedProxy, checkedDial
}

// superadminRole is account.RoleSuperadmin, which this package cannot import.
const superadminRole = "superadmin"

// proxyAddress is the host:port net/http dials for a proxy or request URL.
func proxyAddress(proxyURL *url.URL) string {
	port := proxyURL.Port()
	if port == "" {
		switch strings.ToLower(proxyURL.Scheme) {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(proxyURL.Hostname(), port)
}

// Refused reports whether err carries a refusal of the policy.
func Refused(err error) bool {
	var guardErr *Error
	return errors.As(err, &guardErr)
}

// PolicyRefused reports whether err carries a refusal by the policy itself, which stays until an administrator changes
// the settings, rather than a lookup or settings failure that may pass.
func PolicyRefused(err error) bool {
	var guardErr *Error
	return errors.As(err, &guardErr) && guardErr.Refused()
}

// Refusal returns the account's error a policy refusal inside err carries, or nil when err is not one, so a caller
// that wraps dial errors returns the refusal as it is rather than as a network failure.
func Refusal(err error) error {
	if !Refused(err) {
		return nil
	}
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) {
		return ipcErr
	}
	return err
}

// UserError turns a netguard result into the account's error, an *ipc.Error that wraps it. A name gets one message
// for every reason, so the refusals do not map the server's internal names; the detail goes to the server log. An IP
// literal names its reason, except that only a super administrator learns an address belongs to the server: anyone
// else gets the message of a name, so an account cannot map the server's addresses. Other errors are returned
// unchanged.
func (e *Egress) UserError(ctx context.Context, err error) error {
	var guardErr *Error
	if !errors.As(err, &guardErr) {
		return err
	}
	var already *ipc.Error
	if errors.As(err, &already) && already.Code == ipc.CodeForbidden {
		return err
	}
	if !guardErr.Literal || !guardErr.Refused() {
		if e != nil && e.report != nil {
			e.report(err)
		}
		return ipc.WrapError(ipc.CodeForbidden, msg.Sprintf("Cannot connect to %s: the name did not resolve or its address is not allowed on this server", guardErr.Host), err)
	}
	if role, _ := ipc.RoleFromContext(ctx); guardErr.ServerHost() && role != superadminRole {
		if e != nil && e.report != nil {
			e.report(err)
		}
		return ipc.WrapError(ipc.CodeForbidden, msg.Sprintf("Cannot connect to %s: the address is not allowed on this server", guardErr.Addr.String()), err)
	}
	addr := guardErr.Addr.String()
	var text string
	switch {
	case guardErr.ServerHost():
		text = msg.Sprintf("Connections to %s are refused: it is an address of the NexTerm server. An administrator can allow connections to the server host in the server settings.", addr)
	case guardErr.Reason == ReasonDenied:
		text = msg.Sprintf("Connections to %s are refused: it is on the administrator's list of refused addresses", addr)
	case guardErr.Reason == ReasonLoopback:
		text = msg.Sprintf("Connections to %s are refused: it is a loopback or unspecified address", addr)
	case guardErr.Reason == ReasonLinkLocal:
		text = msg.Sprintf("Connections to %s are refused: it is a link-local or cloud metadata address", addr)
	case guardErr.Reason == ReasonPrivate:
		text = msg.Sprintf("Connections to %s are refused: it is a private network address, and an administrator has turned off connections to private networks in the server settings", addr)
	default:
		text = msg.Sprintf("Connections to %s are refused: it is a reserved or special-purpose address", addr)
	}
	return ipc.WrapError(ipc.CodeForbidden, text, err)
}

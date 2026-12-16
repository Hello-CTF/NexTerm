package netguard

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"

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
// operator's proxy has its host checked first, and the connection to the proxy is not checked. An IP literal is
// judged as it is, and a name by every address it resolves to on this server. A name this server cannot resolve is
// refused unless the administrator lets such names through to the proxy.
//
// By default the proxy is handed the name, which it resolves itself, so the address it reaches is not pinned: a name
// whose answer differs for the proxy, or changes between the two lookups, can reach an address this check would
// refuse. When the administrator turns on PinProxyTargets, an HTTPS request through an http:// proxy is pinned: the
// dialer opens the tunnel itself and asks the proxy to CONNECT to the address that passed the check when the
// connection is made, and net/http then runs TLS over it with the request's host as the server name, so certificate
// verification is unchanged. The proxy then sees that address instead of the name, which a proxy that allows
// traffic by name refuses, so it is off by default.
//
// Even then the other requests go by name: plain HTTP, whose absolute request line net/http writes from the Host
// header, so the proxy would get the name anyway or the target an IP as its Host; an https:// or SOCKS5 proxy; and a
// name let through unresolved.
//
// A nil Egress returns both unchanged.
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
	// proxies holds the operator's proxy addresses, and tunnels the plan of each HTTPS target, by the address net/http
	// dials for it, whose tunnel the dialer opens itself.
	var proxies, tunnels sync.Map
	checkedProxy := func(request *http.Request) (*url.URL, error) {
		proxyURL, err := proxy(request)
		if err != nil {
			return proxyURL, err
		}
		ctx := e.callerContext(request.Context(), who)
		target := dialAddress(request.URL)
		host, _, _ := net.SplitHostPort(target)
		if proxyURL == nil {
			// The request goes direct now, so an earlier tunnel plan for its address no longer applies.
			tunnels.Delete(target)
			// A direct request to the operator's proxy address would skip the check in the dialer.
			if _, operator := proxies.Load(target); operator {
				return nil, e.Check(ctx, host)
			}
			return nil, nil
		}
		proxies.Store(proxyAddress(proxyURL), struct{}{})
		addrs, err := e.guard.Check(ctx, host)
		if err != nil {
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
			tunnels.Delete(target)
			return proxyURL, nil
		}
		if settings, err := e.guard.currentSettings(ctx); err == nil && settings.PinProxyTargets &&
			strings.EqualFold(request.URL.Scheme, "https") && strings.EqualFold(proxyURL.Scheme, "http") {
			// net/http dials the target itself, and checkedDial reaches it through this proxy at these addresses.
			tunnels.Store(target, &tunnelPlan{proxyURL: proxyURL, host: host, addrs: addrs})
			return nil, nil
		}
		tunnels.Delete(target)
		return proxyURL, nil
	}
	checkedDial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if plan, tunnel := tunnels.Load(address); tunnel {
			return e.tunnel(e.callerContext(ctx, who), dial, plan.(*tunnelPlan), address)
		}
		if _, operator := proxies.Load(address); operator {
			return dial(ctx, network, address)
		}
		return guarded(ctx, network, address)
	}
	return checkedProxy, checkedDial
}

// tunnelPlan is how an HTTPS request through the operator's proxy is reached: the proxy, and the addresses its host
// resolved to when the request was checked.
type tunnelPlan struct {
	proxyURL *url.URL
	host     string
	addrs    []netip.Addr
}

// proxyConnectTimeout bounds a CONNECT exchange with the operator's proxy, as net/http does.
var proxyConnectTimeout = time.Minute

const (
	// maxProxyResponseHeader bounds the proxy's CONNECT response header.
	maxProxyResponseHeader = 1 << 20
	// maxProxyRefusalBody bounds what is read of the body of a refused CONNECT.
	maxProxyRefusalBody = 64 << 10
)

// tunnel opens the tunnel of a pinned HTTPS request. The addresses checked for the request are judged again under
// the settings in force now, without a second lookup, and the proxy is asked to CONNECT to the first one it reaches.
// When the administrator has turned pinning off since the request was checked, the proxy gets the name, as it does
// by default.
func (e *Egress) tunnel(ctx context.Context, dial DialFunc, plan *tunnelPlan, address string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	settings, err := e.guard.currentSettings(ctx)
	if err != nil {
		return nil, e.UserError(ctx, &Error{Host: plan.host, Reason: ReasonCheckFailed, Err: err})
	}
	if !settings.PinProxyTargets {
		return connectThrough(ctx, dial, plan.proxyURL, address)
	}
	addrs, err := e.guard.judgeAll(ctx, plan.host, false, plan.addrs)
	if err != nil {
		return nil, e.UserError(ctx, err)
	}
	var errs []error
	for _, addr := range addrs {
		conn, err := connectThrough(ctx, dial, plan.proxyURL, net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("proxy %s: connect to %s: %w", plan.proxyURL.Redacted(), plan.host, errors.Join(errs...))
}

// connectThrough opens an HTTP CONNECT tunnel to target through an http:// proxy, with the proxy URL's credentials.
// Like net/http, the exchange is bounded in time and the response header in size; a refusal's body is read only up
// to a bound before the connection is closed.
func connectThrough(ctx context.Context, dial DialFunc, proxyURL *url.URL, target string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, proxyConnectTimeout)
	defer cancel()
	conn, err := dial(ctx, "tcp", proxyAddress(proxyURL))
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	connect := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: http.Header{}}
	if user := proxyURL.User; user != nil {
		password, _ := user.Password()
		credentials := base64.StdEncoding.EncodeToString([]byte(user.Username() + ":" + password))
		connect.Header.Set("Proxy-Authorization", "Basic "+credentials)
	}
	reader := bufio.NewReader(&io.LimitedReader{R: conn, N: maxProxyResponseHeader})
	err = connect.Write(conn)
	var response *http.Response
	if err == nil {
		response, err = http.ReadResponse(reader, connect)
	}
	if err == nil && response.StatusCode != http.StatusOK {
		_, _ = io.CopyN(io.Discard, response.Body, maxProxyRefusalBody)
		err = errors.New(response.Status)
	}
	if !stop() {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT: %w", context.Cause(ctx))
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if reader.Buffered() != 0 {
		// The target cannot speak before the client's TLS hello.
		_ = conn.Close()
		return nil, errors.New("unexpected data after the proxy's CONNECT response")
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// dialAddress is the host:port net/http dials for a request URL, with an internationalized host in its ASCII form.
func dialAddress(target *url.URL) string {
	address := proxyAddress(target)
	host, port, _ := net.SplitHostPort(address)
	// Like net/http's idnaASCII: an ASCII host is dialed as written, case included; only a non-ASCII one becomes
	// punycode.
	if !isASCII(host) {
		if ascii, err := idna.Lookup.ToASCII(host); err == nil {
			host = ascii
		}
	}
	return net.JoinHostPort(host, port)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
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

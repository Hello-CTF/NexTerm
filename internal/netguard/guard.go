package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Settings are the administrator's choices the check reads.
type Settings struct {
	// AllowPrivate lets private network addresses (RFC 1918, CGNAT, ULA) through.
	AllowPrivate bool
	// AllowServerHost lets the server host through: loopback and the server's own interface addresses, except those
	// that are link-local or special-purpose. Unspecified addresses stay refused.
	AllowServerHost bool
	// AllowUnresolvedViaProxy lets a name this server cannot resolve go to the operator's proxy, which resolves it
	// itself; otherwise such a name is refused.
	AllowUnresolvedViaProxy bool
	// PinProxyTargets sends an HTTPS request through the operator's http:// proxy as a CONNECT to the address that
	// passed the check, rather than to the name. A proxy that allows traffic by name then refuses it.
	PinProxyTargets bool
	// Deny lists further addresses that are always refused, such as the server's public address behind 1:1 NAT.
	Deny []netip.Prefix
}

type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type Config struct {
	Resolver       Resolver
	InterfaceAddrs func() ([]net.Addr, error)
	Dial           func(ctx context.Context, network, address string) (net.Conn, error)
	// Settings reads the administrator's settings; nil refuses private networks and denies nothing else.
	Settings func(context.Context) (Settings, error)
	// ResolveTTL keeps a successful name resolution, InterfaceTTL the server's address list and SettingsTTL the
	// settings; the check itself runs on every call, so a cached address is still judged by the current settings.
	ResolveTTL    time.Duration
	InterfaceTTL  time.Duration
	SettingsTTL   time.Duration
	LookupTimeout time.Duration
	// MaxLookups bounds the name lookups running at once and MaxLookupsPerOwner those of one account (WithOwner);
	// lookups of one name share one query.
	MaxLookups         int
	MaxLookupsPerOwner int
	// FailureTTL keeps a failed lookup, so a name that never answers is not queried on every connection.
	FailureTTL time.Duration
	Now        func() time.Time
}

// Error is a refused or uncheckable target. Its text is for logs: it may name internal addresses.
type Error struct {
	Host    string
	Addr    netip.Addr
	Reason  Reason
	Literal bool
	Err     error
}

func (e *Error) Error() string {
	text := "netguard: target " + e.Host
	if e.Addr.IsValid() && e.Addr.String() != e.Host {
		text += " (" + e.Addr.String() + ")"
	}
	text += ": " + e.Reason.String()
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *Error) Unwrap() error { return e.Err }

// ServerHost reports whether the target was refused as the server host, which Settings.AllowServerHost lets through.
func (e *Error) ServerHost() bool {
	return e.Reason == ReasonServer || e.Reason == ReasonLoopback && serverLoopback(e.Addr)
}

// Refused reports whether the target was judged and refused, as opposed to a check that could not run.
func (e *Error) Refused() bool {
	return e.Reason != ReasonUnresolved && e.Reason != ReasonCheckFailed
}

type lookup struct {
	done    chan struct{}
	addrs   []netip.Addr
	err     error
	expires time.Time
}

type Guard struct {
	config Config
	slots  chan struct{}

	mu               sync.Mutex
	names            map[string]*lookup
	owners           map[string]*ownerSlots
	own              map[netip.Addr]struct{}
	ownExpires       time.Time
	settings         Settings
	settingsExpires  time.Time
	settingsRevision uint64
}

const maxCachedNames = 1024

func New(config Config) *Guard {
	if config.Resolver == nil {
		config.Resolver = net.DefaultResolver
	}
	if config.InterfaceAddrs == nil {
		config.InterfaceAddrs = net.InterfaceAddrs
	}
	if config.Dial == nil {
		config.Dial = (&net.Dialer{Timeout: 15 * time.Second}).DialContext
	}
	if config.Settings == nil {
		config.Settings = func(context.Context) (Settings, error) { return Settings{}, nil }
	}
	if config.ResolveTTL <= 0 {
		config.ResolveTTL = 30 * time.Second
	}
	if config.InterfaceTTL <= 0 {
		config.InterfaceTTL = 30 * time.Second
	}
	if config.SettingsTTL <= 0 {
		config.SettingsTTL = 5 * time.Second
	}
	if config.LookupTimeout <= 0 {
		config.LookupTimeout = 10 * time.Second
	}
	if config.MaxLookups <= 0 {
		config.MaxLookups = 8
	}
	if config.MaxLookupsPerOwner <= 0 {
		config.MaxLookupsPerOwner = 2
	}
	if config.FailureTTL <= 0 {
		config.FailureTTL = 5 * time.Second
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &Guard{
		config: config, slots: make(chan struct{}, config.MaxLookups),
		names: map[string]*lookup{}, owners: map[string]*ownerSlots{},
	}
}

// InvalidateSettings makes the next check read the settings again.
func (g *Guard) InvalidateSettings() {
	g.mu.Lock()
	g.settingsExpires = time.Time{}
	g.settingsRevision++
	g.mu.Unlock()
}

func (g *Guard) currentSettings(ctx context.Context) (Settings, error) {
	g.mu.Lock()
	if g.config.Now().Before(g.settingsExpires) {
		settings := g.settings
		g.mu.Unlock()
		return settings, nil
	}
	revision := g.settingsRevision
	g.mu.Unlock()
	settings, err := g.config.Settings(ctx)
	if err != nil {
		return Settings{}, err
	}
	g.mu.Lock()
	// A read that started before an invalidation may hold the old value; it is used once but not kept.
	if revision == g.settingsRevision {
		g.settings = settings
		g.settingsExpires = g.config.Now().Add(g.config.SettingsTTL)
	}
	g.mu.Unlock()
	return settings, nil
}

// ownAddresses lists the server's interface addresses, cached for InterfaceTTL: an address the server gains is refused
// only once the cache expires, up to 30 s by default.
func (g *Guard) ownAddresses() (map[netip.Addr]struct{}, error) {
	g.mu.Lock()
	if g.own != nil && g.config.Now().Before(g.ownExpires) {
		own := g.own
		g.mu.Unlock()
		return own, nil
	}
	g.mu.Unlock()
	list, err := g.config.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	own := make(map[netip.Addr]struct{}, len(list))
	for _, entry := range list {
		var ip net.IP
		switch value := entry.(type) {
		case *net.IPNet:
			ip = value.IP
		case *net.IPAddr:
			ip = value.IP
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			own[Normalize(addr)] = struct{}{}
		}
	}
	g.mu.Lock()
	g.own = own
	g.ownExpires = g.config.Now().Add(g.config.InterfaceTTL)
	g.mu.Unlock()
	return own, nil
}

type ownerKey struct{}

// WithOwner marks the account a check runs for, so one account's lookups cannot take every lookup slot.
func WithOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

func ownerOf(ctx context.Context) string {
	owner, _ := ctx.Value(ownerKey{}).(string)
	return owner
}

// OwnerOf returns the account a lookup with ctx counts against, as a Resolver sees it; empty when none was given.
func OwnerOf(ctx context.Context) string {
	return ownerOf(ctx)
}

type ownerSlots struct {
	slots chan struct{}
	users int
}

// resolve answers from the cache or shares one lookup per name. The lookup runs detached from the callers, bounded by
// the lookup timeout, so a caller that gives up does not fail the others; each caller waits on its own context.
func (g *Guard) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	key := strings.ToLower(host)
	g.mu.Lock()
	entry := g.names[key]
	if entry != nil {
		select {
		case <-entry.done:
			if g.config.Now().Before(entry.expires) {
				g.mu.Unlock()
				return entry.addrs, entry.err
			}
			entry = nil
		default:
		}
	}
	if entry == nil {
		entry = &lookup{done: make(chan struct{})}
		if len(g.names) >= maxCachedNames {
			now := g.config.Now()
			for name, cached := range g.names {
				select {
				case <-cached.done:
					if !now.Before(cached.expires) {
						delete(g.names, name)
					}
				default:
				}
			}
		}
		g.names[key] = entry
		go g.run(context.WithoutCancel(ctx), ownerOf(ctx), host, entry)
	}
	g.mu.Unlock()
	select {
	case <-entry.done:
		return entry.addrs, entry.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *Guard) run(ctx context.Context, owner, host string, entry *lookup) {
	addrs, err := g.lookup(ctx, owner, host)
	g.mu.Lock()
	entry.addrs, entry.err = addrs, err
	// A failure is kept briefly too, so names that never answer are not queried again on every connection.
	if err == nil {
		entry.expires = g.config.Now().Add(g.config.ResolveTTL)
	} else {
		entry.expires = g.config.Now().Add(g.config.FailureTTL)
	}
	g.mu.Unlock()
	close(entry.done)
}

// lookup runs one query in one of the account's slots and one of the shared slots; the timeout covers the waits for
// slots too. An account holds at most MaxLookupsPerOwner of the shared slots, so its names that never answer cannot
// stall other accounts' lookups.
func (g *Guard) lookup(ctx context.Context, owner, host string) ([]netip.Addr, error) {
	lookupCtx, cancel := context.WithTimeout(ctx, g.config.LookupTimeout)
	defer cancel()
	g.mu.Lock()
	mine := g.owners[owner]
	if mine == nil {
		mine = &ownerSlots{slots: make(chan struct{}, g.config.MaxLookupsPerOwner)}
		g.owners[owner] = mine
	}
	mine.users++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		if mine.users--; mine.users == 0 {
			delete(g.owners, owner)
		}
		g.mu.Unlock()
	}()
	select {
	case mine.slots <- struct{}{}:
		defer func() { <-mine.slots }()
	case <-lookupCtx.Done():
		return nil, lookupCtx.Err()
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	case <-lookupCtx.Done():
		return nil, lookupCtx.Err()
	}
	addrs, err := g.config.Resolver.LookupNetIP(lookupCtx, "ip", host)
	if err == nil && len(addrs) == 0 {
		err = errors.New("no addresses")
	}
	return addrs, err
}

// Check resolves host and returns its addresses when every one of them may be dialed; otherwise it returns an *Error.
func (g *Guard) Check(ctx context.Context, host string) ([]netip.Addr, error) {
	host = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(host), "]"), "[")
	var resolved []netip.Addr
	literal := false
	if addr, err := netip.ParseAddr(host); err == nil {
		resolved, literal = []netip.Addr{addr}, true
	} else if numericHost(host) {
		// 127.1, 0x7f000001 or 2130706433 is no name a resolver should be asked about: some resolvers and libraries
		// read it as an address, which this check would not have judged.
		return nil, &Error{Host: host, Reason: ReasonReserved}
	} else {
		resolved, err = g.resolve(ctx, host)
		if err != nil {
			return nil, &Error{Host: host, Reason: ReasonUnresolved, Err: err}
		}
	}
	return g.judgeAll(ctx, host, literal, resolved)
}

// CheckAddr judges an address already dialed, without resolving anything: a connection opened under earlier
// settings is checked against the current ones.
func (g *Guard) CheckAddr(ctx context.Context, addr netip.Addr) error {
	_, err := g.judgeAll(ctx, addr.String(), true, []netip.Addr{addr})
	return err
}

func (g *Guard) judgeAll(ctx context.Context, host string, literal bool, resolved []netip.Addr) ([]netip.Addr, error) {
	settings, err := g.currentSettings(ctx)
	if err != nil {
		return nil, &Error{Host: host, Reason: ReasonCheckFailed, Literal: literal, Err: err}
	}
	own, err := g.ownAddresses()
	if err != nil {
		return nil, &Error{Host: host, Reason: ReasonCheckFailed, Literal: literal, Err: err}
	}
	checked := make([]netip.Addr, 0, len(resolved))
	for _, addr := range resolved {
		addr = Normalize(addr)
		if reason := judge(addr, own, settings); reason != ReasonNone {
			return nil, &Error{Host: host, Addr: addr, Reason: reason, Literal: literal}
		}
		checked = append(checked, addr)
	}
	return checked, nil
}

func judge(addr netip.Addr, own map[netip.Addr]struct{}, settings Settings) Reason {
	ownAddr := false
	for _, candidate := range candidates(addr) {
		if inAny(candidate, settings.Deny) {
			return ReasonDenied
		}
		if _, ok := own[candidate]; ok {
			ownAddr = true
		}
	}
	reason := Classify(addr)
	if ownAddr || serverLoopback(addr) {
		if !settings.AllowServerHost {
			if ownAddr {
				return ReasonServer
			}
			return reason
		}
		// The switch lifts the server host, not the link-local or special-purpose addresses its interfaces carry.
		switch reason {
		case ReasonNone, ReasonPrivate, ReasonLoopback:
			return ReasonNone
		}
		return reason
	}
	if reason == ReasonPrivate && settings.AllowPrivate {
		return ReasonNone
	}
	return reason
}

// serverLoopback is a loopback address of the server itself; an IPv6 transition address embedding 127.0.0.0/8 is
// refused as loopback but is not the server host.
func serverLoopback(addr netip.Addr) bool {
	return Normalize(addr).IsLoopback()
}

// DialContext checks the host of address and dials the checked IP addresses in turn, never the name itself.
func (g *Guard) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, _, err := g.DialChecked(ctx, network, address)
	return conn, err
}

// DialChecked is DialContext that also returns the IP address it connected to, so a caller can judge the open
// connection again with CheckAddr when the settings change.
func (g *Guard) DialChecked(ctx context.Context, network, address string) (net.Conn, netip.Addr, error) {
	return g.DialCheckedWith(ctx, g.config.Dial, network, address)
}

// DialCheckedWith is DialChecked through the caller's dial function, which keeps its own timeouts and socket options
// and is only ever given a checked IP address.
func (g *Guard) DialCheckedWith(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), network, address string) (net.Conn, netip.Addr, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	checked, err := g.Check(ctx, host)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	conn, addr, err := dialRace(ctx, dial, network, port, checked)
	if err != nil {
		return nil, netip.Addr{}, fmt.Errorf("dial %s: %w", address, err)
	}
	return conn, addr, nil
}

// fallbackDelay is how long a dial waits for an address before it also tries the next one, as net.Dialer's
// FallbackDelay does between address families.
const fallbackDelay = 300 * time.Millisecond

// dialRace dials the addresses in order, starting the next one when the previous fails or has not answered within
// fallbackDelay, and returns the first connection; the others are canceled or closed.
func dialRace(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), network, port string, addrs []netip.Addr) (net.Conn, netip.Addr, error) {
	if len(addrs) == 1 {
		conn, err := dial(ctx, network, net.JoinHostPort(addrs[0].String(), port))
		return conn, addrs[0], err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		conn net.Conn
		addr netip.Addr
		err  error
	}
	results := make(chan result, len(addrs))
	started, pending := 0, 0
	start := func() {
		addr := addrs[started]
		started++
		pending++
		go func() {
			conn, err := dial(ctx, network, net.JoinHostPort(addr.String(), port))
			results <- result{conn, addr, err}
		}()
	}
	timer := time.NewTimer(fallbackDelay)
	defer timer.Stop()
	start()
	var firstErr error
	for pending > 0 {
		select {
		case r := <-results:
			pending--
			if r.err == nil {
				cancel()
				go func(left int) {
					for range left {
						if late := <-results; late.conn != nil {
							_ = late.conn.Close()
						}
					}
				}(pending)
				return r.conn, r.addr, nil
			}
			if firstErr == nil {
				firstErr = r.err
			}
			if started < len(addrs) && ctx.Err() == nil {
				start()
				timer.Reset(fallbackDelay)
			}
		case <-timer.C:
			if started < len(addrs) {
				start()
				timer.Reset(fallbackDelay)
			}
		}
	}
	return nil, netip.Addr{}, firstErr
}

// numericHost reports whether host is a number in any of the forms inet_aton accepts (one to four parts, each
// decimal, octal with a leading 0 or hexadecimal with 0x), which is never a DNS name: a top-level label is not
// numeric.
func numericHost(host string) bool {
	parts := strings.Split(strings.TrimSuffix(host, "."), ".")
	if len(parts) == 0 || len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		digits := part
		hex := false
		if len(part) > 1 && (strings.HasPrefix(part, "0x") || strings.HasPrefix(part, "0X")) {
			digits, hex = part[2:], true
		}
		if digits == "" && !hex {
			return false
		}
		for _, r := range digits {
			switch {
			case r >= '0' && r <= '9':
			case hex && (r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'):
			default:
				return false
			}
		}
	}
	return true
}

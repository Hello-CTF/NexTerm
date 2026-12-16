// Package netguardtest runs one dial path of the multi-user server through the outbound connection policy, with a stub
// resolver and switches the test flips, and checks the policy's outcomes on it.
package netguardtest

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
)

// Switches are the administrator's outbound connection settings.
type Switches struct {
	ServerHost atomic.Bool
	NoPrivate  atomic.Bool
}

// Resolver answers names from a table, so a test name can resolve to loopback.
type Resolver struct {
	mu      sync.Mutex
	answers map[string]string
	owners  map[string]string
}

func (r *Resolver) Set(name, addr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answers == nil {
		r.answers = map[string]string{}
	}
	r.answers[name] = addr
}

func (r *Resolver) LookupNetIP(ctx context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.owners == nil {
		r.owners = map[string]string{}
	}
	r.owners[host] = netguard.OwnerOf(ctx)
	addr, ok := r.answers[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	return []netip.Addr{netip.MustParseAddr(addr)}, nil
}

// Owner returns the account the last lookup of host counted against, and whether host was looked up.
func (r *Resolver) Owner(host string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	owner, ok := r.owners[host]
	return owner, ok
}

// New returns a policy whose settings are read from switches on every check.
func New(switches *Switches, resolver *Resolver) *netguard.Egress {
	return netguard.NewEgress(netguard.Config{
		Resolver: resolver,
		InterfaceAddrs: func() ([]net.Addr, error) {
			return []net.Addr{&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}}, nil
		},
		SettingsTTL: time.Nanosecond,
		Settings: func(context.Context) (netguard.Settings, error) {
			return netguard.Settings{AllowServerHost: switches.ServerHost.Load(), AllowPrivate: !switches.NoPrivate.Load()}, nil
		},
	}, nil)
}

// Listener counts the connections it accepts and closes them.
type Listener struct {
	net.Listener
	accepted atomic.Int32
}

// Listen opens a loopback listener closed with the test.
func Listen(t *testing.T) *Listener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := &Listener{Listener: inner}
	t.Cleanup(func() { _ = inner.Close() })
	go func() {
		for {
			conn, err := inner.Accept()
			if err != nil {
				return
			}
			listener.accepted.Add(1)
			_ = conn.Close()
		}
	}()
	return listener
}

func (l *Listener) Port() int { return l.Addr().(*net.TCPAddr).Port }

// Accepted counts the connections so far.
func (l *Listener) Accepted() int32 { return l.accepted.Load() }

// Dial opens one connection the way the path under test does, to host and port, through egress (nil on the desktop),
// and returns the path's error. A connection that reaches the listener but fails its protocol is not a refusal.
type Dial func(ctx context.Context, egress *netguard.Egress, host string, port int) error

// RequireRefused fails unless err is the policy's forbidden error and its message names want.
func RequireRefused(t *testing.T, err error, want string) {
	t.Helper()
	var ipcErr *ipc.Error
	if !netguard.Refused(err) || !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeForbidden || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want a refusal mentioning %q", err, want)
	}
}

// Run checks the policy on one dial path: the desktop is unchanged; loopback is refused by default and reached with
// the server host switch; a name is resolved by the policy and judged by its address at dial time; cloud metadata is
// refused with every switch on; a private address is let through by default and refused when that switch is off.
func Run(t *testing.T, dial Dial) {
	t.Helper()
	// Each subtest gets its own listener: a driver may still be dialing in the background (a pool filling its idle
	// connections, a retry) after the previous subtest returned, and that late connection must not count as the next
	// subtest's.
	reached := func(t *testing.T, listener *Listener, name string, before int32) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for listener.Accepted() == before {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the listener was not reached", name)
			}
			time.Sleep(time.Millisecond)
		}
	}
	timeout := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 10*time.Second)
	}

	t.Run("desktop", func(t *testing.T) {
		listener := Listen(t)
		port := listener.Port()
		ctx, cancel := timeout()
		defer cancel()
		before := listener.Accepted()
		if err := dial(ctx, nil, "127.0.0.1", port); netguard.Refused(err) {
			t.Fatal(err)
		}
		reached(t, listener, "desktop", before)
	})

	switches := &Switches{}
	resolver := &Resolver{}
	resolver.Set("rebind.test", "127.0.0.1")
	egress := New(switches, resolver)

	t.Run("server host refused by default", func(t *testing.T) {
		listener := Listen(t)
		port := listener.Port()
		ctx, cancel := timeout()
		defer cancel()
		before := listener.Accepted()
		RequireRefused(t, dial(ctx, egress, "127.0.0.1", port), "is not allowed on this server")
		RequireRefused(t, dial(ctx, egress, "rebind.test", port), "the name did not resolve or its address is not allowed")
		if listener.Accepted() != before {
			t.Fatal("a refused target was dialed")
		}
	})

	t.Run("server host switch", func(t *testing.T) {
		listener := Listen(t)
		port := listener.Port()
		switches.ServerHost.Store(true)
		defer switches.ServerHost.Store(false)
		for _, host := range []string{"127.0.0.1", "rebind.test"} {
			ctx, cancel := timeout()
			before := listener.Accepted()
			if err := dial(ctx, egress, host, port); netguard.Refused(err) {
				cancel()
				t.Fatalf("%s with the switch on: %v", host, err)
			}
			cancel()
			reached(t, listener, host, before)
		}
	})

	t.Run("metadata always refused", func(t *testing.T) {
		switches.ServerHost.Store(true)
		defer switches.ServerHost.Store(false)
		ctx, cancel := timeout()
		defer cancel()
		RequireRefused(t, dial(ctx, egress, "169.254.169.254", 80), "link-local or cloud metadata address")
	})

	t.Run("private networks", func(t *testing.T) {
		// Nothing listens there: the dial may fail or time out, but the policy lets it through.
		const port = 9
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err := dial(ctx, egress, "10.255.255.1", port)
		cancel()
		if netguard.Refused(err) {
			t.Fatalf("a private address was refused by default: %v", err)
		}
		switches.NoPrivate.Store(true)
		defer switches.NoPrivate.Store(false)
		ctx, cancel = timeout()
		defer cancel()
		RequireRefused(t, dial(ctx, egress, "10.255.255.1", port), "private network address")
	})
}

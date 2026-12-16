package forward

import (
	"context"
	"errors"
	"io"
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

// serverOwnAddress stands for a public address of the NexTerm server's own interfaces.
const serverOwnAddress = "52.1.2.3"

const genericRefusal = "The forward target is not allowed on this server"

// stubResolver answers each name with the next entry of its answers; the last entry repeats.
type stubResolver struct {
	mu      sync.Mutex
	answers map[string][][]netip.Addr
	lookups map[string]int
}

func newStubResolver() *stubResolver {
	return &stubResolver{answers: map[string][][]netip.Addr{}, lookups: map[string]int{}}
}

func (r *stubResolver) set(host string, answers ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var sequence [][]netip.Addr
	for _, answer := range answers {
		var addrs []netip.Addr
		for _, text := range strings.Split(answer, ",") {
			addrs = append(addrs, netip.MustParseAddr(text))
		}
		sequence = append(sequence, addrs)
	}
	r.answers[host] = sequence
}

func (r *stubResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sequence := r.answers[host]
	if len(sequence) == 0 {
		return nil, errors.New("lookup " + host + " on 10.0.0.53:53: no such host")
	}
	index := r.lookups[host]
	r.lookups[host]++
	if index >= len(sequence) {
		index = len(sequence) - 1
	}
	return sequence[index], nil
}

type recordedDials struct {
	mu        sync.Mutex
	addresses []string
}

func (d *recordedDials) add(address string) {
	d.mu.Lock()
	d.addresses = append(d.addresses, address)
	d.mu.Unlock()
}

func (d *recordedDials) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addresses...)
}

type serverTargetFixture struct {
	service  *Service
	remote   *fakeRemoteDialer
	resolver *stubResolver
	allow    atomic.Bool
	deny     atomic.Pointer[[]netip.Prefix]
	clock    atomic.Int64
	dials    recordedDials
	reported chan error
	// dialHook, when set, runs at the start of every target dial.
	dialHook atomic.Pointer[func()]
}

// newServerTargetFixture builds a server-mode service whose name resolution, interface list, clock and target dials
// are stubbed: every dial reaches a local echo server and is recorded with the address the service asked for.
func newServerTargetFixture(t *testing.T) *serverTargetFixture {
	t.Helper()
	echo := startEchoServer(t)
	fixture := &serverTargetFixture{
		remote:   &fakeRemoteDialer{recordingDialer: &recordingDialer{}},
		resolver: newStubResolver(),
		reported: make(chan error, 256),
	}
	fixture.clock.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	fixture.service = NewService(Config{
		Provider:    &switchProvider{dialer: fixture.remote},
		Policy:      Policy{},
		DialTimeout: time.Second,
		OnError: func(err error) {
			select {
			case fixture.reported <- err:
			default:
			}
		},
	})
	t.Cleanup(func() { _ = fixture.service.Close() })
	fixture.service.guard = netguard.New(netguard.Config{
		Resolver: fixture.resolver,
		InterfaceAddrs: func() ([]net.Addr, error) {
			return []net.Addr{
				&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
				&net.IPNet{IP: net.ParseIP(serverOwnAddress), Mask: net.CIDRMask(24, 32)},
				&net.IPNet{IP: net.ParseIP("10.9.9.9"), Mask: net.CIDRMask(8, 32)},
			}, nil
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if hook := fixture.dialHook.Load(); hook != nil {
				(*hook)()
			}
			fixture.dials.add(address)
			return (&net.Dialer{}).DialContext(ctx, network, echo)
		},
		Settings: func(context.Context) (netguard.Settings, error) {
			settings := netguard.Settings{AllowPrivate: fixture.allow.Load()}
			if deny := fixture.deny.Load(); deny != nil {
				settings.Deny = *deny
			}
			return settings, nil
		},
		Now: func() time.Time { return time.Unix(0, fixture.clock.Load()) },
	})
	return fixture
}

func (f *serverTargetFixture) advance(d time.Duration) { f.clock.Add(int64(d)) }

// setAllow changes the switch as the administrator does: the settings change and running forwards are checked again.
func (f *serverTargetFixture) setAllow(allowed bool) {
	f.allow.Store(allowed)
	f.service.RecheckRemoteTargets(context.Background())
}

func (f *serverTargetFixture) create(host string) (Spec, error) {
	return f.service.CreateRemote(context.Background(), CreateRemoteArgs{SessionID: "s", TargetHost: host, TargetPort: 5432})
}

func requireForbidden(t *testing.T, err error, want string) {
	t.Helper()
	var appErr *ipc.Error
	if !errors.As(err, &appErr) || appErr.Code != ipc.CodeForbidden {
		t.Fatalf("error = %v, want a forbidden refusal", err)
	}
	if !strings.Contains(appErr.Message, want) {
		t.Fatalf("refusal = %q, want it to mention %q", appErr.Message, want)
	}
}

// connectionRefused opens a connection to the forward and reports whether the forward closed it without data.
func connectionRefused(t *testing.T, spec Spec) bool {
	t.Helper()
	conn := dialForward(t, spec)
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_ = writeAll(conn, []byte("ping"))
	buffer := make([]byte, 4)
	_, err := io.ReadFull(conn, buffer)
	return err != nil && !isTimeout(err)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func TestServerRemoteForwardRefusesServerSideTargets(t *testing.T) {
	cases := []struct {
		name, host, resolves, refusal string
	}{
		{name: "IPv4 loopback", host: "127.0.0.1", refusal: "is an address of the NexTerm server"},
		{name: "loopback range", host: "127.8.9.10", refusal: "loopback or unspecified"},
		{name: "IPv6 loopback", host: "::1", refusal: "loopback or unspecified"},
		{name: "mapped loopback", host: "::ffff:127.0.0.2", refusal: "loopback or unspecified"},
		{name: "NAT64 loopback", host: "64:ff9b::7f00:2", refusal: "loopback or unspecified"},
		{name: "IPv4 unspecified", host: "0.0.0.0", refusal: "loopback or unspecified"},
		{name: "IPv6 unspecified", host: "::", refusal: "loopback or unspecified"},
		{name: "zoned unspecified", host: "::%1", refusal: "loopback or unspecified"},
		{name: "zoned NAT64 private", host: "64:ff9b::a00:5%1", refusal: "private network address"},
		{name: "cloud metadata", host: "169.254.169.254", refusal: "link-local or cloud metadata"},
		{name: "IPv6 link-local with zone", host: "fe80::1%eth0", refusal: "link-local or cloud metadata"},
		{name: "Azure wireserver", host: "168.63.129.16", refusal: "link-local or cloud metadata"},
		{name: "RFC 1918", host: "192.168.1.1", refusal: "private network address"},
		{name: "ULA", host: "fd12:3456::1", refusal: "private network address"},
		{name: "CGNAT", host: "100.64.1.1", refusal: "private network address"},
		{name: "documentation", host: "203.0.113.9", refusal: "reserved or special-purpose"},
		{name: "benchmarking", host: "198.18.0.1", refusal: "reserved or special-purpose"},
		{name: "multicast", host: "224.0.0.1", refusal: "reserved or special-purpose"},
		{name: "site-local", host: "fec0::1", refusal: "reserved or special-purpose"},
		{name: "server own address", host: serverOwnAddress, refusal: "is an address of the NexTerm server"},
		{name: "server own address in 6to4", host: "2002:3401:203::1", refusal: "is an address of the NexTerm server"},
		// Names get one message whatever the reason, so refusals do not map the server's internal names.
		{name: "localhost name", host: "localhost", resolves: "127.0.0.1", refusal: genericRefusal},
		{name: "metadata name", host: "metadata.google.internal", resolves: "169.254.169.254", refusal: genericRefusal},
		{name: "private name", host: "db.internal", resolves: "192.168.10.20", refusal: genericRefusal},
		{name: "zoned loopback from DNS", host: "zoned.example", resolves: "::1%lo", refusal: genericRefusal},
		{name: "one bad address among public ones", host: "mixed.example", resolves: "8.8.8.8,10.0.0.1", refusal: genericRefusal},
		{name: "unresolvable name", host: "missing.example", refusal: genericRefusal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newServerTargetFixture(t)
			if tc.resolves != "" {
				fixture.resolver.set(tc.host, tc.resolves)
			}
			_, err := fixture.create(tc.host)
			requireForbidden(t, err, tc.refusal)
			if tc.refusal == genericRefusal {
				for _, leaked := range []string{"10.0.0.53", "192.168.10.20", "127.0.0.1", "169.254", "no such host"} {
					if strings.Contains(err.Error(), leaked) {
						t.Fatalf("refusal %q leaks %q", err.Error(), leaked)
					}
				}
			}
			if calls := fixture.remote.listenCalls(); len(calls) != 0 {
				t.Fatalf("a refused forward listened on the SSH host: %v", calls)
			}
			if listed := fixture.service.List(); len(listed) != 0 {
				t.Fatalf("a refused forward was kept: %+v", listed)
			}
		})
	}
}

func TestServerRemoteForwardNameRefusalIsLoggedWithDetail(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.resolver.set("db.internal", "192.168.10.20")
	_, err := fixture.create("db.internal")
	requireForbidden(t, err, genericRefusal)
	select {
	case reported := <-fixture.reported:
		if !strings.Contains(reported.Error(), "192.168.10.20") || !strings.Contains(reported.Error(), "private") {
			t.Fatalf("logged detail = %v", reported)
		}
	default:
		t.Fatal("the refusal detail was not logged")
	}
}

func TestServerRemoteForwardDialsTheCheckedPublicAddress(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.resolver.set("service.example", "8.8.4.4")
	spec, err := fixture.create("service.example")
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "public-target")
	if dials := fixture.dials.list(); len(dials) != 1 || dials[0] != "8.8.4.4:5432" {
		t.Fatalf("dialed addresses = %v, want the checked IP", dials)
	}
}

func TestServerRemoteForwardRechecksOnEveryConnection(t *testing.T) {
	fixture := newServerTargetFixture(t)
	// The name passes at creation and for the first connection, then rebinds to the server's loopback once the cached
	// answer expires.
	fixture.resolver.set("rebind.example", "8.8.4.4", "127.0.0.1")
	spec, err := fixture.create("rebind.example")
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "before-rebind")
	fixture.advance(time.Minute)
	if !connectionRefused(t, spec) {
		t.Fatal("the rebound connection was relayed")
	}
	if dials := fixture.dials.list(); len(dials) != 1 || dials[0] != "8.8.4.4:5432" {
		t.Fatalf("dialed addresses = %v, want only the public IP", dials)
	}
	listed := fixture.service.List()
	if len(listed) != 1 || listed[0].ID != spec.ID || listed[0].Error != genericRefusal {
		t.Fatalf("forward after a refused connection = %+v", listed)
	}
}

func TestServerPrivateTargetSwitch(t *testing.T) {
	fixture := newServerTargetFixture(t)
	_, err := fixture.create("10.0.0.5")
	requireForbidden(t, err, "An administrator can allow private network targets")

	fixture.setAllow(true)
	for _, host := range []string{"10.0.0.5", "172.16.0.1", "192.168.1.1", "fd12:3456::1", "100.64.1.1"} {
		if _, err := fixture.create(host); err != nil {
			t.Fatalf("%s with private targets allowed: %v", host, err)
		}
	}
	// Loopback, link-local, metadata, reserved and the server's own addresses stay refused, even private ones.
	for host, refusal := range map[string]string{
		"127.0.0.1":       "is an address of the NexTerm server",
		"::1":             "loopback or unspecified",
		"169.254.169.254": "link-local or cloud metadata",
		"fe80::1":         "link-local or cloud metadata",
		"fd00:ec2::254":   "link-local or cloud metadata",
		"100.100.100.200": "link-local or cloud metadata",
		"192.0.0.8":       "reserved or special-purpose",
		serverOwnAddress:  "is an address of the NexTerm server",
		"10.9.9.9":        "is an address of the NexTerm server",
	} {
		_, err := fixture.create(host)
		requireForbidden(t, err, refusal)
	}
}

func TestServerDeniedTargets(t *testing.T) {
	fixture := newServerTargetFixture(t)
	deny := []netip.Prefix{netip.MustParsePrefix("34.9.9.0/24")}
	fixture.deny.Store(&deny)
	for _, host := range []string{"34.9.9.9", "64:ff9b::2209:909", "::ffff:34.9.9.1"} {
		_, err := fixture.create(host)
		requireForbidden(t, err, "on the administrator's list of refused addresses")
	}
	if _, err := fixture.create("34.9.10.1"); err != nil {
		t.Fatalf("an address outside the list: %v", err)
	}
}

func TestServerPrivateTargetSwitchOffClosesOpenConnections(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.setAllow(true)
	spec, err := fixture.create("10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	open := dialForward(t, spec)
	assertEcho(t, open, "allowed")

	fixture.setAllow(false)
	if err := open.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(open, make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("the open connection survived the switch: %v", err)
	}
	if !connectionRefused(t, spec) {
		t.Fatal("a private target was relayed after the switch was turned off")
	}
	if dials := fixture.dials.list(); len(dials) != 1 || dials[0] != "10.0.0.5:5432" {
		t.Fatalf("dialed addresses = %v", dials)
	}
	listed := fixture.service.List()
	if len(listed) != 1 || !strings.Contains(listed[0].Error, "private network address") {
		t.Fatalf("forward after the switch = %+v", listed)
	}
}

func TestServerRecheckKeepsAllowedConnections(t *testing.T) {
	fixture := newServerTargetFixture(t)
	spec, err := fixture.create("8.8.8.8")
	if err != nil {
		t.Fatal(err)
	}
	open := dialForward(t, spec)
	assertEcho(t, open, "first")
	fixture.setAllow(false)
	assertEcho(t, open, "still-open")
}

func TestServerRestoredRemoteForwardFailsWhenTheTargetIsRefused(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.setAllow(true)
	spec, err := fixture.create("10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	fixture.service.SuspendRemote("s")
	fixture.setAllow(false)
	fixture.service.RestoreRemote(context.Background(), "s")
	listed := fixture.service.List()
	if len(listed) != 1 || listed[0].ID != spec.ID || listed[0].Status != StatusFailed ||
		!strings.Contains(listed[0].Error, "private network address") {
		t.Fatalf("restored forward = %+v", listed)
	}
	if calls := fixture.remote.listenCalls(); len(calls) != 1 {
		t.Fatalf("a refused forward listened again: %v", calls)
	}
	_, err = fixture.service.RetryFor(context.Background(), spec.ID, "")
	requireForbidden(t, err, "private network address")
	if listed := fixture.service.List(); len(listed) != 1 || listed[0].Status != StatusFailed {
		t.Fatalf("forward after a refused retry = %+v", listed)
	}
}

func TestDesktopRemoteForwardDoesNotCheckTargets(t *testing.T) {
	targetPort := echoTargetPort(t)
	dialer := &fakeRemoteDialer{recordingDialer: &recordingDialer{}}
	service := newLoopbackService(t, &switchProvider{dialer: dialer})
	if service.guard != nil {
		t.Fatal("desktop built a target guard")
	}
	spec, err := service.CreateRemote(t.Context(), CreateRemoteArgs{SessionID: "s", TargetHost: "127.0.0.1", TargetPort: targetPort})
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "desktop-loopback")
	service.RecheckRemoteTargets(context.Background())
	if listed := service.List(); len(listed) != 1 || listed[0].Error != "" {
		t.Fatalf("desktop forward after a recheck = %+v", listed)
	}
}

func TestServerSavedRuleToLoopbackStillDialsThroughSSH(t *testing.T) {
	// Saved rules are local forwards: their target is reached from the SSH host, so the server-side check does not
	// apply and a rule to the SSH host's own loopback keeps working.
	fixture := newSavedRuleFixture(t)
	fixture.service.guard = netguard.New(netguard.Config{InterfaceAddrs: func() ([]net.Addr, error) {
		t.Error("a saved rule checked its target on the server")
		return nil, errors.New("unexpected")
	}})
	rule, err := fixture.service.SaveRule(fixture.ctx, RuleInput{
		AssetID: fixture.asset.ID, Name: "database", ListenPort: freeSavedRulePort(t),
		TargetHost: "127.0.0.1", TargetPort: 5432,
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := fixture.service.StartRule(fixture.ctx, rule.ID, fixture.connected.ID)
	if err != nil {
		t.Fatal(err)
	}
	listed := fixture.service.ListFor(fixture.ctx)
	if len(listed) != 1 || listed[0].ID != started.ID {
		t.Fatalf("runtime list = %+v", listed)
	}
	assertEcho(t, dialForward(t, listed[0]), "saved-loopback")
	if calls := fixture.transport.calls(); len(calls) != 1 || calls[0] != "127.0.0.1:5432" {
		t.Fatalf("SSH dial addresses = %v", calls)
	}
}

func TestServerSwitchOffJudgesOpenConnectionsByTheDialedAddress(t *testing.T) {
	// The account's name pointed at a private address while the switch was on. When the switch goes off the name
	// answers a public address, or nothing at all; the open relay to the private address must close anyway.
	for name, later := range map[string][]string{"rebound to public": {"10.0.0.5", "8.8.8.8"}, "no longer resolves": {"10.0.0.5"}} {
		t.Run(name, func(t *testing.T) {
			fixture := newServerTargetFixture(t)
			fixture.setAllow(true)
			fixture.resolver.set("mine.example", later...)
			spec, err := fixture.create("mine.example")
			if err != nil {
				t.Fatal(err)
			}
			open := dialForward(t, spec)
			assertEcho(t, open, "private")
			if len(later) == 1 {
				fixture.resolver.mu.Lock()
				delete(fixture.resolver.answers, "mine.example")
				fixture.resolver.mu.Unlock()
			}
			fixture.advance(time.Minute)

			fixture.setAllow(false)
			if err := open.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(open, make([]byte, 1)); err == nil || isTimeout(err) {
				t.Fatalf("the relay to the private address survived the switch: %v", err)
			}
			listed := fixture.service.List()
			if len(listed) != 1 || listed[0].Error != genericRefusal {
				t.Fatalf("forward after the switch = %+v", listed)
			}
			if dials := fixture.dials.list(); len(dials) != 1 || dials[0] != "10.0.0.5:5432" {
				t.Fatalf("dialed addresses = %v", dials)
			}
		})
	}
}

func TestServerRecheckDuringADialClosesTheNewConnection(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.setAllow(true)
	spec, err := fixture.create("10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	// Hold the next dial until a recheck under the switched-off settings has taken its snapshot.
	entered, release := make(chan struct{}), make(chan struct{})
	hook := func() {
		close(entered)
		<-release
	}
	fixture.dialHook.Store(&hook)
	conn := dialForward(t, spec)
	if err := writeAll(conn, []byte("x")); err != nil {
		t.Fatal(err)
	}
	<-entered
	fixture.setAllow(false)
	close(release)
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("a connection dialed during the recheck was relayed: %v", err)
	}
	if listed := fixture.service.List(); len(listed) != 1 || !strings.Contains(listed[0].Error, "private network address") {
		t.Fatalf("forward after the recheck = %+v", listed)
	}
}

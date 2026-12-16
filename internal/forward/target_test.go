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
)

// serverOwnAddress stands for an address of the NexTerm server's own interfaces.
const serverOwnAddress = "203.0.113.9"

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
		return nil, errors.New("no such host")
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
	dials    recordedDials
	reported chan error
}

// newServerTargetFixture builds a server-mode service whose name resolution, interface list and target dials are
// stubbed: every dial reaches a local echo server and is recorded with the address the service asked for.
func newServerTargetFixture(t *testing.T) *serverTargetFixture {
	t.Helper()
	echo := startEchoServer(t)
	fixture := &serverTargetFixture{
		remote:   &fakeRemoteDialer{recordingDialer: &recordingDialer{}},
		resolver: newStubResolver(),
		reported: make(chan error, 64),
	}
	fixture.service = NewService(Config{
		Provider:    &switchProvider{dialer: fixture.remote},
		Policy:      Policy{},
		DialTimeout: time.Second,
		AllowPrivateTargets: func(context.Context) (bool, error) {
			return fixture.allow.Load(), nil
		},
		OnError: func(err error) {
			select {
			case fixture.reported <- err:
			default:
			}
		},
	})
	t.Cleanup(func() { _ = fixture.service.Close() })
	fixture.service.resolver = fixture.resolver
	fixture.service.interfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP(serverOwnAddress), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("10.9.9.9"), Mask: net.CIDRMask(8, 32)},
		}, nil
	}
	fixture.service.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		fixture.dials.add(address)
		return (&net.Dialer{}).DialContext(ctx, network, echo)
	}
	return fixture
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
	return err != nil && !errors.Is(err, context.DeadlineExceeded) && !isTimeout(err)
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
		{name: "localhost name", host: "localhost", resolves: "127.0.0.1", refusal: "is an address of the NexTerm server"},
		{name: "IPv6 loopback", host: "::1", refusal: "loopback or unspecified"},
		{name: "mapped loopback", host: "::ffff:127.0.0.2", refusal: "loopback or unspecified"},
		{name: "NAT64 loopback", host: "64:ff9b::7f00:2", refusal: "loopback or unspecified"},
		{name: "IPv4 unspecified", host: "0.0.0.0", refusal: "loopback or unspecified"},
		{name: "this network", host: "0.1.2.3", refusal: "loopback or unspecified"},
		{name: "IPv6 unspecified", host: "::", refusal: "loopback or unspecified"},
		{name: "zoned unspecified", host: "::%1", refusal: "loopback or unspecified"},
		{name: "zoned unspecified by name", host: "::%lo", refusal: "loopback or unspecified"},
		{name: "zoned NAT64 loopback", host: "64:ff9b::7f00:2%1", refusal: "loopback or unspecified"},
		{name: "zoned NAT64 private", host: "64:ff9b::a00:5%1", refusal: "private network address"},
		{name: "zoned loopback from DNS", host: "zoned.example", resolves: "::1%lo", refusal: "loopback or unspecified"},
		{name: "cloud metadata", host: "169.254.169.254", refusal: "link-local or cloud metadata"},
		{name: "metadata name", host: "metadata.google.internal", resolves: "169.254.169.254", refusal: "link-local or cloud metadata"},
		{name: "IPv6 link-local", host: "fe80::1", refusal: "link-local or cloud metadata"},
		{name: "IPv6 link-local with zone", host: "fe80::1%eth0", refusal: "link-local or cloud metadata"},
		{name: "AWS IPv6 metadata", host: "fd00:ec2::254", refusal: "link-local or cloud metadata"},
		{name: "Alibaba metadata", host: "100.100.100.200", refusal: "link-local or cloud metadata"},
		{name: "RFC 1918 10/8", host: "10.0.0.5", refusal: "private network address"},
		{name: "RFC 1918 172.16/12", host: "172.16.0.1", refusal: "private network address"},
		{name: "RFC 1918 192.168/16", host: "192.168.1.1", refusal: "private network address"},
		{name: "ULA", host: "fd12:3456::1", refusal: "private network address"},
		{name: "CGNAT", host: "100.64.1.1", refusal: "private network address"},
		{name: "private name", host: "db.internal", resolves: "192.168.10.20", refusal: "private network address"},
		{name: "server own address", host: serverOwnAddress, refusal: "is an address of the NexTerm server"},
		{name: "one bad address among public ones", host: "mixed.example", resolves: "198.51.100.7,10.0.0.1", refusal: "private network address"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newServerTargetFixture(t)
			if tc.resolves != "" {
				fixture.resolver.set(tc.host, tc.resolves)
			}
			_, err := fixture.create(tc.host)
			requireForbidden(t, err, tc.refusal)
			if calls := fixture.remote.listenCalls(); len(calls) != 0 {
				t.Fatalf("a refused forward listened on the SSH host: %v", calls)
			}
			if listed := fixture.service.List(); len(listed) != 0 {
				t.Fatalf("a refused forward was kept: %+v", listed)
			}
		})
	}
}

func TestServerRemoteForwardDialsTheCheckedPublicAddress(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.resolver.set("service.example", "198.51.100.7")
	spec, err := fixture.create("service.example")
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "public-target")
	if dials := fixture.dials.list(); len(dials) != 1 || dials[0] != "198.51.100.7:5432" {
		t.Fatalf("dialed addresses = %v, want the checked IP", dials)
	}
}

func TestServerRemoteForwardUnresolvableTargetIsRefused(t *testing.T) {
	fixture := newServerTargetFixture(t)
	_, err := fixture.create("missing.example")
	var appErr *ipc.Error
	if !errors.As(err, &appErr) || appErr.Code != ipc.CodeBadParam || !strings.Contains(appErr.Message, "cannot be resolved") {
		t.Fatalf("error = %v", err)
	}
	if calls := fixture.remote.listenCalls(); len(calls) != 0 {
		t.Fatalf("listened for an unresolvable target: %v", calls)
	}
}

func TestServerRemoteForwardRechecksOnEveryConnection(t *testing.T) {
	fixture := newServerTargetFixture(t)
	// The name passes at creation and for the first connection, then rebinds to the server's loopback.
	fixture.resolver.set("rebind.example", "198.51.100.7", "198.51.100.7", "127.0.0.1")
	spec, err := fixture.create("rebind.example")
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "before-rebind")
	if !connectionRefused(t, spec) {
		t.Fatal("the rebound connection was relayed")
	}
	if dials := fixture.dials.list(); len(dials) != 1 || dials[0] != "198.51.100.7:5432" {
		t.Fatalf("dialed addresses = %v, want only the public IP", dials)
	}
	listed := fixture.service.List()
	if len(listed) != 1 || listed[0].ID != spec.ID || !strings.Contains(listed[0].Error, "127.0.0.1 is an address of the NexTerm server") {
		t.Fatalf("forward after a refused connection = %+v", listed)
	}
}

func TestServerPrivateTargetSwitch(t *testing.T) {
	fixture := newServerTargetFixture(t)
	_, err := fixture.create("10.0.0.5")
	requireForbidden(t, err, "An administrator can allow private network targets")

	fixture.allow.Store(true)
	for _, host := range []string{"10.0.0.5", "172.16.0.1", "192.168.1.1", "fd12:3456::1", "100.64.1.1"} {
		if _, err := fixture.create(host); err != nil {
			t.Fatalf("%s with private targets allowed: %v", host, err)
		}
	}
	// Loopback, link-local, metadata and the server's own addresses stay refused, even private ones.
	for host, refusal := range map[string]string{
		"127.0.0.1":       "is an address of the NexTerm server",
		"::1":             "loopback or unspecified",
		"169.254.169.254": "link-local or cloud metadata",
		"fe80::1":         "link-local or cloud metadata",
		"fd00:ec2::254":   "link-local or cloud metadata",
		"100.100.100.200": "link-local or cloud metadata",
		serverOwnAddress:  "is an address of the NexTerm server",
		"10.9.9.9":        "is an address of the NexTerm server",
	} {
		_, err := fixture.create(host)
		requireForbidden(t, err, refusal)
	}
}

func TestServerPrivateTargetSwitchAppliesToRunningForwards(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.allow.Store(true)
	spec, err := fixture.create("10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "allowed")
	fixture.allow.Store(false)
	if !connectionRefused(t, spec) {
		t.Fatal("a private target was relayed after the switch was turned off")
	}
	if dials := fixture.dials.list(); len(dials) != 1 || dials[0] != "10.0.0.5:5432" {
		t.Fatalf("dialed addresses = %v", dials)
	}
}

func TestServerRestoredRemoteForwardFailsWhenTheTargetIsRefused(t *testing.T) {
	fixture := newServerTargetFixture(t)
	fixture.allow.Store(true)
	spec, err := fixture.create("10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	fixture.service.SuspendRemote("s")
	fixture.allow.Store(false)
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
	service.resolver = newStubResolver()
	service.interfaceAddrs = func() ([]net.Addr, error) {
		t.Error("desktop listed the interfaces")
		return nil, errors.New("unexpected")
	}
	service.dial = func(context.Context, string, string) (net.Conn, error) {
		t.Error("desktop used the checked dial")
		return nil, errors.New("unexpected")
	}
	spec, err := service.CreateRemote(t.Context(), CreateRemoteArgs{SessionID: "s", TargetHost: "127.0.0.1", TargetPort: targetPort})
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "desktop-loopback")
}

func TestServerSavedRuleToLoopbackStillDialsThroughSSH(t *testing.T) {
	// Saved rules are local forwards: their target is reached from the SSH host, so the server-side check does not
	// apply and a rule to the SSH host's own loopback keeps working.
	fixture := newSavedRuleFixture(t)
	fixture.service.interfaceAddrs = func() ([]net.Addr, error) {
		t.Error("a saved rule checked its target on the server")
		return nil, errors.New("unexpected")
	}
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

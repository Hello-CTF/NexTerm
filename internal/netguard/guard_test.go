package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct{ now atomic.Int64 }

func newFakeClock() *fakeClock {
	clock := &fakeClock{}
	clock.now.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	return clock
}

func (c *fakeClock) Now() time.Time          { return time.Unix(0, c.now.Load()) }
func (c *fakeClock) advance(d time.Duration) { c.now.Add(int64(d)) }
func ownAddrs() ([]net.Addr, error) {
	return []net.Addr{&net.IPNet{IP: net.ParseIP("52.1.2.3"), Mask: net.CIDRMask(24, 32)}}, nil
}
func noDial(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no dial") }

// sequenceResolver answers each name with the next answer of its sequence; the last answer repeats.
type sequenceResolver struct {
	mu      sync.Mutex
	answers map[string][]string
	calls   map[string]int
}

func (r *sequenceResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls == nil {
		r.calls = map[string]int{}
	}
	index := r.calls[host]
	r.calls[host]++
	sequence := r.answers[host]
	if len(sequence) == 0 {
		return nil, errors.New("no such host")
	}
	index = min(index, len(sequence)-1)
	return []netip.Addr{netip.MustParseAddr(sequence[index])}, nil
}

func (r *sequenceResolver) count(host string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[host]
}

func requireReason(t *testing.T, err error, reason Reason, literal bool) *Error {
	t.Helper()
	var guardErr *Error
	if !errors.As(err, &guardErr) || guardErr.Reason != reason || guardErr.Literal != literal {
		t.Fatalf("error = %v, want reason %v literal %v", err, reason, literal)
	}
	return guardErr
}

func TestGuardRefusesServerAndDeniedAddresses(t *testing.T) {
	guard := New(Config{
		InterfaceAddrs: ownAddrs,
		Dial:           noDial,
		Settings: func(context.Context) (Settings, error) {
			return Settings{AllowPrivate: true, Deny: []netip.Prefix{netip.MustParsePrefix("34.9.9.0/24")}}, nil
		},
	})
	ctx := context.Background()
	for host, reason := range map[string]Reason{
		"52.1.2.3":          ReasonServer,
		"::ffff:52.1.2.3":   ReasonServer,
		"64:ff9b::3401:203": ReasonServer,
		"2002:3401:203::1":  ReasonServer,
		"34.9.9.200":        ReasonDenied,
		"64:ff9b::2209:909": ReasonDenied,
		"127.0.0.1":         ReasonLoopback,
		"169.254.169.254":   ReasonLinkLocal,
		"240.1.1.1":         ReasonReserved,
	} {
		_, err := guard.Check(ctx, host)
		requireReason(t, err, reason, true)
	}
	if addrs, err := guard.Check(ctx, "[10.0.0.1]"); err != nil || len(addrs) != 1 || addrs[0].String() != "10.0.0.1" {
		t.Fatalf("private with the switch on = %v, %v", addrs, err)
	}
}

func TestGuardPrivateNeedsTheSwitch(t *testing.T) {
	var allow atomic.Bool
	guard := New(Config{InterfaceAddrs: ownAddrs, Dial: noDial, Settings: func(context.Context) (Settings, error) {
		return Settings{AllowPrivate: allow.Load()}, nil
	}})
	_, err := guard.Check(context.Background(), "192.168.1.1")
	requireReason(t, err, ReasonPrivate, true)
	allow.Store(true)
	guard.InvalidateSettings()
	if _, err := guard.Check(context.Background(), "192.168.1.1"); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCachesSettingsUntilInvalidated(t *testing.T) {
	clock := newFakeClock()
	var reads atomic.Int32
	var allow atomic.Bool
	guard := New(Config{InterfaceAddrs: ownAddrs, Dial: noDial, Now: clock.Now, SettingsTTL: 5 * time.Second,
		Settings: func(context.Context) (Settings, error) {
			reads.Add(1)
			return Settings{AllowPrivate: allow.Load()}, nil
		}})
	ctx := context.Background()
	for range 3 {
		_, _ = guard.Check(ctx, "8.8.8.8")
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("settings reads = %d, want 1", got)
	}
	allow.Store(true)
	if _, err := guard.Check(ctx, "10.0.0.1"); err == nil {
		t.Fatal("the cached settings were not used")
	}
	clock.advance(6 * time.Second)
	if _, err := guard.Check(ctx, "10.0.0.1"); err != nil {
		t.Fatalf("after the settings TTL: %v", err)
	}
	allow.Store(false)
	guard.InvalidateSettings()
	if _, err := guard.Check(ctx, "10.0.0.1"); err == nil {
		t.Fatal("an invalidated setting was still used")
	}
}

func TestGuardFailsClosedWhenItCannotCheck(t *testing.T) {
	ctx := context.Background()
	settingsDown := New(Config{InterfaceAddrs: ownAddrs, Dial: noDial, Settings: func(context.Context) (Settings, error) {
		return Settings{}, errors.New("database down")
	}})
	_, err := settingsDown.Check(ctx, "8.8.8.8")
	if guardErr := requireReason(t, err, ReasonCheckFailed, true); guardErr.Refused() {
		t.Fatal("a failed check counts as a refusal")
	}
	interfacesDown := New(Config{Dial: noDial, InterfaceAddrs: func() ([]net.Addr, error) { return nil, errors.New("netlink") }})
	_, err = interfacesDown.Check(ctx, "8.8.8.8")
	requireReason(t, err, ReasonCheckFailed, true)
	unresolved := New(Config{InterfaceAddrs: ownAddrs, Dial: noDial, Resolver: &sequenceResolver{}})
	_, err = unresolved.Check(ctx, "missing.example")
	requireReason(t, err, ReasonUnresolved, false)
}

func TestGuardDialsTheCheckedAddressAndRechecksAfterTheTTL(t *testing.T) {
	clock := newFakeClock()
	resolver := &sequenceResolver{answers: map[string][]string{"rebind.example": {"8.8.4.4", "127.0.0.1"}}, calls: map[string]int{}}
	var dialed []string
	var mu sync.Mutex
	guard := New(Config{Resolver: resolver, InterfaceAddrs: ownAddrs, Now: clock.Now, ResolveTTL: 30 * time.Second,
		Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, address)
			mu.Unlock()
			client, server := net.Pipe()
			_ = server.Close()
			return client, nil
		}})
	ctx := context.Background()
	for range 3 {
		conn, err := guard.DialContext(ctx, "tcp", "rebind.example:443")
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	}
	if got := resolver.count("rebind.example"); got != 1 {
		t.Fatalf("lookups within the TTL = %d, want 1", got)
	}
	clock.advance(31 * time.Second)
	_, err := guard.DialContext(ctx, "tcp", "rebind.example:443")
	guardErr := requireReason(t, err, ReasonLoopback, false)
	if guardErr.Addr.String() != "127.0.0.1" {
		t.Fatalf("refused address = %v", guardErr.Addr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 3 || dialed[0] != "8.8.4.4:443" || dialed[2] != "8.8.4.4:443" {
		t.Fatalf("dialed = %v, want only the checked IP", dialed)
	}
}

// blockingResolver holds every lookup until released and records how many run at once.
type blockingResolver struct {
	release chan struct{}
	started chan string
	running atomic.Int32
	peak    atomic.Int32
	calls   atomic.Int32
}

func (r *blockingResolver) LookupNetIP(ctx context.Context, _, host string) ([]netip.Addr, error) {
	r.calls.Add(1)
	running := r.running.Add(1)
	defer r.running.Add(-1)
	for {
		peak := r.peak.Load()
		if running <= peak || r.peak.CompareAndSwap(peak, running) {
			break
		}
	}
	r.started <- host
	select {
	case <-r.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

func TestGuardSharesAndBoundsLookups(t *testing.T) {
	resolver := &blockingResolver{release: make(chan struct{}), started: make(chan string, 64)}
	guard := New(Config{Resolver: resolver, InterfaceAddrs: ownAddrs, Dial: noDial, MaxLookups: 2, LookupTimeout: time.Minute})
	ctx := context.Background()
	const names, perName = 4, 5
	errs := make(chan error, names*perName)
	var wg sync.WaitGroup
	for n := range names {
		for range perName {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := guard.Check(ctx, fmt.Sprintf("host%d.example", n))
				errs <- err
			}()
		}
	}
	// Two lookups start; the others wait for a slot or share a running lookup.
	<-resolver.started
	<-resolver.started
	select {
	case host := <-resolver.started:
		t.Fatalf("a third lookup (%s) started while two slots were taken", host)
	case <-time.After(50 * time.Millisecond):
	}
	close(resolver.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := resolver.calls.Load(); got != names {
		t.Fatalf("lookups = %d, want one per name", got)
	}
	if got := resolver.peak.Load(); got > 2 {
		t.Fatalf("concurrent lookups = %d, want at most 2", got)
	}
}

func TestGuardCachesTheInterfaceList(t *testing.T) {
	clock := newFakeClock()
	var calls atomic.Int32
	var own atomic.Value
	own.Store("52.1.2.3")
	guard := New(Config{Dial: noDial, Now: clock.Now, InterfaceTTL: 30 * time.Second, InterfaceAddrs: func() ([]net.Addr, error) {
		calls.Add(1)
		return []net.Addr{&net.IPAddr{IP: net.ParseIP(own.Load().(string))}}, nil
	}})
	ctx := context.Background()
	for range 3 {
		_, err := guard.Check(ctx, "52.1.2.3")
		requireReason(t, err, ReasonServer, true)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("interface listings = %d, want 1", got)
	}
	own.Store("52.1.2.4")
	clock.advance(31 * time.Second)
	if _, err := guard.Check(ctx, "52.1.2.3"); err != nil {
		t.Fatalf("a former server address after the TTL: %v", err)
	}
	_, err := guard.Check(ctx, "52.1.2.4")
	requireReason(t, err, ReasonServer, true)
}

func TestGuardCheckAddrJudgesWithoutResolving(t *testing.T) {
	guard := New(Config{InterfaceAddrs: ownAddrs, Dial: noDial, Resolver: &sequenceResolver{}})
	if err := guard.CheckAddr(context.Background(), netip.MustParseAddr("8.8.8.8")); err != nil {
		t.Fatal(err)
	}
	requireReason(t, guard.CheckAddr(context.Background(), netip.MustParseAddr("10.0.0.5")), ReasonPrivate, true)
}

func TestGuardLookupTimeoutCoversTheSlotWait(t *testing.T) {
	resolver := &blockingResolver{release: make(chan struct{}), started: make(chan string, 4)}
	defer close(resolver.release)
	guard := New(Config{Resolver: resolver, InterfaceAddrs: ownAddrs, Dial: noDial, MaxLookups: 1, LookupTimeout: 50 * time.Millisecond})
	ctx := context.Background()
	first := make(chan error, 1)
	go func() {
		_, err := guard.Check(ctx, "slow.example")
		first <- err
	}()
	<-resolver.started
	// The only slot is held; a second name gives up after the lookup timeout instead of waiting for it.
	_, err := guard.Check(ctx, "other.example")
	requireReason(t, err, ReasonUnresolved, false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the lookup timeout", err)
	}
	requireReason(t, <-first, ReasonUnresolved, false)
}

// hangingResolver never answers names under hang.example and answers the others at once.
type hangingResolver struct{ calls atomic.Int32 }

func (r *hangingResolver) LookupNetIP(ctx context.Context, _, host string) ([]netip.Addr, error) {
	r.calls.Add(1)
	if len(host) > len("hang.example") && host[len(host)-len("hang.example"):] == "hang.example" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

func TestGuardOneAccountCannotTakeEveryLookupSlot(t *testing.T) {
	resolver := &hangingResolver{}
	guard := New(Config{Resolver: resolver, InterfaceAddrs: ownAddrs, Dial: noDial, MaxLookups: 3, MaxLookupsPerOwner: 2, LookupTimeout: time.Minute})
	stuck, cancel := context.WithCancel(WithOwner(context.Background(), "account-a"))
	defer cancel()
	var wg sync.WaitGroup
	for n := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = guard.Check(stuck, fmt.Sprintf("n%d.hang.example", n))
		}()
	}
	// Account A's lookups hold at most two of the three shared slots; account B still resolves at once.
	deadline := time.Now().Add(5 * time.Second)
	for resolver.calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	done := make(chan error, 1)
	go func() {
		_, err := guard.Check(WithOwner(context.Background(), "account-b"), "fine.example")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("account B waited behind account A's hanging lookups")
	}
	cancel()
	wg.Wait()
}

func TestGuardSharedLookupSurvivesTheFirstCallerGivingUp(t *testing.T) {
	resolver := &blockingResolver{release: make(chan struct{}), started: make(chan string, 4)}
	guard := New(Config{Resolver: resolver, InterfaceAddrs: ownAddrs, Dial: noDial, LookupTimeout: time.Minute})
	first, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		_, err := guard.Check(first, "shared.example")
		firstDone <- err
	}()
	<-resolver.started
	secondDone := make(chan error, 1)
	go func() {
		_, err := guard.Check(context.Background(), "shared.example")
		secondDone <- err
	}()
	cancelFirst()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller = %v, want its own cancellation", err)
	}
	close(resolver.release)
	if err := <-secondDone; err != nil {
		t.Fatalf("second caller failed with the first caller's cancellation: %v", err)
	}
	if got := resolver.calls.Load(); got != 1 {
		t.Fatalf("lookups = %d, want one shared lookup", got)
	}
}

func TestGuardKeepsAFailedLookupBriefly(t *testing.T) {
	clock := newFakeClock()
	resolver := &sequenceResolver{}
	guard := New(Config{Resolver: resolver, InterfaceAddrs: ownAddrs, Dial: noDial, Now: clock.Now, FailureTTL: 5 * time.Second})
	ctx := context.Background()
	for range 3 {
		_, err := guard.Check(ctx, "missing.example")
		requireReason(t, err, ReasonUnresolved, false)
	}
	if got := resolver.count("missing.example"); got != 1 {
		t.Fatalf("lookups within the failure TTL = %d, want 1", got)
	}
	clock.advance(6 * time.Second)
	_, _ = guard.Check(ctx, "missing.example")
	if got := resolver.count("missing.example"); got != 2 {
		t.Fatalf("lookups after the failure TTL = %d, want 2", got)
	}
}

func TestGuardServerHostNeedsTheSwitch(t *testing.T) {
	var allow atomic.Bool
	guard := New(Config{
		InterfaceAddrs: func() ([]net.Addr, error) {
			return []net.Addr{
				&net.IPNet{IP: net.ParseIP("52.1.2.3"), Mask: net.CIDRMask(24, 32)},
				&net.IPNet{IP: net.ParseIP("10.1.0.5"), Mask: net.CIDRMask(16, 32)},
				&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
				&net.IPNet{IP: net.ParseIP("52.9.9.9"), Mask: net.CIDRMask(32, 32)},
			}, nil
		},
		Dial: noDial,
		Settings: func(context.Context) (Settings, error) {
			return Settings{AllowServerHost: allow.Load(), Deny: []netip.Prefix{netip.MustParsePrefix("52.9.9.9/32")}}, nil
		},
	})
	ctx := context.Background()
	refused := map[string]Reason{"127.0.0.1": ReasonLoopback, "::1": ReasonLoopback, "52.1.2.3": ReasonServer, "10.1.0.5": ReasonServer}
	for host, reason := range refused {
		_, err := guard.Check(ctx, host)
		if guardErr := requireReason(t, err, reason, true); !guardErr.ServerHost() {
			t.Fatalf("%s is not reported as the server host", host)
		}
	}
	// Always refused, whatever the switch says.
	always := map[string]Reason{
		"0.0.0.0": ReasonLoopback, "::": ReasonLoopback, "fe80::1": ReasonLinkLocal, "52.9.9.9": ReasonDenied,
		"169.254.169.254": ReasonLinkLocal, "2002:7f00:1::1": ReasonLoopback, "10.2.0.1": ReasonPrivate,
	}
	allow.Store(true)
	guard.InvalidateSettings()
	for host := range refused {
		if _, err := guard.Check(ctx, host); err != nil {
			t.Fatalf("%s with the switch on: %v", host, err)
		}
	}
	for host, reason := range always {
		_, err := guard.Check(ctx, host)
		if guardErr := requireReason(t, err, reason, true); guardErr.ServerHost() {
			t.Fatalf("%s is reported as the server host", host)
		}
	}
}

func TestGuardDialCheckedWithUsesTheCallersDialer(t *testing.T) {
	guard := New(Config{InterfaceAddrs: ownAddrs, Dial: noDial, Resolver: &sequenceResolver{answers: map[string][]string{"db.example": {"8.8.4.4"}}}})
	var dialed atomic.Value
	conn, addr, err := guard.DialCheckedWith(context.Background(), func(_ context.Context, _, address string) (net.Conn, error) {
		dialed.Store(address)
		client, server := net.Pipe()
		_ = server.Close()
		return client, nil
	}, "tcp", "db.example:5432")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if dialed.Load() != "8.8.4.4:5432" || addr.String() != "8.8.4.4" {
		t.Fatalf("dialed %v (%v), want the checked address", dialed.Load(), addr)
	}
}

// A checked address that does not answer does not hold up the next one, as net.Dialer's fallback does not.
func TestDialRaceTriesTheNextAddressWhenOneHangs(t *testing.T) {
	hanging, answering := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	released := make(chan struct{})
	dial := func(ctx context.Context, _, address string) (net.Conn, error) {
		if address == net.JoinHostPort(hanging.String(), "80") {
			<-ctx.Done()
			close(released)
			return nil, ctx.Err()
		}
		return client, nil
	}
	conn, addr, err := dialRace(context.Background(), dial, "tcp", "80", []netip.Addr{hanging, answering})
	if err != nil || conn != client || addr != answering {
		t.Fatalf("dialRace = %v, %v, %v", conn, addr, err)
	}
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the hanging dial was not canceled")
	}
}

func TestDialRaceReturnsTheFirstErrorWhenAllFail(t *testing.T) {
	first := errors.New("first")
	var calls atomic.Int32
	dial := func(_ context.Context, _, address string) (net.Conn, error) {
		if calls.Add(1) == 1 {
			return nil, first
		}
		return nil, errors.New("later")
	}
	addrs := []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.3")}
	start := time.Now()
	if _, _, err := dialRace(context.Background(), dial, "tcp", "80", addrs); !errors.Is(err, first) {
		t.Fatalf("err = %v, want the first", err)
	}
	if calls.Load() != 3 || time.Since(start) > 2*time.Second {
		t.Fatalf("a failed address did not start the next at once: %d calls", calls.Load())
	}
}

func TestNumericHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.1": true, "0x7f000001": true, "2130706433": true, "0177.0.0.1": true, "1.2.3.4.": true,
		"example.com": false, "cafe": false, "1.2.3.4.5": false, "10.0.0.web": false, "db1": false,
	} {
		if numericHost(host) != want {
			t.Errorf("numericHost(%q) = %v", host, !want)
		}
	}
}

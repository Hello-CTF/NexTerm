package client

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fleet/agent"
	"github.com/Hello-CTF/NexTerm/internal/p2p/signal"
)

func TestNormalizeNetworkIPAndEphemeralInterfaces(t *testing.T) {
	for _, drop := range []string{"127.0.0.1", "::1", "169.254.10.1", "fe80::1", "224.0.0.251", "ff02::1"} {
		if got, ok := normalizeNetworkIP(net.ParseIP(drop)); ok {
			t.Fatalf("normalizeNetworkIP(%s) = %q, true; want false", drop, got)
		}
	}
	if got, ok := normalizeNetworkIP(net.ParseIP("192.168.1.25")); !ok || got != "192.168.1.25" {
		t.Fatalf("normalizeNetworkIP(192.168.1.25) = %q, %v", got, ok)
	}
	a, okA := normalizeNetworkIP(net.ParseIP("2001:db8:1:2::1111:2222"))
	b, okB := normalizeNetworkIP(net.ParseIP("2001:db8:1:2::9999:aaaa"))
	if !okA || !okB || a != "2001:db8:1:2::/64" || a != b {
		t.Fatalf("IPv6 /64 normalization: a=(%q,%v) b=(%q,%v)", a, okA, b, okB)
	}
	for _, skip := range []string{"awdl0", "llw0", "anpi0", "docker0", "veth1a2b", "br-1234", "virbr0", "vmnet8"} {
		if !isEphemeralInterface(skip) {
			t.Fatalf("isEphemeralInterface(%q) = false; want true", skip)
		}
	}
	for _, keep := range []string{"en0", "eth0", "wlan0", "utun0"} {
		if isEphemeralInterface(keep) {
			t.Fatalf("isEphemeralInterface(%q) = true; want false", keep)
		}
	}
}

func TestLoadConfigSingleFlight(t *testing.T) {
	h := newHarness(t)
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	m := New(&singleFlightBackend{
		Backend: h,
		onConfig: func(ctx context.Context) (*agent.P2PConfig, error) {
			if calls.Add(1) == 1 {
				close(entered)
			}
			<-release
			return &agent.P2PConfig{Enabled: true}, nil
		},
	}, Options{Clock: h.clock})
	defer m.Close()

	const waiters = 5
	var wg sync.WaitGroup
	errs := make(chan error, waiters)
	for range waiters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg, err := m.loadConfig(context.Background())
			if err != nil {
				errs <- err
				return
			}
			if cfg == nil || !cfg.Enabled {
				errs <- context.DeadlineExceeded
			}
		}()
	}
	<-entered
	time.Sleep(10 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("loadConfig error: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("backend.Config calls = %d; want 1", got)
	}
}

type singleFlightBackend struct {
	Backend
	onConfig func(context.Context) (*agent.P2PConfig, error)
}

func (b *singleFlightBackend) Config(ctx context.Context) (*agent.P2PConfig, error) {
	return b.onConfig(ctx)
}

func TestNetworkChangeDoesNotResetPolicyFailureBackoff(t *testing.T) {
	for _, reason := range []string{ReasonServerDisabled, ReasonDeviceUnsupported, ReasonKeyPending} {
		if !isPolicyFailure(reason) {
			t.Fatalf("isPolicyFailure(%q) = false; want true", reason)
		}
	}
	for _, reason := range []string{ReasonConnectFailed, ReasonNATBlocked, ReasonOffline} {
		if isPolicyFailure(reason) {
			t.Fatalf("isPolicyFailure(%q) = true; want false", reason)
		}
	}
}

func TestSignalCloseReasonClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frame  *signal.Frame // nil means EOF / transport drop
		expect string
	}{
		{"transport drop", nil, ReasonConnectFailed},
		{"close refused", &signal.Frame{Type: signal.TypeClose, Reason: signal.CloseRefused}, ReasonConnectFailed},
		{"close revoked", &signal.Frame{Type: signal.TypeClose, Reason: signal.CloseRevoked}, ReasonServerDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			b := &signalOverrideBackend{
				Backend: h,
				dialSignal: func(ctx context.Context, deviceID string) (net.Conn, error) {
					c1, c2 := net.Pipe()
					go func() {
						defer c2.Close()
						sc := signal.NewConn(c2)
						_, _ = sc.Read() // read offer
						if tc.frame != nil {
							_ = sc.Write(context.Background(), *tc.frame)
						}
					}()
					return c1, nil
				},
			}
			m := New(b, Options{Clock: h.clock, Probe: h.probe})
			defer m.Close()
			d, ok := m.device(context.Background(), "dev-1")
			if !ok {
				t.Fatal("device creation failed")
			}
			sess, reason := d.connect()
			if sess != nil {
				sess.close()
				t.Fatal("expected nil session")
			}
			if reason != tc.expect {
				t.Fatalf("reason = %q; want %q", reason, tc.expect)
			}
		})
	}
}

type signalOverrideBackend struct {
	Backend
	dialSignal func(context.Context, string) (net.Conn, error)
}

func (b *signalOverrideBackend) DialSignal(ctx context.Context, deviceID string) (net.Conn, error) {
	return b.dialSignal(ctx, deviceID)
}

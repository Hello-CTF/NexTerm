package winrm

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func TestEgressPolicyOnTheWinRMEndpoint(t *testing.T) {
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		transport, err := New(Config{Host: host, Port: port, User: "u", Password: "p", Dial: egress.Dialer(ctx, nil)})
		if err != nil {
			return err
		}
		defer transport.Close()
		_, err = transport.Exec(ctx, "hostname", base.ExecOptions{})
		return err
	})
}

// fakeKDC accepts connections on loopback, records that each one sent a request, and closes it without an answer.
type fakeKDC struct {
	net.Listener
	requests chan struct{}
}

func listenFakeKDC(t *testing.T) *fakeKDC {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	kdc := &fakeKDC{Listener: listener, requests: make(chan struct{}, 16)}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			header := make([]byte, 4)
			_, err = io.ReadFull(conn, header)
			_ = conn.Close()
			if err == nil {
				kdc.requests <- struct{}{}
			}
		}
	}()
	return kdc
}

// On the server every ticket is fetched from the KDC addresses checked for that ticket, and only from IP literals.
func TestKerberosPinnedKDCsAreCheckedForEveryTicket(t *testing.T) {
	kdc := listenFakeKDC(t)
	refusal := errors.New("refused by the policy")
	var resolved []string
	var resolveErr error
	var calls int
	config, err := (Config{
		Host: "win01.corp.example.com", User: "alice@corp.example.com", Password: "secret", Auth: AuthKerberos,
		Kerberos: KerberosConfig{KDCs: []string{"kdc.corp.example.com"}, ResolveKDCs: func(context.Context) ([]string, error) {
			calls++
			return resolved, resolveErr
		}},
	}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	source := newGokrb5TicketSource(config)
	defer source.close()
	if source.client != nil {
		t.Fatal("a pinned ticket source keeps a client whose TGT renewal would dial on its own")
	}
	ctx := t.Context()

	resolved = []string{kdc.Addr().String()}
	if _, err := source.serviceTicket(ctx); err == nil {
		t.Fatal("the fake KDC answered nothing, want an error")
	}
	select {
	case <-kdc.requests:
	case <-time.After(10 * time.Second):
		t.Fatal("the checked KDC address was not dialed")
	}

	// A refusal for this ticket stops it before anything is dialed, and the refusal is what the caller sees.
	resolved, resolveErr = nil, refusal
	if _, err := source.serviceTicket(ctx); !errors.Is(err, refusal) {
		t.Fatalf("error = %v, want the refusal", err)
	}
	// A name, or an address without a usable port, never reaches gokrb5, which would resolve or guess it.
	resolveErr = nil
	for _, bad := range [][]string{{"localhost:" + strconv.Itoa(kdc.Addr().(*net.TCPAddr).Port)}, {"127.0.0.1"}, {"127.0.0.1:0"}, {"[fe80::1%lo]:88"}, nil} {
		resolved = bad
		if _, err := source.serviceTicket(ctx); err == nil {
			t.Fatalf("KDCs %v were accepted", bad)
		}
	}
	select {
	case <-kdc.requests:
		t.Fatal("a refused or unpinned KDC was dialed")
	default:
	}
	if calls != 7 {
		t.Fatalf("the KDCs were checked %d times, want once per ticket (7)", calls)
	}
}

// On the server a Kerberos transport without the KDC hook is refused, so no path builds a client that would resolve
// KDCs, or find them through the realm's DNS records, on its own.
func TestKerberosOnTheServerFailsClosedWithoutTheKDCHook(t *testing.T) {
	for _, auth := range []AuthMethod{"kerberos", "Kerberos", " KERBEROS "} {
		_, err := New(Config{Host: "win01.corp.example.com", User: "alice@corp.example.com", Password: "secret", Auth: auth, PinnedKDCs: true})
		if err == nil {
			t.Fatalf("Kerberos %q without the KDC hook was accepted", auth)
		}
		transport, err := New(Config{
			Host: "win01.corp.example.com", User: "alice@corp.example.com", Password: "secret", Auth: auth, PinnedKDCs: true,
			Kerberos: KerberosConfig{ResolveKDCs: func(context.Context) ([]string, error) { return []string{"10.0.0.5:88"}, nil }},
		})
		if err != nil {
			t.Fatalf("Kerberos %q with the KDC hook: %v", auth, err)
		}
		_ = transport.Close()
	}
	// NTLM needs no KDC.
	transport, err := New(Config{Host: "win01.corp.example.com", User: "alice", Password: "secret", PinnedKDCs: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = transport.Close()
}

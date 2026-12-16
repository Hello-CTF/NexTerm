package netguard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

type egressSwitches struct {
	serverHost         atomic.Bool
	noPrivate          atomic.Bool
	unresolvedViaProxy atomic.Bool
	pinProxyTargets    atomic.Bool
}

func newTestEgress(t *testing.T, switches *egressSwitches, resolver Resolver) (*Egress, *atomic.Int32) {
	t.Helper()
	var reports atomic.Int32
	egress := NewEgress(Config{
		Resolver:       resolver,
		InterfaceAddrs: ownAddrs,
		Settings: func(context.Context) (Settings, error) {
			return Settings{
				AllowServerHost:         switches.serverHost.Load(),
				AllowPrivate:            !switches.noPrivate.Load(),
				AllowUnresolvedViaProxy: switches.unresolvedViaProxy.Load(),
				PinProxyTargets:         switches.pinProxyTargets.Load(),
			}, nil
		},
	}, func(error) { reports.Add(1) })
	return egress, &reports
}

func requireForbidden(t *testing.T, err error, want string) {
	t.Helper()
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeForbidden || !strings.Contains(ipcErr.Message, want) {
		t.Fatalf("error = %v, want a forbidden error mentioning %q", err, want)
	}
	if !Refused(err) || Refusal(err) != ipcErr {
		t.Fatalf("the refusal of %v is not recognized", err)
	}
}

func TestEgressNilKeepsTheCallersDialer(t *testing.T) {
	var egress *Egress
	if egress.Dialer(context.Background(), nil) != nil {
		t.Fatal("a nil egress invented a dialer")
	}
	called := false
	dial := egress.Dialer(context.Background(), func(context.Context, string, string) (net.Conn, error) {
		called = true
		return nil, io.EOF
	})
	if _, err := dial(context.Background(), "tcp", "127.0.0.1:1"); !errors.Is(err, io.EOF) || !called {
		t.Fatalf("a nil egress changed the dial: %v", err)
	}
	if err := egress.Check(context.Background(), "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := egress.CheckDatagram(context.Background(), netip.MustParseAddr("169.254.169.254")); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{}
	egress.GuardTransport(context.Background(), transport, true)
	if transport.DialContext != nil || transport.Proxy != nil {
		t.Fatal("a nil egress changed the transport")
	}
	egress.InvalidateSettings()
}

func TestEgressMessages(t *testing.T) {
	switches := &egressSwitches{}
	switches.noPrivate.Store(true)
	egress, reports := newTestEgress(t, switches, &sequenceResolver{answers: map[string][]string{"internal.example": {"10.0.0.7"}}})
	ctx := ipc.WithRole(context.Background(), "superadmin")
	for host, want := range map[string]string{
		"127.0.0.1":       "An administrator can allow connections to the server host",
		"52.1.2.3":        "An administrator can allow connections to the server host",
		"0.0.0.0":         "loopback or unspecified address",
		"169.254.169.254": "link-local or cloud metadata address",
		"10.0.0.1":        "private network address",
		"192.0.2.1":       "reserved or special-purpose address",
	} {
		requireForbidden(t, egress.Check(ctx, host), want)
	}
	if reports.Load() != 0 {
		t.Fatalf("a literal refusal was reported %d times", reports.Load())
	}
	// Only a super administrator learns that an address belongs to the server.
	user := ipc.WithRole(context.Background(), "user")
	for _, host := range []string{"127.0.0.1", "52.1.2.3"} {
		err := egress.Check(user, host)
		requireForbidden(t, err, "the address is not allowed on this server")
		if strings.Contains(err.Error(), "NexTerm server") {
			t.Fatalf("an account learned the server's address: %v", err)
		}
	}
	reports.Store(0)
	// Numeric forms some resolvers read as addresses are no names.
	for _, host := range []string{"127.1", "0x7f000001", "2130706433", "0177.0.0.1"} {
		requireForbidden(t, egress.Check(ctx, host), "the name did not resolve or its address is not allowed")
	}
	reports.Store(0)
	// A name gets one message whatever it resolved to, or whether it resolved at all; the detail goes to the log.
	requireForbidden(t, egress.Check(ctx, "internal.example"), "the name did not resolve or its address is not allowed")
	requireForbidden(t, egress.Check(ctx, "missing.example"), "the name did not resolve or its address is not allowed")
	if reports.Load() != 2 {
		t.Fatalf("name refusals reported %d times, want 2", reports.Load())
	}
	// A unix socket would be a file on the server.
	_, err := egress.Dialer(ctx, nil)(ctx, "unix", "/var/run/postgresql/.s.PGSQL.5432")
	requireForbidden(t, err, "is not allowed on this server")
}

func listenLoopback(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return listener
}

func TestEgressDialerChecksEveryConnection(t *testing.T) {
	switches := &egressSwitches{}
	resolver := &sequenceResolver{answers: map[string][]string{"rebind.example": {"8.8.8.8", "127.0.0.1"}}}
	egress, _ := newTestEgress(t, switches, resolver)
	listener := listenLoopback(t)
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	var dialed atomic.Value
	dial := egress.Dialer(context.Background(), func(ctx context.Context, network, address string) (net.Conn, error) {
		dialed.Store(address)
		return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
	})
	ctx := context.Background()
	_, err := dial(ctx, "tcp", listener.Addr().String())
	requireForbidden(t, err, "is not allowed on this server")
	switches.serverHost.Store(true)
	egress.InvalidateSettings()
	conn, err := dial(ctx, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("loopback with the switch on: %v", err)
	}
	_ = conn.Close()
	switches.serverHost.Store(false)
	egress.InvalidateSettings()
	// The first answer passes and the connection goes to that address, never to the name.
	conn, err = dial(ctx, "tcp", net.JoinHostPort("rebind.example", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if dialed.Load() != net.JoinHostPort("8.8.8.8", port) {
		t.Fatalf("dialed %v, want the checked address", dialed.Load())
	}
	// The name now resolves to loopback; the next connection is judged again once the cached answer expires.
	egress.guard.mu.Lock()
	delete(egress.guard.names, "rebind.example")
	egress.guard.mu.Unlock()
	_, err = dial(ctx, "tcp", net.JoinHostPort("rebind.example", port))
	requireForbidden(t, err, "the name did not resolve or its address is not allowed")
}

func TestEgressTransportRefusesARedirectToARefusedTarget(t *testing.T) {
	switches := &egressSwitches{}
	switches.serverHost.Store(true)
	egress, _ := newTestEgress(t, switches, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer server.Close()
	transport := &http.Transport{}
	egress.GuardTransport(context.Background(), transport, false)
	client := &http.Client{Transport: transport}
	_, err := client.Get(server.URL)
	requireForbidden(t, err, "link-local or cloud metadata address")
}

func TestEgressOperatorProxy(t *testing.T) {
	switches := &egressSwitches{}
	egress, _ := newTestEgress(t, switches, &sequenceResolver{})
	var proxied atomic.Int32
	// The operator's proxy listens on loopback, which accounts may not reach; it answers every request itself.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer proxy.Close()
	proxyURL, _ := url.Parse(proxy.URL)
	// Like the environment's proxy, it is not used for loopback hosts.
	transport := &http.Transport{Proxy: func(request *http.Request) (*url.URL, error) {
		if addr, err := netip.ParseAddr(request.URL.Hostname()); err == nil && addr.IsLoopback() {
			return nil, nil
		}
		return proxyURL, nil
	}}
	egress.GuardTransport(context.Background(), transport, true)
	client := &http.Client{Transport: transport}
	response, err := client.Get("http://8.8.8.8/v1/models")
	if err != nil {
		t.Fatalf("a request through the operator's proxy: %v", err)
	}
	_ = response.Body.Close()
	_, err = client.Get("http://169.254.169.254/latest/meta-data/")
	requireForbidden(t, err, "link-local or cloud metadata address")
	// A name this server cannot resolve is refused, unless the administrator leaves such names to the proxy.
	_, err = client.Get("http://only-the-proxy-resolves.example/v1/models")
	requireForbidden(t, err, "the name did not resolve")
	switches.unresolvedViaProxy.Store(true)
	egress.InvalidateSettings()
	response, err = client.Get("http://only-the-proxy-resolves.example/v1/models")
	if err != nil {
		t.Fatalf("an unresolvable name through the operator's proxy with the switch on: %v", err)
	}
	_ = response.Body.Close()
	// A numeric name is never left to the proxy.
	_, err = client.Get("http://2130706433/latest/meta-data/")
	requireForbidden(t, err, "the name did not resolve")
	// The proxy's own address, reached directly, is not an exemption for a request.
	_, err = client.Get(proxy.URL + "/admin")
	requireForbidden(t, err, "is not allowed on this server")
	if proxied.Load() != 2 {
		t.Fatalf("the proxy saw %d requests, want 2", proxied.Load())
	}
	// A proxy the account chose is a target like any other.
	account := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	egress.GuardTransport(context.Background(), account, false)
	_, err = (&http.Client{Transport: account}).Get("http://8.8.8.8/v1/models")
	requireForbidden(t, err, "is not allowed on this server")
}

func TestEgressDatagramBroadcastIsPrivate(t *testing.T) {
	switches := &egressSwitches{}
	egress, _ := newTestEgress(t, switches, nil)
	ctx := context.Background()
	for _, target := range []string{"255.255.255.255", "192.168.1.255", "10.0.0.9"} {
		if err := egress.CheckDatagram(ctx, netip.MustParseAddr(target)); err != nil {
			t.Fatalf("%s with private networks allowed: %v", target, err)
		}
	}
	requireForbidden(t, egress.CheckDatagram(ctx, netip.MustParseAddr("169.254.1.1")), "link-local")
	switches.noPrivate.Store(true)
	egress.InvalidateSettings()
	for _, target := range []string{"255.255.255.255", "192.168.1.255"} {
		requireForbidden(t, egress.CheckDatagram(ctx, netip.MustParseAddr(target)), "private network address")
	}
}

// ownerResolver records the account each lookup counts against.
type ownerResolver struct {
	mu     sync.Mutex
	owners map[string]string
}

func (r *ownerResolver) LookupNetIP(ctx context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.owners == nil {
		r.owners = map[string]string{}
	}
	r.owners[host] = ownerOf(ctx)
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

func (r *ownerResolver) owner(host string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.owners[host]
}

// A client built for an account and used later with a context that carries no account, as AI and speech clients
// are, still counts its lookups against that account.
func TestEgressForBindsTheAccountToLaterRequests(t *testing.T) {
	resolver := &ownerResolver{}
	egress, _ := newTestEgress(t, &egressSwitches{}, resolver)
	bound := egress.For(ipc.WithRole(ipc.WithUserID(context.Background(), "alice"), "member"))
	ownerless := context.Background()
	if err := bound.Check(ownerless, "check.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.Dialer(ownerless, noDial)(ownerless, "tcp", "dial.example:443"); err == nil || Refused(err) {
		t.Fatalf("dial = %v, want the stub dialer's error", err)
	}
	proxy, _ := bound.OperatorProxy(ownerless, func(*http.Request) (*url.URL, error) {
		return &url.URL{Scheme: "http", Host: "proxy.invalid:3128"}, nil
	}, nil)
	request, _ := http.NewRequestWithContext(ownerless, http.MethodGet, "https://proxied.example/v1/models", nil)
	if _, err := proxy(request); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"check.example", "dial.example", "proxied.example"} {
		if got := resolver.owner(host); got != "alice" {
			t.Fatalf("the lookup of %s counted against %q, want alice", host, got)
		}
	}
	// A context that carries an account takes precedence over the bound one.
	if err := bound.Check(ipc.WithUserID(context.Background(), "bob"), "bob.example"); err != nil {
		t.Fatal(err)
	}
	if got := resolver.owner("bob.example"); got != "bob" {
		t.Fatalf("the lookup counted against %q, want bob", got)
	}
	if err := egress.Check(ownerless, "unbound.example"); err != nil || resolver.owner("unbound.example") != "" {
		t.Fatalf("the unbound policy counted a lookup against %q (%v)", resolver.owner("unbound.example"), err)
	}
	var none *Egress
	if none.For(context.Background()) != nil {
		t.Fatal("a nil policy bound to an account is not nil")
	}
}

// The bound account's role decides what a refusal says, as it does for a request that carries it.
func TestEgressForKeepsTheRoleForRefusals(t *testing.T) {
	egress, _ := newTestEgress(t, &egressSwitches{}, &sequenceResolver{})
	superadmin := egress.For(ipc.WithRole(ipc.WithUserID(context.Background(), "root"), "superadmin"))
	requireForbidden(t, superadmin.CheckAddr(context.Background(), netip.MustParseAddr("127.0.0.1")), "it is an address of the NexTerm server")
	member := egress.For(ipc.WithRole(ipc.WithUserID(context.Background(), "alice"), "member"))
	requireForbidden(t, member.CheckAddr(context.Background(), netip.MustParseAddr("127.0.0.1")), "the address is not allowed on this server")
}

// recordingProxy is a forward proxy stub that records the request line of every request it gets and answers 502
// without connecting anywhere.
type recordingProxy struct {
	net.Listener
	lines chan string
}

func listenRecordingProxy(t *testing.T) *recordingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy := &recordingProxy{Listener: listener, lines: make(chan string, 16)}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err != nil {
					return
				}
				proxy.lines <- strings.TrimSpace(line)
				_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			}()
		}
	}()
	return proxy
}

func (p *recordingProxy) requests() []string {
	var lines []string
	for {
		select {
		case line := <-p.lines:
			lines = append(lines, line)
		default:
			return lines
		}
	}
}

// Behind the operator's proxy, a name this server resolves is judged by its addresses here before anything reaches
// the proxy. A request that passes reaches the proxy by name, which it resolves again, unless the administrator pins
// HTTPS requests to the checked address; plain HTTP goes by name either way (see OperatorProxy).
func TestEgressOperatorProxyChecksNamesThatResolveHere(t *testing.T) {
	resolver := &sequenceResolver{answers: map[string][]string{
		"metadata.example": {"169.254.169.254"},
		"internal.example": {"10.0.0.5"},
		"public.example":   {"8.8.8.8"},
	}}
	switches := &egressSwitches{}
	egress, _ := newTestEgress(t, switches, resolver)
	proxy := listenRecordingProxy(t)
	proxyURL := &url.URL{Scheme: "http", Host: proxy.Addr().String()}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	egress.GuardTransport(context.Background(), transport, true)
	client := &http.Client{Transport: transport}
	get := func(target string) error {
		response, err := client.Get(target)
		if err == nil {
			_ = response.Body.Close()
		}
		return err
	}

	for _, target := range []string{"http://metadata.example/latest/meta-data/", "https://metadata.example/"} {
		requireForbidden(t, get(target), "the name did not resolve or its address is not allowed")
	}
	switches.noPrivate.Store(true)
	egress.InvalidateSettings()
	requireForbidden(t, get("https://internal.example/v1/models"), "the name did not resolve or its address is not allowed")
	if lines := proxy.requests(); len(lines) != 0 {
		t.Fatalf("refused requests reached the proxy: %q", lines)
	}

	if err := get("http://public.example/v1/models"); err != nil {
		t.Fatalf("plain HTTP through the proxy: %v", err)
	}
	if err := get("https://public.example/v1/models"); err == nil || Refused(err) || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Fatalf("HTTPS through the proxy = %v, want the proxy's 502", err)
	}
	want := []string{"GET http://public.example/v1/models HTTP/1.1", "CONNECT public.example:443 HTTP/1.1"}
	if lines := proxy.requests(); strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("by default the proxy got %q, want %q", lines, want)
	}

	switches.pinProxyTargets.Store(true)
	egress.InvalidateSettings()
	transport.CloseIdleConnections()
	if err := get("http://public.example/v1/models"); err != nil {
		t.Fatalf("plain HTTP through the proxy: %v", err)
	}
	if err := get("https://public.example/v2/models"); err == nil || Refused(err) || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Fatalf("pinned HTTPS through the proxy = %v, want the proxy's 502", err)
	}
	want = []string{"GET http://public.example/v1/models HTTP/1.1", "CONNECT 8.8.8.8:443 HTTP/1.1"}
	if lines := proxy.requests(); strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("with pinning the proxy got %q, want %q", lines, want)
	}
}

// connectProxy is an HTTP CONNECT proxy that records each request line and Proxy-Authorization header and relays the
// tunnel to the address it was asked for.
func listenConnectProxy(t *testing.T, requests chan<- [2]string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				request, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				requests <- [2]string{request.Method + " " + request.RequestURI, request.Header.Get("Proxy-Authorization")}
				// The proxy resolves names itself; example.com stands for the test server.
				address := request.RequestURI
				if host, port, err := net.SplitHostPort(address); err == nil && host == "example.com" {
					address = net.JoinHostPort("127.0.0.1", port)
				}
				target, err := net.Dial("tcp", address)
				if err != nil {
					_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer target.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
				go func() { _, _ = io.Copy(target, reader) }()
				_, _ = io.Copy(conn, target)
			}()
		}
	}()
	return listener
}

// With pinning on, the HTTPS tunnel keeps TLS on the request's name: the certificate is verified for it, not for the
// address, HTTP/2 is negotiated as usual and the proxy's credentials never reach the target. Turned off, the proxy
// gets the name again.
func TestEgressOperatorProxyPinsHTTPSWithVerifiedTLS(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		_, _ = fmt.Fprintf(w, "%s %s %q", request.Host, request.Proto, request.Header.Get("Proxy-Authorization"))
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	// httptest's certificate names example.com; this server resolves it to the test server's loopback address.
	resolver := &sequenceResolver{answers: map[string][]string{"example.com": {"127.0.0.1"}, "other.example": {"127.0.0.1"}}}
	switches := &egressSwitches{}
	switches.serverHost.Store(true)
	switches.pinProxyTargets.Store(true)
	egress, _ := newTestEgress(t, switches, resolver)
	requests := make(chan [2]string, 16)
	proxy := listenConnectProxy(t, requests)
	proxyURL := &url.URL{Scheme: "http", User: url.UserPassword("operator", "secret"), Host: proxy.Addr().String()}
	transport := &http.Transport{
		Proxy: http.ProxyURL(proxyURL), ForceAttemptHTTP2: true,
		TLSClientConfig: server.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
	}
	egress.GuardTransport(context.Background(), transport, true)
	client := &http.Client{Transport: transport}
	get := func(wantConnect string) {
		t.Helper()
		transport.CloseIdleConnections()
		response, err := client.Get("https://example.com:" + port + "/v1/models")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if want := "example.com:" + port + ` HTTP/2.0 ""`; string(body) != want {
			t.Fatalf("the server saw %s, want %s", body, want)
		}
		if got := <-requests; got[0] != wantConnect || got[1] != "Basic b3BlcmF0b3I6c2VjcmV0" {
			t.Fatalf("the proxy got %q with Proxy-Authorization %q, want %q", got[0], got[1], wantConnect)
		}
	}
	get("CONNECT 127.0.0.1:" + port)
	switches.pinProxyTargets.Store(false)
	egress.InvalidateSettings()
	get("CONNECT example.com:" + port)
	switches.pinProxyTargets.Store(true)
	egress.InvalidateSettings()
	get("CONNECT 127.0.0.1:" + port)

	// A name the certificate does not cover still fails verification through the pinned tunnel.
	if _, err := client.Get("https://other.example:" + port + "/"); err == nil || Refused(err) || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("a name the certificate does not cover = %v, want a verification failure", err)
	}
	// The addresses are judged again when the tunnel is opened, under the settings in force then.
	switches.serverHost.Store(false)
	egress.InvalidateSettings()
	transport.CloseIdleConnections()
	_, err := client.Get("https://example.com:" + port + "/v1/models")
	requireForbidden(t, err, "the name did not resolve or its address is not allowed")
}

// scriptedProxy answers every CONNECT with answer, after recording its request line.
func listenScriptedProxy(t *testing.T, answer func(net.Conn)) (net.Listener, chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 16)
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				lines <- request.Method + " " + request.RequestURI
				answer(conn)
				<-done
			}()
		}
	}()
	return listener, lines
}

// pinnedClient is a client behind the operator's proxy at proxyAddr with pinning on. Its dialer reaches only that
// proxy and records any other address, which would be a direct connection.
func pinnedClient(t *testing.T, resolver Resolver, proxy func(*http.Request) (*url.URL, error), proxyAddr string) (*http.Client, *Egress, chan string) {
	t.Helper()
	switches := &egressSwitches{}
	switches.pinProxyTargets.Store(true)
	egress, _ := newTestEgress(t, switches, resolver)
	direct := make(chan string, 16)
	transport := &http.Transport{Proxy: proxy, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == proxyAddr {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}
		direct <- address
		return nil, errors.New("no direct connections in this test")
	}}
	egress.GuardTransport(context.Background(), transport, true)
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}, egress, direct
}

// A proxy that never answers the CONNECT, or refuses it with a large body, does not hold the request.
func TestEgressOperatorProxyConnectIsBounded(t *testing.T) {
	previous := proxyConnectTimeout
	proxyConnectTimeout = 200 * time.Millisecond
	t.Cleanup(func() { proxyConnectTimeout = previous })
	resolver := &sequenceResolver{answers: map[string][]string{"public.example": {"8.8.8.8"}}}

	hanging, lines := listenScriptedProxy(t, func(net.Conn) {})
	client, _, _ := pinnedClient(t, resolver, http.ProxyURL(&url.URL{Scheme: "http", Host: hanging.Addr().String()}), hanging.Addr().String())
	started := time.Now()
	if _, err := client.Get("https://public.example/v1/models"); err == nil || Refused(err) {
		t.Fatalf("a CONNECT that is never answered = %v, want a timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the unanswered CONNECT held the request for %v", elapsed)
	}
	if line := <-lines; line != "CONNECT 8.8.8.8:443" {
		t.Fatalf("the proxy got %q", line)
	}

	refusing, _ := listenScriptedProxy(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 104857600\r\n\r\n")
		chunk := make([]byte, 64<<10)
		for range 32 {
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	})
	client, _, _ = pinnedClient(t, resolver, http.ProxyURL(&url.URL{Scheme: "http", Host: refusing.Addr().String()}), refusing.Addr().String())
	started = time.Now()
	_, err := client.Get("https://public.example/v1/models")
	if err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("a refused CONNECT = %v, want the proxy's 407", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the refusal's body held the request for %v", elapsed)
	}
}

// A request that goes direct after an earlier pinned one, as NO_PROXY can decide, does not reuse the old tunnel; an
// internationalized or mixed-case host is pinned under the address net/http dials; and a pinned request looks its name up once.
func TestEgressOperatorProxyTunnelPlans(t *testing.T) {
	refusing, lines := listenScriptedProxy(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
	})
	proxyURL := &url.URL{Scheme: "http", Host: refusing.Addr().String()}
	var direct atomic.Bool
	resolver := &sequenceResolver{answers: map[string][]string{
		"public.example":        {"8.8.8.8"},
		"xn--bcher-kva.example": {"8.8.4.4"},
		"Upper.Example":         {"9.9.9.9"},
		"upper.example":         {"9.9.9.9"},
		// A second lookup of this name would answer cloud metadata.
		"once.example": {"1.1.1.1", "169.254.169.254"},
	}}
	client, egress, dialed := pinnedClient(t, resolver, func(*http.Request) (*url.URL, error) {
		if direct.Load() {
			return nil, nil
		}
		return proxyURL, nil
	}, refusing.Addr().String())
	get := func(target string) error {
		response, err := client.Get(target)
		if err == nil {
			_ = response.Body.Close()
		}
		return err
	}

	if err := get("https://public.example/"); err == nil || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Fatalf("pinned request = %v", err)
	}
	if line := <-lines; line != "CONNECT 8.8.8.8:443" {
		t.Fatalf("the proxy got %q", line)
	}
	direct.Store(true)
	if err := get("https://public.example/"); err == nil {
		t.Fatal("the direct request reached something")
	}
	if address := <-dialed; address != "8.8.8.8:443" {
		t.Fatalf("the direct request dialed %q", address)
	}
	select {
	case line := <-lines:
		t.Fatalf("a direct request went through the old tunnel: %q", line)
	default:
	}
	direct.Store(false)

	if err := get("https://bücher.example/"); err == nil || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Fatalf("pinned internationalized request = %v", err)
	}
	if line := <-lines; line != "CONNECT 8.8.4.4:443" {
		t.Fatalf("the proxy got %q for the internationalized host", line)
	}
	// An ASCII host keeps its case, as net/http dials it, so it still finds its tunnel.
	if err := get("https://Upper.Example/"); err == nil || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Fatalf("pinned mixed-case request = %v", err)
	}
	if line := <-lines; line != "CONNECT 9.9.9.9:443" {
		t.Fatalf("the proxy got %q for the mixed-case host", line)
	}

	// The guard's cache is cleared so a second lookup would really happen.
	egress.guard.mu.Lock()
	clear(egress.guard.names)
	egress.guard.mu.Unlock()
	if err := get("https://once.example/"); err == nil || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Fatalf("pinned request = %v", err)
	}
	if line := <-lines; line != "CONNECT 1.1.1.1:443" {
		t.Fatalf("the proxy got %q", line)
	}
	resolver.mu.Lock()
	calls := resolver.calls["once.example"]
	resolver.mu.Unlock()
	if calls != 1 {
		t.Fatalf("the pinned request looked its name up %d times, want once", calls)
	}
}

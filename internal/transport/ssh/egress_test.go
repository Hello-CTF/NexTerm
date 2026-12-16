package ssh

import (
	"context"
	"net"
	"strconv"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

func TestEgressPolicyOnTheSSHHost(t *testing.T) {
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		return ProbeReachability(ctx, Config{Host: host, Port: port, Dial: egress.Dialer(ctx, nil)}, 0)
	})
}

func TestEgressPolicyOnTheSSHProxy(t *testing.T) {
	for _, scheme := range []string{"http", "socks5"} {
		t.Run(scheme, func(t *testing.T) {
			// The proxy is dialed from the server; the host behind it is the proxy's to reach.
			netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
				return ProbeReachability(ctx, Config{
					Host: "8.8.8.8", Port: 22, Dial: egress.Dialer(ctx, nil),
					ProxyURL: scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port)),
				}, 0)
			})
		})
	}
}

func TestEgressPolicySkipsTheHopBehindAJumpHost(t *testing.T) {
	jump := newTestSSHServer(t, nil)
	target := newTestSSHServer(t, nil)
	switches := &netguardtest.Switches{}
	switches.ServerHost.Store(true)
	resolver := &netguardtest.Resolver{}
	// To the server, the target's name is cloud metadata; the jump host resolves it on its own.
	resolver.Set("localhost", "169.254.169.254")
	egress := netguardtest.New(switches, resolver)
	ctx := context.Background()

	auth := AuthConfig{Method: AuthPassword, Password: "secret"}
	jumpCfg := testClientConfig(t, jump, auth)
	jumpCfg.Dial = egress.Dialer(ctx, nil)
	targetCfg := testClientConfig(t, target, auth)
	targetCfg.Host = "localhost"
	targetCfg.Dial = egress.Dialer(ctx, nil)

	_, err := Connect(ctx, targetCfg)
	netguardtest.RequireRefused(t, err, "the name did not resolve or its address is not allowed")

	targetCfg.Jump = &jumpCfg
	client, err := Connect(ctx, targetCfg)
	if err != nil {
		t.Fatalf("the hop behind the jump host was restricted: %v", err)
	}
	_ = client.Close()

	// The jump host itself is dialed from the server.
	switches.ServerHost.Store(false)
	_, err = Connect(ctx, targetCfg)
	netguardtest.RequireRefused(t, err, "An administrator can allow connections to the server host")
}

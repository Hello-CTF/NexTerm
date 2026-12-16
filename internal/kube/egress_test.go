package kube

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

func TestEgressPolicyOnDirectAPIServers(t *testing.T) {
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		asset := Asset{ID: "cluster-1", Kind: AssetKind, Host: host, Port: port, AuthKind: AuthToken, Secret: fakeToken, Options: Options{InsecureSkipVerify: true}, Version: "1"}
		_, err := NewService(newResolver(asset), WithEgress(egress)).Info(ctx, "cluster-1", true)
		return err
	})
}

// Exec and port forwarding build their own transport from the rest config, which carries the policy's dialer.
func TestEgressPolicyOnAPIStreams(t *testing.T) {
	fake, _ := newPortForwardCluster(t)
	switches := &netguardtest.Switches{}
	service := NewService(newResolver(fake.asset()), WithEgress(netguardtest.New(switches, &netguardtest.Resolver{})))
	ctx := context.Background()
	_, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 80})
	netguardtest.RequireRefused(t, err, "An administrator can allow connections to the server host")
	switches.ServerHost.Store(true)
	conn, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 80})
	if err != nil {
		t.Fatalf("port forward with the server host allowed: %v", err)
	}
	_ = conn.Close()
}

func TestEgressPolicySkipsTheKubernetesJumpHost(t *testing.T) {
	fake := newFakeCluster(t)
	asset := fake.asset()
	asset.Options.ViaAssetID = "ssh-1"
	var tunneled atomic.Int32
	service := NewService(newResolver(asset),
		WithEgress(netguardtest.New(&netguardtest.Switches{}, &netguardtest.Resolver{})),
		WithDialerFactory(func(context.Context, string) (DialContextFunc, error) {
			return func(ctx context.Context, network, address string) (net.Conn, error) {
				tunneled.Add(1)
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}, nil
		}))
	if _, err := service.Info(context.Background(), "cluster-1", true); err != nil || tunneled.Load() == 0 {
		t.Fatalf("the jump host's connection was checked: %v", err)
	}
}

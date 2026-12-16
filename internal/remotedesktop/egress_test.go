package remotedesktop

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

func TestEgressPolicyOnDirectRemoteDesktops(t *testing.T) {
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		service := NewService(nil, WithEgress(egress))
		dial, err := service.dialFunc(ctx, Asset{Kind: "rdp", Host: host, Port: port}, Options{})
		if err != nil {
			return err
		}
		conn, err := dial(ctx)
		if err == nil {
			_ = conn.Close()
		}
		return err
	})
}

func TestEgressPolicySkipsTheRemoteDesktopJumpHost(t *testing.T) {
	egress := netguardtest.New(&netguardtest.Switches{}, &netguardtest.Resolver{})
	listener := netguardtest.Listen(t)
	var tunneled atomic.Int32
	service := NewService(nil, WithEgress(egress), WithDialerFactory(func(context.Context, string) (DialContextFunc, error) {
		return func(ctx context.Context, network, _ string) (net.Conn, error) {
			tunneled.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
		}, nil
	}))
	dial, err := service.dialFunc(context.Background(), Asset{Kind: "vnc", Host: "127.0.0.1", Port: 5900}, Options{ViaAssetID: "ssh-1"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := dial(context.Background())
	if err != nil || tunneled.Load() != 1 {
		t.Fatalf("the jump host's connection was checked: %v", err)
	}
	_ = conn.Close()
}

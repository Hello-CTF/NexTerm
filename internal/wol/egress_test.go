package wol

import (
	"context"
	"net"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

func TestEgressPolicyOnWakePacketsFromTheServer(t *testing.T) {
	switches := &netguardtest.Switches{}
	egress := netguardtest.New(switches, &netguardtest.Resolver{})
	user := ipc.WithRole(ipc.WithUserID(context.Background(), "u1"), "user")
	wake := func(target string) (*wakeFixture, error) {
		f := newWakeFixture(t, wakeAssetWith(target))
		f.svc.egress = egress
		_, err := f.svc.Wake(user, "a1")
		return f, err
	}
	// Private networks, and broadcasts on them, are allowed by default.
	for _, target := range []string{"255.255.255.255", "192.168.1.255", "10.0.0.9"} {
		if f, err := wake(target); err != nil || len(f.local) != 1 {
			t.Fatalf("%s: %v", target, err)
		}
	}
	switches.NoPrivate.Store(true)
	for _, target := range []string{"255.255.255.255", "192.168.1.255"} {
		f, err := wake(target)
		netguardtest.RequireRefused(t, err, "private network address")
		if len(f.local) != 0 || f.auditor.events[0].Payload["phase"] != "refused" {
			t.Fatalf("%s: a refused packet was sent or not audited", target)
		}
	}

	// A packet sent through a device leaves from the device and is not checked.
	f := newWakeFixture(t, Asset{ID: "a1", OwnerID: "u1", Kind: "ssh", OptionsJSON: `{"wakeMac":"AA:BB:CC:DD:EE:01","wakeBroadcast":"192.168.1.255","viaAssetId":"device/d1"}`})
	f.svc.egress = egress
	f.device = func(context.Context, string) (DialFunc, error) {
		return func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				buffer := make([]byte, PacketSize)
				_, _ = server.Read(buffer)
				_ = server.Close()
			}()
			return client, nil
		}, nil
	}
	if _, err := f.svc.Wake(user, "a1"); err != nil {
		t.Fatalf("the device route was checked: %v", err)
	}
}

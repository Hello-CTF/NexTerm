package db

import (
	"context"
	"net"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

// The drivers dial a database without a jump host through the policy, at connect time and on every reconnect of
// their pools; a local listener stands in for the server, so a permitted connection fails only its protocol.
func TestEgressPolicyOnDirectDatabaseConnections(t *testing.T) {
	for _, kind := range []string{"mysql", "postgres", "redis"} {
		t.Run(kind, func(t *testing.T) {
			netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
				service := NewService(nil, WithEgress(egress))
				value, database := uint16(port), "d"
				if kind == "redis" {
					database = "0"
				}
				connection, _, err := service.open(ctx, ConnectArgs{Inline: &InlineConnection{
					Kind: kind, Host: host, Port: &value, Username: "u", Password: "p", Database: database,
				}})
				if err == nil {
					_ = connection.Close()
				}
				return err
			})
		})
	}
}

func TestEgressPolicyRefusesAPostgresUnixSocket(t *testing.T) {
	egress := netguardtest.New(&netguardtest.Switches{}, &netguardtest.Resolver{})
	service := NewService(nil, WithEgress(egress))
	_, _, err := service.open(context.Background(), ConnectArgs{Inline: &InlineConnection{Kind: "postgres", Host: "/var/run/postgresql", Username: "u"}})
	netguardtest.RequireRefused(t, err, "is not allowed on this server")
}

func TestEgressPolicySkipsTheJumpHost(t *testing.T) {
	listener := netguardtest.Listen(t)
	switches := &netguardtest.Switches{}
	switches.NoPrivate.Store(true)
	egress := netguardtest.New(switches, &netguardtest.Resolver{})
	var tunneled atomic.Int32
	host, port := "127.0.0.1", listener.Port()
	service := NewService(
		AssetResolverFunc(func(context.Context, string) (Asset, error) {
			return Asset{Kind: "redis", Host: &host, Port: &port, OptionsJSON: `{"viaAssetId":"ssh-1"}`}, nil
		}),
		WithEgress(egress),
		WithDialerFactory(func(context.Context, string) (DialContextFunc, error) {
			return func(ctx context.Context, network, address string) (net.Conn, error) {
				tunneled.Add(1)
				if address != net.JoinHostPort(host, strconv.Itoa(port)) {
					t.Errorf("tunneled to %s", address)
				}
				return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
			}, nil
		}),
	)
	_, _, err := service.open(context.Background(), ConnectArgs{AssetID: "db-1"})
	if netguard.Refused(err) || tunneled.Load() == 0 {
		t.Fatalf("the jump host's connection was checked: %v, tunneled %d", err, tunneled.Load())
	}
}

package production

import (
	"context"
	"errors"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// allowServerHostEgress turns on the administrator's server host switch, for server-mode tests whose fakes listen on
// loopback.
func allowServerHostEgress(t *testing.T, production *Production) {
	t.Helper()
	if err := account.New(production.Services.Store.GORM()).SetEgressServerHostAllowed(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	production.Services.Egress.InvalidateSettings()
}

func TestEgressPolicyOnTelnet(t *testing.T) {
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		transport, err := connectTelnet(ctx, productionAssetOptions{Host: host, Port: port}, egress)
		if err == nil {
			_ = transport.Close()
		}
		return err
	})
}

func TestEgressPolicyOnReachabilityProbes(t *testing.T) {
	for _, kind := range []string{session.KindSSH, session.KindTelnet, session.KindRDP, "postgres"} {
		t.Run(kind, func(t *testing.T) {
			netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
				service := &terminalCommandService{egress: egress}
				return service.probeReachability(ctx, assetProbeTarget{kind: kind, options: productionAssetOptions{Host: host, Port: port}}, 0)
			})
		})
	}
}

func TestEgressPolicyOnThePortProbe(t *testing.T) {
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		service := &terminalCommandService{egress: egress}
		_, err := service.probeTCP(ctx, nil, sessionProbeRequest{Host: host, Port: port, TimeoutMS: 2000})
		return err
	})
}

func TestEgressPolicyOnTheSSHConnectorHops(t *testing.T) {
	switches := &netguardtest.Switches{}
	egress := netguardtest.New(switches, &netguardtest.Resolver{})
	connector := &productionConnector{multiUser: true, egress: egress}
	config, err := connector.sshConfig(context.Background(), productionAssetOptions{Host: "127.0.0.1", Port: 22, Username: "u", AuthKind: "password", Password: "p"}, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = config.Dial(context.Background(), "tcp", "127.0.0.1:22")
	netguardtest.RequireRefused(t, err, "An administrator can allow connections to the server host")
	desktop := &productionConnector{}
	config, err = desktop.sshConfig(context.Background(), productionAssetOptions{Host: "127.0.0.1", Port: 22, Username: "u", AuthKind: "password", Password: "p"}, 1, nil)
	if err != nil || config.Dial != nil {
		t.Fatalf("the desktop SSH config has a dial hook: %v", err)
	}
}

func TestEgressPolicyOnWinRMTargets(t *testing.T) {
	switches := &netguardtest.Switches{}
	egress := netguardtest.New(switches, &netguardtest.Resolver{})
	connector := &productionConnector{multiUser: true, egress: egress}
	ctx := context.Background()
	for _, options := range []productionAssetOptions{
		{Host: "127.0.0.1", Port: 5985},
		{Host: "8.8.8.8", Port: 5985, Proxy: "http://169.254.169.254:3128"},
		{Host: "8.8.8.8", Port: 5985, Auth: "kerberos", KerberosRealm: "corp.example.com", KerberosKDC: "8.8.4.4, [fe80::1]:88"},
	} {
		_, err := connector.connectWinRM(ctx, options)
		var appErr *ipc.Error
		if !netguard.Refused(err) || !errors.As(err, &appErr) || appErr.Code != ipc.CodeForbidden {
			t.Fatalf("WinRM %+v = %v, want a refusal", options, err)
		}
	}
	// The desktop builds the transport without a check.
	if _, err := (&productionConnector{}).connectWinRM(ctx, productionAssetOptions{Host: "127.0.0.1", Port: 5985}); err != nil {
		t.Fatal(err)
	}
}

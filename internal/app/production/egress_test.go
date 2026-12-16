package production

import (
	"context"
	"errors"
	"strings"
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
	netguardtest.RequireRefused(t, err, "is not allowed on this server")
	desktop := &productionConnector{}
	config, err = desktop.sshConfig(context.Background(), productionAssetOptions{Host: "127.0.0.1", Port: 22, Username: "u", AuthKind: "password", Password: "p"}, 1, nil)
	if err != nil || config.Dial != nil {
		t.Fatalf("the desktop SSH config has a dial hook: %v", err)
	}
}

// Every hop of a jump chain carries the policy; only the first one is dialed from this process.
func TestEgressPolicyOnTheFirstJumpHop(t *testing.T) {
	production := newHostKeyTestProduction(t)
	initConnectorTestVault(t, production)
	credID := createConnectorTestCredential(t, production, "hop-password", "secret")
	jumpAssetID := createConnectorTestAsset(t, production, "jump", "127.0.0.1", 22, "password", credID, "")
	// The fixture is a desktop; give its connector the policy a server with accounts assembles.
	connector := production.Services.sshConnector
	connector.egress = netguardtest.New(&netguardtest.Switches{}, &netguardtest.Resolver{})
	config, err := connector.sshConfig(context.Background(), productionAssetOptions{
		Host: "10.0.0.5", Port: 22, Username: "u", AuthKind: "password", Password: "p", JumpAssetID: jumpAssetID,
	}, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.Jump == nil || config.Jump.Dial == nil {
		t.Fatalf("the jump hop has no dial hook: %+v", config.Jump)
	}
	_, err = config.Jump.Dial(context.Background(), "tcp", "127.0.0.1:22")
	netguardtest.RequireRefused(t, err, "is not allowed on this server")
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
	// Kerberos KDCs are not looked up in DNS on a server, and the listed ones are handed over as checked addresses.
	// The method is read as the transport reads it, so its case and spacing do not skip the check.
	for _, auth := range []string{"kerberos", "Kerberos", " KERBEROS "} {
		_, err := connector.connectWinRM(ctx, productionAssetOptions{Host: "8.8.8.8", Port: 5985, Auth: auth, KerberosRealm: "corp.example.com"})
		var appErr *ipc.Error
		if !errors.As(err, &appErr) || appErr.Code != ipc.CodeBadParam || !strings.Contains(err.Error(), "must list its KDCs") {
			t.Fatalf("Kerberos %q without KDCs = %v, want a parameter error", auth, err)
		}
		_, err = connector.connectWinRM(ctx, productionAssetOptions{Host: "8.8.8.8", Port: 5985, Auth: auth, KerberosRealm: "corp.example.com", KerberosKDC: "169.254.169.254"})
		netguardtest.RequireRefused(t, err, "link-local or cloud metadata address")
		if connector.winRMKDCResolver(ctx, productionAssetOptions{Auth: auth, KerberosKDC: "8.8.4.4"}) == nil {
			t.Fatalf("Kerberos %q got no KDC resolver", auth)
		}
	}
	var err error
	resolver := &netguardtest.Resolver{}
	resolver.Set("kdc.corp.example.com", "8.8.4.4")
	named := &productionConnector{multiUser: true, egress: netguardtest.New(switches, resolver)}
	kdcs, err := named.checkWinRMTargets(ctx, productionAssetOptions{Host: "8.8.8.8", Auth: "kerberos", KerberosKDC: "kdc.corp.example.com, 8.8.8.8:750"})
	if err != nil || strings.Join(kdcs, ",") != "8.8.4.4:88,8.8.8.8:750" {
		t.Fatalf("KDCs = %v, %v", kdcs, err)
	}
	// The desktop builds the transport without a check.
	if _, err := (&productionConnector{}).connectWinRM(ctx, productionAssetOptions{Host: "127.0.0.1", Port: 5985}); err != nil {
		t.Fatal(err)
	}
}

// The Kerberos client gets its KDCs checked again before every ticket, for the account that connected and under the
// settings in force then, so a switch turned off since the connect applies to the next ticket.
func TestEgressPolicyOnEveryWinRMKerberosTicket(t *testing.T) {
	switches := &netguardtest.Switches{}
	resolver := &netguardtest.Resolver{}
	resolver.Set("kdc.corp.example.com", "8.8.4.4")
	connector := &productionConnector{multiUser: true, egress: netguardtest.New(switches, resolver)}
	options := productionAssetOptions{Host: "8.8.8.8", Auth: "kerberos", KerberosKDC: "kdc.corp.example.com, 10.0.0.5:750, [2001:4860:4860::8888]"}
	alice := ipc.WithRole(ipc.WithUserID(context.Background(), "alice"), "member")
	resolve := connector.winRMKDCResolver(alice, options)
	if resolve == nil {
		t.Fatal("a server builds no KDC resolver for Kerberos")
	}
	// The ticket exchange runs later, with a context that does not carry the account.
	kdcs, err := resolve(context.Background())
	if err != nil || strings.Join(kdcs, ",") != "8.8.4.4:88,10.0.0.5:750,[2001:4860:4860::8888]:88" {
		t.Fatalf("KDCs = %v, %v", kdcs, err)
	}
	if owner, _ := resolver.Owner("kdc.corp.example.com"); owner != "alice" {
		t.Fatalf("the KDC lookup counted against %q, want alice", owner)
	}
	switches.NoPrivate.Store(true)
	_, err = resolve(context.Background())
	netguardtest.RequireRefused(t, err, "private network")
	// The desktop, and WinRM without Kerberos, leave the KDCs to the transport.
	if (&productionConnector{}).winRMKDCResolver(alice, options) != nil || connector.winRMKDCResolver(alice, productionAssetOptions{Host: "8.8.8.8"}) != nil {
		t.Fatal("a KDC resolver was built where none applies")
	}
}

// The sync link is the one account-chosen URL the desktop dials that the outbound policy does not cover: on a server
// it cannot be set, so no sync client is ever built there.
func TestEgressSyncLinkIsDesktopOnly(t *testing.T) {
	production := newUpdateTestProduction(t, false, nil)
	response := dispatchHostKeyTest(t, production, "sync_link_set", `{"args":{"url":"http://169.254.169.254","username":"alice","password":"alice-pw-123"}}`)
	if response.OK || response.Error == nil || response.Error.Code != "unsupported" {
		t.Fatalf("sync_link_set on a server = %+v, want unsupported", response.Error)
	}
}

package production

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func mobileTestConfig(t *testing.T, goos, options string, authKind string) (bool, error) {
	t.Helper()
	database := newKnownHostOwnerTestDB(t)
	row := legacySSHAsset(t, database, "host", options, &authKind, nil, nil)
	resolved, err := database.AssetGetResolved(t.Context(), row.ID)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := productionAssetOptionsFromRow(resolved)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Password = "secret"
	config, err := (&productionConnector{database: database, goos: goos}).sshConfig(t.Context(), parsed, 1, []string{row.ID})
	return config.ForwardAgent, err
}

func TestPhoneRefusesSSHSettingsItCannotUse(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	for _, goos := range []string{"ios", "android"} {
		_, err := mobileTestConfig(t, goos, `{"agentSocket":"/tmp/agent.sock"}`, "agent")
		requireUnsupported(t, err, goos+" agent sign-in")
	}
	_, err := mobileTestConfig(t, "ios", `{"proxyCommand":"nc %h %p"}`, "password")
	requireUnsupported(t, err, "ios proxyCommand")
	// Android has a shell and nc.
	if _, err := mobileTestConfig(t, "android", `{"proxyCommand":"nc %h %p"}`, "password"); err != nil {
		t.Fatalf("android proxyCommand: %v", err)
	}
	requireUnsupported(t, mobileProxyCommandError("nc %h %p", "ios"), "ios reachability probe")
}

func TestPhoneConnectsWithoutAgentForwarding(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	options := `{"forwardAgent":true,"agentSocket":"/tmp/agent.sock"}`
	for _, goos := range []string{"ios", "android"} {
		forward, err := mobileTestConfig(t, goos, options, "password")
		if err != nil || forward {
			t.Fatalf("%s: forward = %v, err = %v", goos, forward, err)
		}
	}
	if forward, err := mobileTestConfig(t, "linux", options, "password"); err != nil || !forward {
		t.Fatalf("linux: forward = %v, err = %v", forward, err)
	}
}

func TestPhoneInventoryRefusesSourcesThatRunPrograms(t *testing.T) {
	service := newInventoryService(newKnownHostOwnerTestDB(t), nil, true, t.TempDir())
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	service.goos = "ios"
	for _, source := range []string{store.InventorySourceDockerContext, store.InventorySourceKubernetes} {
		_, _, err := service.discover(t.Context(), source, "")
		requireUnsupported(t, err, source)
	}
	_, err := service.execTarget(t.Context(), inventoryTargetExecRequest{
		OperationID: "11111111-1111-4111-8111-111111111111", Action: inventoryTargetActionExec, Kind: store.InventorySourceDockerContext,
		Target: map[string]any{"type": "context", "name": "remote", "dockerEndpoint": "ssh://ops@prod.example"}, Container: "web", Command: []string{"id"},
	})
	requireUnsupported(t, err, "target exec")
}

func TestPhoneRefusesLocalTerminals(t *testing.T) {
	_, err := (&productionConnector{goos: "ios"}).Connect(t.Context(), session.Asset{ID: "local", Kind: session.KindLocal}, 1)
	requireUnsupported(t, err, "local terminal")
}

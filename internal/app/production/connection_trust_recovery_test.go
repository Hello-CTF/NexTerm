//go:build darwin || linux

package production

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func TestStartupRecoverySkipsAChangedHost(t *testing.T) {
	server := newSSHConnectorServer(t, nil)
	production := newHostKeyTestProduction(t)
	initConnectorTestVault(t, production)
	credID := createConnectorTestCredential(t, production, "p", "secret")
	assetID := createConnectorTestAsset(t, production, "h", "127.0.0.1", server.port(), "password", credID, "")
	saveAutoStartRuleIPC(t, production, assetID, "r", freeSavedRuleProductionPort(t), 3306)
	ctx := context.Background()
	requireSavedRuleProductionResponse[forwardRecoverySettingsDTO](t, dispatchSavedRuleProduction(t, production, ctx, "forward_rule_recovery_settings_set", map[string]any{"enabled": true}))
	database := production.Services.Store

	known := func() bool {
		t.Helper()
		var value assetConnectionKnownDTO
		requireStoreTestResponse(t, dispatchHostKeyTest(t, production, "asset_connection_known", `{"assetId":"`+assetID+`"}`), &value)
		return value.Known
	}
	if outcome := recoverNowOutcomes(t, production)[assetID]; outcome.Skipped == "" || outcome.Unconfirmed != "h" || outcome.Error != "" || known() {
		t.Fatalf("recovery of a host nobody opened = %+v", outcome)
	}
	automatic := dispatchHostKeyTest(t, production, "session_connect", `{"args":{"assetId":"`+assetID+`","automatic":true}}`)
	if automatic.OK || automatic.Error.Code != ipc.CodeConnectionUnconfirmed {
		t.Fatalf("automatic connect to a host nobody opened = %+v", automatic)
	}

	// Connecting by hand writes the record from the settings the session used.
	pending := requireHostKeyPending(t, dispatchHostKeyTest(t, production, "session_connect", `{"args":{"assetId":"`+assetID+`"}}`), false)
	if known() {
		t.Fatal("a refused connect was recorded")
	}
	acceptHostKeyTest(t, production, pending)
	var info sessionInfoDTO
	requireStoreTestResponse(t, dispatchHostKeyTest(t, production, "session_connect", `{"args":{"assetId":"`+assetID+`"}}`), &info)
	if !known() {
		t.Fatal("a connect by hand was not recorded")
	}
	if err := production.Services.Sessions.Disconnect(info.ID); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(t.TempDir(), "ran")
	changeTestAsset(t, database, assetID, func(row *store.AssetRow) { row.OptionsJSON = `{"proxyCommand":"touch ` + marker + `"}` })
	if outcome := recoverNowOutcomes(t, production)[assetID]; outcome.Unconfirmed != "h" || known() {
		t.Errorf("recovery of a changed host = %+v", outcome)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("startup recovery ran the changed command")
	}
}

// The reason decides: somebody who chose the host now reaches it, work with nobody present does not.

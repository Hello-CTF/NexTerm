package production

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// confirmTestConnection records the asset as connected by hand with its present settings.
func confirmTestConnection(t *testing.T, database *store.Store, assetID string) {
	t.Helper()
	fingerprint, err := database.ConnectionFingerprint(context.Background(), assetID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.ConnectionConfirm(context.Background(), assetID, fingerprint); err != nil {
		t.Fatal(err)
	}
}

// changeTestAsset writes an asset the way a synced edit does.
func changeTestAsset(t *testing.T, database *store.Store, assetID string, edit func(*store.AssetRow)) {
	t.Helper()
	row, err := database.AssetGet(context.Background(), assetID)
	if err != nil {
		t.Fatal(err)
	}
	edit(&row)
	row.UpdatedAt++
	if _, err := database.AssetUpsert(context.Background(), row); err != nil {
		t.Fatal(err)
	}
}

func refusedUnconfirmed(err error) bool {
	_, unconfirmed := store.ConnectionUnconfirmedOf(err)
	return unconfirmed
}

func TestDialAssetStrictFollowsTheReason(t *testing.T) {
	ctx := context.Background()
	dials := &connectTransportLog{}
	services, database, _ := composeConnectRuntime(t, ctx, filepath.Join(t.TempDir(), "connect.db"), dials)
	host := "h.example"
	asset, err := database.AssetCreate(ctx, store.AssetInput{Kind: session.KindSSH, Name: "h", Host: &host})
	if err != nil {
		t.Fatal(err)
	}
	var unset connectReason
	if unset != connectUnattended || aiConnectReason(ctx) != connectByHand ||
		aiConnectReason(guard.WithUnattended(ctx)) != connectUnattended || aiConnectReason(guard.WithEventTriggered(ctx)) != connectUnattended {
		t.Fatal("reasons are mixed up")
	}
	if _, err := dialAssetStrict(ctx, services, "", asset.ID, unset); !refusedUnconfirmed(err) || dials.count() != 0 {
		t.Fatalf("unattended dial = %v after %d dials", err, dials.count())
	}
	if _, err := dialAssetStrict(ctx, services, "", asset.ID, connectByHand); err != nil || dials.count() != 1 {
		t.Fatalf("dial for a present user = %v after %d dials", err, dials.count())
	}
	if used := dials.asset(0); !used.ByHand || used.TargetFingerprint == "" {
		t.Errorf("dialed asset = %+v", used)
	}
	confirmTestConnection(t, database, asset.ID)
	if _, err := dialAssetStrict(ctx, services, "", asset.ID, connectUnattended); err != nil {
		t.Errorf("unattended dial of a confirmed host = %v", err)
	}
}

func TestAutomaticReconnectKeepsTheSettingsOfTheSession(t *testing.T) {
	server := newSSHConnectorServer(t, nil)
	production := newHostKeyTestProduction(t)
	initConnectorTestVault(t, production)
	credID := createConnectorTestCredential(t, production, "p", "secret")
	assetID := createConnectorTestAsset(t, production, "h", "127.0.0.1", server.port(), "password", credID, `{"autoAcceptUnknownHost":true}`)
	var info sessionInfoDTO
	requireStoreTestResponse(t, dispatchHostKeyTest(t, production, "session_connect", `{"args":{"assetId":"`+assetID+`"}}`), &info)
	marker := filepath.Join(t.TempDir(), "ran")
	changeTestAsset(t, production.Services.Store, assetID, func(row *store.AssetRow) { row.OptionsJSON = `{"proxyCommand":"touch ` + marker + `"}` })

	response := dispatchHostKeyTest(t, production, "session_reconnect", `{"sessionId":"`+info.ID+`","automatic":true}`)
	if !response.OK {
		t.Fatalf("automatic reconnect = %+v", response.Error)
	}
	waitTestSessionStatus(t, production, info.ID, session.StatusConnected)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the automatic reconnect ran the changed command")
	}
}

// The jump hosts are read on every dial, so the retry loop of a session must notice that one of them changed.
func TestReconnectRefusesAChangedJumpHost(t *testing.T) {
	jump, target := newSSHConnectorServer(t, nil), newSSHConnectorServer(t, nil)
	production := newHostKeyTestProduction(t)
	initConnectorTestVault(t, production)
	credID := createConnectorTestCredential(t, production, "p", "secret")
	jumpID := createConnectorTestAsset(t, production, "jump", "127.0.0.1", jump.port(), "password", credID, `{"autoAcceptUnknownHost":true}`)
	assetID := createConnectorTestAsset(t, production, "h", "127.0.0.1", target.port(), "password", credID, `{"autoAcceptUnknownHost":true,"jumpAssetId":"`+jumpID+`"}`)
	var info sessionInfoDTO
	requireStoreTestResponse(t, dispatchHostKeyTest(t, production, "session_connect", `{"args":{"assetId":"`+assetID+`"}}`), &info)
	marker := filepath.Join(t.TempDir(), "ran")
	changeTestAsset(t, production.Services.Store, jumpID, func(row *store.AssetRow) { row.OptionsJSON = `{"proxyCommand":"touch ` + marker + `"}` })

	_ = dispatchHostKeyTest(t, production, "session_reconnect", `{"sessionId":"`+info.ID+`","automatic":true}`)
	waitTestSessionStatus(t, production, info.ID, session.StatusFailed)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the reconnect ran the command of the changed jump host")
	}
}

func waitTestSessionStatus(t *testing.T, production *Production, sessionID string, want session.Status) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		current, err := production.Services.Sessions.Session(sessionID)
		if err != nil {
			t.Fatal(err)
		}
		status := current.Info().Status
		if status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session status = %s, want %s", status, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The marker of a scheduled or event run has to survive the whole tool path down to the dial.
func TestUnattendedTerminalConnectNeedsAKnownHost(t *testing.T) {
	ctx := context.Background()
	dials := &connectTransportLog{}
	services, database, assetID := composeConnectRuntime(t, ctx, filepath.Join(t.TempDir(), "connect.db"), dials)
	enableAiTerminalConnectOptIn(t, ctx, database)
	registry := services.Agent.ToolsRegistry()
	for name, run := range map[string]context.Context{"scheduled": guard.WithUnattended(ctx), "event": guard.WithEventTriggered(ctx)} {
		result := registry.Execute(run, "job-"+name, tools.Scope{}, connectCreateCall(assetID), nil)
		if result.OK || !strings.Contains(result.Text, "Nobody has connected") || dials.count() != 0 {
			t.Errorf("%s run = %+v after %d dials", name, result, dials.count())
		}
	}
	if err := database.ConnectionRequireTrustByID(ctx, assetID); !refusedUnconfirmed(err) {
		t.Errorf("a refused run left a record: %v", err)
	}
	if result := registry.Execute(ctx, "job-chat", tools.Scope{}, connectCreateCall(assetID), nil); !result.OK || dials.count() != 1 {
		t.Errorf("conversation = %+v after %d dials", result, dials.count())
	}
}

func TestBroadcastReconnectFollowsTheReason(t *testing.T) {
	fixture := newBroadcastGateFixture(t)
	fixture.service.hostKeys = newBroadcastFixtureHostKeys(t, fixture)
	if err := fixture.database.KnownHostAccept(fixture.ctx, "api.staging.example", 22, "ssh-ed25519", "SHA256:staging"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.SettingSet(fixture.ctx, BroadcastConnectOptInSettingKeyForUser(fixture.ctx), "true"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.manager.Disconnect(fixture.staging.sessionID); err != nil {
		t.Fatal(err)
	}
	before := fixture.connector.dials.Load()
	for _, run := range []context.Context{guard.WithUnattended(fixture.ctx), guard.WithEventTriggered(fixture.ctx)} {
		if _, err := fixture.service.connectDroppedBroadcastSession(run, fixture.staging.sessionID, fixture.staging.assetID); !refusedUnconfirmed(err) {
			t.Errorf("unattended broadcast = %v", err)
		}
	}
	if fixture.connector.dials.Load() != before {
		t.Error("an unattended broadcast dialed a host nobody opened here")
	}
	if _, err := fixture.service.connectDroppedBroadcastSession(fixture.ctx, fixture.staging.sessionID, fixture.staging.assetID); err != nil || fixture.connector.dials.Load() != before+1 {
		t.Errorf("broadcast by a person = %v", err)
	}
}

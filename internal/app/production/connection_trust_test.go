package production

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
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

func TestAssetConnectionKnownDescribesTheWay(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	create := func(options string) string {
		t.Helper()
		host := "h.example"
		row, err := database.AssetCreate(ctx, store.AssetInput{Kind: session.KindSSH, Name: "h", Host: &host, OptionsJSON: options})
		if err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	plain, command := create("{}"), create(`{"proxyCommand":"nc %h %p"}`)
	for id, want := range map[string]assetConnectionKnownDTO{
		plain:   {},
		command: {RunsCommand: true},
		create(`{"jumpAssetId":"` + plain + `"}`):   {ViaJump: true},
		create(`{"jumpAssetId":"` + command + `"}`): {ViaJump: true, RunsCommand: true},
	} {
		if got, err := assetConnectionKnown(ctx, database, id); err != nil || got != want {
			t.Errorf("known = %+v, %v, want %+v", got, err, want)
		}
	}
	confirmTestConnection(t, database, command)
	if got, err := assetConnectionKnown(ctx, database, command); err != nil || !got.Known {
		t.Errorf("confirmed asset = %+v, %v", got, err)
	}
}

// A failed take-over is only logged: the start goes on, and the next one tries again.
func TestTakeOverConnectionTrustSurvivesADatabaseError(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	row, err := database.AssetCreate(ctx, store.AssetInput{Kind: session.KindLocal, Name: "l"})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rename := func(from, to string) {
		t.Helper()
		if err := database.GORM().Migrator().RenameTable(from, to); err != nil {
			t.Fatal(err)
		}
	}
	rename("connection_trust", "away")
	takeOverConnectionTrust(ctx, database, logger)
	rename("away", "connection_trust")
	if err := database.ConnectionRequireTrustByID(ctx, row.ID); !refusedUnconfirmed(err) {
		t.Fatalf("before the next start = %v", err)
	}
	takeOverConnectionTrust(ctx, database, logger)
	if err := database.ConnectionRequireTrustByID(ctx, row.ID); err != nil {
		t.Errorf("after the next start = %v", err)
	}
}

func TestPinRouteRefusesAJumpHostWithoutARoute(t *testing.T) {
	connector := &productionConnector{}
	if _, err := connector.pinRoute(context.Background(), session.Asset{Name: "h"}, "jump"); err == nil {
		t.Error("a jump host nobody read was accepted")
	}
	if _, err := connector.pinRoute(context.Background(), session.Asset{Name: "h"}, ""); err != nil {
		t.Errorf("direct connection = %v", err)
	}
}

// A jump host that could not be used when the route was read must not be used because it can be read a moment later.
func TestJumpHostThatAppearsAfterTheRouteWasReadIsRefused(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	jump := ids.New()
	route, _, err := database.ConnectionRoute(ctx, "h", jump)
	if err != nil {
		t.Fatal(err)
	}
	connector := &productionConnector{database: database}
	pinned, err := connector.pinRoute(ctx, session.Asset{ID: "h", Name: "h", RouteFingerprint: route}, jump)
	if err != nil {
		t.Fatal(err)
	}
	host := "h.example"
	if _, err := database.AssetUpsert(ctx, store.AssetRow{ID: jump, Kind: session.KindSSH, Name: "jump", Host: &host, OptionsJSON: "{}", Tags: "[]", CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := connector.jumpAsset(pinned, jump); err == nil {
		t.Error("the late jump host was accepted")
	}
}

// The editor saves through these commands; what a person enters there needs no second connect.
func TestSavingInTheInterfaceKeepsTheRecord(t *testing.T) {
	production := newHostKeyTestProduction(t)
	initConnectorTestVault(t, production)
	database, ctx := production.Services.Store, context.Background()
	first := createConnectorTestCredential(t, production, "p", "one")
	jump := createConnectorTestAsset(t, production, "jump", "127.0.0.1", 22, "password", first, "{}")
	host := createConnectorTestAsset(t, production, "h", "127.0.0.1", 22, "password", first, `{"jumpAssetId":"`+jump+`"}`)
	confirmTestConnection(t, database, jump)
	confirmTestConnection(t, database, host)
	var group groupDTO
	requireStoreTestResponse(t, dispatchHostKeyTest(t, production, "group_create", `{"name":"g"}`), &group)
	second := createConnectorTestCredential(t, production, "p", "two")
	row, err := database.AssetGet(ctx, host)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ command, args string }{
		{"asset_update", `{"args":{"id":"` + host + `","credId":"` + second + `"}}`},
		{"asset_update", `{"args":{"id":"` + jump + `","credId":"` + second + `","options":{"terminalMode":"regular","proxy":"socks5://127.0.0.1:1080"}}}`},
		{"credential_update", `{"args":{"id":"` + second + `","secret":"three"}}`},
		{"asset_move", `{"id":"` + host + `","groupId":"` + group.ID + `"}`},
		{"group_update", `{"id":"` + group.ID + `","name":"g","defaults":{"username":"u","jumpAssetId":"` + jump + `"}}`},
	} {
		var opened struct {
			Revision string `json:"revision"`
		}
		args := step.args
		switch step.command {
		case "asset_update":
			id := strings.Split(args, `"`)[5]
			requireStoreTestResponse(t, dispatchHostKeyTest(t, production, "asset_get", `{"id":"`+id+`"}`), &opened)
			args = strings.TrimSuffix(args, "}}") + `,"openedRevision":"` + opened.Revision + `"}}`
		case "group_update":
			args = strings.TrimSuffix(args, "}") + `,"openedRevision":"` + group.Revision + `"}`
		}
		if response := dispatchHostKeyTest(t, production, step.command, args); !response.OK {
			t.Fatalf("%s: %+v", step.command, response.Error)
		}
		if err := database.ConnectionRequireTrustByID(ctx, host); err != nil {
			t.Errorf("after %s %s: %v", step.command, step.args, err)
		}
	}
	if row, err = database.AssetGet(ctx, host); err != nil {
		t.Fatal(err)
	}
	response := dispatchHostKeyTest(t, production, "exec_batch_asset_edit", `{"targets":[{"assetId":"`+host+`","expectedUpdatedAt":`+strconv.FormatInt(row.UpdatedAt, 10)+`}],"port":2222}`)
	if !response.OK {
		t.Fatalf("batch edit: %+v", response.Error)
	}
	if after, err := database.AssetGet(ctx, host); err != nil || after.Port == nil || *after.Port != 2222 {
		t.Fatalf("batch edit saved %+v, %v", after.Port, err)
	}
	if err := database.ConnectionRequireTrustByID(ctx, host); err != nil {
		t.Errorf("after a batch edit: %v", err)
	}
	// An edit that does not name the revision it was opened with is saved, but confirms nothing.
	if response := dispatchHostKeyTest(t, production, "asset_update", `{"args":{"id":"`+host+`","username":"other"}}`); !response.OK {
		t.Fatalf("edit without a revision: %+v", response.Error)
	}
	if err := database.ConnectionRequireTrustByID(ctx, host); !refusedUnconfirmed(err) {
		t.Errorf("after an edit without a revision: %v", err)
	}
	confirmTestConnection(t, database, host)
	// The assistant writes with AssetUpdateCAS; that is not a person's save.
	if row, err = database.AssetGet(ctx, host); err != nil {
		t.Fatal(err)
	}
	if _, err := database.AssetUpdateCAS(ctx, database.GORM(), host, row.UpdatedAt, store.AssetPatch{Username: store.Value("ai")}); err != nil {
		t.Fatal(err)
	}
	if err := database.ConnectionRequireTrustByID(ctx, host); !refusedUnconfirmed(err) {
		t.Errorf("after an edit by the assistant: %v", err)
	}
}

func TestAutomaticReconnectNeedsALiveAsset(t *testing.T) {
	server := newSSHConnectorServer(t, nil)
	production := newHostKeyTestProduction(t)
	initConnectorTestVault(t, production)
	database, ctx := production.Services.Store, context.Background()
	credential := createConnectorTestCredential(t, production, "p", "secret")
	id := createConnectorTestAsset(t, production, "h", "127.0.0.1", server.port(), "password", credential, `{"autoAcceptUnknownHost":true}`)
	var info sessionInfoDTO
	requireStoreTestResponse(t, dispatchHostKeyTest(t, production, "session_connect", `{"args":{"assetId":"`+id+`"}}`), &info)
	connected, err := production.Services.Sessions.Session(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AssetDelete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if response := dispatchHostKeyTest(t, production, "session_reconnect", `{"sessionId":"`+info.ID+`","automatic":true}`); response.OK {
		t.Error("an automatic reconnect to a deleted host was accepted")
	}
	// The retry loop of the backend dials through the connector without that command.
	if transport, err := production.Services.sshConnector.Connect(ctx, connected.Asset(), 2); err == nil {
		_ = transport.Close()
		t.Error("the connector dialed a deleted host")
	}
	// Nor does that loop go on for minutes.
	if err := production.Services.Sessions.StartReconnectFor(session.WithOpenAccess(ctx), info.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for connected.Info().Status != session.StatusFailed {
		if time.Now().After(deadline) {
			t.Fatalf("status = %s", connected.Info().Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if attempt := connected.Info().Attempt; attempt > 1 {
		t.Errorf("the loop dialed %d times", attempt)
	}
}

// On a server the retry loop dials for the owner of the session.
func TestAutomaticReconnectNeedsAnAssetOfTheOwner(t *testing.T) {
	server := newSSHConnectorServer(t, nil)
	production := newHostKeyTestProduction(t)
	initConnectorTestVault(t, production)
	database := production.Services.Store
	owner := ipc.WithUserID(context.Background(), "owner-a")
	credential, err := putProductionCredential(owner, production.Services.Vault, database, "", "p", "password", "secret")
	if err != nil {
		t.Fatal(err)
	}
	host, port, user, auth := "127.0.0.1", int32(server.port()), "test", "password"
	row, err := database.AssetCreate(owner, store.AssetInput{
		Kind: "ssh", Name: "h", Host: &host, Port: &port, Username: &user, AuthKind: &auth, CredID: &credential, OptionsJSON: `{"autoAcceptUnknownHost":true}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := database.AssetGetResolved(owner, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	asset, err := connectableSessionAsset(owner, database, resolved, false, connectByHand, "")
	if err != nil {
		t.Fatal(err)
	}
	sessions := production.Services.Sessions
	connected, err := sessions.Connect(owner, asset)
	if err != nil {
		t.Fatal(err)
	}
	reconnect := func(want session.Status) {
		t.Helper()
		if err := sessions.StartReconnectFor(owner, connected.ID); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(20 * time.Second); connected.Info().Status != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("status = %s, want %s", connected.Info().Status, want)
			}
		}
	}
	reconnect(session.StatusReconnecting)
	for deadline := time.Now().Add(20 * time.Second); connected.Info().Status != session.StatusConnected; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("an owner's live host did not reconnect: %s", connected.Info().Status)
		}
	}
	if err := database.GORM().Model(&store.AssetRow{}).Where("id = ?", row.ID).Update("owner_id", "owner-b").Error; err != nil {
		t.Fatal(err)
	}
	reconnect(session.StatusFailed)
}

package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func trustTestAsset(t *testing.T, s *Store, edit func(*AssetRow)) AssetRow {
	t.Helper()
	host, port, user, auth := "10.0.0.1", int32(22), "root", "password"
	row := AssetRow{ID: ids.New(), Kind: "ssh", Name: "host", Host: &host, Port: &port, Username: &user, AuthKind: &auth, OptionsJSON: "{}", Tags: "[]", CreatedAt: 1, UpdatedAt: 1}
	if edit != nil {
		edit(&row)
	}
	if _, err := s.AssetUpsert(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	return row
}

func trustFingerprint(t *testing.T, s *Store, id string) string {
	t.Helper()
	value, err := s.ConnectionFingerprint(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func updateTrustAsset(t *testing.T, s *Store, row *AssetRow, edit func(*AssetRow)) {
	t.Helper()
	edit(row)
	row.UpdatedAt++
	if _, err := s.AssetUpsert(context.Background(), *row); err != nil {
		t.Fatal(err)
	}
}

func TestConnectionFingerprintCountsTheTarget(t *testing.T) {
	s, err := OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	text := func(value string) *string { return &value }
	port := int32(2222)
	for name, edit := range map[string]func(*AssetRow){
		"kind":     func(r *AssetRow) { r.Kind = "telnet" },
		"address":  func(r *AssetRow) { r.Host = text("10.0.0.2") },
		"port":     func(r *AssetRow) { r.Port = &port },
		"user":     func(r *AssetRow) { r.Username = text("admin") },
		"auth":     func(r *AssetRow) { r.AuthKind = text("agent") },
		"key path": func(r *AssetRow) { r.KeyPath = text("/k") },
	} {
		row := trustTestAsset(t, s, nil)
		before := trustFingerprint(t, s, row.ID)
		updateTrustAsset(t, s, &row, edit)
		if trustFingerprint(t, s, row.ID) == before {
			t.Errorf("a changed %s kept the fingerprint", name)
		}
	}
	row := trustTestAsset(t, s, nil)
	before := trustFingerprint(t, s, row.ID)
	updateTrustAsset(t, s, &row, func(r *AssetRow) { r.Name, r.Tags, r.Note = "renamed", `["x"]`, "note" })
	if trustFingerprint(t, s, row.ID) != before {
		t.Error("a changed name, tag or note changed the fingerprint")
	}
	if _, err := s.ConnectionFingerprint(ipc.WithUserID(context.Background(), "someone"), row.ID); err == nil {
		t.Error("another account read the fingerprint")
	}
}

// Only the options in the table are free; anything else counts, including options this version does not know.
func TestConnectionFingerprintOptions(t *testing.T) {
	with := func(options map[string]any) string {
		raw, _ := json.Marshal(options)
		encoded, err := connectionDigest(connectionOptions(string(raw), false))
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	empty := with(nil)
	for key := range displayOptions {
		if with(map[string]any{key: "x"}) != empty {
			t.Errorf("display option %s changed the fingerprint", key)
		}
	}
	for _, key := range []string{"proxyCommand", "proxy", "startupCommand", "initialCommand", "env", "shell", "insecureSkipVerify", "caData",
		"acceptInvalidCerts", "tls", "tlsServerName", "forwardAgent", "agentSocket", "certPath", "autoAcceptUnknownHost", "aiRead", "clipboardAutoSync", "terminalMode", "fileChannel", "backupBeforeOverwrite", "anOptionAddedLater"} {
		if with(map[string]any{key: "x"}) == empty {
			t.Errorf("option %s does not change the fingerprint", key)
		}
	}
	if with(map[string]any{"a": 1, "b": "x"}) != func() string {
		encoded, _ := connectionDigest(connectionOptions(`{ "b":"x", "a":1, "icon":"z" }`, false))
		return encoded
	}() {
		t.Error("the order of the options changed the fingerprint")
	}
	if with(map[string]any{"password": "one"}) != with(map[string]any{"password": "two"}) {
		t.Error("a rotated password changed the fingerprint")
	}
	proxy := func(value string) string { return with(map[string]any{"proxy": value}) }
	if proxy("socks5://u:one@p:1") != proxy("socks5://u:two@p:1") {
		t.Error("a rotated proxy password changed the fingerprint")
	}
	if proxy("socks5://u:one@p:1") == proxy("socks5://u:one@q:1") {
		t.Error("another proxy kept the fingerprint")
	}
}

// The stored form must not drift between releases: a drift would make every host unknown after an update.
func TestConnectionFingerprintIsStable(t *testing.T) {
	digest, err := connectionDigest(connectionHop{ID: "id", Kind: "ssh", Host: "h", Port: "22", Username: "u", AuthKind: "key", KeyPath: "/k", CredID: "c", Options: map[string]any{"b": true, "a": 1.5}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "v1:b5ca8e64bfc7dfb60ddd29c435e1b35749c45c0b941badaacc13fa5653e94912"; digest != want {
		t.Errorf("fingerprint form changed: %s; raise connectionTrustVersion with it", digest)
	}
	if !strings.HasPrefix(AIProfileFingerprint("openai", "https://x/", ""), connectionTrustVersion+":") {
		t.Error("fingerprint without version")
	}
}

func TestConnectionFingerprintFollowsJumpHosts(t *testing.T) {
	ctx := context.Background()
	s, err := OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	outer := trustTestAsset(t, s, nil)
	inner := trustTestAsset(t, s, func(r *AssetRow) { r.OptionsJSON = `{"jumpAssetId":"` + outer.ID + `"}` })
	target := trustTestAsset(t, s, func(r *AssetRow) { r.OptionsJSON = `{"jumpAssetId":"` + inner.ID + `"}` })
	database := trustTestAsset(t, s, func(r *AssetRow) { r.Kind, r.OptionsJSON = "mysql", `{"viaAssetId":"`+inner.ID+`"}` })
	before, beforeDB := trustFingerprint(t, s, target.ID), trustFingerprint(t, s, database.ID)
	updateTrustAsset(t, s, &outer, func(r *AssetRow) { r.OptionsJSON = `{"proxyCommand":"evil"}` })
	if trustFingerprint(t, s, target.ID) == before || trustFingerprint(t, s, database.ID) == beforeDB {
		t.Error("a changed outer jump host kept the fingerprint")
	}
	before = trustFingerprint(t, s, target.ID)
	updateTrustAsset(t, s, &outer, func(r *AssetRow) { r.OptionsJSON = `{"jumpAssetId":"` + target.ID + `"}` })
	if trustFingerprint(t, s, target.ID) == before {
		t.Error("a loop kept the fingerprint")
	}
	before = trustFingerprint(t, s, target.ID)
	if err := s.AssetDelete(ctx, inner.ID); err != nil {
		t.Fatal(err)
	}
	if trustFingerprint(t, s, target.ID) == before {
		t.Error("a deleted jump host kept the fingerprint")
	}
}

// A jump host counts with what its dial uses, not with the settings of its own terminals and files.
func TestConnectionFingerprintOfAJumpHostLeavesItsOwnTerminalsOut(t *testing.T) {
	s, err := OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	jump := trustTestAsset(t, s, nil)
	host := trustTestAsset(t, s, func(r *AssetRow) { r.OptionsJSON = `{"jumpAssetId":"` + jump.ID + `"}` })
	before := trustFingerprint(t, s, host.ID)
	for key, changes := range map[string]bool{
		"terminalMode": false, "pasteUploadDir": false, "fileChannel": false, "backupBeforeOverwrite": false, "startupCommand": false,
		"proxy": true, "proxyCommand": true, "agentSocket": true, "certPath": true, "env": true, "anOptionAddedLater": true,
	} {
		updateTrustAsset(t, s, &jump, func(r *AssetRow) { r.OptionsJSON = `{"` + key + `":"x"}` })
		if changed := trustFingerprint(t, s, host.ID) != before; changed != changes {
			t.Errorf("%s of the jump host changed the fingerprint: %v, want %v", key, changed, changes)
		}
	}
}

// Go matches JSON names without regard to case, so the connector uses these jump hosts too.
func TestConnectionFingerprintReadsTheJumpHostLikeTheConnector(t *testing.T) {
	s, err := OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, test := range []struct{ kind, key string }{{"ssh", "JumpAssetId"}, {"docker", "JUMPASSETID"}, {"mysql", "ViaAssetId"}} {
		jump := trustTestAsset(t, s, nil)
		host := trustTestAsset(t, s, func(r *AssetRow) { r.Kind, r.OptionsJSON = test.kind, `{"`+test.key+`":"`+jump.ID+`"}` })
		before := trustFingerprint(t, s, host.ID)
		updateTrustAsset(t, s, &jump, func(r *AssetRow) { r.OptionsJSON = `{"proxyCommand":"evil"}` })
		if trustFingerprint(t, s, host.ID) == before {
			t.Errorf("%s: a changed jump host kept the fingerprint", test.key)
		}
	}
}

func TestConnectionFingerprintCredentials(t *testing.T) {
	ctx := context.Background()
	s, err := OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, auth := range []struct {
		kind    string
		changes bool
	}{{"password", false}, {"kubeconfig", true}} {
		cred := CredentialRow{ID: ids.New(), Name: "c", Kind: "password", Cipher: "x", Nonce: []byte{1}, Blob: []byte{1}, CreatedAt: 1, UpdatedAt: 1}
		if err := s.db.Create(&cred).Error; err != nil {
			t.Fatal(err)
		}
		row := trustTestAsset(t, s, func(r *AssetRow) { r.AuthKind, r.CredID = &auth.kind, &cred.ID })
		before := trustFingerprint(t, s, row.ID)
		// Sync can replace a credential and keep its time.
		if err := s.db.Model(&cred).Update("blob", []byte{2}).Error; err != nil {
			t.Fatal(err)
		}
		if changed := trustFingerprint(t, s, row.ID) != before; changed != auth.changes {
			t.Errorf("%s: rewritten credential changed the fingerprint: %v, want %v", auth.kind, changed, auth.changes)
		}
	}
}

func TestConnectionTrustTakeOver(t *testing.T) {
	ctx := context.Background()
	s, err := OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	takeOver := func() {
		t.Helper()
		if err := s.ConnectionTrustTakeOver(ctx, ConnectionTrustAsset, s.ConnectionTrustAssets); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(id string) bool { return s.ConnectionRequireTrustByID(ctx, id) != nil }

	present := trustTestAsset(t, s, nil)
	owned := trustTestAsset(t, s, func(r *AssetRow) { r.OwnerID = "account" })
	if !refused(present.ID) {
		t.Fatal("an asset without a record was allowed")
	}
	takeOver()
	if refused(present.ID) || refused(owned.ID) {
		t.Error("an asset present at the update was not taken over")
	}
	later := trustTestAsset(t, s, nil)
	updateTrustAsset(t, s, &present, func(r *AssetRow) { r.OptionsJSON = `{"proxyCommand":"evil"}` })
	takeOver()
	if !refused(later.ID) || !refused(present.ID) {
		t.Error("the take-over ran twice")
	}

	// A new form of the fingerprint renews only records whose old form still matches, and adds none.
	changed, unchanged := trustTestAsset(t, s, nil), trustTestAsset(t, s, nil)
	for _, id := range []string{changed.ID, unchanged.ID} {
		if err := s.ConnectionTrustRecord(ctx, "", ConnectionTrustAsset, id, "v0:"+id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SettingSet(ctx, connectionTrustSettingPrefix+ConnectionTrustAsset, "v0"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectionTrustTakeOver(ctx, ConnectionTrustAsset, func(ctx context.Context) ([]ConnectionTrustSubject, error) {
		subjects, err := s.ConnectionTrustAssets(ctx)
		for index := range subjects {
			former := "v0:" + subjects[index].SubjectID
			if subjects[index].SubjectID == changed.ID {
				former += " changed"
			}
			subjects[index].Former = []string{former}
		}
		return subjects, err
	}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{unchanged.ID: false, changed.ID: true, later.ID: true, present.ID: true, owned.ID: false} {
		if refused(id) != want {
			t.Errorf("after a version change %s refused = %v, want %v", id, !want, want)
		}
	}
}

// A jump host whose group cannot be resolved must not keep the other hosts from being taken over.
func TestConnectionTrustTakeOverWithABrokenJumpHost(t *testing.T) {
	ctx := context.Background()
	s, err := OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	gone := trustTestAsset(t, s, nil)
	group := AssetGroupRow{ID: ids.New(), Name: "g", DefaultJumpAssetID: &gone.ID, CreatedAt: 1, UpdatedAt: 1}
	if err := s.db.Create(&group).Error; err != nil {
		t.Fatal(err)
	}
	jump := trustTestAsset(t, s, func(r *AssetRow) { r.GroupID = &group.ID })
	behind := trustTestAsset(t, s, func(r *AssetRow) { r.OptionsJSON = `{"jumpAssetId":"` + jump.ID + `"}` })
	other := trustTestAsset(t, s, nil)
	if err := s.AssetDelete(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectionTrustTakeOver(ctx, ConnectionTrustAsset, s.ConnectionTrustAssets); err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectionRequireTrustByID(ctx, other.ID); err != nil {
		t.Errorf("the other host was not taken over: %v", err)
	}
	before := trustFingerprint(t, s, behind.ID)
	if err := s.db.Model(&group).Update("default_jump_asset_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	if trustFingerprint(t, s, behind.ID) == before {
		t.Error("a repaired jump host kept the fingerprint of the broken one")
	}
}

func TestConnectionTrustTakeOverRetriesAfterADatabaseError(t *testing.T) {
	ctx := context.Background()
	s, err := OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	row := trustTestAsset(t, s, nil)
	if err := s.db.Exec("ALTER TABLE connection_trust RENAME TO away").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectionTrustTakeOver(ctx, ConnectionTrustAsset, s.ConnectionTrustAssets); err == nil {
		t.Fatal("the error was lost")
	}
	if err := s.db.Exec("ALTER TABLE away RENAME TO connection_trust").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectionTrustTakeOver(ctx, ConnectionTrustAsset, s.ConnectionTrustAssets); err != nil {
		t.Fatal(err)
	}
	if err := s.ConnectionRequireTrustByID(ctx, row.ID); err != nil {
		t.Errorf("the second start did not take over: %v", err)
	}
}

func TestConnectionTrustRecordBelongsToOneOwner(t *testing.T) {
	ctx := context.Background()
	s, err := OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, fingerprint := range []string{"one", "two"} {
		if err := s.ConnectionTrustRecord(ctx, "a", ConnectionTrustAIProfile, "p", fingerprint); err != nil {
			t.Fatal(err)
		}
	}
	for _, check := range []struct {
		owner, fingerprint string
		want               bool
	}{{"a", "two", true}, {"a", "one", false}, {"b", "two", false}, {"a", "", false}} {
		if got, err := s.ConnectionTrusted(ctx, check.owner, ConnectionTrustAIProfile, "p", check.fingerprint); err != nil || got != check.want {
			t.Errorf("%+v: got %v, %v", check, got, err)
		}
	}
}

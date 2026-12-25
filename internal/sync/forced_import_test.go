package sync

import (
	"context"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type forcedImportWorld struct {
	t                                  *testing.T
	server                             *testSyncServer
	a, b                               *testDevice
	group, asset, cred, gone, snippet  string
	deletedGroup, deletedSnip, delCred string
}

// newForcedImportWorld has two devices with the same objects, all newer than the file of bundle.
func newForcedImportWorld(t *testing.T) *forcedImportWorld {
	ctx := context.Background()
	w := &forcedImportWorld{t: t, server: newTestSyncServer(t), a: newTestDevice(t), b: newTestDevice(t),
		group: ids.New(), asset: ids.New(), cred: ids.New(), gone: ids.New(), snippet: ids.New(),
		deletedGroup: ids.New(), deletedSnip: ids.New(), delCred: ids.New()}
	w.server.createUser(t, "alice", "alice-pw-123")
	putDeviceGroup(t, w.a, w.group, nil, "new", 500)
	putDeviceGroup(t, w.a, w.deletedGroup, nil, "new", 500)
	for _, id := range []string{w.cred, w.gone, w.delCred} {
		putDeviceCredential(t, w.a, id, "new", "new-secret", 500)
	}
	putDeviceAsset(t, w.a, store.AssetRow{ID: w.asset, Kind: "ssh", Name: "new", OptionsJSON: "{}", CreatedAt: 1, UpdatedAt: 500})
	putDeviceSnippet(t, w.a, w.deletedSnip, "new", "true", 500)
	putDeviceSnippet(t, w.a, w.snippet, "new", "true", 500)
	w.sync(w.a, w.b)
	if err := w.a.db.GroupDelete(ctx, w.deletedGroup); err != nil {
		t.Fatal(err)
	}
	if err := w.a.db.SnippetDelete(ctx, w.deletedSnip); err != nil {
		t.Fatal(err)
	}
	if err := w.a.db.CredentialDelete(ctx, w.delCred); err != nil {
		t.Fatal(err)
	}
	w.sync(w.a, w.b)
	return w
}

func (w *forcedImportWorld) sync(devices ...*testDevice) {
	w.t.Helper()
	for _, device := range devices {
		syncDevice(w.t, device, w.server, "alice", "alice-pw-123")
	}
}

func (w *forcedImportWorld) load(force bool) ImportReport {
	w.t.Helper()
	report, err := New(w.a.db, w.a.vault).ImportBundle(context.Background(), ImportBundleRequest{Force: force, Bundle: SyncBundle{
		Protocol: BundleProtocolVersion,
		Groups:   []SyncBundleGroup{{ID: w.group, Name: "file", CreatedAt: 1, UpdatedAt: 300}, {ID: w.deletedGroup, Name: "file", CreatedAt: 1, UpdatedAt: 300}},
		Assets:   []SyncBundleAsset{{ID: w.asset, Kind: "ssh", Name: "file", CreatedAt: 1, UpdatedAt: 300, CredID: &w.cred}},
		Creds: []SyncBundleCredential{{ID: w.cred, Name: "file", Kind: "password", Secret: "file-secret", UpdatedAt: 300},
			{ID: w.delCred, Name: "file", Kind: "password", Secret: "file-secret", UpdatedAt: 300}},
		CredTombstones: []SyncCredentialTombstone{{ID: w.gone, DeletedAt: 300}},
		Snippets:       []SyncBundleSnippet{{ID: w.snippet, Name: "file", Body: "true", CreatedAt: 1, UpdatedAt: 300}, {ID: w.deletedSnip, Name: "file", Body: "true", CreatedAt: 1, UpdatedAt: 300}},
	}})
	if err != nil {
		w.t.Fatal(err)
	}
	return report
}

func (w *forcedImportWorld) state(device *testDevice) string {
	w.t.Helper()
	ctx := context.Background()
	objects, err := device.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), "")
	if err != nil {
		w.t.Fatal(err)
	}
	parts := []string{}
	for _, id := range []string{w.group, w.deletedGroup, w.asset, w.cred, w.delCred, w.gone, w.snippet, w.deletedSnip} {
		name := compareName(id, objects[id].kind, objects[id].plaintext)
		if objects[id].kind == KindTombstone {
			name = "deleted"
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, " ")
}

func TestForcedImportOfOlderVersionsStays(t *testing.T) {
	w := newForcedImportWorld(t)
	w.load(true)
	w.sync(w.a, w.b, w.a, w.b)
	const want = "file file file file file deleted file file"
	for index, device := range []*testDevice{w.a, w.b} {
		if got := w.state(device); got != want {
			t.Errorf("device %d holds %q, want %q", index, got, want)
		}
	}
	for _, device := range []*testDevice{w.a, w.b, w.a, w.b} {
		if report := syncDevice(t, device, w.server, "alice", "alice-pw-123"); report.Pushed != 0 {
			t.Fatalf("still pushed %d", report.Pushed)
		}
	}
}

// The file has the snippet without its steps. The commands are the same, so only a marker takes the steps away elsewhere.
func TestForcedImportTakesStepsAway(t *testing.T) {
	ctx := context.Background()
	w := newForcedImportWorld(t)
	steps := []store.SnippetStep{{ID: "a", Name: "one", Command: "ls"}, {ID: "b", Name: "two", Command: "id"}}
	row, err := w.a.db.SnippetCreateContent(ctx, "steps", store.SnippetContent{Steps: steps}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.sync(w.a, w.b)
	if _, err := New(w.a.db, w.a.vault).ImportBundle(ctx, ImportBundleRequest{Force: true, Bundle: SyncBundle{Protocol: BundleProtocolVersion,
		Snippets: []SyncBundleSnippet{{ID: row.ID, Name: "steps", Body: row.Body, CreatedAt: 1, UpdatedAt: 300}}}}); err != nil {
		t.Fatal(err)
	}
	w.sync(w.a, w.b, w.a, w.b)
	for index, device := range []*testDevice{w.a, w.b} {
		if got, err := device.db.SnippetGet(ctx, row.ID); err != nil || got.Steps != "" {
			t.Errorf("device %d: steps %q, %v", index, got.Steps, err)
		}
	}
}

func TestOrdinaryImportKeepsTheTimeOfTheFile(t *testing.T) {
	ctx := context.Background()
	w := newForcedImportWorld(t)
	device := newTestDevice(t)
	w.a = device
	w.load(false)
	if row, err := device.db.AssetGet(ctx, w.asset); err != nil || row.UpdatedAt != 300 {
		t.Errorf("host dated %d, %v", row.UpdatedAt, err)
	}
	if row, err := device.db.GroupGet(ctx, w.group); err != nil || row.UpdatedAt != 300 {
		t.Errorf("group dated %d, %v", row.UpdatedAt, err)
	}
	if row, err := device.db.CredentialGetRow(ctx, w.cred); err != nil || row.UpdatedAt != 300 {
		t.Errorf("credential dated %d, %v", row.UpdatedAt, err)
	}
	if row, err := device.db.SnippetGet(ctx, w.snippet); err != nil || row.UpdatedAt != 300 {
		t.Errorf("snippet dated %d, %v", row.UpdatedAt, err)
	}
}

func TestImportNamesTheMissingGroupAndWhatRefersToIt(t *testing.T) {
	device := newTestDevice(t)
	missing, group, snippet := ids.New(), ids.New(), ids.New()
	report, err := New(device.db, device.vault).ImportBundle(context.Background(), ImportBundleRequest{Bundle: SyncBundle{
		Protocol: BundleProtocolVersion,
		Groups:   []SyncBundleGroup{{ID: group, Name: "group", ParentID: &missing, CreatedAt: 1, UpdatedAt: 1}},
		Snippets: []SyncBundleSnippet{{ID: snippet, Name: "snippet", Body: "true", GroupID: &missing, CreatedAt: 1, UpdatedAt: 1}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(report.Warnings, "\n")
	for _, want := range []string{"parent " + missing + " of group " + group, "Group " + missing + " referenced by snippet " + snippet} {
		if !strings.Contains(text, want) {
			t.Errorf("warnings %q lack %q", text, want)
		}
	}
}

// A file without credentials says nothing about the default credential and jump host of a group.
func TestImportKeepsTheDefaultsThatTheFileLeftOut(t *testing.T) {
	ctx := context.Background()
	user, kind := "root", "password"
	for _, test := range []struct {
		name          string
		force, marked bool
		at            int64
		kept          bool
	}{
		{"an old file by force", true, false, 300, true},
		{"a newer file with the mark", false, true, 900, true},
		{"a newer old file", false, false, 900, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newForcedImportWorld(t)
			if err := w.a.db.GORM().Table("asset_group").Where("id = ?", w.group).Updates(map[string]any{
				"default_username": user, "default_auth_kind": kind, "default_cred_id": w.cred, "default_jump_asset_id": w.asset, "updated_at": 600}).Error; err != nil {
				t.Fatal(err)
			}
			w.sync(w.a, w.b)
			if _, err := New(w.a.db, w.a.vault).ImportBundle(ctx, ImportBundleRequest{Force: test.force, Bundle: SyncBundle{Protocol: BundleProtocolVersion,
				Groups: []SyncBundleGroup{{ID: w.group, Name: "file", CreatedAt: 1, UpdatedAt: test.at, DefaultUsername: &user, DefaultAuthKind: &kind,
					DefaultCredOmitted: test.marked, DefaultJumpAssetOmitted: test.marked}}}}); err != nil {
				t.Fatal(err)
			}
			w.sync(w.a, w.b)
			for index, device := range []*testDevice{w.a, w.b} {
				row, err := device.db.GroupGet(ctx, w.group)
				if err != nil || row.Name != "file" || (row.DefaultCredID != nil) != test.kept || (row.DefaultJumpAssetID != nil) != test.kept {
					t.Errorf("device %d: %+v, %v", index, row, err)
				}
			}
		})
	}
}

func TestExportMarksTheDefaultsItLeavesOut(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	cred, jump, host, group := ids.New(), ids.New(), ids.New(), ids.New()
	putDeviceCredential(t, device, cred, "credential", "secret", 100)
	putDeviceAsset(t, device, store.AssetRow{ID: jump, Kind: "ssh", Name: "jump", OptionsJSON: "{}", CreatedAt: 1, UpdatedAt: 100})
	putDeviceGroup(t, device, group, nil, "group", 100)
	putDeviceAsset(t, device, store.AssetRow{ID: host, GroupID: &group, Kind: "ssh", Name: "host", OptionsJSON: "{}", CreatedAt: 1, UpdatedAt: 100})
	if err := device.db.GORM().Table("asset_group").Where("id = ?", group).Updates(map[string]any{"default_cred_id": cred, "default_jump_asset_id": jump}).Error; err != nil {
		t.Fatal(err)
	}
	for _, all := range []bool{false, true} {
		assets := []string{host}
		if all {
			assets = append(assets, jump)
		}
		bundle, err := New(device.db, device.vault).ExportBundle(ctx, ExportBundleRequest{AssetIDs: assets, WithCreds: all})
		if err != nil {
			t.Fatal(err)
		}
		got := bundle.Groups[0]
		if got.DefaultCredOmitted == all || got.DefaultJumpAssetOmitted == all || (got.DefaultCredID != nil) != all || (got.DefaultJumpAssetID != nil) != all {
			t.Errorf("everything exported %v: %+v", all, got)
		}
	}
}

// What the file does not change keeps its time: it is not sent, and an edit of another device that did not arrive yet
// is not undone.
func TestForcedImportOfTheSameContentChangesNothing(t *testing.T) {
	ctx := context.Background()
	w := newForcedImportWorld(t)
	parent := ids.New()
	putDeviceGroup(t, w.a, parent, nil, "parent", 500)
	putDeviceGroup(t, w.a, w.group, &parent, "new", 550)
	putDeviceAsset(t, w.a, store.AssetRow{ID: w.asset, GroupID: &w.group, Kind: "ssh", Name: "new", CredID: &w.cred, OptionsJSON: `{"encoding":"utf-8"}`, Tags: "a, b", CreatedAt: 1, UpdatedAt: 550})
	if _, err := w.a.db.SnippetCreateContent(ctx, "steps", store.SnippetContent{Description: "d", Steps: []store.SnippetStep{{ID: "a", Name: "one", Command: "ls"}, {ID: "b", Name: "two", Command: "id"}}}, &w.group, 0); err != nil {
		t.Fatal(err)
	}
	w.sync(w.a, w.b)
	service := New(w.a.db, w.a.vault)
	bundle, err := service.ExportBundle(ctx, ExportBundleRequest{AssetIDs: []string{w.asset}, WithCreds: true})
	if err != nil {
		t.Fatal(err)
	}
	putDeviceGroup(t, w.b, w.group, &parent, "edit on b", 600)
	w.sync(w.b)
	report, err := service.ImportBundle(ctx, ImportBundleRequest{Force: true, Bundle: bundle})
	if err != nil || len(report.Warnings) != 0 || report.Conflicts != 0 {
		t.Fatalf("%+v, %v", report, err)
	}
	if report := syncDevice(t, w.a, w.server, "alice", "alice-pw-123"); report.Pushed != 0 {
		t.Errorf("pushed %d unchanged objects", report.Pushed)
	}
	w.sync(w.b)
	for index, device := range []*testDevice{w.a, w.b} {
		if row, err := device.db.GroupGet(ctx, w.group); err != nil || row.Name != "edit on b" {
			t.Errorf("device %d has %q, %v", index, row.Name, err)
		}
	}
}

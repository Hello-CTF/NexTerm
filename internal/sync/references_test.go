package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm/clause"
)

// referenceWorld has many hosts and snippets that share a group and a credential. Many, because a lost reference used
// to win or lose by the hash of the object.
type referenceWorld struct {
	server            *testSyncServer
	author            *testDevice
	group, credential string
	hosts, snippets   []string
	keyless           map[string]bool // the hosts without a credential
}

const referenceCount = 12

func newReferenceWorld(t *testing.T) *referenceWorld {
	t.Helper()
	w := &referenceWorld{server: newTestSyncServer(t), author: newTestDevice(t), group: ids.New(), credential: ids.New(), keyless: map[string]bool{}}
	w.server.createUser(t, "alice", "alice-pw-123")
	return w
}

func (w *referenceWorld) fill(t *testing.T) {
	t.Helper()
	putDeviceGroup(t, w.author, w.group, nil, "servers", 100)
	putDeviceCredential(t, w.author, w.credential, "root", "s3cret", 100)
	for index := range referenceCount {
		host, snippet := ids.New(), ids.New()
		credential := &w.credential
		if index%2 == 1 { // only the group can be missing
			credential = nil
			w.keyless[host] = true
		}
		putDeviceAsset(t, w.author, store.AssetRow{ID: host, GroupID: &w.group, CredID: credential, Kind: "ssh", Name: fmt.Sprint("host ", index), CreatedAt: 100, UpdatedAt: 100})
		putDeviceSnippet(t, w.author, snippet, fmt.Sprint("snippet ", index), "uptime", 100)
		if err := w.author.db.GORM().Model(&store.SnippetRow{}).Where("id = ?", snippet).UpdateColumn("group_id", w.group).Error; err != nil {
			t.Fatal(err)
		}
		w.hosts, w.snippets = append(w.hosts, host), append(w.snippets, snippet)
	}
}

func (w *referenceWorld) sync(t *testing.T, device *testDevice) SyncReport {
	t.Helper()
	return syncDevice(t, device, w.server, "alice", "alice-pw-123")
}

func (w *referenceWorld) blobs(t *testing.T) map[string]string {
	t.Helper()
	var rows []store.UserSyncObject
	if err := w.server.db.GORM().Where("id IN ?", append(append([]string{}, w.hosts...), w.snippets...)).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	blobs := map[string]string{}
	for _, row := range rows {
		blobs[row.ID] = string(row.Blob)
	}
	return blobs
}

// stripped returns how many hosts and snippets lack a reference on the device and on the server.
func (w *referenceWorld) stripped(t *testing.T, device *testDevice) (local, remote int) {
	t.Helper()
	ctx := context.Background()
	lost := func(want string, got *string) bool { return got == nil || *got != want }
	for _, id := range w.hosts {
		if row, err := device.db.AssetGet(ctx, id); err != nil {
			t.Fatal(err)
		} else if lost(w.group, row.GroupID) || !w.keyless[id] && lost(w.credential, row.CredID) {
			local++
		}
	}
	for _, id := range w.snippets {
		if row, err := device.db.SnippetGet(ctx, id); err != nil {
			t.Fatal(err)
		} else if lost(w.group, row.GroupID) {
			local++
		}
	}
	dek := mustDEK(t, w.server, "alice", "alice-pw-123")
	for id, blob := range w.blobs(t) {
		kind, plaintext, err := tryOpenObject(dek, []byte(blob), id)
		if err != nil {
			t.Fatal(err)
		}
		var object struct {
			GroupID *string `json:"groupId"`
			CredID  *string `json:"credId"`
		}
		if err := json.Unmarshal(plaintext, &object); err != nil {
			t.Fatal(err)
		}
		if lost(w.group, object.GroupID) || kind == KindAsset && !w.keyless[id] && lost(w.credential, object.CredID) {
			remote++
		}
	}
	return local, remote
}

func (w *referenceWorld) intact(t *testing.T, devices ...*testDevice) {
	t.Helper()
	for index, device := range devices {
		if local, remote := w.stripped(t, device); local != 0 || remote != 0 {
			t.Fatalf("device %d: %d of %d objects lost a reference there, %d on the server", index, local, 2*referenceCount, remote)
		}
	}
}

// strip does what a 2.0.x device does when hosts arrive before their group: it drops the reference and keeps the time
// of the last change, so the next round pushes that form.
func (w *referenceWorld) strip(t *testing.T, device *testDevice) {
	t.Helper()
	for _, statement := range []string{
		"UPDATE asset SET group_id = NULL, cred_id = NULL, pending_group_id = NULL, pending_cred_id = NULL WHERE builtin = 0",
		"UPDATE snippet SET group_id = NULL, pending_group_id = NULL",
		"UPDATE asset_group SET parent_id = NULL, default_cred_id = NULL, pending_parent_id = NULL, pending_default_cred_id = NULL",
	} {
		if err := device.db.GORM().Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// stripAndPush is a round of v2.0.0 after it stored objects without their references: it calls that round complete and
// pushes what it has.
func (w *referenceWorld) stripAndPush(t *testing.T, device *testDevice, more ...string) {
	t.Helper()
	w.strip(t, device)
	var rows []store.UserSyncObject
	if err := w.server.db.GORM().Where("id IN ?", append(append(more, w.hosts...), w.snippets...)).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := device.engine.syncStatePut(context.Background(), row.UserID, row.ID, nil, hashBlob(row.Blob), nil); err != nil {
			t.Fatal(err)
		}
	}
	w.sync(t, device)
}

// A group and a credential that were changed after the hosts reach a new device behind them.
func TestReferencesSurviveTheOrderOfArrival(t *testing.T) {
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	putDeviceGroup(t, w.author, w.group, nil, "renamed", 200)
	putDeviceCredential(t, w.author, w.credential, "renamed", "s3cret", 200)
	w.sync(t, w.author)
	before := w.blobs(t)

	device, other := newTestDevice(t), newTestDevice(t)
	w.sync(t, device)
	w.intact(t, device)
	for id, blob := range w.blobs(t) {
		if blob != before[id] {
			t.Fatalf("the new device pushed %s", id)
		}
	}
	w.sync(t, w.author)
	w.sync(t, other)
	w.intact(t, w.author, device, other)
	for _, device := range []*testDevice{w.author, device, other} {
		requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
	}
}

// The group and the credential arrive rounds later, after a restart. Until then nothing stripped goes to the server.
func TestReferencesSurviveARestartBeforeTheTargetArrives(t *testing.T) {
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	// The server as it is while the author is still sending: without the group and the credential.
	var held []store.UserSyncObject
	targets := []string{w.group, w.credential}
	if err := w.server.db.GORM().Where("id IN ?", targets).Find(&held).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.server.db.GORM().Where("id IN ?", targets).Delete(&store.UserSyncObject{}).Error; err != nil {
		t.Fatal(err)
	}
	before := w.blobs(t)
	device := newTestDevice(t)
	for range 3 {
		if report := w.sync(t, device); report.Pushed != 0 {
			t.Fatalf("pushed while a target is missing: %+v", report)
		}
		device.engine = NewEngine(device.db, device.vault, nil)
	}
	for id, blob := range w.blobs(t) {
		if blob != before[id] {
			t.Fatalf("%s was replaced while its group was missing", id)
		}
	}
	if local, _ := w.stripped(t, device); local != 2*referenceCount {
		t.Fatalf("%d objects are stripped, the test expects all", local)
	}
	if err := w.server.db.GORM().Create(&held).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(t, device)
	w.intact(t, device)
	requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
}

// A device of an older release drops the references and pushes that form with the time of the original. A device that
// holds the complete form keeps it and gives it back with a newer time, which the older device takes.
func TestReferencesAreNotTakenFromAStrippedEcho(t *testing.T) {
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	old := newTestDevice(t)
	w.sync(t, old)
	w.strip(t, old)
	w.sync(t, old)
	if _, remote := w.stripped(t, old); remote != 2*referenceCount {
		t.Fatalf("%d objects are stripped on the server, the test expects all", remote)
	}
	w.sync(t, w.author)
	w.intact(t, w.author)
	w.sync(t, old)
	w.intact(t, w.author, old)
	requireSettled(t, w.server, w.author, old)
	w.intact(t, w.author, old)
}

// An older release stored objects without their references and was updated before its next round. It takes the complete
// form back, whatever the hash of the two says, and does not push its own.
func TestReferencesStrippedByAnOlderReleaseComeBackAfterTheUpdate(t *testing.T) {
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	before, device := w.blobs(t), newTestDevice(t)
	w.sync(t, device)
	w.strip(t, device)
	// v2.0.0 records no such object as synced, but calls the round complete. Its cursor lacks the ignored objects, which
	// is why the next round lists everything once more.
	var state store.SyncState
	if err := device.db.GORM().First(&state).Error; err != nil {
		t.Fatal(err)
	}
	cursor, err := device.engine.loadCursor(context.Background(), state.UserID)
	if err != nil || cursor.ReconciledFor == "" {
		t.Fatalf("the test expects a complete round: %+v, %v", cursor, err)
	}
	cursor.Ignored = nil
	if err := device.engine.saveCursor(context.Background(), state.UserID, cursor); err != nil {
		t.Fatal(err)
	}
	if err := device.db.GORM().Where("object_id IN ?", append(append([]string{}, w.hosts...), w.snippets...)).Delete(&store.SyncState{}).Error; err != nil {
		t.Fatal(err)
	}
	if local, _ := w.stripped(t, device); local != 2*referenceCount {
		t.Fatalf("%d objects are stripped, the test expects all", local)
	}
	w.sync(t, device)
	w.intact(t, device)
	for id, blob := range w.blobs(t) {
		if blob != before[id] {
			t.Fatalf("the updated device pushed %s", id)
		}
	}
	requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
}

// Removing a reference and deleting its target stay possible.
func TestReferencesCanBeRemoved(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	device := newTestDevice(t)
	w.sync(t, device)

	if err := device.db.GORM().Model(&store.AssetRow{}).Where("id = ?", w.hosts[0]).UpdateColumns(map[string]any{"group_id": nil, "updated_at": 101}).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(t, device)
	w.sync(t, w.author)
	if row, err := w.author.db.AssetGet(ctx, w.hosts[0]); err != nil || row.GroupID != nil {
		t.Fatalf("the group was not removed: %+v, %v", row.GroupID, err)
	}

	// A host edited elsewhere before that deletion reached it still names the group.
	if err := device.db.GroupDeleteAt(ctx, w.group, 300); err != nil {
		t.Fatal(err)
	}
	late := newTestDevice(t)
	w.sync(t, late)
	if err := late.db.GORM().Model(&store.AssetRow{}).Where("id = ?", w.hosts[1]).UpdateColumns(map[string]any{"name": "late", "updated_at": 299}).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(t, late)
	w.sync(t, device)
	requireSettled(t, w.server, w.author, device, late)
	for _, device := range []*testDevice{w.author, device, late} {
		for _, id := range w.hosts {
			if row, err := device.db.AssetGet(ctx, id); err != nil || row.GroupID != nil {
				t.Fatalf("%s still has the deleted group: %+v, %v", id, row.GroupID, err)
			}
		}
		for _, id := range w.snippets {
			if row, err := device.db.SnippetGet(ctx, id); err != nil || row.GroupID != nil {
				t.Fatalf("%s still has the deleted group: %+v, %v", id, row.GroupID, err)
			}
		}
		requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
	}
}

// The connection breaks after any number of pulled objects and the app starts again: what arrived without its group or
// credential so far is completed later, and the server keeps the complete objects.
func TestReferencesSurviveAnInterruptedPull(t *testing.T) {
	previous := maxPullBytes
	maxPullBytes = 1 // one object per page
	defer func() { maxPullBytes = previous }()
	w := newReferenceWorld(t)
	var left atomic.Int64
	left.Store(1 << 30)
	next := w.server.Config.Handler
	w.server.Config.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pull") && left.Add(-1) < 0 {
			http.Error(rw, "cut", http.StatusBadGateway)
			return
		}
		next.ServeHTTP(rw, r)
	})
	w.fill(t)
	w.sync(t, w.author)
	putDeviceGroup(t, w.author, w.group, nil, "renamed", 200)
	putDeviceCredential(t, w.author, w.credential, "renamed", "s3cret", 200)
	w.sync(t, w.author)
	before := w.blobs(t)

	device := newTestDevice(t)
	interrupted := 0
	for ; ; interrupted++ {
		left.Store(5)
		_, err := device.engine.Sync(context.Background(), device.config(w.server, "alice", "alice-pw-123"))
		device.engine = NewEngine(device.db, device.vault, nil)
		for id, blob := range w.blobs(t) {
			if blob != before[id] {
				t.Fatalf("%s was replaced after %d interruptions", id, interrupted)
			}
		}
		if err == nil {
			break
		}
		if interrupted > 2*referenceCount {
			t.Fatal(err)
		}
	}
	if interrupted < 2 {
		t.Fatalf("only %d rounds were interrupted", interrupted)
	}
	left.Store(1 << 30)
	w.intact(t, device)
	requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
}

// complete fails unless every device and the account have the group and the credential of the host.
func (w *referenceWorld) complete(t *testing.T, id string, devices ...*testDevice) {
	t.Helper()
	for index, device := range devices {
		row, err := device.db.AssetGet(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !sameReference(row.GroupID, &w.group) || !sameReference(row.CredID, &w.credential) || row.PendingGroupID != nil || row.PendingCredID != nil {
			t.Errorf("device %d: host %q has group %v, credential %v, pending %v and %v", index, row.Name, row.GroupID, row.CredID, row.PendingGroupID, row.PendingCredID)
		}
	}
	kind, plaintext, err := tryOpenObject(mustDEK(t, w.server, "alice", "alice-pw-123"), []byte(w.blobs(t)[id]), id)
	var object assetObject
	if err != nil || kind != KindAsset || unmarshalObject(plaintext, &object) != nil {
		t.Fatalf("%s %v", kind, err)
	}
	if !sameReference(object.GroupID, &w.group) || !sameReference(object.CredID, &w.credential) {
		t.Errorf("the account has group %v and credential %v", object.GroupID, object.CredID)
	}
}

// editorPatch is what the host editor sends for a new name: every field it shows, the empty ones included.
func editorPatch(name string) store.AssetPatch {
	return store.AssetPatch{Name: &name, GroupID: store.Null[string](), CredID: store.Null[string]()}
}

// Somebody edits hosts and snippets on a device that does not have their group or credential yet. Wherever the target
// arrives, before the edit is sent or after, the edit and the reference both survive on every device.
func TestReferencesSurviveAnEditWhileTheTargetIsMissing(t *testing.T) {
	ctx := context.Background()
	for _, sent := range []bool{true, false} {
		for name, patch := range map[string]func() store.AssetPatch{
			"name only": func() store.AssetPatch { name := "edited"; return store.AssetPatch{Name: &name} },
			"editor":    func() store.AssetPatch { return editorPatch("edited") },
			"order":     func() store.AssetPatch { sort := int64(7); return store.AssetPatch{Sort: &sort} },
		} {
			t.Run(fmt.Sprintf("%s sent %v", name, sent), func(t *testing.T) {
				w := newReferenceWorld(t)
				w.fill(t)
				w.sync(t, w.author)
				var group []store.UserSyncObject
				if err := w.server.db.GORM().Where("id = ?", w.group).Find(&group).Error; err != nil || len(group) != 1 {
					t.Fatal(group, err)
				}
				w.server.db.GORM().Where("id = ?", w.group).Delete(&store.UserSyncObject{})
				device := newMasterTestDevice(t)
				device.vault.Lock()
				w.sync(t, device)
				if row, err := device.db.AssetGet(ctx, w.hosts[0]); err != nil || row.GroupID != nil || row.CredID != nil {
					t.Fatalf("the test expects both targets to be missing: %+v, %v", row, err)
				}
				if _, err := device.db.AssetUpdate(ctx, w.hosts[0], patch()); err != nil {
					t.Fatal(err)
				}
				if err := device.db.SnippetUpdateFields(ctx, w.snippets[0], store.SnippetPatch{Name: "edited", Body: "date"}); err != nil {
					t.Fatal(err)
				}
				if sent {
					w.sync(t, device)
					w.sync(t, w.author)
				}
				if err := w.server.db.GORM().Clauses(clause.OnConflict{DoNothing: true}).Create(&group).Error; err != nil {
					t.Fatal(err)
				}
				if err := device.vault.UnlockMaster(ctx, "device-master-pw"); err != nil {
					t.Fatal(err)
				}
				requireSettled(t, w.server, device, w.author)
				w.complete(t, w.hosts[0], w.author, device)
				w.intact(t, w.author, device)
				want, _ := device.db.AssetGet(ctx, w.hosts[0])
				if got, err := w.author.db.AssetGet(ctx, w.hosts[0]); err != nil || got.Name != want.Name || got.Sort != want.Sort || got.UpdatedAt <= 100 {
					t.Fatalf("the edit did not arrive: %+v, %v", got, err)
				}
				if got, err := w.author.db.SnippetGet(ctx, w.snippets[0]); err != nil || got.Body != "date" {
					t.Fatalf("the edit did not arrive: %+v, %v", got, err)
				}
				requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
			})
		}
	}
}

// What the user chooses while the target is missing wins, also when it is taken back afterwards.
func TestReferencesFollowTheUserWhileTheTargetIsMissing(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	device := newMasterTestDevice(t)
	device.vault.Lock()
	w.sync(t, device)
	w.server.db.GORM().Where("id = ?", w.group).Delete(&store.UserSyncObject{})
	device2 := newMasterTestDevice(t)
	device2.vault.Lock()
	w.sync(t, device2)

	other, err := device2.db.GroupCreate(ctx, store.GroupInput{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	update := func(id string, patch store.AssetPatch) {
		t.Helper()
		if _, err := device2.db.AssetUpdate(ctx, id, patch); err != nil {
			t.Fatal(err)
		}
	}
	update(w.hosts[0], store.AssetPatch{GroupID: store.Value(other.ID)})
	update(w.hosts[2], store.AssetPatch{GroupID: store.Value(other.ID)})
	update(w.hosts[2], store.AssetPatch{GroupID: store.Null[string]()})
	update(w.hosts[4], store.AssetPatch{AuthKind: store.Value("agent")})
	if err := device2.db.SnippetUpdateFields(ctx, w.snippets[0], store.SnippetPatch{Name: "s", Body: "date", GroupID: store.Value(other.ID)}); err != nil {
		t.Fatal(err)
	}
	if err := device2.db.SnippetUpdateFields(ctx, w.snippets[0], store.SnippetPatch{Name: "s", Body: "date", GroupID: store.Null[string]()}); err != nil {
		t.Fatal(err)
	}
	requireSettled(t, w.server, device2, w.author)
	for id, want := range map[string]*string{w.hosts[0]: &other.ID, w.hosts[2]: nil, w.hosts[4]: &w.group} {
		row, err := w.author.db.AssetGet(ctx, id)
		if err != nil || !sameReference(row.GroupID, want) {
			t.Errorf("group = %v, want %v, %v", row.GroupID, want, err)
		}
	}
	if row, _ := w.author.db.AssetGet(ctx, w.hosts[4]); row.CredID != nil {
		t.Error("the credential came back after the user chose another authentication")
	}
	if row, _ := w.author.db.SnippetGet(ctx, w.snippets[0]); row.GroupID != nil {
		t.Error("the group came back after the user removed it")
	}
}

// The parent, the default credential and the unit it belongs to survive a new name given to a group.
func TestReferencesOfGroupsSurviveAnEditWhileTheTargetIsMissing(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	parent, group, credential := ids.New(), ids.New(), ids.New()
	putDeviceGroup(t, w.author, parent, nil, "parent", 100)
	putDeviceCredential(t, w.author, credential, "root", "s3cret", 100)
	putDeviceGroup(t, w.author, group, &parent, "child", 100)
	if err := w.author.db.GORM().Model(&store.AssetGroupRow{}).Where("id = ?", group).UpdateColumns(map[string]any{"default_cred_id": credential, "default_auth_kind": "password"}).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(t, w.author)
	var held []store.UserSyncObject
	w.server.db.GORM().Where("id = ?", parent).Find(&held)
	w.server.db.GORM().Where("id = ?", parent).Delete(&store.UserSyncObject{})
	device := newMasterTestDevice(t)
	device.vault.Lock()
	w.sync(t, device)
	name := "edited"
	if row, err := device.db.GroupUpdate(ctx, group, store.GroupPatch{Name: &name}); err != nil || row.ParentID != nil || row.DefaultCredID != nil {
		t.Fatalf("%+v, %v", row, err)
	}
	w.sync(t, device)
	w.sync(t, w.author)
	if err := w.server.db.GORM().Clauses(clause.OnConflict{DoNothing: true}).Create(&held).Error; err != nil {
		t.Fatal(err)
	}
	if err := device.vault.UnlockMaster(ctx, "device-master-pw"); err != nil {
		t.Fatal(err)
	}
	requireSettled(t, w.server, device, w.author)
	for index, device := range []*testDevice{w.author, device} {
		row, err := device.db.GroupGet(ctx, group)
		if err != nil || row.Name != "edited" || !sameReference(row.ParentID, &parent) || !sameReference(row.DefaultCredID, &credential) || row.DefaultAuthKind == nil || *row.DefaultAuthKind != "password" {
			t.Errorf("device %d: %+v, %v", index, row, err)
		}
	}
}

// A deletion of the missing target ends the wait.
func TestReferencesToADeletedTargetEnd(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	device := newMasterTestDevice(t)
	device.vault.Lock()
	w.sync(t, device)
	if row, _ := device.db.AssetGet(ctx, w.hosts[0]); !sameReference(row.PendingCredID, &w.credential) {
		t.Fatalf("pending = %v", row.PendingCredID)
	}
	if err := w.author.db.CredentialDelete(ctx, w.credential); err != nil {
		t.Fatal(err)
	}
	requireSettled(t, w.server, w.author, device)
	for index, device := range []*testDevice{w.author, device} {
		for _, id := range w.hosts {
			if row, err := device.db.AssetGet(ctx, id); err != nil || row.CredID != nil || row.PendingCredID != nil || !sameReference(row.GroupID, &w.group) {
				t.Fatalf("device %d: %+v, %v", index, row, err)
			}
		}
		requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
	}
}

// A host in the trash keeps its references too: they come back with it.
func TestReferencesOfAHostInTheTrash(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	if err := w.author.db.AssetDelete(ctx, w.hosts[0]); err != nil {
		t.Fatal(err)
	}
	w.sync(t, w.author)
	old := newTestDevice(t)
	w.sync(t, old)
	w.strip(t, old)
	w.sync(t, old)
	requireSettled(t, w.server, w.author, old)
	w.complete(t, w.hosts[0], w.author, old)
	if row, err := old.db.AssetGet(ctx, w.hosts[0]); err != nil || row.DeletedAt == nil {
		t.Fatalf("%+v, %v", row, err)
	}
}

// The browser applies what it opened and then collects the workspace to see what it has to send. What it collects names
// the missing targets, in every later round too, and the server fills them in when they come.
func TestReferencesInTheWorkspaceOfTheBrowser(t *testing.T) {
	ctx := context.Background()
	device := newMasterTestDevice(t)
	service := New(device.db, device.vault)
	group, credential, host := ids.New(), ids.New(), ids.New()
	apply := func(kind, id string, object any) ApplyObjectResult {
		t.Helper()
		payload, err := marshalObject(object)
		if err != nil {
			t.Fatal(err)
		}
		result, err := service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{ID: id, Kind: kind, Payload: payload}}})
		if err != nil {
			t.Fatal(err)
		}
		return result.Objects[0]
	}
	asset := assetObject{ID: host, GroupID: &group, CredID: &credential, Kind: "ssh", Name: "web", OptionsJSON: "{}", CreatedAt: 100, UpdatedAt: 100}
	credentialValue := credentialObject{ID: credential, Name: "root", Kind: "password", Secret: "s3cret", UpdatedAt: 200}
	device.vault.Lock()
	for range 2 {
		apply(KindAsset, host, asset)
		apply(KindCredential, credential, credentialValue)
		collected, err := service.CollectAssets(ctx, CollectAssetsRequest{IncludeDeleted: true})
		if err != nil || len(collected.Assets) != 1 || !sameReference(collected.Assets[0].GroupID, &group) || !sameReference(collected.Assets[0].CredID, &credential) || collected.Assets[0].UpdatedAt != 100 {
			t.Fatalf("collected %+v, %v", collected.Assets, err)
		}
	}
	if err := device.vault.UnlockMaster(ctx, "device-master-pw"); err != nil {
		t.Fatal(err)
	}
	apply(KindCredential, credential, credentialValue)
	apply(KindGroup, group, groupObject{ID: group, Name: "servers", CreatedAt: 1, UpdatedAt: 300})
	row, err := device.db.AssetGet(ctx, host)
	if err != nil || !sameReference(row.GroupID, &group) || !sameReference(row.CredID, &credential) || row.UpdatedAt != 100 {
		t.Fatalf("%+v, %v", row, err)
	}
}

// An imported file keeps the time of its hosts. When their group is in the account but not on this device yet, the
// import must not send the form without it; a target that nobody has does not stay in the account either.
func TestReferencesOfAnImportedFile(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	device := newMasterTestDevice(t)
	unknown, stray := ids.New(), ids.New()
	service := New(device.db, device.vault)
	if _, err := service.ImportBundle(ctx, ImportBundleRequest{Bundle: SyncBundle{Protocol: BundleProtocolVersion, Assets: []SyncBundleAsset{
		{ID: w.hosts[0], GroupID: &w.group, CredID: &w.credential, Kind: "ssh", Name: "newer in the file", OptionsJSON: "{}", CreatedAt: 100, UpdatedAt: 200},
		{ID: stray, GroupID: &unknown, CredID: &unknown, Kind: "ssh", Name: "stray", OptionsJSON: "{}", CreatedAt: 100, UpdatedAt: 200},
	}, Snippets: []SyncBundleSnippet{{ID: w.snippets[0], GroupID: &w.group, Name: "newer in the file", Body: "date", CreatedAt: 1, UpdatedAt: 200}}}}); err != nil {
		t.Fatal(err)
	}
	requireSettled(t, w.server, device, w.author)
	w.complete(t, w.hosts[0], w.author, device)
	w.intact(t, w.author, device)
	for index, device := range []*testDevice{w.author, device} {
		if row, err := device.db.AssetGet(ctx, stray); err != nil || row.PendingGroupID != nil || row.PendingCredID != nil {
			t.Errorf("device %d waits for a target that nobody has: %+v, %v", index, row, err)
		}
		requireDeviceQuiescent(t, device, w.server, "alice", "alice-pw-123")
	}
}

// hold takes objects off the server, as if the device that has them did not send them yet, and returns how to add them.
func (w *referenceWorld) hold(t *testing.T, targets ...string) (release func()) {
	t.Helper()
	var held []store.UserSyncObject
	if err := w.server.db.GORM().Where("id IN ?", targets).Find(&held).Error; err != nil || len(held) != len(targets) {
		t.Fatalf("%d objects, %v", len(held), err)
	}
	if err := w.server.db.GORM().Where("id IN ?", targets).Delete(&store.UserSyncObject{}).Error; err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := w.server.db.GORM().Create(&held).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// A device that waits for a target itself must not defend the reference against an older release that clears it: both
// would push without end when the target is gone for good. It still keeps what it knows, and gives it back to the
// account when the target arrives.
func TestReferencesThatWaitAreNotDefendedButKept(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	child := ids.New()
	putDeviceGroup(t, w.author, child, &w.group, "child", 100)
	if err := w.author.db.GORM().Exec("UPDATE asset_group SET default_auth_kind = 'password', default_cred_id = ? WHERE id = ?", w.credential, child).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(t, w.author)
	release := w.hold(t, w.group, w.credential)
	device, old := newTestDevice(t), newTestDevice(t)
	w.sync(t, device)
	for round := range 8 {
		w.sync(t, old)
		w.stripAndPush(t, old, child)
		if report := w.sync(t, device); report.Pushed != 0 {
			t.Fatalf("round %d: the waiting device pushed %d objects", round, report.Pushed)
		}
	}
	if _, remote := w.stripped(t, device); remote != 2*referenceCount {
		t.Fatalf("%d objects are stripped on the server, the test expects all", remote)
	}
	if report := w.sync(t, old); report.Pushed != 0 {
		t.Fatalf("the older device still pushes %d objects", report.Pushed)
	}
	release()
	// A change moves the head of the account. It comes from a device that never saw the references.
	fresh := newTestDevice(t)
	putDeviceGroup(t, fresh, ids.New(), nil, "new", 100)
	w.sync(t, fresh)
	for range 3 {
		w.sync(t, device)
		w.sync(t, old)
	}
	w.sync(t, w.author)
	w.intact(t, device, old, w.author)
	for index, device := range []*testDevice{device, old, w.author} {
		if group, err := device.db.GroupGet(ctx, child); err != nil || !sameReference(group.ParentID, &w.group) || !sameReference(group.DefaultCredID, &w.credential) {
			t.Fatalf("device %d: group %+v, %v", index, group, err)
		}
	}
	requireSettled(t, w.server, w.author, device, old)
}

// An older release that cannot open its vault clears the credential again in every round.
func TestReferencesAreDefendedAtAPace(t *testing.T) {
	w := newReferenceWorld(t)
	w.fill(t)
	w.sync(t, w.author)
	old := newTestDevice(t)
	rounds := 0
	for range 10 {
		w.sync(t, old)
		w.stripAndPush(t, old)
		if w.sync(t, w.author).Pushed > 0 {
			rounds++
		}
	}
	if rounds != keptReferenceBurst {
		t.Fatalf("answered in %d rounds without a pause, want %d", rounds, keptReferenceBurst)
	}
	if local, _ := w.stripped(t, w.author); local != 0 {
		t.Fatalf("%d objects lost a reference", local)
	}
	for id, answers := range w.author.engine.keptReferences {
		answers.last = answers.last.Add(-keptReferencePause)
		w.author.engine.keptReferences[id] = answers
	}
	w.sync(t, w.author)
	w.sync(t, old)
	w.intact(t, w.author, old)
	requireSettled(t, w.server, w.author, old)
}

// Two groups that were put into each other on two devices. Each device takes one of them out again, which looks like a
// lost parent to the other.
func TestReferencesOfGroupsInACycleSettle(t *testing.T) {
	w := newReferenceWorld(t)
	a, b := ids.New(), ids.New()
	putDeviceGroup(t, w.author, a, nil, "a", 100)
	putDeviceGroup(t, w.author, b, nil, "b", 100)
	w.sync(t, w.author)
	other := newTestDevice(t)
	w.sync(t, other)
	putDeviceGroup(t, w.author, a, &b, "a", 200)
	putDeviceGroup(t, other, b, &a, "b", 200)
	pushed := 0
	for range 12 {
		pushed = w.sync(t, w.author).Pushed + w.sync(t, other).Pushed
	}
	if pushed != 0 {
		t.Fatalf("still %d pushes", pushed)
	}
	// It is settled for good, not only until the pause between two answers is over.
	for _, device := range []*testDevice{w.author, other} {
		for id, answers := range device.engine.keptReferences {
			answers.last = answers.last.Add(-keptReferencePause)
			device.engine.keptReferences[id] = answers
		}
	}
	if pushed := w.sync(t, w.author).Pushed + w.sync(t, other).Pushed; pushed != 0 {
		t.Fatalf("%d pushes after the pause", pushed)
	}
}

// The database was used by an older release for a while: the user chose another group and credential there, and the
// columns for the missing ones, which that release does not know, still name the old ones.
func TestReferencesChosenInAnOlderReleaseStay(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	group, credential, child := ids.New(), ids.New(), ids.New()
	putDeviceGroup(t, w.author, group, nil, "other", 100)
	putDeviceCredential(t, w.author, credential, "other", "s3cret", 100)
	putDeviceGroup(t, w.author, child, &w.group, "child", 100)
	if err := w.author.db.GORM().Exec("UPDATE asset_group SET default_auth_kind = 'password', default_cred_id = ?, default_jump_asset_id = ? WHERE id = ?", w.credential, w.hosts[0], child).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(t, w.author)
	release := w.hold(t, w.group, w.credential)
	device := newTestDevice(t)
	w.sync(t, device)
	for _, statement := range []string{
		"UPDATE asset SET group_id = @group, cred_id = @credential, updated_at = 500 WHERE builtin = 0",
		"UPDATE snippet SET group_id = @group, updated_at = 500",
		"UPDATE asset_group SET parent_id = @group, default_cred_id = @credential, default_jump_asset_id = @jump, pending_default_jump_asset_id = @old, updated_at = 500 WHERE id = @child",
	} {
		if err := device.db.GORM().Exec(statement, map[string]any{"group": group, "credential": credential, "jump": w.hosts[1], "old": w.hosts[0], "child": child}).Error; err != nil {
			t.Fatal(err)
		}
	}
	release()
	w.sync(t, device)
	w.sync(t, w.author)
	for index, device := range []*testDevice{device, w.author} {
		for _, id := range w.hosts {
			if row, err := device.db.AssetGet(ctx, id); err != nil || !sameReference(row.GroupID, &group) || !sameReference(row.CredID, &credential) || row.PendingGroupID != nil || row.PendingCredID != nil {
				t.Fatalf("device %d: host %+v, %v", index, row, err)
			}
		}
		for _, id := range w.snippets {
			if row, err := device.db.SnippetGet(ctx, id); err != nil || !sameReference(row.GroupID, &group) || row.PendingGroupID != nil {
				t.Fatalf("device %d: snippet %+v, %v", index, row, err)
			}
		}
		row, err := device.db.GroupGet(ctx, child)
		if err != nil || !sameReference(row.ParentID, &group) || !sameReference(row.DefaultCredID, &credential) || !sameReference(row.DefaultJumpAssetID, &w.hosts[1]) ||
			row.PendingParentID != nil || row.PendingDefaultCredID != nil || row.PendingDefaultJumpAssetID != nil {
			t.Fatalf("device %d: group %+v, %v", index, row, err)
		}
	}
}

// An older release compares the time and then the hash. Only a newer time makes it take the complete copy for sure.
func TestReferencesAreGivenBackWithANewerTime(t *testing.T) {
	w := newReferenceWorld(t)
	w.fill(t)
	child := ids.New()
	putDeviceGroup(t, w.author, child, &w.group, "child", 100)
	w.sync(t, w.author)
	old := newTestDevice(t)
	w.sync(t, old)
	w.stripAndPush(t, old, child)
	w.sync(t, w.author)
	var rows []store.UserSyncObject
	if err := w.server.db.GORM().Where("id IN ?", append(append([]string{child}, w.hosts...), w.snippets...)).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	dek := mustDEK(t, w.server, "alice", "alice-pw-123")
	for _, row := range rows {
		kind, plaintext, err := tryOpenObject(dek, row.Blob, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if revision := localRevision(kind, plaintext); revision <= 100 {
			t.Errorf("%s %s was given back with the time %d of the incomplete copy", kind, row.ID, revision)
		}
	}
	if len(rows) != 2*referenceCount+1 {
		t.Fatalf("%d objects", len(rows))
	}
}

// What a device sends while it waits for a target names the target, so nobody depends on a later correction.
func TestReferencesThatWaitAreSent(t *testing.T) {
	ctx := context.Background()
	w := newReferenceWorld(t)
	w.fill(t)
	child := ids.New()
	putDeviceGroup(t, w.author, child, &w.group, "child", 100)
	if err := w.author.db.GORM().Exec("UPDATE asset_group SET default_auth_kind = 'password', default_cred_id = ? WHERE id = ?", w.credential, child).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(t, w.author)
	w.hold(t, w.group, w.credential)
	device := newTestDevice(t)
	w.sync(t, device)
	for table, id := range map[string]string{"asset": w.hosts[0], "snippet": w.snippets[0], "asset_group": child} {
		if err := device.db.GORM().Exec("UPDATE "+table+" SET name = 'edited', updated_at = 200 WHERE id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
	}
	if report := w.sync(t, device); report.Pushed != 3 {
		t.Fatalf("pushed %d objects", report.Pushed)
	}
	dek := mustDEK(t, w.server, "alice", "alice-pw-123")
	for id, want := range map[string][]string{w.hosts[0]: {w.group, w.credential}, w.snippets[0]: {w.group}, child: {w.group, w.credential}} {
		var row store.UserSyncObject
		if err := w.server.db.GORM().Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		kind, plaintext, err := tryOpenObject(dek, row.Blob, id)
		if err != nil || !strings.Contains(string(plaintext), "edited") {
			t.Fatalf("%s: %s, %v", kind, plaintext, err)
		}
		for _, target := range want {
			if !strings.Contains(string(plaintext), target) {
				t.Errorf("%s was sent without %s: %s", kind, target, plaintext)
			}
		}
	}
	if _, err := device.db.GroupGet(ctx, w.group); !isNotFound(err) {
		t.Fatalf("the test expects the group to be missing: %v", err)
	}
}

// A reference to a target that was deleted after the object changed is over. An older deletion says nothing about it.
func TestReferencesEndOnlyWithALaterDeletion(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	group, credential := ids.New(), ids.New()
	if err := device.engine.syncTombstonePut(ctx, group, KindGroup, 500); err != nil {
		t.Fatal(err)
	}
	if err := device.db.GORM().Create(&store.CredentialTombstone{ID: credential, OwnerID: ipc.OwnerID(ctx), DeletedAt: 500}).Error; err != nil {
		t.Fatal(err)
	}
	for revision, ended := range map[int64]bool{100: true, 500: true, 600: false} {
		for name, target := range map[string]reference{
			"group":      must(device.engine.arrivedGroup(ctx, &group, revision)),
			"credential": must(device.engine.arrivedCredential(ctx, &credential, revision)),
		} {
			if (target.pending == nil) != ended || (target.deletedAt == 500) != ended {
				t.Errorf("%s of an object from %d = %+v", name, revision, target)
			}
		}
	}
}

// Somebody can edit the object between the look at its references and the write.
func TestReferencesAreFilledOnlyIntoTheSameVersion(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	group, host := ids.New(), ids.New()
	putDeviceAsset(t, device, store.AssetRow{ID: host, PendingGroupID: &group, Kind: "ssh", Name: "host", CreatedAt: 100, UpdatedAt: 100})
	visited := false
	if err := device.engine.eachPendingReference(ctx, func(_, _ string, _ map[string]reference, row pendingRow) error {
		visited = true
		if err := device.db.GORM().Exec("UPDATE asset SET updated_at = 200 WHERE id = ?", host).Error; err != nil {
			return err
		}
		if changed, err := row.update(map[string]any{"pending_group_id": nil}); err != nil || changed {
			t.Errorf("changed = %v, %v", changed, err)
		}
		return nil
	}); err != nil || !visited {
		t.Fatal(visited, err)
	}
	if row, err := device.db.AssetGet(ctx, host); err != nil || !sameReference(row.PendingGroupID, &group) {
		t.Fatalf("%+v, %v", row, err)
	}
	// Local data can get an owner, when the user signs in, without a new time.
	if err := device.engine.eachPendingReference(ctx, func(_, _ string, _ map[string]reference, row pendingRow) error {
		if err := device.db.GORM().Exec("UPDATE asset SET owner_id = 'somebody' WHERE id = ?", host).Error; err != nil {
			return err
		}
		if changed, err := row.update(map[string]any{"pending_group_id": nil}); err != nil || changed {
			t.Errorf("written into the row of another owner: %v, %v", changed, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Only an object that got a reference back is compared with the account once more.
func TestReferencesThatEndNeedNoSecondLook(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	group, arrived, ended, filled := ids.New(), ids.New(), ids.New(), ids.New()
	putDeviceGroup(t, device, arrived, nil, "arrived", 100)
	putDeviceAsset(t, device, store.AssetRow{ID: ended, PendingGroupID: &group, Kind: "ssh", Name: "ended", CreatedAt: 100, UpdatedAt: 100})
	putDeviceAsset(t, device, store.AssetRow{ID: filled, PendingGroupID: &arrived, Kind: "ssh", Name: "filled", CreatedAt: 100, UpdatedAt: 100})
	if err := device.engine.syncTombstonePut(ctx, group, KindGroup, 500); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ended, filled} {
		if err := device.db.GORM().Create(&store.SyncState{UserID: "u", ObjectID: id, BlobHash: []byte{1}}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := device.engine.settlePendingReferences(ctx, &SyncReport{}); err != nil {
		t.Fatal(err)
	}
	if row := must(device.db.AssetGet(ctx, ended)); row.PendingGroupID != nil || row.GroupID != nil {
		t.Fatalf("the wait did not end: %+v", row)
	}
	if states := must(device.engine.syncStateMap(ctx, "u")); len(states) != 1 || states[ended].blobHash == "" {
		t.Fatalf("states = %+v", states)
	}
}

// What the user chooses for a group ends the wait for the old target, so it does not come back when the choice is
// taken back.
func TestReferencesOfGroupsFollowTheUser(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	missing, group, parent, credential := ids.New(), ids.New(), ids.New(), ids.New()
	putDeviceGroup(t, device, parent, nil, "parent", 100)
	putDeviceGroup(t, device, group, nil, "child", 100)
	putDeviceCredential(t, device, credential, "root", "s3cret", 100)
	if err := device.db.GORM().Exec("UPDATE asset_group SET pending_parent_id = ?, pending_default_cred_id = ? WHERE id = ?", missing, missing, group).Error; err != nil {
		t.Fatal(err)
	}
	patch := store.GroupPatch{ParentID: store.Optional[string]{Set: true, Value: &parent}, Defaults: &store.GroupDefaults{AuthKind: "password", CredID: credential}}
	if _, err := device.db.GroupUpdate(ctx, group, patch); err != nil {
		t.Fatal(err)
	}
	if row, err := device.db.GroupGet(ctx, group); err != nil || !sameReference(row.ParentID, &parent) || !sameReference(row.DefaultCredID, &credential) || row.PendingParentID != nil || row.PendingDefaultCredID != nil {
		t.Fatalf("%+v, %v", row, err)
	}
}

func TestReferencesOfImportedGroupsAndDeletions(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	service := New(device.db, device.vault)
	missing, waiting, same, deleted, credential, host := ids.New(), ids.New(), ids.New(), ids.New(), ids.New(), ids.New()
	putDeviceCredential(t, device, credential, "root", "s3cret", 100)
	putDeviceCredential(t, device, deleted, "old", "s3cret", 100)
	putDeviceGroup(t, device, same, nil, "same", 200)
	if err := device.db.GORM().Exec("UPDATE asset_group SET default_auth_kind = 'password', default_cred_id = ? WHERE id = ?", credential, same).Error; err != nil {
		t.Fatal(err)
	}
	putDeviceAsset(t, device, store.AssetRow{ID: host, CredID: &deleted, Kind: "ssh", Name: "host", CreatedAt: 100, UpdatedAt: 100})
	password, user := "password", "root"
	if _, err := service.ImportBundle(ctx, ImportBundleRequest{Force: true, Bundle: SyncBundle{Protocol: BundleProtocolVersion, Groups: []SyncBundleGroup{
		{ID: waiting, ParentID: &missing, Name: "waiting", CreatedAt: 100, UpdatedAt: 200, DefaultAuthKind: &password, DefaultCredID: &missing},
		{ID: same, Name: "same", CreatedAt: 100, UpdatedAt: 200, DefaultAuthKind: &password, DefaultUsername: &user},
	}, CredTombstones: []SyncCredentialTombstone{{ID: deleted, DeletedAt: 500}}}}); err != nil {
		t.Fatal(err)
	}
	if row, err := device.db.GroupGet(ctx, waiting); err != nil || !sameReference(row.PendingParentID, &missing) || !sameReference(row.PendingDefaultCredID, &missing) || row.ParentID != nil || row.DefaultCredID != nil {
		t.Errorf("a group whose targets are missing: %+v, %v", row, err)
	}
	if row, err := device.db.GroupGet(ctx, same); err != nil || !sameReference(row.DefaultCredID, &credential) || !sameReference(row.DefaultUsername, &user) {
		t.Errorf("the same version of a group: %+v, %v", row, err)
	}
	if row, err := device.db.AssetGet(ctx, host); err != nil || row.CredID != nil || row.UpdatedAt < 500 {
		t.Errorf("a host whose credential was deleted: %+v, %v", row, err)
	}
}

// The workspace of a server account waits only for a target that the account really has: nothing else will bring it.
func TestReferencesOfAnImportIntoAServerAccount(t *testing.T) {
	device := newTestDevice(t)
	service := New(device.db, device.vault)
	user, known, unknown := ids.New(), ids.New(), ids.New()
	ctx := ipc.WithUserID(context.Background(), user)
	for _, row := range []any{
		&store.AppUser{ID: user, Username: user, Role: "user", PasswordHash: "x", State: "active", CreatedAt: 1, UpdatedAt: 1},
		&store.UserSyncObject{UserID: user, ID: known, Seq: 1, Blob: []byte("x")},
	} {
		if err := device.db.GORM().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{KindGroup, KindCredential, KindAsset} {
		if got, err := service.expectedReference(ctx, kind, known, 100); err != nil || !sameReference(got, &known) {
			t.Errorf("%s that the account has: %v, %v", kind, got, err)
		}
		if got, err := service.expectedReference(ctx, kind, unknown, 100); err != nil || got != nil {
			t.Errorf("%s that the account does not have: %v, %v", kind, got != nil, err)
		}
	}
}

// Filling in what arrived must not put two groups into each other, and a group whose default credential was deleted
// loses the authentication kind that belongs to it, like on the device that deleted it.
func TestReferencesOfGroupsAreFilledWithCare(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	outer, inner, plain, credential := ids.New(), ids.New(), ids.New(), ids.New()
	putDeviceGroup(t, device, outer, nil, "outer", 100)
	putDeviceGroup(t, device, inner, &outer, "inner", 100)
	putDeviceGroup(t, device, plain, nil, "plain", 100)
	for _, statement := range []struct {
		text string
		args []any
	}{
		{"UPDATE asset_group SET pending_parent_id = ? WHERE id = ?", []any{inner, outer}},
		{"UPDATE asset_group SET default_auth_kind = 'password', default_username = 'root', pending_default_cred_id = ? WHERE id = ?", []any{credential, plain}},
	} {
		if err := device.db.GORM().Exec(statement.text, statement.args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := device.db.GORM().Create(&store.CredentialTombstone{ID: credential, OwnerID: ipc.OwnerID(ctx), DeletedAt: 500}).Error; err != nil {
		t.Fatal(err)
	}
	if err := device.engine.settlePendingReferences(ctx, &SyncReport{}); err != nil {
		t.Fatal(err)
	}
	if row, err := device.db.GroupGet(ctx, outer); err != nil || row.ParentID != nil {
		t.Errorf("the outer group is inside the inner one: %+v, %v", row, err)
	}
	row, err := device.db.GroupGet(ctx, plain)
	if err != nil || row.DefaultAuthKind != nil || row.DefaultCredID != nil || row.PendingDefaultCredID != nil || row.DefaultUsername == nil || row.UpdatedAt != 500 {
		t.Errorf("a group whose credential was deleted: %+v, %v", row, err)
	}
}

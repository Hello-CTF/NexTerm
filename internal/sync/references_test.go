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
	"github.com/Hello-CTF/NexTerm/internal/store"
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
	for _, statement := range []string{"UPDATE asset SET group_id = NULL, cred_id = NULL WHERE builtin = 0", "UPDATE snippet SET group_id = NULL"} {
		if err := device.db.GORM().Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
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

package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func TestApplyPlainObjectsMergesWithServerBase(t *testing.T) {
	ctx := applyingRemote(context.Background())
	userID := "user-browser"
	device := newTestDevice(t)
	id := ids.New()

	baseRow := newHost(id)
	basePayload, err := marshalObject(assetObjectFromRow(baseRow))
	if err != nil {
		t.Fatal(err)
	}
	baseBlob := sha256.Sum256([]byte("blob-v1"))
	res, err := device.engine.applyPlainObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{
		ID: id, Kind: KindAsset, Payload: basePayload, BlobHash: hex.EncodeToString(baseBlob[:]),
	}}}, userID)
	if err != nil || res.Applied != 1 {
		t.Fatalf("initial apply: %+v, %v", res, err)
	}

	// Local edit on the server workspace (newer).
	localRow := baseRow
	localRow.Note = "server-note"
	localRow.UpdatedAt = 400
	putDeviceAsset(t, device, localRow)

	// Remote edit from another device (older) applied via browser ApplyObjects.
	remoteRow := baseRow
	remoteRow.Name = "remote-name"
	remoteRow.UpdatedAt = 300
	remotePayload, err := marshalObject(assetObjectFromRow(remoteRow))
	if err != nil {
		t.Fatal(err)
	}
	remoteBlob := sha256.Sum256([]byte("blob-v2"))
	res, err = device.engine.applyPlainObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{
		ID: id, Kind: KindAsset, Payload: remotePayload, BlobHash: hex.EncodeToString(remoteBlob[:]),
	}}}, userID)
	if err != nil || res.Applied != 1 {
		t.Fatalf("merge apply: %+v, %v", res, err)
	}
	got, err := device.db.AssetGet(context.Background(), id)
	if err != nil || got.Name != "remote-name" || got.Note != "server-note" {
		t.Fatalf("expected merged host, got %+v, %v", got, err)
	}
}

func TestRecordBasesAndPushDropsStaleBases(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	userID, _ := seedTestSyncUser(t, device.db, "alice", "alice-pw-123")

	id1, id2 := ids.New(), ids.New()
	p1, _ := marshalObject(assetObjectFromRow(newHost(id1)))
	p2, _ := marshalObject(assetObjectFromRow(newHost(id2)))
	b1, b2 := sha256.Sum256([]byte("b1")), sha256.Sum256([]byte("b2"))

	rec, err := device.engine.recordPlainBases(ctx, RecordBasesRequest{Objects: []ApplyObject{
		{ID: id1, Kind: KindAsset, Payload: p1, BlobHash: hex.EncodeToString(b1[:])},
		{ID: id2, Kind: KindAsset, Payload: p2, BlobHash: hex.EncodeToString(b2[:])},
	}}, userID)
	if err != nil || rec.Recorded != 2 {
		t.Fatalf("record bases: %+v, %v", rec, err)
	}

	// Simulate an older tab pushing id1 without calling RecordBases.
	os := newObjectStore(device.db.GORM())
	head, err := os.currentHead(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := os.push(ctx, userID, head, []WireObject{{ID: id1, Blob: []byte("new-ciphertext")}}); err != nil {
		t.Fatal(err)
	}

	var s1, s2 store.SyncState
	if err := device.db.GORM().Where("user_id = ? AND object_id = ?", userID, id1).First(&s1).Error; err != nil {
		t.Fatal(err)
	}
	if err := device.db.GORM().Where("user_id = ? AND object_id = ?", userID, id2).First(&s2).Error; err != nil {
		t.Fatal(err)
	}
	if len(s1.Base) != 0 {
		t.Fatalf("expected push to drop base for %s, still had %d bytes", id1, len(s1.Base))
	}
	if len(s2.Base) == 0 {
		t.Fatalf("expected untouched %s to keep its base", id2)
	}
}

func TestE2EEEnableClearsServerMergeBases(t *testing.T) {
	w := newSwitchWorld(t)
	a := w.newcomer(t)

	// Seed a server-side merge base for the account being switched to E2EE, and one for another user.
	for _, userID := range []string{w.account.userID, "other-user"} {
		if err := w.db.GORM().Create(&store.SyncState{
			UserID:   userID,
			ObjectID: "obj-1",
			BlobHash: make([]byte, 32),
			Base:     []byte("fake-base-bytes"),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Switching to E2EE must clear the server's merge bases for w.account.userID.
	w.prepare(t, a)
	if res := a.start(t); res.Problem != nil {
		t.Fatalf("enable failed: %+v", res.Problem)
	}

	var switched, other store.SyncState
	if err := w.db.GORM().Where("user_id = ? AND object_id = ?", w.account.userID, "obj-1").First(&switched).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.db.GORM().Where("user_id = ? AND object_id = ?", "other-user", "obj-1").First(&other).Error; err != nil {
		t.Fatal(err)
	}
	if len(switched.Base) != 0 {
		t.Fatalf("expected E2EE enable to clear server bases for %s, got %d bytes", w.account.userID, len(switched.Base))
	}
	if len(other.Base) == 0 {
		t.Fatal("expected other user's bases to remain untouched")
	}
}

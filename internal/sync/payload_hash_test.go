package sync

import (
	"context"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func TestSyncStatePayloadHashIsKeyedForCredentials(t *testing.T) {
	ctx := context.Background()
	w := newMergeWorld(t)

	credID := ids.New()
	putDeviceCredential(t, w.a, credID, "prod-ssh", "super-secret-password-123", 100)
	w.sync(w.a, w.b)

	// Compute the plain SHA-256 of the credential's collected sync payload.
	objects, err := w.a.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), w.userID)
	if err != nil {
		t.Fatal(err)
	}
	local, ok := objects[credID]
	if !ok {
		t.Fatalf("credential %s not collected", credID)
	}
	plainHash := objectPayloadHash(local.plaintext)

	hashes := make([]string, 0, 2)
	for index, device := range []*testDevice{w.a, w.b} {
		var row store.SyncState
		if err := device.db.GORM().Where("user_id = ? AND object_id = ?", w.userID, credID).First(&row).Error; err != nil {
			t.Fatalf("device %d sync_state: %v", index, err)
		}
		stored := string(row.PayloadHash)
		if !strings.HasPrefix(stored, keyedPayloadHashPrefix) {
			t.Errorf("device %d: expected keyed payload_hash prefix %q, got %q", index, keyedPayloadHashPrefix, stored)
		}
		if stored == plainHash || strings.Contains(stored, plainHash) {
			t.Errorf("device %d: sync_state.payload_hash leaked plain SHA-256", index)
		}
		hashes = append(hashes, stored)
	}
	if hashes[0] == hashes[1] {
		t.Errorf("two devices stored identical payload_hash %q (keys should differ)", hashes[0])
	}
}

func TestLegacyUnkeyedPayloadHashUpgradesWithoutPushStorm(t *testing.T) {
	ctx := context.Background()
	w := newMergeWorld(t)

	hostID, credID := ids.New(), ids.New()
	putDeviceAsset(t, w.a, newHost(hostID))
	putDeviceCredential(t, w.a, credID, "db-cred", "another-secret-456", 100)
	w.sync(w.a, w.b)

	// Collect plain hashes on B and downgrade B's sync_state.payload_hash rows to legacy plain SHA-256.
	objects, err := w.b.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), w.userID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{hostID, credID} {
		plain := objectPayloadHash(objects[id].plaintext)
		if err := w.b.db.GORM().Model(&store.SyncState{}).
			Where("user_id = ? AND object_id = ?", w.userID, id).
			UpdateColumn("payload_hash", []byte(plain)).Error; err != nil {
			t.Fatal(err)
		}
	}

	// First round after upgrade must not push anything and must re-key payload_hash in-place.
	report := w.sync(w.b)
	if report.Pushed != 0 || report.Pulled != 0 {
		t.Fatalf("expected zero push/pull storm on upgrade, got pushed=%d pulled=%d", report.Pushed, report.Pulled)
	}
	for _, id := range []string{hostID, credID} {
		var row store.SyncState
		if err := w.b.db.GORM().Where("user_id = ? AND object_id = ?", w.userID, id).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(row.PayloadHash), keyedPayloadHashPrefix) {
			t.Errorf("object %s: expected upgraded keyed payload_hash, got %q", id, string(row.PayloadHash))
		}
	}
	w.settled(w.a, w.b)
}

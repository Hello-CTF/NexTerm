package sync

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func failWrites(t *testing.T, device *testDevice, trigger string) (restore func()) {
	t.Helper()
	exec := func(statement string) {
		if err := device.db.GORM().Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER fail_remote_write " + trigger)
	return func() { exec("DROP TRIGGER fail_remote_write") }
}

func TestFailedApplyDoesNotPushTheOldCopyBack(t *testing.T) {
	id := ids.New()
	tests := []struct {
		name, trigger string
		edit          func(t *testing.T, device *testDevice, name string, at int64)
	}{
		{
			// The row changed between the read and the guarded write.
			name:    "asset write conflict",
			trigger: "BEFORE UPDATE ON asset WHEN NEW.name = 'remote' BEGIN SELECT RAISE(IGNORE); END",
			edit: func(t *testing.T, device *testDevice, name string, at int64) {
				putDeviceAsset(t, device, store.AssetRow{ID: id, Kind: "ssh", Name: name, OptionsJSON: "{}", CreatedAt: 1, UpdatedAt: at})
			},
		},
		{
			name:    "database error",
			trigger: "BEFORE UPDATE ON asset_group WHEN NEW.name = 'remote' BEGIN SELECT RAISE(ABORT, 'disk full'); END",
			edit: func(t *testing.T, device *testDevice, name string, at int64) {
				putDeviceGroup(t, device, id, nil, name, at)
			},
		},
	}
	names := func(t *testing.T, device *testDevice) []string {
		groups, err := device.db.GroupList(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		found := slices.Collect(maps.Values(deviceAssetNames(t, device)))
		for _, group := range groups {
			found = append(found, group.Name)
		}
		return found
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newTestSyncServer(t)
			server.createUser(t, "alice", "alice-pw-123")
			a, b := newTestDevice(t), newTestDevice(t)
			test.edit(t, a, "base", 100)
			syncDevice(t, a, server, "alice", "alice-pw-123")
			syncDevice(t, b, server, "alice", "alice-pw-123")
			test.edit(t, a, "remote", 300)
			syncDevice(t, a, server, "alice", "alice-pw-123")

			restore := failWrites(t, b, test.trigger)
			report := syncDevice(t, b, server, "alice", "alice-pw-123")
			if report.Pushed != 0 || len(report.Warnings) == 0 {
				t.Fatalf("pushed %d, warnings %v: want nothing pushed and a warning", report.Pushed, report.Warnings)
			}
			restore()
			syncDevice(t, b, server, "alice", "alice-pw-123")
			syncDevice(t, a, server, "alice", "alice-pw-123")
			for _, device := range []*testDevice{a, b} {
				if found := names(t, device); !slices.Contains(found, "remote") || slices.Contains(found, "base") {
					t.Fatalf("names = %v, want the change of the other device", found)
				}
			}
		})
	}
}

// An object that can never be stored must not keep every round listing the whole account.
func TestFailingApplyIsSettledAfterABoundedNumberOfRounds(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	a, b := newTestDevice(t), newTestDevice(t)
	putDeviceGroup(t, a, ids.New(), nil, "remote", 100)
	syncDevice(t, a, server, "alice", "alice-pw-123")
	defer failWrites(t, b, "BEFORE INSERT ON asset_group BEGIN SELECT RAISE(ABORT, 'disk full'); END")()
	for round := 0; round < maxPendingRounds; round++ {
		if report := syncDevice(t, b, server, "alice", "alice-pw-123"); len(report.Warnings) == 0 {
			t.Fatalf("round %d is silent about the group it cannot store", round)
		}
	}
	syncDevice(t, b, server, "alice", "alice-pw-123")
	if report := syncDevice(t, b, server, "alice", "alice-pw-123"); report.Pulled != 0 {
		t.Fatalf("still pulls %d objects", report.Pulled)
	}
}

// A copy that could not take the change of another device never replaces that change, however long the failure lasts.
func TestLastingFailureNeverPushesTheOldCopy(t *testing.T) {
	ctx := context.Background()
	for _, end := range []string{"edit", "deletion", "restart", "sign-out", "an hour later", "newer version"} {
		t.Run(end, func(t *testing.T) {
			server := newTestSyncServer(t)
			server.createUser(t, "alice", "alice-pw-123")
			sync := func(device *testDevice) SyncReport {
				t.Helper()
				return syncDevice(t, device, server, "alice", "alice-pw-123")
			}
			expect := func(want string, devices ...*testDevice) {
				t.Helper()
				for index, device := range devices {
					groups, err := device.db.GroupList(ctx)
					if err != nil {
						t.Fatal(err)
					}
					got := ""
					for _, group := range groups {
						got += group.Name
					}
					if got != want {
						t.Fatalf("device %d has %q, want %q", index, got, want)
					}
				}
			}
			a, b := newTestDevice(t), newTestDevice(t)
			id := ids.New()
			putDeviceGroup(t, a, id, nil, "base", 100)
			sync(a)
			sync(b)
			putDeviceGroup(t, a, id, nil, "good", 300)
			sync(a)
			restore := failWrites(t, b, "BEFORE UPDATE ON asset_group WHEN NEW.name = 'good' BEGIN SELECT RAISE(ABORT, 'disk full'); END")
			var last SyncReport
			for round := range maxPendingRounds + 4 {
				if last = sync(b); last.Pushed != 0 || len(last.Warnings) == 0 {
					t.Fatalf("round %d pushed %d, warnings %v", round, last.Pushed, last.Warnings)
				}
			}
			if last.Pulled != 0 || len(last.Warnings) != 1 {
				t.Fatalf("a waiting object: pulled %d, warnings %v", last.Pulled, last.Warnings)
			}
			fresh := newTestDevice(t)
			sync(fresh)
			expect("good", fresh)

			switch end {
			case "edit":
				edited := "edited"
				if _, err := b.db.GroupUpdate(ctx, id, store.GroupPatch{Name: &edited}); err != nil {
					t.Fatal(err)
				}
				if report := sync(b); report.Pushed != 1 || len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "Your change of edited replaces") {
					t.Fatalf("the edit: pushed %d, warnings %v", report.Pushed, report.Warnings)
				}
				sync(a)
				expect("edited", a, b)
			case "deletion":
				if err := b.db.GroupDelete(ctx, id); err != nil {
					t.Fatal(err)
				}
				sync(b)
				sync(a)
				expect("", a, b)
			case "restart":
				restore()
				b.engine = NewEngine(b.db, b.vault, nil)
				sync(b)
				expect("good", b)
			case "sign-out":
				b.engine.resetSession()
				if len(b.engine.failedApplies) != 0 {
					t.Fatal("the list outlives the session")
				}
				if report := sync(b); report.Pulled == 0 || report.Pushed != 0 {
					t.Fatalf("after the sign-out: pulled %d, pushed %d", report.Pulled, report.Pushed)
				}
				restore()
				sync(b)
				expect("good", b)
			case "an hour later":
				userID := slices.Collect(maps.Keys(b.engine.failedApplies))[0]
				b.engine.failedApplies[userID][id].retryAt = time.Now()
				if report := sync(b); report.Pulled == 0 || report.Pushed != 0 || len(report.Warnings) != 1 {
					t.Fatalf("the retry pulled %d and pushed %d", report.Pulled, report.Pushed)
				}
				if report := sync(b); report.Pulled != 0 {
					t.Fatalf("pulled %d again at once", report.Pulled)
				}
				restore()
				b.engine.failedApplies[userID][id].retryAt = time.Now()
				if report := sync(b); len(report.Warnings) != 0 {
					t.Fatalf("warnings %v", report.Warnings)
				}
				expect("good", b)
			case "newer version":
				putDeviceGroup(t, a, id, nil, "newer", 400)
				sync(a)
				if report := sync(b); len(report.Warnings) != 0 {
					t.Fatalf("warnings %v", report.Warnings)
				}
				expect("newer", b)
			}
		})
	}
}

// Only a copy that was sent before is kept back for good. An edit that never left the device is sent: at once when it was
// made after the failure, and after the retries when it was made before.
func TestAnUnsentEditIsNotKeptBack(t *testing.T) {
	ctx := context.Background()
	damaged := localObject{KindGroup, []byte(`{"id":7,"name":"x","updatedAt":300}`)}
	for _, when := range []string{"before the failure", "while waiting, with a failed push", "by an import"} {
		t.Run(when, func(t *testing.T) {
			server := newTestSyncServer(t)
			server.createUser(t, "alice", "alice-pw-123")
			a, b := newTestDevice(t), newTestDevice(t)
			sync := func(device *testDevice) SyncReport {
				t.Helper()
				return syncDevice(t, device, server, "alice", "alice-pw-123")
			}
			id := ids.New()
			if when != "by an import" {
				putDeviceGroup(t, b, id, nil, "base", 100)
			}
			sync(b)
			sync(a)
			session := a.engine.session
			listed, err := session.list(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			blob, err := session.seal(id, damaged, true)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := session.push(ctx, listed.Head, []WireObject{{ID: id, Blob: blob}}); err != nil {
				t.Fatal(err)
			}
			if when != "before the failure" {
				for range maxPendingRounds + 2 {
					if report := sync(b); report.Pushed != 0 {
						t.Fatalf("pushed %d", report.Pushed)
					}
				}
			}
			putDeviceGroup(t, b, id, nil, "edited", 200)
			if when == "while waiting, with a failed push" {
				// The round ends between the decision and the push.
				for userID := range b.engine.failedApplies {
					states, err := b.engine.syncStateMap(ctx, userID)
					if err != nil {
						t.Fatal(err)
					}
					if b.engine.failedApplyHolds(userID, id, localObject{kind: KindGroup}, "edited", states[id], true, &SyncReport{}) {
						t.Fatal("held")
					}
				}
			}
			if when == "before the failure" {
				for round := range maxPendingRounds {
					if report := sync(b); report.Pushed != 0 || len(report.Warnings) == 0 {
						t.Fatalf("round %d pushed %d, warnings %v", round, report.Pushed, report.Warnings)
					}
				}
			}
			if report := sync(b); report.Pushed != 1 || !strings.Contains(strings.Join(report.Warnings, "\n"), "Your change of edited replaces") {
				t.Fatalf("pushed %d, warnings %v", report.Pushed, report.Warnings)
			}
			sync(a)
			if row, err := a.db.GroupGet(ctx, id); err != nil || row.Name != "edited" {
				t.Fatalf("the other device has %q, %v", row.Name, err)
			}
			if report := sync(b); report.Pushed != 0 || len(report.Warnings) != 0 {
				t.Fatalf("pushed %d, warnings %v", report.Pushed, report.Warnings)
			}
		})
	}
}

// The remote version is the newer one and fails only for a moment: an older edit that was not sent does not replace it.
func TestAShortFailureLetsTheNewerRemoteVersionWin(t *testing.T) {
	ctx := context.Background()
	for _, later := range []bool{false, true} {
		server := newTestSyncServer(t)
		server.createUser(t, "alice", "alice-pw-123")
		a, b := newTestDevice(t), newTestDevice(t)
		sync := func(device *testDevice) SyncReport {
			t.Helper()
			return syncDevice(t, device, server, "alice", "alice-pw-123")
		}
		id := ids.New()
		putDeviceGroup(t, a, id, nil, "base", 100)
		sync(a)
		sync(b)
		putDeviceGroup(t, a, id, nil, "good", 300)
		sync(a)
		putDeviceGroup(t, b, id, nil, "older edit", 200)
		restore := failWrites(t, b, "BEFORE UPDATE ON asset_group WHEN NEW.name = 'good' BEGIN SELECT RAISE(ABORT, 'busy'); END")
		if report := sync(b); report.Pushed != 0 {
			t.Fatalf("pushed %d", report.Pushed)
		}
		want := "good"
		if later {
			want = "later edit"
			putDeviceGroup(t, b, id, nil, want, 400)
			if report := sync(b); report.Pushed != 1 {
				t.Fatalf("the later edit: pushed %d", report.Pushed)
			}
		}
		restore()
		sync(b)
		sync(a)
		for index, device := range []*testDevice{a, b} {
			if row, err := device.db.GroupGet(ctx, id); err != nil || row.Name != want {
				t.Errorf("device %d has %q, %v, want %q", index, row.Name, err, want)
			}
		}
	}
}

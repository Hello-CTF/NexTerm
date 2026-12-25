package sync

import (
	"context"
	"maps"
	"slices"
	"testing"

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

package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// clockWorld is an account with devices. The test process has one clock, so a device whose clock differs from the
// server is modeled by adjusting the server's Date header.
type clockWorld struct {
	t      *testing.T
	server *testSyncServer
	group  string
}

func newClockWorld(t *testing.T) *clockWorld {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	return &clockWorld{t: t, server: server, group: ids.New()}
}

// sync runs a round where this device's clock is ahead of the server by ahead (negative means behind).
func (w *clockWorld) sync(device *testDevice, ahead time.Duration) SyncReport {
	w.t.Helper()
	w.server.setAnswer(func(_ proxiedRequest, response *httptest.ResponseRecorder) {
		response.Header().Set("Date", time.Now().Add(-ahead).UTC().Format(http.TimeFormat))
	})
	return syncDevice(w.t, device, w.server, "alice", "alice-pw-123")
}

func (w *clockWorld) put(device *testDevice, name string, at int64) {
	w.t.Helper()
	putDeviceGroup(w.t, device, w.group, nil, name, at)
}

func (w *clockWorld) row(device *testDevice) (name string, at int64) {
	w.t.Helper()
	row, err := device.db.GroupGet(context.Background(), w.group)
	if isNotFound(err) {
		return "", 0
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return row.Name, row.UpdatedAt
}

func (w *clockWorld) expect(name string, devices ...*testDevice) {
	w.t.Helper()
	for index, device := range devices {
		if got, at := w.row(device); got != name || at > time.Now().Add(time.Hour).UnixMilli() {
			w.t.Fatalf("device %d has %q dated %s, want %q with a sane time", index, got, time.UnixMilli(at), name)
		}
	}
}

func (w *clockWorld) quiet(devices ...*testDevice) {
	w.t.Helper()
	for round := range 3 {
		for index, device := range devices {
			if report := w.sync(device, 0); report.Pushed != 0 || len(report.Warnings) != 0 {
				w.t.Fatalf("round %d: device %d pushed %d, warnings %v", round, index, report.Pushed, report.Warnings)
			}
		}
	}
}

func (w *clockWorld) edit(device *testDevice, name string) {
	w.t.Helper()
	if _, err := device.db.GroupUpdate(context.Background(), w.group, store.GroupPatch{Name: &name}); err != nil {
		w.t.Fatal(err)
	}
}

// pushOld sends an object directly to the server, simulating an older 2.0.x device with a wrong clock.
func (w *clockWorld) pushOld(device *testDevice, id string, object localObject) {
	w.t.Helper()
	ctx := context.Background()
	w.sync(device, 0)
	session := device.engine.session
	listed, err := session.list(ctx, "")
	if err != nil {
		w.t.Fatal(err)
	}
	blob, err := session.seal(id, object, true)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := session.push(ctx, listed.Head, []WireObject{{ID: id, Blob: blob}}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *clockWorld) groupObject(name string, at int64) localObject {
	w.t.Helper()
	payload, err := marshalObject(groupObject{ID: w.group, Name: name, CreatedAt: 1, UpdatedAt: at})
	if err != nil {
		w.t.Fatal(err)
	}
	return localObject{KindGroup, payload}
}

func inDays(days int) int64 { return time.Now().AddDate(0, 0, days).UnixMilli() }

func hasWarning(report SyncReport, part string) bool {
	return strings.Contains(strings.Join(report.Warnings, "\n"), part)
}

// H1: a pulled future version V must NEVER be stamped "now" by a receiving device and must NOT beat a real local edit
// or local deletion. Covers all four cases:
//  1. remote future vs local newer edit
//  2. remote future vs local older edit
//  3. remote future vs local deletion
//  4. remote future on a fresh device (wins at minimal timestamp 1, never stamped "now", beaten by any real edit/deletion)
func TestPulledFutureNeverBeatsLocalEditOrDeletion(t *testing.T) {
	t.Run("remote future vs local newer edit", func(t *testing.T) {
		w := newClockWorld(t)
		old, b := newTestDevice(t), newTestDevice(t)
		w.put(b, "base", 100)
		w.sync(b, 0)
		w.edit(b, "newer-edit")
		w.sync(b, 0)
		w.pushOld(old, w.group, w.groupObject("future", inDays(300)))

		report := w.sync(b, 0)
		if !hasWarning(report, "newer-edit") {
			t.Fatalf("expected report to name the object, got warnings %v", report.Warnings)
		}
		w.expect("newer-edit", b)
	})

	t.Run("remote future vs local older edit", func(t *testing.T) {
		w := newClockWorld(t)
		old, b := newTestDevice(t), newTestDevice(t)
		w.put(b, "older-edit", 100)
		w.sync(b, 0)
		// Even though local timestamp (100) is older than now, b cannot prove "future" was based on "older-edit".
		w.pushOld(old, w.group, w.groupObject("future", inDays(300)))

		report := w.sync(b, 0)
		if !hasWarning(report, "older-edit") {
			t.Fatalf("expected report to name the object, got warnings %v", report.Warnings)
		}
		name, at := w.row(b)
		if name != "older-edit" || at != 100 {
			t.Fatalf("local older edit was altered: got %q at %d", name, at)
		}
	})

	t.Run("remote future vs local deletion", func(t *testing.T) {
		ctx := context.Background()
		w := newClockWorld(t)
		old, b := newTestDevice(t), newTestDevice(t)
		w.put(b, "to-delete", 100)
		w.sync(b, 0)
		if err := b.db.GroupDelete(ctx, w.group); err != nil {
			t.Fatal(err)
		}
		w.sync(b, 0)
		w.pushOld(old, w.group, w.groupObject("future-resurrect", inDays(300)))

		report := w.sync(b, 0)
		if !hasWarning(report, "future-resurrect") {
			t.Fatalf("expected report to name the object, got warnings %v", report.Warnings)
		}
		if name, _ := w.row(b); name != "" {
			t.Fatalf("deleted group was resurrected as %q", name)
		}
		at, err := b.db.SyncTombstoneTime(ctx, w.group)
		if err != nil || at == 0 || at > inDays(1) {
			t.Fatalf("tombstone corrupted: at=%d err=%v", at, err)
		}
	})

	t.Run("remote future on fresh device", func(t *testing.T) {
		ctx := context.Background()
		w := newClockWorld(t)
		old, fresh, editor := newTestDevice(t), newTestDevice(t), newTestDevice(t)
		w.pushOld(old, w.group, w.groupObject("future", inDays(300)))

		// Fresh device has no local copy: takes "future" at minimal timestamp 1, never stamped "now", never pushed back.
		report := w.sync(fresh, 0)
		if report.Pushed != 0 {
			t.Fatalf("fresh device must not push restamped future object back; pushed=%d", report.Pushed)
		}
		name, at := w.row(fresh)
		if name != "future" || at != 1 {
			t.Fatalf("fresh device got %q at %d, want \"future\" at 1", name, at)
		}

		// A real edit from another device immediately beats the minimal timestamp 1.
		w.put(editor, "real-edit", time.Now().UnixMilli())
		w.sync(editor, 0)
		w.sync(fresh, 0)
		w.expect("real-edit", fresh, editor)

		// And a real deletion also beats a fresh device's minimal timestamp 1.
		fresh2 := newTestDevice(t)
		group2 := ids.New()
		payload, err := marshalObject(groupObject{ID: group2, Name: "future-2", CreatedAt: 1, UpdatedAt: inDays(300)})
		if err != nil {
			t.Fatal(err)
		}
		w.pushOld(old, group2, localObject{KindGroup, payload})
		w.sync(fresh2, 0)
		row, err := fresh2.db.GroupGet(ctx, group2)
		if err != nil || row.Name != "future-2" || row.UpdatedAt != 1 {
			t.Fatalf("fresh2 got %+v, err=%v", row, err)
		}
		tombstonePayload, err := marshalObject(tombstoneObject{TargetKind: KindGroup, DeletedAt: time.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		w.pushOld(editor, group2, localObject{KindTombstone, tombstonePayload})
		w.sync(fresh2, 0)
		if _, err := fresh2.db.GroupGet(ctx, group2); !isNotFound(err) {
			t.Fatalf("expected group2 to be deleted on fresh2, err=%v", err)
		}
	})
}

// M1: two alternating future versions must not cause an infinite push loop and must not lose a sane edit.
func TestAlternatingFutureVersionsDoNotLoopOrLoseSaneEdit(t *testing.T) {
	w := newClockWorld(t)
	old1, old2, b := newTestDevice(t), newTestDevice(t), newTestDevice(t)
	w.put(b, "sane-edit", time.Now().UnixMilli())
	w.sync(b, 0)

	v1 := w.groupObject("future-1", inDays(300))
	v2 := w.groupObject("future-2", inDays(400))

	totalPushed := 0
	for round := range futureAnswerLimit + 4 {
		if round%2 == 0 {
			w.pushOld(old1, w.group, v1)
		} else {
			w.pushOld(old2, w.group, v2)
		}
		report := w.sync(b, 0)
		totalPushed += report.Pushed
		if round >= futureAnswerLimit && report.Pushed != 0 {
			t.Fatalf("round %d: expected rate limit to stop push loop, but pushed %d", round, report.Pushed)
		}
		w.expect("sane-edit", b)
	}
	if totalPushed > futureAnswerLimit {
		t.Fatalf("total pushed %d exceeded daily limit %d", totalPushed, futureAnswerLimit)
	}

	// While rate-limited against repeated future versions, a brand new local edit still pushes immediately.
	w.edit(b, "newer-local-edit")
	if report := w.sync(b, 0); report.Pushed != 1 {
		t.Fatalf("expected new local edit to push once, pushed=%d warnings=%v", report.Pushed, report.Warnings)
	}
	w.expect("newer-local-edit", b)
}

// M3: when the sync server's clock is >24h behind, normal sync continues for everyone and the warning names both clocks.
func TestServerClockBehindDoesNotHaltSyncAndNamesBothClocks(t *testing.T) {
	w := newClockWorld(t)
	a, b := newTestDevice(t), newTestDevice(t)
	const serverBehind = 48 * time.Hour

	w.put(a, "from-a", time.Now().UnixMilli())
	reportA := w.sync(a, serverBehind)
	if reportA.Pushed != 1 {
		t.Fatalf("server clock behind halted push on a: pushed=%d warnings=%v", reportA.Pushed, reportA.Warnings)
	}
	if !hasWarning(reportA, "this device") || !hasWarning(reportA, "sync server") {
		t.Fatalf("warning must name both clocks, got %v", reportA.Warnings)
	}

	reportB := w.sync(b, serverBehind)
	if reportB.Applied != 1 {
		t.Fatalf("server clock behind halted pull on b: applied=%d warnings=%v", reportB.Applied, reportB.Warnings)
	}
	if !hasWarning(reportB, "this device") || !hasWarning(reportB, "sync server") {
		t.Fatalf("warning must name both clocks, got %v", reportB.Warnings)
	}
	w.expect("from-a", a, b)

	// Device B can edit and push back normally too.
	w.edit(b, "from-b")
	if report := w.sync(b, serverBehind); report.Pushed != 1 {
		t.Fatalf("b failed to push while server clock behind: pushed=%d warnings=%v", report.Pushed, report.Warnings)
	}
	w.sync(a, serverBehind)
	w.expect("from-b", a, b)
}

// L1: Date headers from HTTP error responses (>=400) or cached responses (Age header present) must be ignored.
func TestClockReadingIgnoresErrorAndCachedResponses(t *testing.T) {
	client := &remoteClient{}
	now := time.Now().UTC()

	// Seed with a valid 200 OK uncached response matching local clock.
	valid := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Date": {now.Format(http.TimeFormat)}},
	}
	client.recordClock(valid)
	if !client.clockReading().trusted() {
		t.Fatalf("expected valid 200 response to produce trusted clock reading, got %+v", client.clockReading())
	}

	// Error responses (>=400) with wild Date headers must not overwrite the reading.
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusInternalServerError, http.StatusBadGateway} {
		errResp := &http.Response{
			StatusCode: status,
			Header:     http.Header{"Date": {now.Add(-72 * time.Hour).Format(http.TimeFormat)}},
		}
		client.recordClock(errResp)
		if !client.clockReading().trusted() {
			t.Fatalf("HTTP %d error response poisoned clock reading: %+v", status, client.clockReading())
		}
	}

	// Cached 200 responses with an Age header (even Age: 0) must not overwrite the reading.
	for _, age := range []string{"3600", "0", ""} {
		cached := &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Date": {now.Add(-72 * time.Hour).Format(http.TimeFormat)},
				"Age":  {age},
			},
		}
		client.recordClock(cached)
		if !client.clockReading().trusted() {
			t.Fatalf("cached response (Age: %q) poisoned clock reading: %+v", age, client.clockReading())
		}
	}
}

// Only the device holding a future-dated object redates it once its own clock agrees with the server.
func TestHolderRedatesOwnFutureObjectsWhenClockIsSane(t *testing.T) {
	w := newClockWorld(t)
	a, b := newTestDevice(t), newTestDevice(t)
	w.put(a, "future-local", inDays(300))

	// While a's clock disagrees with the server, its future-dated local object is held back, not redated or pushed.
	report := w.sync(a, 48*time.Hour)
	if report.Pushed != 0 || !hasWarning(report, "this device") || !hasWarning(report, "sync server") {
		t.Fatalf("expected future local object held while skewed: pushed=%d warnings=%v", report.Pushed, report.Warnings)
	}

	// Once a's clock agrees with the server, a redates its own local object to now and pushes it.
	report = w.sync(a, 0)
	if report.Pushed != 1 || !hasWarning(report, "dated more than 24 hours ahead") {
		t.Fatalf("expected a to redate and push: pushed=%d warnings=%v", report.Pushed, report.Warnings)
	}
	w.sync(b, 0)
	w.expect("future-local", a, b)
	w.quiet(a, b)
}

// Two devices healing future-dated copies at the same moment converge cleanly with sane timestamps.
func TestTwoDevicesHealingAtSameMoment(t *testing.T) {
	for _, tc := range []struct {
		name     string
		nameA    string
		nameB    string
		wantSame bool
	}{
		{name: "same content", nameA: "shared-future", nameB: "shared-future", wantSame: true},
		{name: "diverging content", nameA: "future-a", nameB: "future-b", wantSame: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newClockWorld(t)
			a, b := newTestDevice(t), newTestDevice(t)
			w.put(a, tc.nameA, inDays(300))
			w.put(b, tc.nameB, inDays(300))

			// Both heal with sane clocks back-to-back.
			w.sync(a, 0)
			w.sync(b, 0)
			w.sync(a, 0)
			w.sync(b, 0)

			gotA, atA := w.row(a)
			gotB, atB := w.row(b)
			if gotA != gotB || gotA == "" {
				t.Fatalf("devices did not converge: a=%q (%d), b=%q (%d)", gotA, atA, gotB, atB)
			}
			if atA > time.Now().Add(time.Hour).UnixMilli() || atB > time.Now().Add(time.Hour).UnixMilli() {
				t.Fatalf("timestamps still in future: a=%d, b=%d", atA, atB)
			}
			if tc.wantSame && gotA != tc.nameA {
				t.Fatalf("got %q, want %q", gotA, tc.nameA)
			}
			w.quiet(a, b)
		})
	}
}

// A clock corrected (or broken) mid-round is reflected before redating/pushing.
func TestClockCorrectedDuringARound(t *testing.T) {
	t.Run("corrected mid-round allows redating", func(t *testing.T) {
		w := newClockWorld(t)
		a, b := newTestDevice(t), newTestDevice(t)
		// Establish session and seed a remote object so the round performs both list and pull.
		w.put(b, "other", time.Now().UnixMilli())
		w.sync(b, 0)
		w.sync(a, 0)

		localFutureID := ids.New()
		putDeviceGroup(t, a, localFutureID, nil, "healed-mid-round", inDays(300))
		// Edit b's group so a has something to pull.
		w.edit(b, "other-updated")
		w.sync(b, 0)

		var calls atomic.Int32
		w.server.setAnswer(func(req proxiedRequest, response *httptest.ResponseRecorder) {
			// First response (/sync/v2/ids) looks 48h skewed; subsequent responses (/sync/v2/pull, push) are sane.
			if calls.Add(1) == 1 {
				response.Header().Set("Date", time.Now().Add(-48*time.Hour).UTC().Format(http.TimeFormat))
			} else {
				response.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
			}
		})
		report := syncDevice(t, a, w.server, "alice", "alice-pw-123")
		if report.Pushed != 1 {
			t.Fatalf("expected mid-round clock correction to allow redating and pushing: pushed=%d warnings=%v", report.Pushed, report.Warnings)
		}
		row, err := a.db.GroupGet(context.Background(), localFutureID)
		if err != nil || row.Name != "healed-mid-round" || row.UpdatedAt > time.Now().Add(time.Hour).UnixMilli() {
			t.Fatalf("expected localFutureID redated to sane time, got %+v err=%v", row, err)
		}
	})

	t.Run("skewed mid-round prevents redating", func(t *testing.T) {
		w := newClockWorld(t)
		a, b := newTestDevice(t), newTestDevice(t)
		w.put(b, "other", time.Now().UnixMilli())
		w.sync(b, 0)
		w.sync(a, 0)

		localFutureID := ids.New()
		putDeviceGroup(t, a, localFutureID, nil, "stay-held", inDays(300))
		w.edit(b, "other-updated-2")
		w.sync(b, 0)

		var calls atomic.Int32
		w.server.setAnswer(func(req proxiedRequest, response *httptest.ResponseRecorder) {
			// First response (/sync/v2/ids) is sane; pull response reveals 48h skew.
			if calls.Add(1) == 1 {
				response.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
			} else {
				response.Header().Set("Date", time.Now().Add(-48*time.Hour).UTC().Format(http.TimeFormat))
			}
		})
		report := syncDevice(t, a, w.server, "alice", "alice-pw-123")
		if report.Pushed != 0 {
			t.Fatalf("expected mid-round skew to prevent redating/pushing: pushed=%d warnings=%v", report.Pushed, report.Warnings)
		}
		row, err := a.db.GroupGet(context.Background(), localFutureID)
		if err != nil || row.UpdatedAt <= inDays(1) {
			t.Fatalf("expected localFutureID to remain untouched when skewed mid-round, got %+v err=%v", row, err)
		}
	})
}

// When in doubt, the stricter AI permission stays.
func TestStricterAIPermissionStaysOnFutureConflict(t *testing.T) {
	ctx := context.Background()

	readPerm := func(t *testing.T, d *testDevice) (guard.Config, int64, bool) {
		t.Helper()
		key := guard.PermissionSettingKeyForUser(ctx)
		raw, found, err := d.db.SettingGet(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return guard.Config{}, 0, false
		}
		var cfg guard.Config
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		rev, _, err := d.engine.settingRevision(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Normalized(), rev, true
	}

	writePerm := func(t *testing.T, d *testDevice, cfg guard.Config, at int64) {
		t.Helper()
		encoded, err := json.Marshal(cfg.Normalized())
		if err != nil {
			t.Fatal(err)
		}
		if err := d.engine.settingPut(ctx, guard.PermissionSettingKeyForUser(ctx), string(encoded), at); err != nil {
			t.Fatal(err)
		}
	}

	permPayload := func(t *testing.T, cfg guard.Config, at int64) localObject {
		t.Helper()
		cfg = cfg.Normalized()
		payload, err := marshalObject(aiPermissionObject{
			ID:          "global",
			Mode:        string(cfg.Mode),
			DangerRules: cfg.DangerRules,
			UpdatedAt:   at,
		})
		if err != nil {
			t.Fatal(err)
		}
		return localObject{KindAIPermission, payload}
	}

	enablePermOptIn := func(t *testing.T, d *testDevice) {
		t.Helper()
		if err := d.db.SetAIPermissionSyncOptIn(ctx, d.engine.session.userID, true); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("local stricter ReadOnly beats remote future FullAccess", func(t *testing.T) {
		w := newClockWorld(t)
		old, b := newTestDevice(t), newTestDevice(t)
		w.sync(b, 0)
		enablePermOptIn(t, b)
		writePerm(t, b, guard.Config{Mode: guard.ReadOnly, DangerRules: []string{"rm -rf"}}, time.Now().UnixMilli())
		w.sync(b, 0)

		w.pushOld(old, "global", permPayload(t, guard.Config{Mode: guard.FullAccess}, inDays(300)))
		report := w.sync(b, 0)
		if !hasWarning(report, "stricter AI permission") {
			t.Fatalf("expected stricter AI permission warning, got %v", report.Warnings)
		}
		cfg, rev, found := readPerm(t, b)
		if !found || cfg.Mode != guard.ReadOnly || !slices.Contains(cfg.DangerRules, "rm -rf") || rev > inDays(1) {
			t.Fatalf("got cfg=%+v rev=%d found=%v", cfg, rev, found)
		}
	})

	t.Run("remote future stricter ReadOnly tightens local FullAccess and merges danger rules", func(t *testing.T) {
		w := newClockWorld(t)
		old, b := newTestDevice(t), newTestDevice(t)
		w.sync(b, 0)
		enablePermOptIn(t, b)
		writePerm(t, b, guard.Config{Mode: guard.FullAccess, DangerRules: []string{"local-rule"}}, time.Now().UnixMilli())
		w.sync(b, 0)

		w.pushOld(old, "global", permPayload(t, guard.Config{Mode: guard.ReadOnly, DangerRules: []string{"remote-rule"}}, inDays(300)))
		report := w.sync(b, 0)
		if !hasWarning(report, "stricter AI permission") {
			t.Fatalf("expected stricter AI permission warning, got %v", report.Warnings)
		}
		cfg, rev, found := readPerm(t, b)
		if !found || cfg.Mode != guard.ReadOnly || rev > inDays(1) {
			t.Fatalf("expected stricter ReadOnly with sane rev, got cfg=%+v rev=%d found=%v", cfg, rev, found)
		}
		if !slices.Contains(cfg.DangerRules, "local-rule") || !slices.Contains(cfg.DangerRules, "remote-rule") {
			t.Fatalf("expected union of danger rules, got %v", cfg.DangerRules)
		}
	})

	t.Run("fresh device refuses future FullAccess looser than default ReadWrite", func(t *testing.T) {
		w := newClockWorld(t)
		old, fresh := newTestDevice(t), newTestDevice(t)
		w.sync(fresh, 0)
		enablePermOptIn(t, fresh)

		w.pushOld(old, "global", permPayload(t, guard.Config{Mode: guard.FullAccess}, inDays(300)))
		report := w.sync(fresh, 0)
		if !hasWarning(report, "stricter AI permission") {
			t.Fatalf("expected stricter AI permission warning, got %v", report.Warnings)
		}
		if cfg, _, found := readPerm(t, fresh); found {
			t.Fatalf("fresh device must not adopt future FullAccess; got %+v", cfg)
		}
	})

	t.Run("fresh device adopts future ReadOnly at minimal timestamp 1", func(t *testing.T) {
		w := newClockWorld(t)
		old, fresh := newTestDevice(t), newTestDevice(t)
		w.sync(fresh, 0)
		enablePermOptIn(t, fresh)

		w.pushOld(old, "global", permPayload(t, guard.Config{Mode: guard.ReadOnly}, inDays(300)))
		w.sync(fresh, 0)
		cfg, rev, found := readPerm(t, fresh)
		if !found || cfg.Mode != guard.ReadOnly || rev != 1 {
			t.Fatalf("expected fresh device to adopt ReadOnly at rev 1, got cfg=%+v rev=%d found=%v", cfg, rev, found)
		}
	})
}

// A slow device (clock reset) leaves good server objects untouched and names both clocks in its warning.
func TestSlowClockLeavesServerObjectsAlone(t *testing.T) {
	w := newClockWorld(t)
	a, b := newTestDevice(t), newTestDevice(t)
	w.put(a, "base", inDays(300))
	w.pushOld(b, w.group, w.groupObject("good", inDays(300)))
	b = newTestDevice(t)
	before, at := w.row(a)
	for range maxPendingRounds + 2 {
		for _, device := range []*testDevice{a, b} {
			report := w.sync(device, -300*24*time.Hour)
			if report.Pushed != 0 || !hasWarning(report, "this device") || !hasWarning(report, "sync server") {
				t.Fatalf("pushed=%d warnings=%v", report.Pushed, report.Warnings)
			}
		}
	}
	if name, now := w.row(a); name != before || now != at {
		t.Fatalf("the group became %q dated %d", name, now)
	}
}

// Every mutable kind can be redated locally by the device that holds it (on an E2EE account).
func TestEveryKindIsRedatedLocally(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "phone")
	enableAllKinds(t, a, w.account.userID)
	enableAllKinds(t, b, w.account.userID)
	putEveryKind(t, a, w.account.userID)
	if err := a.engine.syncTombstonePut(ctx, ids.New(), KindSnippet, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	a.round(t)
	b.round(t)
	collect := func(client *e2eeClient) map[string]localObject {
		objects, err := client.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), w.account.userID)
		if err != nil {
			t.Fatal(err)
		}
		return objects
	}
	fixed := func(object localObject) bool {
		return object.kind == KindTranscript || object.kind == KindAIGrant || object.kind == KindSnippetSteps
	}
	for id, object := range collect(a) {
		if fixed(object) {
			continue
		}
		if done, err := a.engine.restampLocal(ctx, w.account.userID, id, object, inDays(300)); err != nil || !done {
			t.Fatalf("%s %s was not restamped: %v", object.kind, id, err)
		}
	}
	a.round(t)
	b.round(t)
	for index, client := range []*e2eeClient{a, b, a, b} {
		if report := client.round(t); report.Pushed != 0 {
			t.Fatalf("round %d still pushed %d: %v", index, report.Pushed, report.Warnings)
		}
	}
	here, there := collect(a), collect(b)
	for id, object := range here {
		if localRevision(object.kind, object.plaintext) > inDays(1) {
			t.Errorf("%s %s is still dated in the future", object.kind, id)
		}
		if string(there[id].plaintext) != string(object.plaintext) {
			t.Errorf("%s %s differs: %.120q and %.120q", object.kind, id, object.plaintext, there[id].plaintext)
		}
	}
}

// An AI grant from a slightly fast clock waits instead of being marked reconciled or overwritten.
func TestPermissionFromAFastClockWaits(t *testing.T) {
	ctx := context.Background()
	w := newClockWorld(t)
	old, b := newTestDevice(t), newTestDevice(t)
	w.sync(b, 0)
	if err := b.db.SetAIGrantSyncOptIn(ctx, b.engine.session.userID, true); err != nil {
		t.Fatal(err)
	}
	id := aiGrantDevicePrefix + "dev-1"
	payload, err := marshalObject(aiGrantDeviceObject{ID: id, DeviceID: "dev-1", Kinds: []string{"read"}, UpdatedAt: time.Now().Add(20 * time.Minute).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	w.pushOld(old, id, localObject{KindAIGrant, payload})
	for round := range maxPendingRounds + 2 {
		if report := w.sync(b, 0); report.Pulled == 0 || report.Pushed != 0 || !hasWarning(report, "ahead of the local clock") {
			t.Fatalf("round %d: pulled %d, pushed %d, warnings %v", round, report.Pulled, report.Pushed, report.Warnings)
		}
	}
}

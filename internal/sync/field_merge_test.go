package sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type mergeWorld struct {
	t      *testing.T
	server *testSyncServer
	userID string
	a, b   *testDevice
}

func newMergeWorld(t *testing.T) *mergeWorld {
	server := newTestSyncServer(t)
	userID, _ := seedTestSyncUser(t, server.db, "alice", "alice-pw-123")
	return &mergeWorld{t: t, server: server, userID: userID, a: newTestDevice(t), b: newTestDevice(t)}
}

func (w *mergeWorld) sync(devices ...*testDevice) (last SyncReport) {
	w.t.Helper()
	for _, device := range devices {
		last = syncDevice(w.t, device, w.server, "alice", "alice-pw-123")
	}
	return last
}

// settled expects that the devices hold the same and that three more rounds send nothing.
func (w *mergeWorld) settled(devices ...*testDevice) {
	w.t.Helper()
	for round := range 3 {
		for index, device := range devices {
			if report := w.sync(device); report.Pushed != 0 {
				w.t.Fatalf("round %d: device %d still pushed %d, warnings %v", round, index, report.Pushed, report.Warnings)
			}
		}
	}
	want := w.replica(devices[0])
	for index, device := range devices[1:] {
		if got := w.replica(device); !reflect.DeepEqual(got, want) {
			w.t.Fatalf("device %d holds\n%v\nwant\n%v", index+1, got, want)
		}
	}
}

func (w *mergeWorld) replica(device *testDevice) map[string]string {
	w.t.Helper()
	objects, err := device.engine.collectLocalObjects(context.Background(), &SyncReport{}, allKindOptIn(), w.userID)
	if err != nil {
		w.t.Fatal(err)
	}
	result := map[string]string{}
	for id, object := range objects {
		if mergedKind(object.kind) || object.kind == KindTombstone {
			result[id] = object.kind + string(object.plaintext)
		}
	}
	return result
}

func (w *mergeWorld) host(device *testDevice, id string) store.AssetRow {
	w.t.Helper()
	row, err := device.db.AssetGet(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return row
}

func (w *mergeWorld) editHost(device *testDevice, id string, at int64, edit func(*store.AssetRow)) {
	w.t.Helper()
	row := w.host(device, id)
	edit(&row)
	row.UpdatedAt = at
	putDeviceAsset(w.t, device, row)
}

func setOption(key string, value any) func(*store.AssetRow) {
	return func(row *store.AssetRow) {
		options := map[string]any{}
		_ = json.Unmarshal([]byte(row.OptionsJSON), &options)
		if options[key] = value; value == nil {
			delete(options, key)
		}
		encoded, _ := json.Marshal(options)
		row.OptionsJSON = string(encoded)
	}
}

func hostOption(row store.AssetRow, key string) string {
	options := map[string]json.RawMessage{}
	_ = json.Unmarshal([]byte(row.OptionsJSON), &options)
	return string(options[key])
}

func newHost(id string) store.AssetRow {
	return store.AssetRow{ID: id, Kind: "ssh", Name: "host", Host: new("10.0.0.1"), Port: new(int32(22)), Username: new("root"), AuthKind: new("password"),
		OptionsJSON: `{"encoding":"utf-8","startupCommand":"uptime","password":"opt-secret"}`, Tags: "one, two", Note: "note", CreatedAt: 1, UpdatedAt: 100}
}

type hostEdit struct {
	name string
	edit func(*store.AssetRow)
	done func(store.AssetRow) bool
}

func hostEdits(group string) []hostEdit {
	return []hostEdit{
		{"name", func(r *store.AssetRow) { r.Name = "renamed" }, func(r store.AssetRow) bool { return r.Name == "renamed" }},
		{"note", func(r *store.AssetRow) { r.Note = "" }, func(r store.AssetRow) bool { return r.Note == "" }},
		{"group", func(r *store.AssetRow) { r.GroupID = &group }, func(r store.AssetRow) bool { return text(r.GroupID) == group }},
		{"sort", func(r *store.AssetRow) { r.Sort = 7 }, func(r store.AssetRow) bool { return r.Sort == 7 }},
		{"tag added", func(r *store.AssetRow) { r.Tags += ", three" }, func(r store.AssetRow) bool { return strings.Contains(r.Tags, "three") }},
		{"tag removed", func(r *store.AssetRow) { r.Tags = strings.Replace(r.Tags, "one, ", "", 1) }, func(r store.AssetRow) bool { return !strings.Contains(r.Tags, "one") }},
		{"port", func(r *store.AssetRow) { r.Port = new(int32(2222)) }, func(r store.AssetRow) bool { return *r.Port == 2222 }},
		{"start command", setOption("startupCommand", "htop"), func(r store.AssetRow) bool { return hostOption(r, "startupCommand") == `"htop"` }},
		{"option removed", setOption("encoding", nil), func(r store.AssetRow) bool { return hostOption(r, "encoding") == "" }},
		{"option added", setOption("terminalMode", "exec"), func(r store.AssetRow) bool { return hostOption(r, "terminalMode") == `"exec"` }},
	}
}

func TestEditsOfDifferentPartsOfAHostAreBothKept(t *testing.T) {
	w := newMergeWorld(t)
	group := ids.New()
	putDeviceGroup(t, w.a, group, nil, "group", 100)
	type pair struct {
		id          string
		first, last hostEdit
	}
	pairs := []pair{}
	edits := hostEdits(group)
	for i, first := range edits {
		for j, last := range edits {
			if i != j {
				pairs = append(pairs, pair{ids.New(), first, last})
				putDeviceAsset(t, w.a, newHost(pairs[len(pairs)-1].id))
			}
		}
	}
	w.sync(w.a, w.b)
	for index, pair := range pairs {
		// The device that syncs second has the newer time for every other host.
		w.editHost(w.a, pair.id, 300, pair.first.edit)
		w.editHost(w.b, pair.id, int64(200+index%2*200), pair.last.edit)
	}
	w.sync(w.a)
	if report := w.sync(w.b); len(report.Warnings) != 0 {
		t.Errorf("warnings %v", report.Warnings)
	}
	w.sync(w.a)
	for _, pair := range pairs {
		for index, device := range []*testDevice{w.a, w.b} {
			if row := w.host(device, pair.id); !pair.first.done(row) || !pair.last.done(row) {
				t.Errorf("device %d, %s and %s: %+v", index, pair.first.name, pair.last.name, row)
			}
		}
	}
	w.settled(w.a, w.b)
}

// Address, sign-in and every option that is not known to be harmless are never put together from two versions.
func TestAConnectionIsNeverPutTogetherFromTwoVersions(t *testing.T) {
	members := map[string]func(*store.AssetRow){
		"host": func(r *store.AssetRow) { r.Host = new("10.0.0.9") }, "port": func(r *store.AssetRow) { r.Port = new(int32(2222)) },
		"username": func(r *store.AssetRow) { r.Username = new("deploy") }, "authKind": func(r *store.AssetRow) { r.AuthKind = new("key") },
		"keyPath": func(r *store.AssetRow) { r.KeyPath = new("/keys/id") }, "password": setOption("password", "opt-other"),
		"trust": setOption("autoAcceptUnknownHost", true), "unknown": setOption("optionOfALaterVersion", "x"),
	}
	w := newMergeWorld(t)
	type pair struct{ id, first, last string }
	pairs := []pair{}
	for first := range members {
		for last := range members {
			if first != last {
				pairs = append(pairs, pair{ids.New(), first, last})
				putDeviceAsset(t, w.a, newHost(pairs[len(pairs)-1].id))
			}
		}
	}
	w.sync(w.a, w.b)
	want := map[string]store.AssetRow{}
	for index, pair := range pairs {
		w.editHost(w.a, pair.id, 300, members[pair.first])
		w.editHost(w.b, pair.id, int64(200+index%2*200), func(row *store.AssetRow) {
			members[pair.last](row)
			row.Note = "edited on b"
		})
		want[pair.id] = w.host([]*testDevice{w.a, w.b}[index%2], pair.id)
	}
	w.sync(w.a)
	report := w.sync(w.b)
	w.sync(w.a)
	connection := func(row store.AssetRow) string {
		object, _ := marshalObject(assetObjectFromRow(row))
		decoded, ok := decodeMerged(KindAsset, object)
		if !ok {
			t.Fatal("not decoded")
		}
		return decoded.units[unitConnection]
	}
	for _, pair := range pairs {
		for _, device := range []*testDevice{w.a, w.b} {
			row := w.host(device, pair.id)
			if connection(row) != connection(want[pair.id]) {
				t.Errorf("%s and %s: %s", pair.first, pair.last, connection(row))
			}
			if row.Note != "edited on b" {
				t.Errorf("%s and %s: the note was lost", pair.first, pair.last)
			}
		}
	}
	if len(report.Warnings) != len(pairs) {
		t.Errorf("%d warnings for %d conflicts", len(report.Warnings), len(pairs))
	}
	w.settled(w.a, w.b)
}

func TestAConflictNamesTheHostThePartAndTheDevice(t *testing.T) {
	for at, side := range map[int64]string{200: "another device", 400: "this device"} {
		w := newMergeWorld(t)
		id := ids.New()
		putDeviceAsset(t, w.a, newHost(id))
		w.sync(w.a, w.b)
		w.editHost(w.a, id, 300, setOption("password", "opt-first"))
		w.editHost(w.b, id, at, setOption("password", "opt-second"))
		w.sync(w.a)
		report := w.sync(w.b)
		if len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "host was changed on two devices in the same part (the connection settings)") ||
			!strings.Contains(report.Warnings[0], side) || strings.Contains(report.Warnings[0], "opt-") {
			t.Errorf("at %d: %q", at, report.Warnings)
		}
		if report := w.sync(w.b); len(report.Warnings) != 0 {
			t.Errorf("reported again: %q", report.Warnings)
		}
		w.sync(w.a)
		w.settled(w.a, w.b)
	}
}

// A host without a sign-in of its own uses the credential of its group, so a new address and a new group from two
// devices do not come together.
func TestAnInheritedSignInTiesTheGroupToTheAddress(t *testing.T) {
	for _, own := range []bool{false, true} {
		w := newMergeWorld(t)
		id, group := ids.New(), ids.New()
		putDeviceGroup(t, w.a, group, nil, "group", 100)
		row := newHost(id)
		if !own {
			row.AuthKind = nil
		}
		putDeviceAsset(t, w.a, row)
		w.sync(w.a, w.b)
		w.editHost(w.a, id, 300, func(row *store.AssetRow) { row.Host = new("10.0.0.9") })
		w.editHost(w.b, id, 400, func(row *store.AssetRow) { row.GroupID = &group })
		w.sync(w.a)
		report := w.sync(w.b)
		w.sync(w.a)
		got := w.host(w.a, id)
		if moved := text(got.GroupID) == group; !moved || (text(got.Host) == "10.0.0.9") != own || (len(report.Warnings) == 0) != own {
			t.Errorf("own sign-in %v: %+v, warnings %v", own, got, report.Warnings)
		}
		w.settled(w.a, w.b)
	}
}

func TestEditsOfDifferentPartsOfAGroupAndASnippetAreBothKept(t *testing.T) {
	ctx := context.Background()
	w := newMergeWorld(t)
	group, parent := ids.New(), ids.New()
	putDeviceGroup(t, w.a, parent, nil, "parent", 100)
	putDeviceGroup(t, w.a, group, nil, "group", 100)
	snippet, err := w.a.db.SnippetCreate(ctx, "snippet", "ls", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.sync(w.a, w.b)
	if _, err := w.a.db.GroupUpdate(ctx, group, store.GroupPatch{Name: new("renamed")}); err != nil {
		t.Fatal(err)
	}
	if err := w.a.db.SnippetUpdateFields(ctx, snippet.ID, store.SnippetPatch{Name: "renamed", Body: "ls"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.b.db.GroupUpdate(ctx, group, store.GroupPatch{ParentID: store.Value(parent), Defaults: &store.GroupDefaults{Username: "deploy"}}); err != nil {
		t.Fatal(err)
	}
	if err := w.b.db.SnippetUpdateFields(ctx, snippet.ID, store.SnippetPatch{Name: "snippet", Body: "ls -l"}); err != nil {
		t.Fatal(err)
	}
	w.sync(w.a, w.b, w.a)
	for index, device := range []*testDevice{w.a, w.b} {
		row, err := device.db.GroupGet(ctx, group)
		if err != nil || row.Name != "renamed" || text(row.ParentID) != parent || text(row.DefaultUsername) != "deploy" {
			t.Errorf("device %d: %+v, %v", index, row, err)
		}
		got, err := device.db.SnippetGet(ctx, snippet.ID)
		if err != nil || got.Name != "renamed" || got.Body != "ls -l" {
			t.Errorf("device %d: %+v, %v", index, got, err)
		}
	}
	w.settled(w.a, w.b)
}

func TestTheStepsOfASnippetMergeWithTheRestOfIt(t *testing.T) {
	ctx := context.Background()
	steps := []store.SnippetStep{{ID: "a", Name: "one", Command: "ls"}, {ID: "b", Name: "two", Command: "id"}}
	confirm := slices.Clone(steps)
	confirm[1].Confirm = true
	command := slices.Clone(steps)
	command[1].Command = "whoami"
	body := store.SnippetStepsBody(steps)
	patches := map[string]store.SnippetPatch{
		"rename":  {Name: "renamed", Body: body, Steps: steps},
		"option":  {Name: "snippet", Body: body, Steps: confirm},
		"command": {Name: "snippet", Steps: command},
		"remove":  {Name: "snippet", Body: body},
	}
	for _, test := range []struct {
		first, last string
		want        []store.SnippetStep
	}{
		{"rename", "option", confirm}, {"option", "rename", confirm},
		{"rename", "command", command}, {"command", "rename", command},
		{"rename", "remove", nil}, {"remove", "rename", nil},
	} {
		for _, aIsNewer := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s then %s, first newer %v", test.first, test.last, aIsNewer), func(t *testing.T) {
				w := newMergeWorld(t)
				row, err := w.a.db.SnippetCreateContent(ctx, "snippet", store.SnippetContent{Steps: steps}, nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				w.sync(w.a, w.b)
				edits := []func(){
					func() { err = w.a.db.SnippetUpdateFields(ctx, row.ID, patches[test.first]) },
					func() { err = w.b.db.SnippetUpdateFields(ctx, row.ID, patches[test.last]) },
				}
				if aIsNewer {
					slices.Reverse(edits)
				}
				for index, edit := range edits {
					if index == 1 {
						nextMillisecond()
					}
					if edit(); err != nil {
						t.Fatal(err)
					}
				}
				w.sync(w.a)
				if report := w.sync(w.b); len(report.Warnings) != 0 {
					t.Errorf("warnings %v", report.Warnings)
				}
				w.sync(w.a, w.b)
				for index, device := range []*testDevice{w.a, w.b} {
					got, err := device.db.SnippetGet(ctx, row.ID)
					if err != nil {
						t.Fatal(err)
					}
					held, err := store.DecodeSnippetSteps(got.Steps)
					if err != nil || got.Name != "renamed" || !slices.Equal(held, test.want) {
						t.Errorf("device %d: %q with %+v, %v", index, got.Name, held, err)
					}
				}
				w.settled(w.a, w.b)
			})
		}
	}
}

// Without the key there is nothing to compare with. This is also what a release without the merge does.
func TestWithoutTheKeyTheNewerVersionWinsAsAWhole(t *testing.T) {
	ctx := context.Background()
	w := newMergeWorld(t)
	w.b = newMasterTestDevice(t)
	w.b.vault.Lock()
	id := ids.New()
	putDeviceAsset(t, w.a, newHost(id))
	w.sync(w.a, w.b)
	w.editHost(w.a, id, 300, func(row *store.AssetRow) { row.Name = "renamed" })
	w.editHost(w.b, id, 400, func(row *store.AssetRow) { row.Note = "edited" })
	w.sync(w.a, w.b, w.a)
	if got := w.host(w.a, id); got.Name != "host" || got.Note != "edited" {
		t.Errorf("%+v", got)
	}
	var based int64
	if err := w.b.db.GORM().WithContext(ctx).Model(&store.SyncState{}).Where("base IS NOT NULL").Count(&based).Error; err != nil || based != 0 {
		t.Errorf("%d bases without a key, %v", based, err)
	}
	w.settled(w.a, w.b)
	// The device with the merge takes both changes when it is the second one.
	w.editHost(w.b, id, 500, func(row *store.AssetRow) { row.Note = "again" })
	w.editHost(w.a, id, 600, func(row *store.AssetRow) { row.Name = "renamed" })
	w.sync(w.b, w.a, w.b)
	if got := w.host(w.b, id); got.Name != "renamed" || got.Note != "again" {
		t.Errorf("%+v", got)
	}
	w.settled(w.a, w.b)
}

// A field of a later version would be dropped by a merge and the rest sent as the newest version.
func TestAVersionWithUnknownContentIsNotMerged(t *testing.T) {
	w := newMergeWorld(t)
	id := ids.New()
	putDeviceAsset(t, w.a, newHost(id))
	w.sync(w.a, w.b)
	row := w.host(w.a, id)
	row.Name, row.UpdatedAt = "renamed", 300
	payload := map[string]any{}
	encoded, err := marshalObject(assetObjectFromRow(row))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	payload["fieldOfALaterVersion"] = "x"
	pushLegacyObject(t, w.a, w.server, KindAsset, id, payload)
	w.editHost(w.b, id, 200, func(row *store.AssetRow) { row.Note = "edited" })
	w.sync(w.b)
	if got := w.host(w.b, id); got.Name != "renamed" || got.Note != "note" || got.UpdatedAt != 300 {
		t.Errorf("%+v", got)
	}
}

func TestABaseOfAnotherVersionOrKeyIsNotUsed(t *testing.T) {
	key, other := mergeKey{1}, mergeKey{2}
	blob, later := sha256.Sum256([]byte("a")), sha256.Sum256([]byte("b"))
	encoded := key.encode("id", mergeUnits{"name": "x"}, 5, blob[:])
	base, ok := key.decode(encoded, blob[:])
	if !ok || base.revision != 5 || key.changed(base, "id", "name", "x") || !key.changed(base, "id", "name", "y") || key.changed(base, "id", "note", "") {
		t.Fatalf("base %+v, %v", base, ok)
	}
	if _, ok := key.decode(encoded, later[:]); ok {
		t.Error("used for a later version")
	}
	if _, ok := other.decode(encoded, blob[:]); ok {
		t.Error("used with another key")
	}
	if _, ok := key.decode(encoded[:len(encoded)-1], blob[:]); ok {
		t.Error("used although it is cut")
	}
	encoded[0]++
	if _, ok := key.decode(encoded, blob[:]); ok {
		t.Error("used with another format")
	}
}

func TestTheBaseTellsNothingAboutAnOptionPassword(t *testing.T) {
	w := newMergeWorld(t)
	first, second := ids.New(), ids.New()
	putDeviceAsset(t, w.a, newHost(first))
	putDeviceAsset(t, w.a, newHost(second))
	w.sync(w.a, w.b)
	rows := map[*testDevice][]store.SyncState{}
	for _, device := range []*testDevice{w.a, w.b} {
		var states []store.SyncState
		if err := device.db.GORM().Where("object_id IN ?", []string{first, second}).Order("object_id").Find(&states).Error; err != nil {
			t.Fatal(err)
		}
		rows[device] = states
		object, _ := marshalObject(assetObjectFromRow(w.host(device, first)))
		decoded, _ := decodeMerged(KindAsset, object)
		for _, state := range states {
			if len(state.Base) <= mergeBaseUnitsAt {
				t.Fatalf("no base for %s", state.ObjectID)
			}
			for _, value := range []string{"opt-secret", decoded.units[unitConnection]} {
				plain := sha256.Sum256([]byte(value))
				if bytes.Contains(state.Base, plain[:8]) || bytes.Contains(state.Base, []byte("opt-secret")) {
					t.Error("the base holds a hash that anybody can compute")
				}
			}
		}
		fingerprints := func(state store.SyncState) map[string]bool {
			found := map[string]bool{}
			for rest := state.Base[mergeBaseUnitsAt:]; len(rest) > 0; rest = rest[mergeBaseUnitSize:] {
				found[string(rest[4:mergeBaseUnitSize])] = true
			}
			return found
		}
		one := fingerprints(states[0])
		for value := range fingerprints(states[1]) {
			if one[value] {
				t.Error("two hosts with the same settings can be told from their bases")
			}
		}
	}
	if bytes.Equal(rows[w.a][0].Base[mergeBaseUnitsAt:], rows[w.b][0].Base[mergeBaseUnitsAt:]) {
		t.Error("two devices use the same key")
	}
}

// What was in sync before the update gets its base in the first round, without sending anything.
func TestTheFirstRoundAfterTheUpdateRecordsBases(t *testing.T) {
	w := newMergeWorld(t)
	id := ids.New()
	putDeviceAsset(t, w.a, newHost(id))
	w.sync(w.a, w.b)
	if err := w.b.db.GORM().Model(&store.SyncState{}).Where("1 = 1").UpdateColumn("base", nil).Error; err != nil {
		t.Fatal(err)
	}
	if report := w.sync(w.b); report.Pushed != 0 || report.Pulled != 0 {
		t.Fatalf("pulled %d, pushed %d", report.Pulled, report.Pushed)
	}
	w.editHost(w.a, id, 300, func(row *store.AssetRow) { row.Name = "renamed" })
	w.editHost(w.b, id, 400, func(row *store.AssetRow) { row.Note = "edited" })
	w.sync(w.a, w.b)
	if got := w.host(w.b, id); got.Name != "renamed" || got.Note != "edited" {
		t.Errorf("%+v", got)
	}
}

func TestAnotherAccountOnTheDeviceClearsTheBases(t *testing.T) {
	w := newMergeWorld(t)
	w.server.createUser(t, "bob", "bob-pw-12345")
	putDeviceAsset(t, w.a, newHost(ids.New()))
	w.sync(w.a)
	syncDevice(t, w.a, w.server, "bob", "bob-pw-12345")
	var states []store.SyncState
	if err := w.a.db.GORM().Find(&states).Error; err != nil {
		t.Fatal(err)
	}
	for _, state := range states {
		if (state.UserID == w.userID) != (state.Base == nil) {
			t.Errorf("user %s: base %v", state.UserID, state.Base)
		}
	}
}

// The merged version was stored, and the app ended before the round recorded anything.
func TestAMergeRepeatedAfterACrashGivesTheSame(t *testing.T) {
	w := newMergeWorld(t)
	id := ids.New()
	putDeviceAsset(t, w.a, newHost(id))
	w.sync(w.a, w.b)
	w.editHost(w.a, id, 300, func(row *store.AssetRow) { row.Name, row.Port = "renamed", new(int32(2222)) })
	w.editHost(w.b, id, 200, func(row *store.AssetRow) { row.Note, row.Port = "edited", new(int32(2200)) })
	w.sync(w.a)
	var before store.SyncState
	if err := w.b.db.GORM().Where("object_id = ?", id).First(&before).Error; err != nil {
		t.Fatal(err)
	}
	w.server.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if strings.HasSuffix(request.path, "/push") {
			response.Code = 500
		}
	})
	_, _ = w.b.engine.Sync(context.Background(), w.b.config(w.server, "alice", "alice-pw-123"))
	w.server.setAnswer(nil)
	if err := w.b.db.GORM().Where("object_id = ?", id).Save(&before).Error; err != nil {
		t.Fatal(err)
	}
	w.sync(w.b, w.a)
	for _, device := range []*testDevice{w.a, w.b} {
		if got := w.host(device, id); got.Name != "renamed" || got.Note != "edited" || *got.Port != 2222 {
			t.Errorf("%+v", got)
		}
	}
	w.settled(w.a, w.b)
}

// Three devices edit the same few objects offline, with clocks up to two hours apart, one of them without the merge.
func TestDevicesThatEditAtRandomEndUpEqual(t *testing.T) {
	ctx := context.Background()
	for _, old := range []bool{false, true} {
		for seed := range uint64(6) {
			t.Run(fmt.Sprintf("seed %d, an old device %v", seed, old), func(t *testing.T) {
				random := rand.New(rand.NewPCG(seed, 1))
				w := newMergeWorld(t)
				devices := []*testDevice{w.a, w.b, newTestDevice(t)}
				if old {
					devices[2] = newMasterTestDevice(t)
					devices[2].vault.Lock()
				}
				groups := []string{ids.New(), ids.New(), ids.New()}
				hosts := []string{ids.New(), ids.New()}
				for _, id := range groups {
					putDeviceGroup(t, w.a, id, nil, "group", 100)
				}
				for _, id := range hosts {
					putDeviceAsset(t, w.a, newHost(id))
				}
				steps := []store.SnippetStep{{ID: "a", Name: "one", Command: "ls"}, {ID: "b", Name: "two", Command: "id"}}
				snippet, err := w.a.db.SnippetCreateContent(ctx, "snippet", store.SnippetContent{Steps: steps}, nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				w.sync(devices...)
				edits := hostEdits(groups[0])
				now := snippet.UpdatedAt
				for step := range 60 {
					which := random.IntN(len(devices))
					device := devices[which]
					at := now + int64(step*1000) + int64(which-1)*7_200_000
					switch random.IntN(5) {
					case 0, 1:
						id := hosts[random.IntN(len(hosts))]
						row := w.host(device, id)
						edits[random.IntN(len(edits))].edit(&row)
						row.Note = fmt.Sprint(random.IntN(3))
						row.UpdatedAt = max(row.UpdatedAt+1, at)
						putDeviceAsset(t, device, row)
					case 2:
						id := groups[random.IntN(len(groups))]
						patch := store.GroupPatch{Name: new(fmt.Sprint("group ", random.IntN(5)))}
						if random.IntN(2) == 0 {
							patch = store.GroupPatch{Sort: new(random.Int64N(9))}
						}
						if _, err := device.db.GroupUpdate(ctx, id, patch); err != nil {
							t.Fatal(err)
						}
					case 3:
						row, err := device.db.SnippetGet(ctx, snippet.ID)
						if err != nil {
							t.Fatal(err)
						}
						held, err := store.DecodeSnippetSteps(row.Steps)
						if err != nil {
							t.Fatal(err)
						}
						patch := store.SnippetPatch{Name: row.Name, Body: row.Body, Steps: held}
						switch {
						case random.IntN(2) == 0:
							patch.Name = fmt.Sprint("snippet ", random.IntN(5))
						case len(held) > 0 && random.IntN(3) > 0:
							held[0].Confirm = !held[0].Confirm
						case random.IntN(3) == 0:
							patch.Steps = nil
						default:
							patch.Steps = steps
						}
						if err := device.db.SnippetUpdateFields(ctx, snippet.ID, patch); err != nil {
							t.Fatal(err)
						}
					default:
						w.sync(device)
					}
				}
				w.sync(devices...)
				w.sync(devices...)
				w.sync(devices...)
				w.settled(devices...)
			})
		}
	}
}

// Another device sends between the pull and the push of a merge.
func TestAMergeIsRepeatedWhenTheServerMovedOn(t *testing.T) {
	w := newMergeWorld(t)
	id := ids.New()
	putDeviceAsset(t, w.a, newHost(id))
	w.sync(w.a, w.b)
	w.editHost(w.a, id, 300, func(row *store.AssetRow) { row.Name = "renamed" })
	w.sync(w.a)
	w.editHost(w.b, id, 200, func(row *store.AssetRow) { row.Note = "edited" })
	w.editHost(w.a, id, 400, func(row *store.AssetRow) { row.Port = new(int32(2222)) })
	raced := false
	w.server.setAnswer(func(request proxiedRequest, _ *httptest.ResponseRecorder) {
		if strings.HasSuffix(request.path, "/sync/v2/pull") && !raced {
			raced = true
			w.sync(w.a)
		}
	})
	report := w.sync(w.b)
	w.server.setAnswer(nil)
	if !raced || report.Conflicts != 1 {
		t.Fatalf("raced %v, conflicts %d", raced, report.Conflicts)
	}
	w.sync(w.a)
	for _, device := range []*testDevice{w.a, w.b} {
		if got := w.host(device, id); got.Name != "renamed" || got.Note != "edited" || *got.Port != 2222 {
			t.Errorf("%+v", got)
		}
	}
	w.settled(w.a, w.b)
}

// The merged version cannot be stored for a moment: the local one is not sent in place of it.
func TestAMergeThatCannotBeStoredIsTriedAgain(t *testing.T) {
	for _, action := range []string{"RAISE(IGNORE)", "RAISE(ABORT, 'busy')"} {
		w := newMergeWorld(t)
		id := ids.New()
		putDeviceAsset(t, w.a, newHost(id))
		w.sync(w.a, w.b)
		w.editHost(w.a, id, 300, func(row *store.AssetRow) { row.Name = "renamed" })
		w.editHost(w.b, id, 400, func(row *store.AssetRow) { row.Note = "edited" })
		w.sync(w.a)
		restore := failWrites(t, w.b, "BEFORE UPDATE ON asset WHEN NEW.name = 'renamed' BEGIN SELECT "+action+"; END")
		if report := w.sync(w.b); report.Pushed != 0 {
			t.Fatalf("%s: pushed %d", action, report.Pushed)
		}
		restore()
		w.sync(w.b, w.a)
		for _, device := range []*testDevice{w.a, w.b} {
			if got := w.host(device, id); got.Name != "renamed" || got.Note != "edited" {
				t.Errorf("%s: %+v", action, got)
			}
		}
		w.settled(w.a, w.b)
	}
}

// The other device moved the host into a group that cannot be stored here yet.
func TestAMergeWaitsForAMissingGroup(t *testing.T) {
	w := newMergeWorld(t)
	id, group := ids.New(), ids.New()
	putDeviceAsset(t, w.a, newHost(id))
	w.sync(w.a, w.b)
	putDeviceGroup(t, w.a, group, nil, "group", 200)
	w.editHost(w.a, id, 300, func(row *store.AssetRow) { row.GroupID = &group })
	w.editHost(w.b, id, 400, func(row *store.AssetRow) { row.Note = "edited" })
	w.sync(w.a)
	restore := failWrites(t, w.b, "BEFORE INSERT ON asset_group BEGIN SELECT RAISE(ABORT, 'busy'); END")
	w.sync(w.b)
	w.sync(w.a)
	if got := w.host(w.a, id); text(got.GroupID) != group {
		t.Fatalf("the other device lost the group: %+v", got)
	}
	restore()
	w.sync(w.b, w.b, w.a)
	for index, device := range []*testDevice{w.a, w.b} {
		if got := w.host(device, id); text(got.GroupID) != group || got.Note != "edited" {
			t.Errorf("device %d: %+v", index, got)
		}
	}
	w.settled(w.a, w.b)
}

func TestAnEncryptedAccountMergesToo(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "phone")
	id := ids.New()
	putDeviceAsset(t, a.testDevice, newHost(id))
	a.round(t)
	b.round(t)
	name, note := "renamed", "edited"
	if _, err := a.db.AssetUpdate(context.Background(), id, store.AssetPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.db.AssetUpdate(context.Background(), id, store.AssetPatch{Note: &note}); err != nil {
		t.Fatal(err)
	}
	a.round(t)
	b.round(t)
	a.round(t)
	for index, client := range []*e2eeClient{a, b} {
		row, err := client.db.AssetGet(context.Background(), id)
		if err != nil || row.Name != name || row.Note != note {
			t.Errorf("device %d: %+v, %v", index, row, err)
		}
		if report := client.round(t); report.Pushed != 0 {
			t.Errorf("device %d still pushed %d", index, report.Pushed)
		}
	}
}

package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
)

func hostPayload(id string, group, credential *string) []byte {
	encoded, _ := marshalObject(assetObject{ID: id, Name: "web", Kind: "ssh", GroupID: group, CredID: credential, OptionsJSON: "{}", Tags: "[]", CreatedAt: 1, UpdatedAt: 100})
	return encoded
}

func (w *workspaceWorld) kindItems(t *testing.T, kind string) map[string]E2EEWorkspaceItem {
	t.Helper()
	items := map[string]E2EEWorkspaceItem{}
	for _, item := range w.items(t, kind) {
		items[item.ID] = item
	}
	return items
}

func (w *workspaceWorld) giveUp(t *testing.T, request E2EEWorkspaceGiveUpRequest) E2EEWorkspaceGiveUpResult {
	t.Helper()
	result := must(w.app.service.E2EEWorkspaceGiveUp(context.Background(), request))
	if result.Problem != nil {
		t.Fatalf("give up = %+v", result.Problem)
	}
	return result
}

// accountRules returns the port forwarding rules as they are sealed in the account.
func (w *workspaceWorld) accountRules(t *testing.T) map[string]mergeset.Item {
	t.Helper()
	rules := map[string]mergeset.Item{}
	for _, text := range w.encrypted(t, w.app) {
		var preference preferenceObject
		if json.Unmarshal([]byte(text[strings.Index(text, "{"):]), &preference) != nil || preference.Key != account.ForwardRulesKey {
			continue
		}
		set, ok := account.ParseMergedPreference(preference.Key, preference.Value)
		if !ok {
			t.Fatalf("the list of the account is damaged: %s", text)
		}
		for _, item := range set.Items {
			rules[item.ID] = item
		}
	}
	return rules
}

// Every entry of a list is an item of its own: one that differs does not hold back the others, and settling it for the
// version of the account does not give up what only the server has.
func TestE2EEWorkspaceListsAreDecidedPerEntry(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	host, same, differs, removed, only, mine := ids.New(), ids.New(), ids.New(), ids.New(), ids.New(), ids.New()
	w.leave(t, host, KindAsset, hostPayload(host, nil, nil))
	id := preferenceObjectPrefix + account.ForwardRulesKey
	w.leave(t, id, KindPreference, forwardRules(100, forwardRuleEntry(same, host, 10, 8001), forwardRuleEntry(differs, host, 10, 8002),
		forwardRuleEntry(removed, host, 10, 8003), forwardRuleEntry(only, host, 10, 8004)))
	w.store(t, w.app, func(keys *e2ee.Keyring) []WireObject {
		return []WireObject{sealed(keys, KindPreference, id, forwardRules(200, forwardRuleEntry(same, host, 10, 8001), forwardRuleEntry(differs, host, 20, 9002),
			fmt.Sprintf(`{"id":%q,"at":20,"removed":true}`, removed), forwardRuleEntry(mine, host, 20, 9005)))}
	})
	before := w.accountRules(t)
	if len(before) != 4 {
		t.Fatalf("rules of the account = %+v", before)
	}
	if _, entries := w.inventory(t); entries["forwards"].Items != 4 || entries["forwards"].Open != 4 {
		t.Fatalf("forwards = %+v", entries["forwards"])
	}
	items := w.kindItems(t, "forwards")
	if len(items) != 4 || items[only].Name != "web" || len(items[only].References) != 1 || items[only].References[0].ID != host {
		t.Fatalf("items = %+v", items)
	}
	result := w.transfer(t, E2EEWorkspaceTransferRequest{})
	conflicts := map[string]E2EEWorkspaceConflict{}
	for _, conflict := range result.Conflicts {
		conflicts[conflict.ID] = conflict
	}
	if c := conflicts[differs]; result.Transferred != 3 || len(conflicts) != 2 || c.AccountUpdatedAt != 20 || c.ServerUpdatedAt != 10 || c.AccountDeleted ||
		!conflicts[removed].AccountDeleted || c.Name != "web" || result.Replaced != 0 || len(result.Waiting) != 0 {
		t.Fatalf("transfer = %+v", result)
	}
	after := w.accountRules(t)
	if len(after[only].Value) == 0 || len(after) != len(before)+1 {
		t.Fatalf("the entry that only the server has is not in the account: %+v", after)
	}
	for id, item := range before {
		if !reflect.DeepEqual(after[id], item) {
			t.Fatalf("entry %s of the account changed: %+v", id, after[id])
		}
	}

	// The version of the account counts only where there is one.
	both := []E2EEWorkspaceItemRef{conflicts[differs].E2EEWorkspaceItemRef, conflicts[removed].E2EEWorkspaceItemRef}
	if kept := w.giveUp(t, E2EEWorkspaceGiveUpRequest{KeepAccount: true, Items: both}); kept.GivenUp != 1 || kept.Missing != 1 {
		t.Fatalf("for the version of the account: %+v", kept)
	}
	inventory, entries := w.inventory(t)
	if entry := entries["forwards"]; entry.AccountKept != 1 || entry.Open != 1 || entry.GivenUp != 0 || inventory.Lost != 0 || inventory.AccountKept != 1 {
		t.Fatalf("forwards = %+v of %+v", entry, inventory)
	}
	requireReason(t, must(w.app.service.E2EEWorkspaceDelete(ctx, w.confirmation(t))).Problem, E2EEReasonWorkspaceOpen)
	// It can be taken back, and then the version of the server replaces the one of the account.
	if undone := w.giveUp(t, E2EEWorkspaceGiveUpRequest{Undo: true, Items: both[:1]}); undone.GivenUp != 1 {
		t.Fatalf("undo = %+v", undone)
	}
	if result = w.transfer(t, E2EEWorkspaceTransferRequest{UseServer: both}); result.Transferred != 2 || result.Replaced != 1 || len(result.Conflicts) != 0 {
		t.Fatalf("for the version of the server: %+v", result)
	}
	after = w.accountRules(t)
	if !strings.Contains(string(after[differs].Value), "8002") || after[removed].Removed || !reflect.DeepEqual(after[mine], before[mine]) {
		t.Fatalf("rules = %+v", after)
	}
	confirm := w.confirmation(t)
	if confirm.Deletable != 5 || confirm.Lost != 0 { // four rules and the host
		t.Fatalf("confirmation = %+v", confirm)
	}
	if status := must(w.app.service.E2EEWorkspaceDelete(ctx, confirm)); status.Problem != nil {
		t.Fatalf("delete = %+v", status.Problem)
	}
	if status := w.finished(t); status.Deleted != 5 || status.Left != 0 {
		t.Fatalf("done = %+v", status)
	}
}

// The other lists: model profiles, skills, voice profiles and the lists among the preferences.
func TestE2EEWorkspaceSplitsEveryList(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	w.leaveEverything(t)
	hidden := ids.New()
	set := func(key, value string) {
		t.Helper()
		if err := w.db.SettingSet(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	set(account.PreferenceUserKeyPrefix(w.account.userID)+"explorer.hiddenAssets", fmt.Sprintf(`{"items":[{"id":%q,"at":5},{"id":"gone","at":5,"removed":true}]}`, hidden))
	set("ai.production_environments.user."+w.account.userID, `["live","edge"]`)
	preferences := 0
	for kind, want := range map[string]int{"ai_profiles": 1, "ai_skills": 1, "voice_profiles": 1, "forwards": 1, "preferences": -1} {
		items := w.items(t, kind)
		if want >= 0 && len(items) != want {
			t.Errorf("%s = %+v, want %d", kind, items, want)
		}
		for _, item := range items {
			if strings.Contains(item.ID, "#") {
				preferences++
			}
			if item.ID == workspaceWhole || item.Name == "" || item.Records != 1 || item.Unavailable != "" {
				t.Errorf("%s: %+v", kind, item)
			}
		}
	}
	if preferences != 3 { // a hidden host and two environments
		t.Errorf("%d entries among the preferences", preferences)
	}
	w.transfer(t, E2EEWorkspaceTransferRequest{})
	all := strings.Join(slices.Collect(maps.Values(w.encrypted(t, w.app))), "\n")
	if _, entries := w.inventory(t); entries["preferences"].Open != 0 || !strings.Contains(all, hidden) || !strings.Contains(all, `"edge"`) || !strings.Contains(all, `"live"`) || strings.Contains(all, `"gone"`) {
		t.Fatalf("preferences = %+v, account = %s", entries["preferences"], all)
	}
	// A list whose entries cannot be told apart is one item, and nothing of it counts as copied.
	set("user.ai.skills."+w.account.userID, `{"overrides":[{"name":"a"},{"name":"a"}]}`)
	if items := w.items(t, "ai_skills"); len(items) != 1 || items[0].Unavailable != workspaceDamaged || items[0].State != E2EEWorkspaceOpen {
		t.Fatalf("items = %+v", items)
	}
}

// A copy counts only when the account has everything it refers to, or the user gave that up. The group and the host
// here refer to each other, so no order alone is enough.
func TestE2EEWorkspaceWaitsForReferences(t *testing.T) {
	w := newWorkspaceWorld(t)
	group, credential, host := ids.New(), ids.New(), ids.New()
	w.leave(t, credential, KindCredential, must(marshalObject(credentialObject{ID: credential, Name: "root", Kind: "password", Secret: "hunter2", UpdatedAt: 100})))
	w.leave(t, group, KindGroup, must(marshalObject(groupObject{ID: group, Name: "servers", CreatedAt: 1, UpdatedAt: 100, DefaultJumpAssetID: &host})))
	w.leave(t, host, KindAsset, hostPayload(host, &group, &credential))
	w.engine.vault.Lock() // the credential cannot be transferred now
	result := w.transfer(t, E2EEWorkspaceTransferRequest{})
	if result.Transferred != 1 || len(result.Waiting) != 1 || result.Waiting[0].ID != host || result.Waiting[0].Name != "web" ||
		len(result.Waiting[0].Missing) != 1 || result.Waiting[0].Missing[0].ID != credential || result.Waiting[0].Missing[0].Name != "root" {
		t.Fatalf("transfer = %+v", result)
	}
	if _, entries := w.inventory(t); entries["hosts"].Open != 1 || entries["groups"].Transferred != 1 {
		t.Fatalf("hosts = %+v, groups = %+v", entries["hosts"], entries["groups"])
	}
	item := w.kindItems(t, "hosts")[host]
	if len(item.References) != 2 || item.References[0].State != E2EEWorkspaceOpen || item.References[1].State != E2EEWorkspaceTransferred {
		t.Fatalf("references = %+v", item.References)
	}
	// Only the explicit decision about the credential lets the host count.
	w.giveUp(t, E2EEWorkspaceGiveUpRequest{Items: []E2EEWorkspaceItemRef{w.kindItems(t, "credentials")[credential].E2EEWorkspaceItemRef}})
	if result = w.transfer(t, E2EEWorkspaceTransferRequest{}); result.Transferred != 1 || len(result.Waiting) != 0 {
		t.Fatalf("after giving the credential up: %+v", result)
	}
}

// References are found wherever they are: in columns, in the options of a host, in a rule, a job and a template.
func TestE2EEWorkspaceFindsEveryReference(t *testing.T) {
	target := &workspaceItem{kind: workspaceKindNamed("hosts"), id: ids.New(), name: "jump"}
	short := &workspaceItem{kind: workspaceKindNamed("ai_profiles"), id: "main", name: "model"}
	view := &workspaceView{units: []*workspaceItem{target, short}, status: map[string]E2EEWorkspaceItemState{}}
	for text, want := range map[string]int{
		`{"groupId":"` + target.id + `"}`:                                 1,
		`{"optionsJson":"{\"jumpAssetId\":\"` + target.id + `\"}"}`:       1,
		`{"value":{"items":[{"value":{"assetId":"` + target.id + `"}}]}}`: 1,
		`{"value":{"items":[{"id":"` + target.id + `"}]}}`:                1,
		`{"modelProfileId":"main"}`:                                       1,
		`{"name":"main"}`:                                                 0,
		`{"note":"see ` + target.id + `"}`:                                0,
	} {
		if found := view.references(nil, []E2EEWorkspaceObject{{Payload: []byte(text)}}); len(found) != want {
			t.Errorf("%s: %+v, want %d", text, found, want)
		}
	}
}

// A copy in the account that lost its group is another version, never a transferred item.
func TestE2EEWorkspaceNoticesAStrippedCopy(t *testing.T) {
	w := newWorkspaceWorld(t)
	group, host := ids.New(), ids.New()
	w.leave(t, group, KindGroup, must(marshalObject(groupObject{ID: group, Name: "servers", CreatedAt: 1, UpdatedAt: 100})))
	w.leave(t, host, KindAsset, hostPayload(host, &group, nil))
	w.store(t, w.app, func(keys *e2ee.Keyring) []WireObject {
		return []WireObject{sealed(keys, KindAsset, host, hostPayload(host, nil, nil))}
	})
	result := w.transfer(t, E2EEWorkspaceTransferRequest{})
	if result.Transferred != 1 || len(result.Conflicts) != 1 || result.Conflicts[0].ID != host {
		t.Fatalf("transfer = %+v", result)
	}
}

// What was exported can be saved again, and no export replaces a file.
func TestE2EEWorkspaceExportAgain(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	w.files.kept[w.account.userID] = map[string]string{ids.New(): "first"}
	dir := t.TempDir()
	path := filepath.Join(dir, "server data.zip")
	export := func(request E2EEWorkspaceExportRequest) E2EEWorkspaceExportResult {
		t.Helper()
		return must(w.app.service.E2EEWorkspaceExport(ctx, request))
	}
	if result := export(E2EEWorkspaceExportRequest{Path: path}); result.Exported != 1 || result.Saved != 1 {
		t.Fatalf("export = %+v, %+v", result, result.Problem)
	}
	before := string(must(os.ReadFile(path)))
	w.files.mu.Lock()
	w.files.kept[w.account.userID][ids.New()] = "second"
	w.files.mu.Unlock()
	result := export(E2EEWorkspaceExportRequest{Path: path})
	requireReason(t, result.Problem, E2EEReasonWorkspaceFileExists)
	if string(must(os.ReadFile(path))) != before || filepath.Dir(result.Suggested) != dir || result.Path != "" {
		t.Fatalf("result = %+v", result)
	}
	if result = export(E2EEWorkspaceExportRequest{Path: result.Suggested}); result.Exported != 1 || result.Saved != 1 || len(readZip(t, result.Path)) != 2 {
		t.Fatalf("export = %+v, %+v", result, result.Problem)
	}
	// Again means everything, and an attempt that fails changes nothing.
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeWorkspaceExportPath {
			return cutBefore
		}
		return cutNever
	})
	again := E2EEWorkspaceExportRequest{Path: filepath.Join(dir, "again.zip"), Again: true}
	requireReason(t, export(again).Problem, E2EEReasonOffline)
	w.setCut(nil)
	if _, entries := w.inventory(t); entries[workspaceKeptFiles].Exported != 2 {
		t.Fatalf("a failed export changed what counts as exported: %+v", entries[workspaceKeptFiles])
	}
	if result = export(again); result.Saved != 2 || result.Exported != 0 || len(readZip(t, result.Path)) != 3 {
		t.Fatalf("again = %+v, %+v", result, result.Problem)
	}
	if result = export(E2EEWorkspaceExportRequest{Path: filepath.Join(dir, "nothing.zip")}); result.Path != "" || result.Saved != 0 {
		t.Fatalf("nothing is open: %+v", result)
	}
}

// The name is taken between the check and the end of an export.
func TestE2EEWorkspaceArchiveNeverReplaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.zip")
	archive := must(newWorkspaceArchive(path))
	defer archive.discard()
	if err := os.WriteFile(path, []byte("an earlier export"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.finish(context.Background()); !errors.Is(err, os.ErrExist) || string(must(os.ReadFile(path))) != "an earlier export" {
		t.Fatalf("finish = %v", err)
	}
}

// Another device writes to the list between the read and the push: both edits survive.
func TestE2EEWorkspaceTransferMeetsAnotherDevice(t *testing.T) {
	w := newWorkspaceWorld(t)
	other := w.approve(t, w.app, "phone")
	host, theirs, mine := ids.New(), ids.New(), ids.New()
	w.leave(t, host, KindAsset, hostPayload(host, nil, nil))
	id := preferenceObjectPrefix + account.ForwardRulesKey
	w.leave(t, id, KindPreference, forwardRules(100, forwardRuleEntry(theirs, host, 10, 8001)))
	var once atomic.Bool
	w.setAnswer(func(r proxiedRequest, _ *httptest.ResponseRecorder) {
		if r.path == e2eePathPrefix+"pull" && once.CompareAndSwap(false, true) {
			w.store(t, other, func(keys *e2ee.Keyring) []WireObject {
				return []WireObject{sealed(keys, KindPreference, id, forwardRules(200, forwardRuleEntry(mine, host, 20, 9001)))}
			})
		}
	})
	result := w.transfer(t, E2EEWorkspaceTransferRequest{Kinds: []string{"forwards"}})
	rules := w.accountRules(t)
	if !once.Load() || len(rules) != 2 || rules[mine].At != 20 || len(result.Waiting) != 1 {
		t.Fatalf("transfer = %+v, rules = %+v", result, rules)
	}
}

// Another device gets a complete copy whatever the order of arrival, and never sends a stripped one back. This is
// TestReferencesSurviveTheOrderOfArrival for an encrypted account.
func TestE2EEReferencesSurviveTheOrderOfArrival(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprint("interrupted=", interrupted), func(t *testing.T) { testE2EEReferenceOrder(t, interrupted) })
	}
}

func testE2EEReferenceOrder(t *testing.T, interrupted bool) {
	w := newWorkspaceWorld(t)
	group, credential := ids.New(), ids.New()
	var hosts []string
	objects := map[string]localObject{group: {KindGroup, must(marshalObject(groupObject{ID: group, Name: "servers", CreatedAt: 1, UpdatedAt: 100}))},
		credential: {KindCredential, must(marshalObject(credentialObject{ID: credential, Name: "root", Kind: "password", Secret: "hunter2", UpdatedAt: 100}))}}
	put := func(ids ...string) {
		w.store(t, w.app, func(keys *e2ee.Keyring) (wire []WireObject) {
			for _, id := range ids {
				wire = append(wire, sealed(keys, objects[id].kind, id, objects[id].plaintext))
			}
			return wire
		})
	}
	for range 12 {
		id := ids.New()
		hosts = append(hosts, id)
		objects[id] = localObject{KindAsset, hostPayload(id, &group, &credential)}
	}
	put(hosts...)
	device := w.approve(t, w.app, "phone")
	device.round(t)
	device.round(t)
	before := w.encrypted(t, w.app)
	put(group, credential)
	if interrupted { // the group and the credential do not get through, and the app starts again
		w.setCut(func(r proxiedRequest) cutConnection {
			if r.path == e2eePathPrefix+"pull" {
				return cutBefore
			}
			return cutNever
		})
		if report, err := device.service.Sync(context.Background()); err == nil {
			t.Fatalf("the round was not interrupted: %+v", report)
		}
		w.setCut(nil)
		device.restart(t)
	}
	device.round(t)
	device.round(t)
	want := w.encrypted(t, w.app)
	for _, id := range hosts {
		if before[id] == "" || want[id] != before[id] {
			t.Fatalf("the device replaced %s in the account", id)
		}
	}
	complete := 0
	for _, id := range hosts {
		row, err := device.db.AssetGet(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row.GroupID != nil && *row.GroupID == group && row.CredID != nil && *row.CredID == credential {
			complete++
		}
	}
	sealedComplete := 0
	for _, text := range want {
		if strings.Contains(text, `"groupId":"`+group+`"`) && strings.Contains(text, `"credId":"`+credential+`"`) {
			sealedComplete++
		}
	}
	if complete != len(hosts) || sealedComplete != len(hosts) {
		t.Fatalf("%d of %d hosts are complete on the device, %d in the account", complete, len(hosts), sealedComplete)
	}
}

// Only a version that the account really has can be kept. A missing object and a deleted one need the plain decision.
func TestE2EEWorkspaceKeepsOnlyWhatTheAccountHas(t *testing.T) {
	w := newWorkspaceWorld(t)
	absent, deleted, present := ids.New(), ids.New(), ids.New()
	for _, id := range []string{absent, deleted, present} {
		w.leave(t, id, KindAsset, hostPayload(id, nil, nil))
	}
	w.store(t, w.app, func(keys *e2ee.Keyring) []WireObject {
		return []WireObject{
			sealed(keys, KindTombstone, deleted, must(marshalObject(tombstoneObject{TargetKind: KindAsset, DeletedAt: 200}))),
			sealed(keys, KindAsset, present, []byte(strings.Replace(string(hostPayload(present, nil, nil)), `"web"`, `"other"`, 1))),
		}
	})
	items := w.kindItems(t, "hosts")
	result := w.giveUp(t, E2EEWorkspaceGiveUpRequest{KeepAccount: true, Items: []E2EEWorkspaceItemRef{
		items[absent].E2EEWorkspaceItemRef, items[deleted].E2EEWorkspaceItemRef, items[present].E2EEWorkspaceItemRef}})
	if _, entries := w.inventory(t); result.GivenUp != 1 || result.Missing != 2 || entries["hosts"].AccountKept != 1 || entries["hosts"].Open != 2 {
		t.Fatalf("result = %+v, hosts = %+v", result, entries["hosts"])
	}
	if items = w.kindItems(t, "hosts"); items[present].State != E2EEWorkspaceAccountKept {
		t.Fatalf("items = %+v", items)
	}
}

// A reference to something that no longer exists on the server either does not hold the item back.
func TestE2EEWorkspaceIgnoresADanglingReference(t *testing.T) {
	w := newWorkspaceWorld(t)
	host, gone := ids.New(), ids.New()
	payload := strings.Replace(string(hostPayload(host, nil, nil)), `"optionsJson":"{}"`, `"optionsJson":"{\"jumpAssetId\":\"`+gone+`\"}"`, 1)
	if !strings.Contains(payload, gone) {
		t.Fatal(payload)
	}
	w.leave(t, host, KindAsset, []byte(payload))
	if result := w.transfer(t, E2EEWorkspaceTransferRequest{}); result.Transferred != 1 || len(result.Waiting) != 0 {
		t.Fatalf("transfer = %+v", result)
	}
}

// Quick commands and layout templates are plain lists that sync replaces as a whole. A transfer joins them entry by
// entry, and never drops one that only the account has.
func TestE2EEWorkspacePlainListsAreDecidedPerEntry(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	user, host := w.account.userID, ids.New()
	w.leave(t, host, KindAsset, hostPayload(host, nil, nil))
	command := func(label, text string) string {
		return fmt.Sprintf(`{"label":%q,"text":%q,"appendEnter":true}`, label, text)
	}
	layout := func(id, name string) string {
		return fmt.Sprintf(`{"id":%q,"name":%q,"assetId":%q,"layout":{"type":"leaf"}}`, id, name, host)
	}
	lists := map[string][2][]string{
		quickCommandsKey:   {{command("disk", "df"), command("logs", "tail"), command("logs", "less"), command("up", "uptime")}, {command("disk", "df"), command("up", "w"), command("mine", "ls")}},
		layoutTemplatesKey: {{layout("a", "same"), layout("b", "theirs"), layout("c", "only theirs")}, {layout("a", "same"), layout("b", "mine"), layout("d", "only mine")}},
	}
	for key, list := range lists {
		if err := w.db.SettingSet(ctx, account.PreferenceUserKeyPrefix(user)+key, "["+strings.Join(list[0], ",")+"]"); err != nil {
			t.Fatal(err)
		}
		id := account.PreferenceObjectID(key)
		w.store(t, w.app, func(keys *e2ee.Keyring) []WireObject {
			return []WireObject{sealed(keys, KindPreference, id, must(marshalObject(preferenceObject{ID: id, Key: key, Value: json.RawMessage("[" + strings.Join(list[1], ",") + "]"), UpdatedAt: 50})))}
		})
	}
	names := func(key string) (names []string) {
		t.Helper()
		var payload preferenceObject
		text := w.encrypted(t, w.app)[account.PreferenceObjectID(key)]
		if err := json.Unmarshal([]byte(text[max(0, strings.Index(text, "{")):]), &payload); err != nil {
			t.Fatal(err)
		}
		var entries []map[string]any
		if err := json.Unmarshal(payload.Value, &entries); err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if key == quickCommandsKey {
				names = append(names, fmt.Sprint(entry["label"], "=", entry["text"]))
			} else {
				names = append(names, fmt.Sprint(entry["name"]))
			}
		}
		return names
	}
	require := func(key string, want ...string) {
		t.Helper()
		if got := names(key); !slices.Equal(got, want) {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	items := w.items(t, "preferences")
	if len(items) != 7 {
		t.Fatalf("items = %+v", items)
	}
	for _, item := range items {
		if item.Unavailable != "" || strings.HasSuffix(item.Name, ": ") || strings.Contains(item.ID, layoutTemplatesKey) != (len(item.References) == 1) {
			t.Errorf("item = %+v", item)
		}
	}
	result := w.transfer(t, E2EEWorkspaceTransferRequest{})
	// "up" and the layout "b" differ, and the second "logs" differs from the first.
	if len(result.Conflicts) != 3 || result.Replaced != 0 {
		t.Fatalf("transfer = %+v", result)
	}
	require(quickCommandsKey, "disk=df", "up=w", "mine=ls", "logs=tail")
	require(layoutTemplatesKey, "same", "mine", "only mine", "only theirs")

	var conflicts []E2EEWorkspaceItemRef
	for _, conflict := range result.Conflicts {
		conflicts = append(conflicts, conflict.E2EEWorkspaceItemRef)
	}
	if kept := w.giveUp(t, E2EEWorkspaceGiveUpRequest{KeepAccount: true, Items: conflicts}); kept.GivenUp != 3 || kept.Missing != 0 {
		t.Fatalf("for the version of the account: %+v", kept)
	}
	w.giveUp(t, E2EEWorkspaceGiveUpRequest{Undo: true, Items: conflicts})
	if result = w.transfer(t, E2EEWorkspaceTransferRequest{UseServer: conflicts}); len(result.Conflicts) != 0 || result.Replaced != 1 {
		t.Fatalf("for the version of the server: %+v", result)
	}
	// A layout has an id and is replaced. A label is no identity, so both commands stay.
	require(quickCommandsKey, "disk=df", "up=w", "mine=ls", "logs=tail", "logs=less", "up=uptime")
	require(layoutTemplatesKey, "same", "theirs", "only mine", "only theirs")
	if inventory, _ := w.inventory(t); inventory.Open != 0 || inventory.Lost != 0 {
		t.Fatalf("inventory = %+v", inventory)
	}
}

// One entry never takes the place of the whole list, also when the user prefers the server and the list of the account
// is full or cannot be read here.
func TestTransferNeverReplacesAList(t *testing.T) {
	object := func(key, value string) E2EEWorkspaceObject { return preferencePayload(key, value) }
	var full, rules []string
	for index := range 50 {
		full = append(full, fmt.Sprintf(`{"label":"c%d","text":"x","appendEnter":false}`, index))
	}
	for range mergeset.MaxItems {
		rules = append(rules, forwardRuleEntry(ids.New(), "h", 5, 8080))
	}
	for name, test := range map[string]struct{ theirs, ours E2EEWorkspaceObject }{
		"full commands":     {object(quickCommandsKey, `[{"label":"new","text":"x","appendEnter":false}]`), object(quickCommandsKey, "["+strings.Join(full, ",")+"]")},
		"unreadable layout": {object(layoutTemplatesKey, `[{"id":"a","name":"a","assetId":"h","layout":{"type":"leaf"}}]`), object(layoutTemplatesKey, `{"newer":"form"}`)},
		"full rules":        {object(account.ForwardRulesKey, `{"items":[`+forwardRuleEntry(ids.New(), "h", 5, 8080)+`]}`), object(account.ForwardRulesKey, `{"items":[`+strings.Join(rules, ",")+`]}`)},
		"unreadable rules":  {object(account.ForwardRulesKey, `{"items":[`+forwardRuleEntry(ids.New(), "h", 5, 8080)+`]}`), object(account.ForwardRulesKey, `{"items":"newer"}`)},
	} {
		current := accountObject{openedObject: openedObject{id: test.ours.ID, kind: KindPreference, plaintext: test.ours.Payload}}
		for _, useServer := range []bool{false, true} {
			if plan, differs := planTransfer(test.theirs, current, true, useServer, 9); !differs {
				t.Errorf("%s, server preferred %v: the account would hold %.200s", name, useServer, plan.plaintext)
			}
		}
	}
}

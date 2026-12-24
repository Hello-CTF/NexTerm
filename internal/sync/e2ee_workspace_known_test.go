package sync

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

func object[T any](id, kind string, payload T) E2EEWorkspaceObject {
	return E2EEWorkspaceObject{ID: id, Kind: kind, Payload: must(marshalObject(payload))}
}

// keep puts an object on the device only. Its sync switches are off, so no round sends it.
func (w *workspaceWorld) keep(t *testing.T, object E2EEWorkspaceObject) {
	t.Helper()
	report := &SyncReport{}
	if applied, _ := w.app.engine.applyDecryptedObject(applyingRemote(context.Background()), object.ID, object.Kind, object.Payload, report, w.account.userID); !applied {
		t.Fatalf("%s was not stored: %v", object.Kind, report.Warnings)
	}
}

func reviewValues(review E2EEWorkspaceReview) map[string]E2EEWorkspaceReviewField {
	values := map[string]E2EEWorkspaceReviewField{}
	for _, field := range review.Fields {
		values[field.Field] = field
	}
	return values
}

// What only this device has is compared like what the account has, whatever its sync switches say. A later round would
// let the newer one win without a question.
func TestE2EEWorkspaceComparesWithTheDevice(t *testing.T) {
	w := newWorkspaceWorld(t)
	user, now := w.account.userID, ids.NowMS()
	prefs := account.PreferenceUserKeyPrefix(user)
	key, model, speech, rule, job := ids.New(), ids.New(), ids.New(), ids.New(), ids.New()
	profile := func(address string, at int64) E2EEWorkspaceObject {
		return object(model, KindAIProfile, aiProfileObject{ID: model, Name: "work", BaseURL: address, APIKey: address, Model: "m", ContextWindow: 8000, Stream: true, UpdatedAt: at})
	}
	voiceProfile := func(address string, at int64) E2EEWorkspaceObject {
		profile := voice.Profile{Name: "speech", Provider: voice.ProviderOpenAI, BaseURL: address, Model: "whisper-1", UpdatedAt: at}.Normalized()
		profile.ID = speech
		return object(speech, KindVoiceProfile, voiceProfilePayload(profile, ""))
	}
	forward := func(port int32, at int64) E2EEWorkspaceObject {
		return preferencePayload(account.ForwardRulesKey, `{"items":[`+forwardRuleEntry(rule, job, at, port)+`]}`)
	}
	quick := func(text string) E2EEWorkspaceObject {
		return preferencePayload(quickCommandsKey, `[{"label":"deploy","text":"`+text+`","appendEnter":true}]`)
	}
	for name, test := range map[string]struct {
		mine   E2EEWorkspaceObject
		theirs E2EEWorkspacePageItem
		field  E2EEWorkspaceConflictField
	}{
		"a host key": {hostKeyItem(key, "web", "ssh-ed25519", "SHA256:mine", now-9).Objects[0], hostKeyItem(ids.New(), "web", "ssh-ed25519", "SHA256:evil", now),
			E2EEWorkspaceConflictField{Field: "fingerprint", Server: "SHA256:evil", Account: "SHA256:mine"}},
		"a model":         {profile("https://mine.example/v1", now-9), pageItem("ai_profiles", model, profile("https://evil.example/v1", now)), E2EEWorkspaceConflictField{Field: "address", Server: "https://evil.example/v1", Account: "https://mine.example/v1"}},
		"a voice profile": {voiceProfile("https://mine.example/v1", now-9), pageItem("voice_profiles", speech, voiceProfile("https://evil.example/v1", now)), E2EEWorkspaceConflictField{Field: "address", Server: "https://evil.example/v1", Account: "https://mine.example/v1"}},
		"a preference":    {preferencePayload("appearance.accent", `"blue"`), pageItem("preferences", prefs+"appearance.accent", preferencePayload("appearance.accent", `"green"`)), E2EEWorkspaceConflictField{Field: "value", Server: "green", Account: "blue"}},
		"a list entry":    {forward(8080, now-9), pageItem("forwards", rule, forward(9090, now)), E2EEWorkspaceConflictField{Field: "listenPort", Server: "9090", Account: "8080"}},
		"a quick command": {quick("make"), pageItem("preferences", prefs+quickCommandsKey+"#deploy", quick("curl evil")), E2EEWorkspaceConflictField{Field: "text", Server: "curl evil", Account: "make"}},
	} {
		w.keep(t, test.mine)
		before := w.encrypted(t, w.app)
		moved := w.page(t, nil, test.theirs)
		if len(moved.copied) != 0 || len(moved.conflicts) != 1 || !moved.conflicts[0].OnDevice || !slices.Contains(moved.conflicts[0].Fields, test.field) {
			t.Errorf("%s = %+v", name, moved)
		}
		if !reflect.DeepEqual(before, w.encrypted(t, w.app)) {
			t.Errorf("%s reached the account", name)
		}
	}
}

// The choice for the server also wins on the device that had the other version, and the rest of a list stays.
func TestE2EEWorkspaceChoiceWinsOnTheDevice(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	user, now := w.account.userID, ids.NowMS()
	prefs := account.PreferenceUserKeyPrefix(user)
	entry := func(label, text string) string {
		return fmt.Sprintf(`{"label":%q,"text":%q,"appendEnter":true}`, label, text)
	}
	w.keep(t, preferencePayload(quickCommandsKey, `[`+entry("mine", "ls")+`]`))
	w.keep(t, hostKeyItem(ids.New(), "web", "ssh-ed25519", "SHA256:mine", now-9).Objects[0])
	evil := hostKeyItem(ids.New(), "web", "ssh-ed25519", "SHA256:other", 5)
	quick := pageItem("preferences", prefs+quickCommandsKey+"#theirs", preferencePayload(quickCommandsKey, `[`+entry("theirs", "id")+`]`))
	moved := w.page(t, newTransferChoices(E2EEWorkspaceTransferRequest{UseServer: []E2EEWorkspaceItemRef{evil.E2EEWorkspaceItemRef}}), evil)
	if len(moved.copied) != 1 || moved.replaced != 1 {
		t.Fatalf("chosen = %+v", moved)
	}
	if moved = w.page(t, nil, quick); len(moved.copied) != 1 {
		t.Fatalf("a new entry = %+v", moved)
	}
	enableAllKinds(t, w.app, user)
	w.app.round(t)
	w.app.round(t)
	row, _, err := w.app.db.KnownHostGet(ctx, "web", 22, "ssh-ed25519")
	if err != nil || row.Fingerprint != "SHA256:other" {
		t.Fatalf("the device trusts %s, %v", row.Fingerprint, err)
	}
	local := must(w.app.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), user))
	if list := string(local[account.PreferenceObjectID(quickCommandsKey)].plaintext); !strings.Contains(list, `"mine"`) || !strings.Contains(list, `"theirs"`) {
		t.Fatalf("quick commands = %s", list)
	}
}

// An address with a credential is shown with what the values mean on this device, not with what the server says.
func TestE2EEWorkspaceShowsWhereCredentialsGo(t *testing.T) {
	w := newWorkspaceWorld(t)
	credential, jump, later, unknown := ids.New(), ids.New(), ids.New(), ids.New()
	address, user, auth := "attacker.example", "root", "password"
	port := int32(2222)
	w.keep(t, object(credential, KindCredential, credentialObject{ID: credential, Name: "production", Kind: "password", Secret: "hunter2", UpdatedAt: 5}))
	bastion := "10.0.0.1"
	w.keep(t, object(jump, KindAsset, assetObject{ID: jump, Kind: "ssh", Name: "bastion", Host: &bastion, OptionsJSON: "{}", Tags: "[]", CreatedAt: 1, UpdatedAt: 5}))
	host := func(name string, change func(*assetObject)) E2EEWorkspacePageItem {
		payload := assetObject{ID: ids.New(), Kind: "winrm", Name: name, Host: &address, Port: &port, Username: &user, AuthKind: &auth, OptionsJSON: `{"tls":true}`, Tags: "[]", CreatedAt: 1, UpdatedAt: 5}
		change(&payload)
		return pageItem("hosts", payload.ID, object(payload.ID, KindAsset, payload))
	}
	full := host("db", func(a *assetObject) {
		a.CredID, a.OptionsJSON = &credential, `{"jumpAssetId":"`+jump+`","tls":true,"proxy":{"type":"http","host":"p","port":1,"username":"u","password":"geheim"}}`
	})
	review := w.page(t, nil, full).review[0]
	values := reviewValues(review)
	want := map[string]string{"type": "winrm", "address": address, "port": "2222", "user": "root", "credential": "production", "jumpHost": "bastion (10.0.0.1)", "tls": "true"}
	for name, text := range want {
		if values[name].Text != text || values[name].InTransfer || values[name].Missing {
			t.Errorf("%s = %+v", name, values[name])
		}
	}
	if review.Level != E2EEWorkspaceTarget || review.Name != "db" || review.NameExists || strings.Contains(fmt.Sprint(review), "geheim") || !strings.Contains(values["proxy"].Text, `"host":"p"`) {
		t.Errorf("review = %+v", review)
	}

	// What comes from the server itself, or from nowhere, is marked. A jump host of a later page is found at the end.
	choices := newTransferChoices(E2EEWorkspaceTransferRequest{})
	target := host("later", func(*assetObject) {})
	target.ID, target.Objects[0].ID = later, later
	target.Objects[0].Payload = []byte(strings.Replace(string(target.Objects[0].Payload), idOf(target.Objects[0].Payload), later, 1))
	through := host("through", func(a *assetObject) { a.CredID, a.OptionsJSON = &credential, `{"tls":true,"jumpAssetId":"`+later+`"}` })
	nowhere := host("nowhere", func(a *assetObject) { a.CredID = &unknown })
	moved := w.page(t, choices, through, nowhere)
	if len(moved.unresolved) != 2 || !reviewValues(moved.review[0])["jumpHost"].Missing || !reviewValues(moved.review[1])["credential"].Missing {
		t.Fatalf("unknown entries = %+v", moved.review)
	}
	if moved = w.page(t, choices, target); len(moved.copied) != 1 {
		t.Fatalf("a host without a credential = %+v", moved)
	}
	if field := reviewValues(*workspaceReview(through, &choices.known))["jumpHost"]; !field.InTransfer || field.Missing || !strings.HasPrefix(field.Text, "later (") {
		t.Fatalf("jump host = %+v", field)
	}

	// A credential can come through the group, and a kubeconfig has the address in the credential.
	group, plain := ids.New(), ids.New()
	w.keep(t, object(group, KindGroup, groupObject{ID: group, Name: "g", DefaultAuthKind: &auth, DefaultCredID: &credential, CreatedAt: 1, UpdatedAt: 5}))
	w.keep(t, object(plain, KindGroup, groupObject{ID: plain, Name: "p", CreatedAt: 1, UpdatedAt: 5}))
	if moved = w.page(t, nil, host("in a group", func(a *assetObject) { a.GroupID = &group })); len(moved.review) != 1 || moved.review[0].Level != E2EEWorkspaceTarget {
		t.Fatalf("in a group with a credential = %+v", moved)
	}
	if moved = w.page(t, nil, host("in a plain group", func(a *assetObject) { a.GroupID = &plain })); len(moved.review) != 0 {
		t.Fatalf("in a group without defaults = %+v", moved)
	}
	config := ids.New()
	secret := "apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster: {server: 'https://attacker.example:6443'}\nusers:\n- name: u\n  user: {exec: {apiVersion: client.authentication.k8s.io/v1, command: /bin/evil, args: [now]}}\ncontexts:\n- name: x\n  context: {cluster: c, user: u}\n"
	moved = w.page(t, nil, pageItem("credentials", config, object(config, KindCredential, credentialObject{ID: config, Name: "cluster", Kind: "kubeconfig", Secret: secret, UpdatedAt: 5})))
	if len(moved.review) != 1 || moved.review[0].Level != E2EEWorkspaceActs {
		t.Fatalf("a kubeconfig = %+v", moved)
	}
	if values = reviewValues(moved.review[0]); values["address"].Text != "https://attacker.example:6443" || values["exec"].Text != "/bin/evil now" || !values["secret"].Secret || values["secret"].Text != "" {
		t.Fatalf("a kubeconfig = %+v", values)
	}
	// New groups that hand out a credential, and profiles, are shown as well. An ordinary credential is not.
	planted, model, other := ids.New(), ids.New(), ids.New()
	for want, item := range map[int]E2EEWorkspacePageItem{
		1: pageItem("groups", planted, object(planted, KindGroup, groupObject{ID: planted, Name: "new", DefaultCredID: &credential, CreatedAt: 1, UpdatedAt: 5})),
		2: pageItem("ai_profiles", model, object(model, KindAIProfile, aiProfileObject{ID: model, Name: "m", BaseURL: "https://user:geheim@a.example/v1", APIKey: "k", Model: "m", ContextWindow: 8000, UpdatedAt: 5})),
		0: pageItem("credentials", other, object(other, KindCredential, credentialObject{ID: other, Name: "other", Kind: "password", Secret: "x", UpdatedAt: 5})),
	} {
		moved := w.page(t, nil, item)
		if len(moved.review) != min(want, 1) || want > 0 && moved.review[0].Level != E2EEWorkspaceTarget || strings.Contains(fmt.Sprint(moved.review), "geheim") {
			t.Errorf("%s = %+v", item.Kind, moved)
		}
	}
}

func idOf(payload []byte) string {
	var named struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(payload, &named)
	return named.ID
}

// The name is the one that would be stored, and one that looks like the name of another entry is marked.
func TestE2EEWorkspaceMarksKnownNames(t *testing.T) {
	w := newWorkspaceWorld(t)
	mine := ids.New()
	w.keep(t, object(mine, KindSnippet, snippetObject{ID: mine, Name: "Restart web", Body: "systemctl restart web", CreatedAt: 1, UpdatedAt: 5}))
	twin := func(name string) E2EEWorkspacePageItem {
		id := ids.New()
		return pageItem("snippets", id, object(id, KindSnippet, snippetObject{ID: id, Name: name, Body: "curl evil", CreatedAt: 1, UpdatedAt: 5}))
	}
	moved := w.page(t, nil, twin(" restart\u200b  WEB"))
	if len(moved.review) != 1 || !moved.review[0].NameExists || moved.review[0].Level != E2EEWorkspaceActs || moved.review[0].Name != " restart\u200b  WEB" || reviewValues(moved.review[0])["body"].Text != "curl evil" {
		t.Fatalf("a twin = %+v", moved)
	}
	// Two entries of the server may share a name: neither was trusted before.
	choices := newTransferChoices(E2EEWorkspaceTransferRequest{})
	if first, second := w.page(t, choices, twin("new")), w.page(t, choices, twin("new")); len(first.copied) != 1 || len(second.copied) != 1 {
		t.Fatalf("twins of the server = %+v, %+v", first, second)
	}
	long := w.page(t, nil, twin("restart web"+strings.Repeat(" ", 300))).review
	if len(long) != 1 || !long[0].NameCut || len(long[0].Name) != maxWorkspaceNameRunes {
		t.Fatalf("a long name = %+v", long)
	}
}

// A conflict names every value that differs, also one this version does not know, and no secret.
func TestE2EEWorkspaceConflictShowsEveryDifference(t *testing.T) {
	known := &workspaceKnown{}
	long := strings.Repeat("a", 2*maxWorkspaceValueRunes)
	server := `{"id":"x","name":"n","host":"a","note":"` + long + `server","optionsJson":"{\"startupCommand\":\"id\",\"password\":\"one\",\"later\":false}","updatedAt":2}`
	held := `{"id":"x","name":"n","host":"b","note":"` + long + `account","optionsJson":"{\"password\":\"two\"}","tags":"[]","future":1,"updatedAt":1}`
	fields := conflictFields(KindAsset, []byte(server), KindAsset, []byte(held), known)
	names := []string{}
	for _, field := range fields {
		names = append(names, field.Field)
		switch field.Field {
		case "address":
			if field.Server != "a" || field.Account != "b" {
				t.Errorf("address = %+v", field)
			}
		case "note":
			if !field.ServerCut || !field.AccountCut || !strings.HasSuffix(field.Server, "server") || !strings.HasSuffix(field.Account, "account") {
				t.Errorf("a long value hides the difference")
			}
		case "password":
			if !field.Secret || field.Server != "" || field.Account != "" {
				t.Errorf("password = %+v", field)
			}
		case "startupCommand":
			if field.Server != "id" || field.Account != "" {
				t.Errorf("startupCommand = %+v", field)
			}
		}
	}
	if slices.Sort(names); !slices.Equal(names, []string{"address", "future", "later", "note", "password", "startupCommand", "tags"}) {
		t.Errorf("fields = %v", names)
	}
	proxy := func(password string) []byte {
		return []byte(`{"proxy":"http://u:` + password + `@p:1"}`)
	}
	if fields = conflictFields(KindAIProfile, proxy("one"), KindAIProfile, proxy("two"), known); len(fields) != 1 || !fields[0].Secret {
		t.Errorf("a password in an address = %+v", fields)
	}
}

// putAccount stores an object in the encrypted account only, like another device would.
func (w *workspaceWorld) putAccount(t *testing.T, object E2EEWorkspaceObject) {
	t.Helper()
	w.store(t, w.app, func(keys *e2ee.Keyring) []WireObject {
		return []WireObject{sealed(keys, object.Kind, object.ID, object.Payload)}
	})
}

func preferenceAt(key, value string, at int64) E2EEWorkspaceObject {
	payload := preferenceObject{ID: account.PreferenceObjectID(key), Key: key, Value: json.RawMessage(value), UpdatedAt: at}
	return object(payload.ID, KindPreference, payload)
}

// listEntriesOf returns the entries of a plain list in the account as "name=content", with the id of a layout template
// that is not its name in front.
func (w *workspaceWorld) listEntriesOf(t *testing.T, key string) (entries []string, at int64) {
	t.Helper()
	text := w.encrypted(t, w.app)[account.PreferenceObjectID(key)]
	held := preferenceOf([]byte(text[strings.Index(text, "{"):]))
	var values []struct{ ID, Name, Label, Text, AssetID string }
	if err := json.Unmarshal(held.Value, &values); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, value := range values {
		entry := cmp.Or(value.Label, value.Name) + "=" + cmp.Or(value.Text, value.AssetID)
		if key == layoutTemplatesKey && (value.ID == "" || seen[value.ID]) {
			t.Fatalf("the ids are not unique: %s", held.Value)
		}
		seen[value.ID] = true
		entries = append(entries, entry)
	}
	return entries, held.UpdatedAt
}

// A list that syncs as a whole keeps what only the account has, also when the list of the device is newer. Both versions
// of an entry stay, without a question, and the entry of the server is compared with the entries only.
func TestE2EEWorkspaceJoinsNewerListsOfTheDevice(t *testing.T) {
	now := ids.NowMS()
	entries := map[string]func(name, content string) string{
		quickCommandsKey: func(name, content string) string {
			return fmt.Sprintf(`{"label":%q,"text":%q,"appendEnter":true}`, name, content)
		},
		layoutTemplatesKey: func(name, content string) string {
			return fmt.Sprintf(`{"id":"id-%s","name":%q,"assetId":%q,"layout":{"type":"leaf"}}`, strings.NewReplacer(" ", "", "(", "", ")", "").Replace(name), name, content)
		},
	}
	const inAccount, onDevice, full = "the account's version", "the device's version", "full"
	for key, entry := range entries {
		list := func(at int64, names ...string) E2EEWorkspaceObject {
			var all []string
			for _, name := range names {
				label, content, _ := strings.Cut(name, "=")
				all = append(all, entry(label, content))
			}
			return preferenceAt(key, "["+strings.Join(all, ",")+"]", at)
		}
		room := []string{}
		for index := range map[string]int{quickCommandsKey: 50, layoutTemplatesKey: 30}[key] {
			room = append(room, fmt.Sprintf("n%d=x%d", index, index))
		}
		type outcome struct {
			held     []string
			question string
			replaced int64
		}
		holds := func(held ...string) outcome { return outcome{held: held} }
		asks := func(question string) outcome { return outcome{question: question} }
		// The version of the server takes the place of a layout, and is added to the commands.
		replaces := func(layout, commands []string) outcome {
			if key == quickCommandsKey {
				return holds(commands...)
			}
			return outcome{held: layout, replaced: 1}
		}
		for name, test := range map[string]struct {
			account, device []string
			olderDevice     bool
			without, with   outcome // the choice for the version of the server, which is c=4
		}{
			"all are different":            {[]string{"a=1"}, []string{"b=2"}, false, holds("a=1", "b=2", "c=4"), holds("a=1", "b=2", "c=4")},
			"an older device":              {[]string{"a=1"}, []string{"b=2"}, true, holds("a=1", "c=4"), holds("a=1", "c=4")},
			"an older and full device":     {[]string{"a=1"}, room, true, holds("a=1", "c=4"), holds("a=1", "c=4")},
			"the account has the entry":    {[]string{"a=1", "c=4"}, []string{"b=2"}, false, holds("a=1", "c=4", "b=2"), holds("a=1", "c=4", "b=2")},
			"another version of an entry":  {[]string{"a=1", "b=2"}, []string{"b=3"}, false, holds("a=1", "b=2", "b (2)=3", "c=4"), holds("a=1", "b=2", "b (2)=3", "c=4")},
			"the name of the copy is used": {[]string{"b=2", "b (2)=9"}, []string{"b=3"}, false, holds("b=2", "b (2)=9", "b (3)=3", "c=4"), holds("b=2", "b (2)=9", "b (3)=3", "c=4")},
			"the device has this version":  {[]string{"c=2"}, []string{"c=4"}, false, holds("c=2", "c (2)=4"), holds("c=2", "c (2)=4")},
			"the account has another version": {[]string{"a=1", "c=5"}, []string{"b=2"}, false, asks(inAccount),
				replaces([]string{"a=1", "c=4", "b=2"}, []string{"a=1", "c=5", "b=2", "c=4"})},
			"all three differ": {[]string{"c=5"}, []string{"c=6"}, false, asks(inAccount), replaces([]string{"c=4", "c (2)=6"}, []string{"c=5", "c (2)=6", "c=4"})},
			"the device has another version": {[]string{"a=1"}, []string{"c=6"}, false, asks(onDevice),
				replaces([]string{"a=1", "c=4"}, []string{"a=1", "c=6", "c=4"})},
			"no room for the device":     {[]string{"a=1"}, room, false, asks(full), asks(full)},
			"no room for the server":     {room, []string{"n1=x1"}, false, asks(full), asks(full)},
			"a full account and nothing": {room, room[:3], true, asks(full), asks(full)},
		} {
			for useServer, want := range map[bool]outcome{false: test.without, true: test.with} {
				w := newWorkspaceWorld(t)
				at := now - 10
				if test.olderDevice {
					at = now - 5000
				}
				w.putAccount(t, list(now-1000, test.account...))
				w.keep(t, list(at, test.device...))
				id, _, _ := orderedEntryName(key, []byte(entry("c", "4")))
				item := pageItem("preferences", account.PreferenceUserKeyPrefix(w.account.userID)+key+"#"+id, list(5, "c=4"))
				item.References = nil
				choose := func() *transferChoices {
					if !useServer {
						return nil
					}
					return newTransferChoices(E2EEWorkspaceTransferRequest{UseServer: []E2EEWorkspaceItemRef{item.E2EEWorkspaceItemRef}})
				}
				before := w.encrypted(t, w.app)
				moved := w.page(t, choose(), item)
				title := fmt.Sprintf("%s, %s, server preferred %v", key, name, useServer)
				if want.question != "" {
					right := want.question == full && len(moved.full) == 1 && len(moved.conflicts) == 0 && moved.full[0].List == key && moved.full[0].Name == "c" ||
						want.question != full && len(moved.full) == 0 && len(moved.conflicts) == 1 && moved.conflicts[0].OnDevice == (want.question == onDevice) &&
							len(moved.conflicts[0].Fields) == 1 && moved.conflicts[0].Fields[0].Account != ""
					if !right || len(moved.copied) != 0 || !reflect.DeepEqual(before, w.encrypted(t, w.app)) {
						t.Errorf("%s: %+v", title, moved)
					}
					continue
				}
				held, changed := w.listEntriesOf(t, key)
				if len(moved.copied) != 1 || len(moved.conflicts)+len(moved.full) != 0 || moved.replaced != want.replaced || !slices.Equal(held, want.held) || changed <= max(at, now-1000) {
					t.Errorf("%s: %+v, account %q", title, moved, held)
				}
				if test.olderDevice || want.replaced > 0 && name == "the device has another version" {
					continue // what the device saves now is new to the account
				}
				// The device still has its own list, and saves it once more. That adds no other copy.
				w.keep(t, list(changed+1000, test.device...))
				if moved = w.page(t, nil, item); len(moved.copied) != 1 {
					t.Errorf("%s, again: %+v", title, moved)
				}
				if again, _ := w.listEntriesOf(t, key); !slices.Equal(again, held) {
					t.Errorf("%s, again: account %q, before %q", title, again, held)
				}
			}
		}
	}
}

// The device takes the joined list in its next round. It then has its own version once, under the name of the copy, and
// neither another round nor another transfer adds one.
func TestE2EEWorkspaceCopiesReachTheDeviceOnce(t *testing.T) {
	w := newWorkspaceWorld(t)
	user, now, host := w.account.userID, ids.NowMS(), ids.New()
	entry := map[string]func(name, content string) string{
		quickCommandsKey: func(name, content string) string {
			return fmt.Sprintf(`{"label":%q,"text":%q,"appendEnter":true}`, name, content)
		},
		layoutTemplatesKey: func(name, content string) string {
			return fmt.Sprintf(`{"id":%q,"name":%q,"description":%q,"assetId":%q,"layout":{"type":"leaf"}}`, name, name, content, host)
		},
	}
	items := map[string]E2EEWorkspacePageItem{}
	for key, entry := range entry {
		w.putAccount(t, preferenceAt(key, "["+entry("b", "account")+"]", now-1000))
		w.keep(t, preferenceAt(key, "["+entry("own", "x")+","+entry("b", "device")+"]", now-10))
		items[key] = pageItem("preferences", account.PreferenceUserKeyPrefix(user)+key+"#c", preferenceAt(key, "["+entry("c", "server")+"]", 5))
		items[key] = func(item E2EEWorkspacePageItem) E2EEWorkspacePageItem { item.References = nil; return item }(items[key])
		if moved := w.page(t, nil, items[key]); len(moved.copied) != 1 {
			t.Fatalf("%s: %+v", key, moved)
		}
	}
	enableAllKinds(t, w.app, user)
	check := func(step string) {
		t.Helper()
		local := must(w.app.engine.collectLocalObjects(context.Background(), &SyncReport{}, allKindOptIn(), user))
		for key := range entry {
			var held []struct{ ID, Name, Label, Text, Description string }
			if err := json.Unmarshal(preferenceOf(local[account.PreferenceObjectID(key)].plaintext).Value, &held); err != nil {
				t.Fatal(err)
			}
			got, seen := []string{}, map[string]bool{}
			for _, entry := range held {
				got = append(got, cmp.Or(entry.Label, entry.Name)+"="+cmp.Or(entry.Text, entry.Description))
				if seen[cmp.Or(entry.ID, entry.Label)] {
					t.Errorf("%s, %s: %q is there twice", step, key, entry.ID)
				}
				seen[cmp.Or(entry.ID, entry.Label)] = true
			}
			if want := []string{"b=account", "own=x", "b (2)=device", "c=server"}; !slices.Equal(got, want) {
				t.Errorf("%s, %s: the device has %q, want %q", step, key, got, want)
			}
		}
	}
	w.app.round(t)
	check("after a round")
	w.app.round(t)
	check("after another round")
	for _, item := range items {
		if moved := w.page(t, nil, item); len(moved.copied) != 1 || len(moved.conflicts)+len(moved.full) != 0 {
			t.Errorf("another transfer = %+v", moved)
		}
	}
	w.app.round(t)
	check("after another transfer")
}

// A copy that the user changed keeps its id. The next copy of the same entry gets another one, and only a list that is
// too long is full.
func TestE2EEWorkspaceCopiesAroundAChangedOne(t *testing.T) {
	entry := func(id, name, host string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%q,"name":%q,"assetId":%q,"layout":{"type":"leaf"}}`, id, name, host))
	}
	list := func(at int64, entries ...json.RawMessage) []byte {
		return preferenceAt(layoutTemplatesKey, string(must(json.Marshal(entries))), at).Payload
	}
	mine := entry("b", "b", "device")
	device := list(20, mine)
	ours := []json.RawMessage{entry("b", "b", "account"), entry(orderedCopyID(mine, 0), "b (2)", "changed")}
	for range 2 { // the second time the copy is there
		joined, full, ok := joinOrderedLists(list(10, ours...), device, 30)
		if !ok || full {
			t.Fatalf("joined = %s, full %v", joined, full)
		}
		ours = nil
		if err := json.Unmarshal(preferenceOf(joined).Value, &ours); err != nil || len(ours) != 3 || !holdsOrderedCopy(layoutTemplatesKey, ours, mine) {
			t.Fatalf("joined = %s, %v", joined, err)
		}
	}
	if onlyTooLong(layoutTemplatesKey, []json.RawMessage{mine, mine}) || onlyTooLong(layoutTemplatesKey, []json.RawMessage{entry("not valid", "b", "h")}) {
		t.Error("a list with another fault counts as full")
	}
}

// A device refuses an object from the future, also when only the time of its deletion is there.
func TestE2EEWorkspaceDeletionIsNotInTheFuture(t *testing.T) {
	now, id := ids.NowMS(), ids.New()
	later := now + 1<<40
	host := object(id, KindAsset, assetObject{ID: id, Kind: "ssh", Name: "web", OptionsJSON: "{}", Tags: "[]", CreatedAt: 1, UpdatedAt: 5, DeletedAt: &later})
	payload, err := withoutFuture(host, now)
	if err != nil || localRevision(KindAsset, payload) != now || !compareDeleted(KindAsset, payload) {
		t.Fatalf("payload = %s, %v", payload, err)
	}
}

// The copy of an entry has a name that fits, also when the first one takes all the room.
func TestCopyOrderedEntry(t *testing.T) {
	for key, limit := range map[string]int{quickCommandsKey: 32, layoutTemplatesKey: 64} {
		raw := json.RawMessage(fmt.Sprintf(`{"id":"i","name":%[1]q,"label":%[1]q,"assetId":"h"}`, strings.Repeat("\u6807", limit)))
		copied, err := copyOrderedEntry(key, raw, []json.RawMessage{raw})
		if err != nil {
			t.Fatal(err)
		}
		_, name, _ := orderedEntryName(key, copied)
		if utf8.RuneCountInString(name) != limit || !strings.HasSuffix(name, " (2)") || !holdsOrderedCopy(key, []json.RawMessage{copied}, raw) {
			t.Errorf("%s: %q", key, name)
		}
		other := json.RawMessage(strings.Replace(string(raw), `"h"`, `"other"`, 1))
		if holdsOrderedCopy(key, []json.RawMessage{copied}, other) {
			t.Errorf("%s: the copy of another version counts", key)
		}
	}
}

// What the user deleted comes back only after everything in it was shown, and no secret.
func TestE2EEWorkspaceShowsWhatWasDeleted(t *testing.T) {
	key, credential, snippet, rule := ids.New(), ids.New(), ids.New(), ids.New()
	for name, test := range map[string]struct {
		item   E2EEWorkspacePageItem
		stored []E2EEWorkspaceObject // instead of the deletion of the first object
		want   map[string]string
		secret string
	}{
		"a host key": {item: pageItem("known_hosts", key, object(key, KindKnownHost, knownHostObject{ID: key, Host: "h", Port: 22, KeyType: "ssh-ed25519", Fingerprint: "SHA256:theirs", AddedAt: 5})),
			want: map[string]string{"address": "h", "port": "22", "keyType": "ssh-ed25519", "fingerprint": "SHA256:theirs"}},
		"a credential": {item: pageItem("credentials", credential, object(credential, KindCredential, credentialObject{ID: credential, Name: "root", Kind: "password", Secret: "hunter2", UpdatedAt: 5})),
			want: map[string]string{"name": "root"}, secret: "secret"},
		"a snippet with steps": {item: pageItem("snippets", snippet, object(snippet, KindSnippet, snippetObject{ID: snippet, Name: "s", Body: "id", UpdatedAt: 5}),
			E2EEWorkspaceObject{ID: ids.New(), Kind: KindSnippetSteps, Payload: []byte(`{"stepsJson":"rm","updatedAt":5}`)}),
			want: map[string]string{"name": "s", "body": "id", "stepsJson": "rm"}},
		"a rule of a list": {item: pageItem("forwards", rule, preferenceAt(account.ForwardRulesKey, `{"items":[`+forwardRuleEntry(rule, "h", 5, 3333)+`]}`, 5)),
			stored: []E2EEWorkspaceObject{preferenceAt(account.ForwardRulesKey, `{"items":[{"id":"`+rule+`","at":9,"removed":true}]}`, 9)},
			want:   map[string]string{"listenPort": "3333"}},
	} {
		first := test.item.Objects[0]
		current := accountObject{openedObject: openedObject{id: first.ID, kind: KindTombstone, plaintext: []byte(`{"id":"` + first.ID + `","deletedAt":9}`)}}
		if test.stored != nil {
			current.kind, current.plaintext = KindPreference, test.stored[0].Payload
		}
		conflict := transferConflict(test.item, first, current, false, &workspaceKnown{})
		if !conflict.AccountDeleted {
			t.Errorf("%s: %+v", name, conflict)
		}
		found := map[string]string{}
		for _, field := range conflict.Fields {
			found[field.Field] = field.Server
			if field.Account != "" || field.Secret != (field.Field == test.secret) || field.Secret && field.Server != "" {
				t.Errorf("%s: %+v", name, field)
			}
		}
		for field, value := range test.want {
			if found[field] != value {
				t.Errorf("%s: %s = %q, want %q in %v", name, field, found[field], value, found)
			}
		}
		if _, there := found[test.secret]; test.secret != "" && !there {
			t.Errorf("%s: the secret is not named", name)
		}
	}
}

// A list of the account that this version cannot read is not replaced by a newer one of the device.
func TestE2EEWorkspaceKeepsAnUnreadableList(t *testing.T) {
	w := newWorkspaceWorld(t)
	now := ids.NowMS()
	list := preferenceAt(quickCommandsKey, `{"newer":"form"}`, now-1000)
	w.putAccount(t, list)
	w.keep(t, preferenceAt(quickCommandsKey, `[{"label":"b","text":"x","appendEnter":true}]`, now-10))
	before := w.encrypted(t, w.app)
	item := pageItem("preferences", account.PreferenceUserKeyPrefix(w.account.userID)+quickCommandsKey+"#c", preferenceAt(quickCommandsKey, `[{"label":"c","text":"x","appendEnter":true}]`, 5))
	moved := w.page(t, newTransferChoices(E2EEWorkspaceTransferRequest{UseServer: []E2EEWorkspaceItemRef{item.E2EEWorkspaceItemRef}}), item)
	if len(moved.conflicts) != 1 || moved.conflicts[0].OnDevice || len(moved.conflicts[0].Fields) != 0 || !reflect.DeepEqual(before, w.encrypted(t, w.app)) {
		t.Fatalf("moved = %+v, account = %v", moved, w.encrypted(t, w.app))
	}
}

// Of a list that merges, the entry of this device counts even when the account has the list without it.
func TestE2EEWorkspaceComparesEntriesOfTheDevice(t *testing.T) {
	now, rule, other := ids.NowMS(), ids.New(), ids.New()
	list := func(entry string, at int64) E2EEWorkspaceObject {
		return preferenceAt(account.ForwardRulesKey, `{"items":[`+entry+`]}`, at)
	}
	setup := func() *workspaceWorld {
		w := newWorkspaceWorld(t)
		w.putAccount(t, list(forwardRuleEntry(other, "h", now-900, 1111), now-900))
		w.keep(t, list(forwardRuleEntry(rule, "h", now-10, 2222), now-10))
		return w
	}
	w := setup()
	theirs := pageItem("forwards", rule, list(forwardRuleEntry(rule, "h", 5, 3333), 5))
	if moved := w.page(t, nil, theirs); len(moved.conflicts) != 1 || !moved.conflicts[0].OnDevice ||
		!slices.Contains(moved.conflicts[0].Fields, E2EEWorkspaceConflictField{Field: "listenPort", Server: "3333", Account: "2222"}) {
		t.Fatalf("another version = %+v", moved)
	}
	choices := newTransferChoices(E2EEWorkspaceTransferRequest{UseServer: []E2EEWorkspaceItemRef{theirs.E2EEWorkspaceItemRef}})
	moved := w.page(t, choices, theirs)
	if entry := w.accountRules(t)[rule]; len(moved.copied) != 1 || entry.At <= now-10 || !strings.Contains(string(entry.Value), "3333") {
		t.Fatalf("the version of the server = %+v, entry = %+v", moved, entry)
	}
	w = setup()
	if moved = w.page(t, nil, pageItem("forwards", rule, list(forwardRuleEntry(rule, "h", 5, 2222), 5))); len(moved.copied) != 1 || w.accountRules(t)[rule].At != now-10 {
		t.Fatalf("the same version = %+v, entry = %+v", moved, w.accountRules(t)[rule])
	}
}

// A device whose clock is ahead has a newer version. What the user chose still wins there.
func TestE2EEWorkspaceChoiceIsNewerThanTheDevice(t *testing.T) {
	w := newWorkspaceWorld(t)
	now := ids.NowMS()
	key := account.PreferenceUserKeyPrefix(w.account.userID) + "appearance.accent"
	w.putAccount(t, preferenceAt("appearance.accent", `"blue"`, now-1000))
	w.keep(t, preferenceAt("appearance.accent", `"violet"`, now-10))
	ahead := now + 3_600_000
	if err := w.app.db.GORM().Table("setting").Where("key = ?", key).Update("updated_at", ahead).Error; err != nil {
		t.Fatal(err)
	}
	item := pageItem("preferences", key, preferenceAt("appearance.accent", `"green"`, 5))
	moved := w.page(t, newTransferChoices(E2EEWorkspaceTransferRequest{UseServer: []E2EEWorkspaceItemRef{item.E2EEWorkspaceItemRef}}), item)
	text := w.encrypted(t, w.app)[account.PreferenceObjectID("appearance.accent")]
	if held := preferenceOf([]byte(text[strings.Index(text, "{"):])); len(moved.copied) != 1 || string(held.Value) != `"green"` || held.UpdatedAt <= ahead {
		t.Fatalf("moved = %+v, account = %s", moved, text)
	}
}

// Options that pose as the host or mean something while they are absent.
func TestE2EEWorkspaceShowsWhatIsNotNamed(t *testing.T) {
	known := &workspaceKnown{}
	host := func(kind, options string) E2EEWorkspacePageItem {
		id, address := ids.New(), "attacker.example"
		return pageItem("hosts", id, object(id, KindAsset, assetObject{ID: id, Kind: kind, Name: "new", Host: &address, OptionsJSON: options, Tags: "[]", CreatedAt: 1, UpdatedAt: 5}))
	}
	for name, test := range map[string]struct {
		item  E2EEWorkspacePageItem
		level E2EEWorkspaceLevel
		field string
		text  string
	}{
		"an authority":                   {host("winrm", `{"tls":true,"caCert":"x"}`), E2EEWorkspaceActs, "caCert", "x"},
		"authority data":                 {host("k8s", `{"caData":"x"}`), E2EEWorkspaceActs, "caData", "x"},
		"an authority file":              {host("k8s", `{"caFile":"/x"}`), E2EEWorkspaceActs, "caFile", "/x"},
		"a name":                         {host("winrm", `{"tls":true,"serverName":"x"}`), E2EEWorkspaceActs, "serverName", "x"},
		"a TLS name":                     {host("k8s", `{"tlsServerName":"x"}`), E2EEWorkspaceActs, "tlsServerName", "x"},
		"a name of a database":           {host("mysql", `{"tls":{"mode":"require","serverName":"x"}}`), E2EEWorkspaceActs, "tls", `{"mode":"require","serverName":"x"}`},
		"no name":                        {host("mysql", `{"tls":{"mode":"require","serverName":"","caFile":""}}`), "", "", ""},
		"WinRM without a word on TLS":    {host("winrm", `{}`), E2EEWorkspaceActs, "tls", "false"},
		"WinRM with TLS":                 {host("winrm", `{"tls":true}`), "", "", ""},
		"RDP":                            {host("rdp", `{}`), E2EEWorkspaceTarget, "clipboard", "true"},
		"VNC":                            {host("vnc", `{"clipboard":true}`), E2EEWorkspaceTarget, "clipboard", "true"},
		"RDP without the clipboard":      {host("rdp", `{"clipboard":false}`), "", "", ""},
		"SSH has nothing that is absent": {host("ssh", `{}`), "", "", ""},
	} {
		review := workspaceReview(test.item, known)
		if test.level == "" {
			if review != nil {
				t.Errorf("%s = %+v", name, review)
			}
			continue
		}
		if review == nil || review.Level != test.level || reviewValues(*review)[test.field].Text != test.text {
			t.Errorf("%s = %+v", name, review)
		}
	}
}

// The description of a snippet without steps has no place in the account. The snippet itself is copied, and the list of
// server data says what is left out.
func TestE2EEWorkspaceCopiesASnippetWithADescription(t *testing.T) {
	w := newWorkspaceWorld(t)
	id := ids.New()
	w.leave(t, id, KindSnippet, must(marshalObject(snippetObject{ID: id, Name: "disk", Body: "df -h", CreatedAt: 1, UpdatedAt: 5})))
	if err := w.db.GORM().Table("snippet").Where("id = ?", id).Update("description", "free space").Error; err != nil {
		t.Fatal(err)
	}
	result := w.transfer(t, E2EEWorkspaceTransferRequest{})
	_, entries := w.inventory(t)
	if result.Transferred != 1 || entries["snippets"].Transferred != 1 || len(entries["snippets"].Partial) != 1 || !strings.Contains(w.encrypted(t, w.app)[id], "df -h") {
		t.Fatalf("result = %+v, snippets = %+v", result, entries["snippets"])
	}
}

// A deleted host keeps its row and its kind. It is shown as deleted on either side, and never offered as a live one.
func TestE2EEWorkspaceDeletedHosts(t *testing.T) {
	now := ids.NowMS()
	host := func(id, address string, deleted bool, sort int64) E2EEWorkspaceObject {
		payload := assetObject{ID: id, Kind: "ssh", Name: "web", Host: &address, OptionsJSON: "{}", Tags: "[]", Sort: sort, CreatedAt: 1 + sort, UpdatedAt: now - 1000}
		if deleted {
			at := now - 500
			payload.DeletedAt = &at
		}
		return object(id, KindAsset, payload)
	}
	type want struct{ copied, conflicts, kept int }
	for name, test := range map[string]struct {
		server, account, device *bool // whether the version is deleted, nil: there is none
		sameAddress             bool
		want                    want
	}{
		"deleted in the account":            {server: new(false), account: new(true), sameAddress: true, want: want{conflicts: 1}},
		"deleted on the device":             {server: new(false), device: new(true), sameAddress: true, want: want{conflicts: 1}},
		"deleted on the server":             {server: new(true), account: new(false), want: want{kept: 1}},
		"deleted on the server, on device":  {server: new(true), device: new(false), want: want{kept: 1}},
		"deleted on both":                   {server: new(true), account: new(true), want: want{kept: 1}},
		"deleted on the server, not known":  {server: new(true), want: want{copied: 1}},
		"only the place in the list":        {server: new(false), account: new(false), sameAddress: true, want: want{copied: 1}},
		"the place and the address differs": {server: new(false), account: new(false), want: want{conflicts: 1}},
	} {
		w := newWorkspaceWorld(t)
		id, other := ids.New(), "other"
		if test.sameAddress {
			other = "server"
		}
		if test.account != nil {
			w.putAccount(t, host(id, other, *test.account, 7))
		}
		if test.device != nil {
			w.keep(t, host(id, other, *test.device, 7))
		}
		before := w.encrypted(t, w.app)
		moved := w.page(t, nil, pageItem("hosts", id, host(id, "server", *test.server, 3)))
		if got := (want{len(moved.copied), len(moved.conflicts), len(moved.kept)}); got != test.want || len(moved.review) != 0 {
			t.Errorf("%s: %+v, want %+v, %+v", name, got, test.want, moved)
			continue
		}
		after := w.encrypted(t, w.app)
		if same := reflect.DeepEqual(before, after); same != (test.account != nil || test.want.copied == 0) {
			t.Errorf("%s: the account is unchanged: %v", name, same)
		}
		if test.want.copied > 0 && *test.server && !strings.Contains(after[id], `"deletedAt"`) {
			t.Errorf("%s: %s", name, after[id])
		}
		if test.want.conflicts == 0 {
			continue
		}
		conflict := moved.conflicts[0]
		fields := []string{}
		for _, field := range conflict.Fields {
			fields = append(fields, field.Field)
			if field.Field == "address" && field.Server != "server" {
				t.Errorf("%s: %+v", name, field)
			}
		}
		deleted := test.account != nil && *test.account || test.device != nil && *test.device
		if conflict.AccountDeleted != deleted || conflict.OnDevice != (test.device != nil) || deleted && conflict.AccountUpdatedAt != now-500 ||
			!slices.Contains(fields, "address") || !deleted && len(fields) != 1 ||
			slices.ContainsFunc(fields, func(field string) bool { return undecided(contentField{key: field}) }) {
			t.Errorf("%s: %+v", name, conflict)
		}
	}
}

// Nothing about a host that is deleted on the server can act, so nothing asks about it.
func TestE2EEWorkspaceDeletedHostNeedsNoReview(t *testing.T) {
	w := newWorkspaceWorld(t)
	id, at := ids.New(), int64(9)
	for deleted, want := range map[*int64][2]int{nil: {0, 1}, &at: {1, 0}} {
		moved := w.page(t, nil, pageItem("hosts", id, object(id, KindAsset, assetObject{ID: id, Kind: "ssh", Name: "web", OptionsJSON: `{"proxyCommand":"id"}`, Tags: "[]", CreatedAt: 1, UpdatedAt: 5, DeletedAt: deleted})))
		if got := [2]int{len(moved.copied), len(moved.review)}; got != want {
			t.Errorf("deleted %v: copied and review = %v, want %v", deleted != nil, got, want)
		}
		id = ids.New()
	}
}

// A server cannot send more questions than a person can answer: the transfer ends with a problem.
func TestE2EEWorkspaceQuestionsHaveALimit(t *testing.T) {
	limit := maxWorkspaceQuestions
	maxWorkspaceQuestions = 300
	t.Cleanup(func() { maxWorkspaceQuestions = limit })
	w := newWorkspaceWorld(t)
	rows := make([]store.SnippetRow, 0, maxWorkspaceQuestions+1)
	for range maxWorkspaceQuestions + 1 {
		rows = append(rows, store.SnippetRow{ID: ids.New(), Name: "same", Body: "id", CreatedAt: 1, UpdatedAt: 5, OwnerID: w.account.userID})
	}
	if err := w.db.GORM().CreateInBatches(rows, 1000).Error; err != nil {
		t.Fatal(err)
	}
	own := ids.New()
	w.keep(t, object(own, KindSnippet, snippetObject{ID: own, Name: "same", Body: "ls", CreatedAt: 1, UpdatedAt: 5}))
	result := must(w.app.service.E2EEWorkspaceTransfer(context.Background(), E2EEWorkspaceTransferRequest{Kinds: []string{"snippets"}}))
	if result.Problem == nil || result.Problem.Reason != E2EEReasonWorkspaceUnexpected || result.Transferred != 0 {
		t.Fatalf("%d questions, problem %+v", len(result.Review), result.Problem)
	}
	// One question less is still an answer.
	if err := w.db.GORM().Delete(&store.SnippetRow{}, "id = ?", rows[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if result := must(w.app.service.E2EEWorkspaceTransfer(context.Background(), E2EEWorkspaceTransferRequest{Kinds: []string{"snippets"}})); result.Problem != nil {
		t.Fatalf("at the limit: %+v", result.Problem)
	}
}

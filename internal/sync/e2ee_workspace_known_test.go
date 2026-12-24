package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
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
		payload := assetObject{ID: ids.New(), Kind: "winrm", Name: name, Host: &address, Port: &port, Username: &user, AuthKind: &auth, OptionsJSON: "{}", Tags: "[]", CreatedAt: 1, UpdatedAt: 5}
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
	through := host("through", func(a *assetObject) { a.CredID, a.OptionsJSON = &credential, `{"jumpAssetId":"`+later+`"}` })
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

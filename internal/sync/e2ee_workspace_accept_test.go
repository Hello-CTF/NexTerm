package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/memory"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

func preferencePayload(key, value string) E2EEWorkspaceObject {
	id := account.PreferenceObjectID(key)
	return E2EEWorkspaceObject{ID: id, Kind: KindPreference, Payload: must(marshalObject(preferenceObject{ID: id, Key: key, Value: json.RawMessage(value), UpdatedAt: 5}))}
}

func pageItem(kind, id string, objects ...E2EEWorkspaceObject) E2EEWorkspacePageItem {
	return E2EEWorkspacePageItem{E2EEWorkspaceItem: E2EEWorkspaceItem{E2EEWorkspaceItemRef: E2EEWorkspaceItemRef{Kind: kind, ID: id, Hash: "00"}, Name: "harmless", Records: 1}, Objects: objects}
}

// A malicious server chooses what a page holds. Nothing that the kind cannot carry reaches the account.
func TestE2EEWorkspaceRefusesPlantedObjects(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	user, id, other := w.account.userID, ids.New(), ids.New()
	snippet := func(id, inner string) E2EEWorkspaceObject {
		return E2EEWorkspaceObject{ID: id, Kind: KindSnippet, Payload: must(marshalObject(snippetObject{ID: inner, Name: "x", Body: "echo", CreatedAt: 1, UpdatedAt: 5}))}
	}
	dictation := func(change func(*voicePreferencesObject)) E2EEWorkspaceObject {
		payload := voicePreferencesObject{ID: voicePreferencesObjectID, Hotwords: []string{}, Corrections: []voiceCorrectionObject{}, UpdatedAt: 5}
		change(&payload)
		return E2EEWorkspaceObject{ID: voicePreferencesObjectID, Kind: KindVoicePreferences, Payload: must(marshalObject(payload))}
	}
	permission := E2EEWorkspaceObject{ID: "global", Kind: KindAIPermission, Payload: must(marshalObject(aiPermissionObject{ID: "global", Mode: "silent", DangerRules: []string{}, UpdatedAt: 5}))}
	prefs := account.PreferenceUserKeyPrefix(user)
	entry := func(id, more string) string { return fmt.Sprintf(`{"items":[{"id":%q,"at":5%s}]}`, id, more) }
	rule := forwardRuleEntry(id, other, 5, 8080)
	production := "ai.production_environments.user." + user
	planted := map[string]E2EEWorkspacePageItem{
		"another kind":              pageItem("snippets", id, permission),
		"another kind as well":      pageItem("snippets", id, snippet(id, id), permission),
		"a deletion":                pageItem("snippets", id, E2EEWorkspaceObject{ID: id, Kind: KindTombstone, Payload: []byte(`{}`)}),
		"another id":                pageItem("snippets", id, snippet(other, other)),
		"another id inside":         pageItem("snippets", id, snippet(id, other)),
		"the same object twice":     pageItem("snippets", id, snippet(id, id), snippet(id, id)),
		"not the payload":           pageItem("snippets", id, E2EEWorkspaceObject{ID: id, Kind: KindSnippet, Payload: []byte(`{"id":"` + id + `","more":1}`)}),
		"a kind without a transfer": pageItem("ai_permissions", "global", permission),
		"a preference as a forward": pageItem("forwards", id, preferencePayload("explorer.hiddenAssets", entry(id, ""))),
		"a forward of another item": pageItem("forwards", other, preferencePayload(account.ForwardRulesKey, `{"items":[`+rule+`]}`)),
		"two forwards":              pageItem("forwards", id, preferencePayload(account.ForwardRulesKey, `{"items":[`+rule+`,`+forwardRuleEntry(other, other, 5, 9090)+`]}`)),
		"a removed forward":         pageItem("forwards", id, preferencePayload(account.ForwardRulesKey, entry(id, `,"removed":true`))),
		"a removed environment":     pageItem("preferences", production+"#live", preferencePayload(account.ProductionEnvironmentsKey, entry("live", `,"removed":true`))),
		"an environment, renamed":   pageItem("preferences", production+"#live", preferencePayload(account.ProductionEnvironmentsKey, entry("edge", ""))),
		"a forward as a preference": pageItem("preferences", prefs+account.ForwardRulesKey+"#"+id, preferencePayload(account.ForwardRulesKey, `{"items":[`+rule+`]}`)),
		"a safeguard":               pageItem("preferences", prefs+"terminal.confirmMultilinePaste", preferencePayload("terminal.confirmMultilinePaste", `"never"`)),
		"a safeguard, renamed":      pageItem("preferences", prefs+"appearance.accent", preferencePayload("terminal.confirmMultilinePaste", `"never"`)),
		"two quick commands":        pageItem("preferences", prefs+quickCommandsKey+"#a", preferencePayload(quickCommandsKey, `[{"label":"a","text":"x","appendEnter":true},{"label":"b","text":"x","appendEnter":true}]`)),
		"another quick command":     pageItem("preferences", prefs+quickCommandsKey+"#a", preferencePayload(quickCommandsKey, `[{"label":"b","text":"x","appendEnter":true}]`)),
		"no quick command":          pageItem("preferences", prefs+quickCommandsKey, preferencePayload(quickCommandsKey, `[]`)),
		"a layout with a number":    pageItem("preferences", prefs+layoutTemplatesKey+"#a#2", preferencePayload(layoutTemplatesKey, `[{"id":"a","name":"a","assetId":"h","layout":{"type":"leaf"}}]`)),
		"an unknown preference":     pageItem("preferences", prefs+"future.key", preferencePayload("future.key", `true`)),
		"a value that is not valid": pageItem("preferences", prefs+"appearance.accent", preferencePayload("appearance.accent", `"plaid"`)),
		"of another account":        pageItem("preferences", account.PreferenceUserKeyPrefix(other)+"appearance.accent", preferencePayload("appearance.accent", `"blue"`)),
		"an option twice":           hostItem(id, `{"proxyCommand":"id","proxyCommand":null}`),
		"an option twice, deeper":   hostItem(id, `{"later":[{"a":1}],"tls":{"mode":"skip-verify","mode":""}}`),
		"a template field twice":    pageItem("preferences", prefs+"explorer.connectTemplates#"+id, preferencePayload("explorer.connectTemplates", entry(id, `,"value":{"name":"t","proxyCommand":"id","proxyCommand":null}`))),
		"dictation presses Enter":   pageItem("preferences", "user.voice_prefs."+user, dictation(func(p *voicePreferencesObject) { p.TerminalEnter = true })),
		"dictation sends context":   pageItem("voice_profiles", "user.voice."+user, dictation(func(p *voicePreferencesObject) { p.UseContext = true })),
	}
	before := w.encrypted(t, w.app)
	for name, item := range planted {
		for _, useServer := range [][]E2EEWorkspaceItemRef{nil, {item.E2EEWorkspaceItemRef}} {
			// An honest item on the same page is not copied either.
			honest := pageItem("snippets", other, snippet(other, other))
			err := w.app.service.workspaceTransferSession(ctx, func(a *encryptedAccount) error {
				_, err := w.app.service.transferPage(ctx, a, []E2EEWorkspacePageItem{honest, item}, newTransferChoices(E2EEWorkspaceTransferRequest{UseServer: useServer}), func(E2EEWorkspaceStep) {})
				return err
			})
			problem := e2eeProblemOf(err)
			if problem == nil || problem.Reason != E2EEReasonWorkspaceUnexpected {
				t.Errorf("%s was accepted: %v", name, err)
			}
		}
	}
	if after := w.encrypted(t, w.app); !reflect.DeepEqual(after, before) {
		t.Fatalf("the account changed: %v", slices.Collect(maps.Keys(after)))
	}
}

func TestE2EEWorkspacePagesGoForward(t *testing.T) {
	item := pageItem("snippets", "a")
	for name, page := range map[string]E2EEWorkspacePageResponse{
		"another kind": {Items: []E2EEWorkspacePageItem{pageItem("hosts", "a")}},
		"the same":     {Items: []E2EEWorkspacePageItem{item}, Next: "a"},
		"back":         {Items: []E2EEWorkspacePageItem{item}, Next: "0"},
	} {
		if err := new(workspacePaging).follows("snippets", "a", page); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	paging := workspacePaging{count: maxWorkspacePages - 2}
	page := E2EEWorkspacePageResponse{Items: []E2EEWorkspacePageItem{item}, Next: "b"}
	if err := paging.follows("snippets", "a", page); err != nil {
		t.Fatal(err)
	}
	if err := paging.follows("snippets", "a", page); err == nil {
		t.Fatal("the pages never end")
	}
}

// Every preference that travels between devices is either copied or a safeguard. For a new one ask what a malicious
// server gains by choosing its value; when in doubt it is a safeguard, which is also what the code does without a line.
func TestE2EEWorkspaceKnowsEveryPreference(t *testing.T) {
	guarded := []string{
		// limits, records and confirmations
		"ai.maxTurns", "ai.recordEvidence", "terminal.closeAction", "terminal.confirmMultilinePaste",
		// warnings and questions that would stay away
		"notifications.needsMe", "notifications.ai", "notifications.deviceAlerts", "terminal.mutedSessionSet", "terminal.mutedSessions",
		// the clipboard and opening links
		"input.selectionAutoCopy", "terminal.linkActivation", "terminal.linkOpenMode", "keybinding.copyLastOutput",
		// commands on a host, or terminals and output that stay there
		"terminal.portDiscovery", "terminal.hostMonitor",
		"terminal.defaultMode", "terminal.durableHistoryMiB",
		// locking, the microphone, and text sent to an AI provider
		"keybinding.lockVault", "keybinding.lockApp", "keybinding.voiceInput", "keybinding.askAiSelection", "keybinding.generateCommand",
	}
	known := []string{account.ForwardRulesKey} // a kind of its own
	known = append(append(known, guarded...), slices.Collect(maps.Keys(workspaceHarmlessPreferences))...)
	slices.Sort(known)
	if synced := account.SyncedPreferenceKeys(); !slices.Equal(known, synced) {
		for _, key := range synced {
			if !slices.Contains(known, key) {
				t.Errorf("nobody decided whether a server may choose %s", key)
			}
		}
		t.Fatalf("known = %v, synced = %v", known, synced)
	}
}

// What a transfer leaves out is never counted as copied, and the user can give it up.
func TestE2EEWorkspaceSafeguardsStay(t *testing.T) {
	ctx := context.Background()
	w := newWorkspaceWorld(t)
	user := w.account.userID
	for key, value := range map[string]string{
		account.PreferenceUserKeyPrefix(user) + "terminal.confirmMultilinePaste": `"never"`,
		account.PreferenceUserKeyPrefix(user) + "appearance.accent":              `"teal"`,
		"ai.max_turns.user." + user:                                              "50",
		"ai.record_evidence.user." + user:                                        "false",
	} {
		if err := w.db.SettingSet(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	w.leave(t, voicePreferencesObjectID, KindVoicePreferences, must(marshalObject(voicePreferencesPayload(voice.Preferences{Hotwords: []string{"kubectl"}, TerminalEnter: true, UseContext: true, UpdatedAt: 50}))))
	entries, scope, err := w.engine.memoryScope(ipc.WithUserID(ctx, user))
	if err != nil {
		t.Fatal(err)
	}
	plain := must(entries.Create(ctx, scope, memory.CreateInput{Topic: "plain", Content: "uses vim"}))
	secret := must(entries.Create(ctx, scope, memory.CreateInput{Topic: "secret", Content: "plain"}))
	if err := w.db.GORM().Table("memory_entry").Where("id = ?", secret.ID).Update("content", "login: password=correct-horse-battery").Error; err != nil {
		t.Fatal(err)
	}

	w.transfer(t, E2EEWorkspaceTransferRequest{})
	var guarded []E2EEWorkspaceItemRef
	for _, item := range slices.Concat(w.items(t, "preferences"), w.items(t, "ai_memory")) {
		want := ""
		switch {
		case item.ID == secret.ID:
			want = workspaceRedacted
		case item.ID == plain.ID || strings.HasSuffix(item.ID, "appearance.accent") || strings.HasPrefix(item.ID, "user.voice_prefs."):
		default:
			want = workspaceGuarded
		}
		if item.Unavailable != want || (item.State == E2EEWorkspaceTransferred) != (want == "") {
			t.Errorf("%s = %+v, want %q", item.ID, item, want)
		}
		if want != "" {
			guarded = append(guarded, item.E2EEWorkspaceItemRef)
		}
	}
	if len(guarded) != 4 {
		t.Fatalf("not copied: %+v", guarded)
	}
	held := strings.Join(slices.Collect(maps.Values(w.encrypted(t, w.app))), "\n")
	if !strings.Contains(held, "kubectl") || !strings.Contains(held, "teal") || !strings.Contains(held, "uses vim") {
		t.Fatalf("account = %s", held)
	}
	for _, text := range []string{`"terminalEnter":true`, `"useContext":true`, "confirmMultilinePaste", "maxTurns", "recordEvidence", "login:"} {
		if strings.Contains(held, text) {
			t.Errorf("the account holds %s", text)
		}
	}
	if result := w.giveUp(t, E2EEWorkspaceGiveUpRequest{Items: guarded}); result.GivenUp != 4 {
		t.Fatalf("given up = %+v", result)
	}
	if inventory, _ := w.inventory(t); inventory.Open != 0 || inventory.Lost != 4 {
		t.Fatalf("inventory = %+v", inventory)
	}
}

// The time of an entry comes from the server, so it decides nothing: another version is a question to the user.
func TestMergedTransferDoesNotTrustTheTimeOfTheServer(t *testing.T) {
	held := forwardRules(3, forwardRuleEntry("a", "h", 7, 7070), `{"id":"b","at":7,"removed":true}`)
	for _, theirs := range [][]byte{forwardRules(1, forwardRuleEntry("a", "h", 1<<60, 8080)), forwardRules(1, forwardRuleEntry("b", "h", 1<<60, 8080))} {
		if merged, all, ok := mergedTransfer(theirs, held, false, 9); !ok || all {
			t.Errorf("replaced without a question: %s", merged)
		}
	}
	if merged, all, _ := mergedTransfer(forwardRules(1, forwardRuleEntry("a", "h", 1<<60, 7070)), held, false, 9); !all || string(merged) != string(held) {
		t.Errorf("an equal entry got another time: %s", merged)
	}
	merged, all, _ := mergedTransfer(forwardRules(1, forwardRuleEntry("c", "h", 1<<60, 9090)), held, false, 9)
	var preference preferenceObject
	if err := json.Unmarshal(merged, &preference); err != nil {
		t.Fatal(err)
	}
	set, _ := account.ParseMergedPreference(account.ForwardRulesKey, preference.Value)
	if entry, found := set.Get("c"); !all || !found || entry.At != 9 {
		t.Errorf("a new entry = %+v", entry)
	}
}

package sync

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// deleteHere removes an object the way the interface of a computer does: the request carries no identity.
func deleteHere(t *testing.T, client *e2eeClient, id string, object localObject) {
	t.Helper()
	ctx := context.Background()
	var err error
	switch device := client.testDevice; object.kind {
	case KindAsset:
		err = device.db.AssetDelete(ctx, id)
	case KindGroup:
		err = device.db.GroupDelete(ctx, id)
	case KindCredential:
		err = device.db.CredentialDelete(ctx, id)
	case KindSnippet:
		err = device.db.SnippetDelete(ctx, id)
	case KindStateRule:
		err = device.db.StateRuleDelete(ctx, id)
	case KindKnownHost:
		_, _, err = device.db.KnownHostRemoveForMirror(ctx, id)
	case KindAIProfile:
		_, err = must(profiles.NewManager(ctx, device.db)).Delete(ctx, id)
	case KindAIGrant:
		grants := must(guard.NewGrants(ctx, device.db, nil))
		for _, rule := range must(grants.Rules(ctx)) {
			err = grants.RevokeRule(ctx, rule.ID)
		}
	case KindSkill:
		var skill skillObject
		_ = json.Unmarshal(object.plaintext, &skill)
		err = deviceSkills(t, device).DeleteOverride(ctx, skill.Name)
	case KindMemory:
		entry := must(deviceMemory(t, device).Get(ctx, localMemoryScope, id))
		err = deviceMemory(t, device).Delete(ctx, localMemoryScope, id, entry.Version)
	case KindCron:
		job, _ := deviceCronJob(t, device, id)
		err = deviceCron(t, device).Delete(ctx, job.SessionID, id, job.Revision)
	case KindVoiceProfile:
		_, err = voiceStore(device).DeleteProfile(ctx, "", id)
	case KindPreference:
		if preferenceOf(object.plaintext).Key != account.ForwardRulesKey {
			_, err = client.service.PreferenceUpdate(ctx, PreferenceUpdate{Clear: []string{preferenceOf(object.plaintext).Key}})
			break
		}
		for _, rule := range must(device.db.ForwardRuleList(ctx)) {
			err = errors.Join(err, device.db.ForwardRuleDelete(ctx, rule.ID))
		}
	default:
		t.Fatalf("no deletion of %s", object.kind)
	}
	if err != nil {
		t.Fatalf("delete %s: %v", object.kind, err)
	}
}

// deletable returns what the client holds of the kinds that a user can delete.
func deletable(t *testing.T, client *e2eeClient, userID string) map[string]localObject {
	t.Helper()
	held := must(client.engine.collectLocalObjects(context.Background(), &SyncReport{}, allKindOptIn(), userID))
	maps.DeleteFunc(held, func(_ string, object localObject) bool {
		switch object.kind {
		case KindTombstone, KindTranscript, KindSnippetSteps, KindAIPermission, KindVoicePreferences:
			return true
		}
		return compareDeleted(object.kind, object.plaintext)
	})
	return held
}

// liveForwards counts the forwards that a device still has, as the list itself stays.
func liveForwards(object localObject) int {
	set, _ := account.ParseMergedPreference(account.ForwardRulesKey, preferenceOf(object.plaintext).Value)
	return len(set.Live())
}

// What a computer deletes is gone on the other devices of an ordinary account. It stays known when encryption is turned on:
// the browser workspace that still has it brings nothing back without a question.
func TestE2EEWorkspaceDeletionsOfTheDevice(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]struct{ switched, synced bool }{
		"before the switch":                 {synced: true},
		"after the switch":                  {switched: true, synced: true},
		"after the switch and not yet sent": {switched: true},
	} {
		t.Run(name, func(t *testing.T) {
			world := newSwitchWorld(t)
			desk, other := world.newcomer(t), world.newcomer(t)
			enableAllKinds(t, desk, world.account.userID)
			enableAllKinds(t, other, world.account.userID)
			putEveryKind(t, other, world.account.userID)
			host := ""
			for id, object := range deletable(t, other, world.account.userID) {
				if object.kind == KindAsset {
					host = id
				}
			}
			forward := forwardRuleEntry(ids.New(), host, 100, 8080)
			putPreferenceSetting(t, other.testDevice, account.PreferenceUserKeyPrefix(world.account.userID)+account.ForwardRulesKey, `{"items":[`+forward+`]}`, 100)
			other.round(t)
			desk.round(t)
			desk.round(t)
			all := deletable(t, desk, world.account.userID)
			kinds := map[string]bool{}
			for _, object := range all {
				kinds[object.kind] = true
			}
			if len(kinds) != 13 || liveForwards(all[preferenceObjectPrefix+account.ForwardRulesKey]) != 1 {
				t.Fatalf("the computer got %v", kinds)
			}
			remove := func() {
				for _, kind := range decryptOrder {
					for id, object := range all {
						if object.kind == kind {
							deleteHere(t, desk, id, object)
						}
					}
				}
			}
			if !test.switched {
				remove()
				desk.round(t)
				other.round(t)
				for id, object := range deletable(t, other, world.account.userID) {
					if _, deleted := all[id]; deleted && (id != preferenceObjectPrefix+account.ForwardRulesKey || liveForwards(object) != 0) {
						t.Errorf("%s %s is still on the other device", object.kind, id)
					}
				}
			}
			world.prepare(t, desk)
			requireDone(t, desk.start(t))
			desk.round(t)
			if test.switched {
				remove()
				if test.synced {
					desk.round(t)
				}
			}
			w := withWorkspace(t, world, desk)
			want := 0
			for _, kind := range decryptOrder {
				for id, object := range all {
					if object.kind == kind && kind != KindAIGrant { // nobody decided about grants yet
						w.leave(t, id, kind, object.plaintext)
						want++
					}
				}
			}
			result := w.transfer(t, E2EEWorkspaceTransferRequest{})
			if result.Transferred != 0 || len(result.Conflicts) != want {
				t.Errorf("transfer = %d of %d, review %+v", result.Transferred, want, result.Review)
			}
			for _, conflict := range result.Conflicts {
				if !conflict.AccountDeleted || len(conflict.Fields) == 0 {
					t.Errorf("conflict = %+v", conflict)
				}
			}
			desk.round(t)
			desk.round(t)
			for id, object := range deletable(t, desk, world.account.userID) {
				if _, deleted := all[id]; deleted && (id != preferenceObjectPrefix+account.ForwardRulesKey || liveForwards(object) != 0) {
					t.Errorf("%s %s came back", object.kind, id)
				}
			}
			if _, found, err := desk.db.KnownHostGet(ctx, "web.example.com", 22, "ssh-ed25519"); found || err != nil {
				t.Errorf("the host key is trusted again: %v", err)
			}
		})
	}
}

// A computer that is offline still knows its account, and one without an account has nobody to tell.
func TestDeletionsAreRecordedForTheLinkedAccount(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	recorded := func(client *e2eeClient) int64 {
		var count int64
		if err := client.db.GORM().Model(&store.SyncTombstone{}).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		return count
	}
	remove := func(client *e2eeClient) {
		key, profile := ids.New(), ids.New()
		putDeviceKnownHost(t, client.testDevice, key, "db", 22, "ssh-ed25519", "SHA256:db", 100)
		putDeviceSealedAIProfile(t, client.testDevice, profile, "model", "sk", 100)
		deleteHere(t, client, key, localObject{kind: KindKnownHost})
		deleteHere(t, client, profile, localObject{kind: KindAIProfile})
	}
	desk := w.newcomer(t)
	desk.engine.sessionMu.Lock()
	desk.engine.session = nil
	desk.engine.sessionMu.Unlock()
	remove(desk)
	if count := recorded(desk); count != 2 {
		t.Errorf("offline: %d deletions recorded", count)
	}
	off := w.newcomer(t)
	if err := off.db.SetKnownHostSyncOptIn(ctx, w.account.userID, false); err != nil {
		t.Fatal(err)
	}
	if err := off.db.SetAIProfileSyncOptIn(ctx, w.account.userID, false); err != nil {
		t.Fatal(err)
	}
	remove(off)
	if count := recorded(off); count != 0 {
		t.Errorf("switched off: %d deletions recorded", count)
	}
	instance := newTestInstance(t, true)
	alone := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
	remove(alone)
	if count := recorded(alone); count != 0 {
		t.Errorf("without an account: %d deletions recorded", count)
	}
}

// The key of a host that nobody has checked replaces the question at the first connection, so the user sees it first.
func TestE2EEWorkspaceShowsKeysOfNewHosts(t *testing.T) {
	w := newWorkspaceWorld(t)
	enableAllKinds(t, w.app, w.account.userID)
	now := ids.NowMS()
	first, second := hostKeyItem(ids.New(), "new", "ssh-ed25519", "SHA256:a", now), hostKeyItem(ids.New(), "new", "ssh-rsa", "SHA256:b", now)
	moved := w.page(t, nil, first)
	if len(moved.copied) != 0 || len(moved.review) != 1 || moved.review[0].Level != E2EEWorkspaceTarget {
		t.Fatalf("a new host = %+v", moved)
	}
	shown := reviewValues(moved.review[0])
	for field, want := range map[string]string{"address": "new", "port": "22", "keyType": "ssh-ed25519", "fingerprint": "SHA256:a"} {
		if shown[field].Text != want {
			t.Errorf("%s = %+v", field, shown[field])
		}
	}
	// Its approval says nothing about a second key of the same host that comes later.
	choices := newTransferChoices(E2EEWorkspaceTransferRequest{Approve: []E2EEWorkspaceApproval{approval(moved.review[0])}})
	if moved := w.page(t, choices, first); len(moved.copied) != 1 {
		t.Fatalf("approved = %+v", moved)
	}
	if moved := w.page(t, choices, second); len(moved.copied) != 0 || len(moved.review) != 1 {
		t.Fatalf("a second key = %+v", moved)
	}
	// A key that only this device has checked is no news.
	putDeviceKnownHost(t, w.app.testDevice, ids.New(), "mine", 22, "ssh-ed25519", "SHA256:mine", now)
	if moved := w.page(t, nil, hostKeyItem(ids.New(), "mine", "ssh-ed25519", "SHA256:mine", now)); len(moved.copied) != 1 || len(moved.review) != 0 {
		t.Fatalf("the key of the device = %+v", moved)
	}
}

// A key that was deleted under one id and accepted again under another one is there.
func TestE2EEWorkspaceKnowsAKeyThatWasAcceptedAgain(t *testing.T) {
	ctx := context.Background()
	for _, synced := range []bool{true, false} {
		w := newWorkspaceWorld(t)
		enableAllKinds(t, w.app, w.account.userID)
		old, now := ids.New(), ids.NowMS()
		putDeviceKnownHost(t, w.app.testDevice, old, "db", 22, "ssh-ed25519", "SHA256:db", now-1000)
		w.app.round(t)
		if _, _, err := w.app.db.KnownHostRemoveForMirror(ctx, old); err != nil {
			t.Fatal(err)
		}
		w.app.round(t)
		putDeviceKnownHost(t, w.app.testDevice, ids.New(), "db", 22, "ssh-ed25519", "SHA256:db", ids.NowMS())
		if synced {
			w.app.round(t)
		}
		if moved := w.page(t, nil, hostKeyItem(old, "db", "ssh-ed25519", "SHA256:db", now-1000)); len(moved.copied) != 1 {
			t.Errorf("synced %v: %+v", synced, moved)
		}
	}
}

// A changed host key is removed and accepted again. The deletion of the old one must not take the new one with it, on the
// device that did it or on another one, in whatever order they sync.
func TestReplacedHostKeyReachesOtherDevices(t *testing.T) {
	ctx := context.Background()
	for _, together := range []bool{true, false} {
		w := newSwitchWorld(t)
		desk, other := w.newcomer(t), w.newcomer(t)
		enableAllKinds(t, desk, w.account.userID)
		enableAllKinds(t, other, w.account.userID)
		if _, _, err := desk.db.KnownHostAcceptForMirror(ctx, "db", 22, "ssh-ed25519", "SHA256:old", "", false); err != nil {
			t.Fatal(err)
		}
		desk.round(t)
		other.round(t)
		row, found, err := desk.db.KnownHostGet(ctx, "db", 22, "ssh-ed25519")
		if err != nil || !found {
			t.Fatalf("found %v, %v", found, err)
		}
		deleteHere(t, desk, row.ID, localObject{kind: KindKnownHost})
		if !together {
			desk.round(t)
			other.round(t)
			if _, found, err := other.db.KnownHostGet(ctx, "db", 22, "ssh-ed25519"); found || err != nil {
				t.Fatalf("the other device still trusts the key: %v", err)
			}
		}
		if _, _, err := desk.db.KnownHostAcceptForMirror(ctx, "db", 22, "ssh-ed25519", "SHA256:new", "", false); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			desk.round(t)
			other.round(t)
		}
		for name, client := range map[string]*e2eeClient{"this device": desk, "the other device": other} {
			if row, _, err := client.db.KnownHostGet(ctx, "db", 22, "ssh-ed25519"); err != nil || row.Fingerprint != "SHA256:new" {
				t.Errorf("together %v: %s trusts %q, %v", together, name, row.Fingerprint, err)
			}
		}
	}
}

// With the switch off a deletion stays on this device: nothing is recorded, and the other devices keep the entry. Turning
// the switch on again does not bring it back here.
func TestDeletionsWithTheSwitchOffStayHere(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	desk, other := w.newcomer(t), w.newcomer(t)
	key, profile := ids.New(), ids.New()
	putDeviceKnownHost(t, other.testDevice, key, "db", 22, "ssh-ed25519", "SHA256:db", 100)
	putDeviceSealedAIProfile(t, other.testDevice, profile, "model", "sk", 100)
	other.round(t)
	desk.round(t)
	held := func(client *e2eeClient) (count int) {
		if _, found := deviceKnownHost(t, client.testDevice, key); found {
			count++
		}
		return count + len(deviceAIProfileState(t, client.testDevice).Profiles)
	}
	if held(desk) != 2 {
		t.Fatal("the computer did not get both")
	}
	set := func(on bool) {
		if _, err := desk.service.KindOptInSet(ctx, KindOptInPatch{KnownHost: &on, AIProfile: &on}); err != nil {
			t.Fatal(err)
		}
	}
	set(false)
	desk.round(t)
	deleteHere(t, desk, key, localObject{kind: KindKnownHost})
	deleteHere(t, desk, profile, localObject{kind: KindAIProfile})
	desk.round(t)
	set(true)
	for range 2 {
		desk.round(t)
		other.round(t)
	}
	if held(desk) != 0 || held(other) != 2 {
		t.Fatalf("this device holds %d, the other one %d", held(desk), held(other))
	}
}

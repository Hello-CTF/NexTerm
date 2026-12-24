package sync

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"github.com/Hello-CTF/NexTerm/internal/voice"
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
		// The voice settings of the app ask the service for the account.
		settings := voice.NewSettingsStore(client.db, func() store.SecretProtector { return client.vault }).WithSyncUser(client.service.SyncUserID)
		_, spoken, err := settings.SaveProfile(ctx, "", voice.Profile{Name: "Cloud", Provider: voice.ProviderDeepgram, APIKey: "dg"}, false)
		if err == nil {
			_, err = settings.DeleteProfile(ctx, "", spoken.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	desk := w.newcomer(t)
	desk.engine.sessionMu.Lock()
	desk.engine.session = nil
	desk.engine.sessionMu.Unlock()
	remove(desk)
	if count := recorded(desk); count != 3 {
		t.Errorf("offline: %d deletions recorded", count)
	}
	off := w.newcomer(t)
	if err := off.db.SetKnownHostSyncOptIn(ctx, w.account.userID, false); err != nil {
		t.Fatal(err)
	}
	if err := off.db.SetAIProfileSyncOptIn(ctx, w.account.userID, false); err != nil {
		t.Fatal(err)
	}
	quiet := false
	if _, err := off.service.KindOptInSet(ctx, KindOptInPatch{Voice: &quiet}); err != nil {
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

// The link cannot be read while the vault is locked, but the account of the device is known.
func TestDeletionsAreRecordedWhileTheVaultIsLocked(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	instance := newMasterTestInstance(t)
	desk := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
	if result := w.link(t, desk); result.Connect != LinkConnectConnected {
		t.Fatalf("link = %+v", result)
	}
	remove := func() int64 {
		key := ids.New()
		putDeviceKnownHost(t, desk.testDevice, key, "db", 22, "ssh-ed25519", "SHA256:db", 100)
		deleteHere(t, desk, key, localObject{kind: KindKnownHost})
		return must(desk.db.SyncTombstoneTime(ctx, key))
	}
	// The app starts again and nobody unlocks it.
	restarted := New(instance.db, vault.Load(ctx, instance.db), WithMetadata("test", true))
	if _, err := restarted.LinkGet(ctx); err == nil {
		t.Fatal("the vault is not locked")
	}
	if remove() == 0 {
		t.Error("the deletion is not recorded")
	}
	if err := desk.db.SetKnownHostSyncOptIn(ctx, w.account.userID, false); err != nil {
		t.Fatal(err)
	}
	if remove() != 0 {
		t.Error("recorded with the switch off")
	}
}

// An account that the user signed out of, or replaced, does not count after a start with a locked vault.
func TestFormerAccountDoesNotCountWhileTheVaultIsLocked(t *testing.T) {
	empty, other, password := "", "somebody-else", "wrong"
	for name, patch := range map[string]LinkPatch{
		"signed out": {URL: &empty, Username: &empty, Password: &empty},
		"replaced":   {Username: &other, Password: &password},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := newSwitchWorld(t)
			instance := newMasterTestInstance(t)
			desk := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
			if result := w.link(t, desk); result.Connect != LinkConnectConnected {
				t.Fatalf("link = %+v", result)
			}
			if _, err := desk.service.LinkSet(ctx, patch); err != nil {
				t.Fatal(err)
			}
			restarted := New(instance.db, vault.Load(ctx, instance.db), WithMetadata("test", true))
			if id, ok := restarted.SyncUserID(ctx); ok {
				t.Fatalf("account = %q", id)
			}
		})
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

// A computer whose clock is ahead accepted the key. Its removal here has to be later than that, and the key accepted after
// it later still, whichever of the two another device sees first.
func TestHostKeysFollowAClockThatIsAhead(t *testing.T) {
	ctx := context.Background()
	ahead := time.Now().Add(5 * time.Minute).UnixMilli()
	for name, act := range map[string]struct {
		remove, accept bool
		how            func(db *store.Store) error
	}{
		"removed": {remove: true},
		"removed, then accepted with the file": {remove: true, accept: true, how: func(db *store.Store) error {
			_, _, err := db.KnownHostAcceptForMirror(ctx, "db", 22, "ssh-ed25519", "SHA256:new", "", false)
			return err
		}},
		"removed, then accepted": {remove: true, accept: true, how: func(db *store.Store) error {
			return db.KnownHostAccept(ctx, "db", 22, "ssh-ed25519", "SHA256:new")
		}},
		"removed, then accepted with the key": {remove: true, accept: true, how: func(db *store.Store) error {
			_, err := db.KnownHostAcceptWithKey(ctx, "db", 22, "ssh-ed25519", "SHA256:new", "")
			return err
		}},
		"replaced with the file": {accept: true, how: func(db *store.Store) error {
			_, _, err := db.KnownHostAcceptForMirror(ctx, "db", 22, "ssh-ed25519", "SHA256:new", "", true)
			return err
		}},
		"replaced": {accept: true, how: func(db *store.Store) error {
			return db.KnownHostAccept(ctx, "db", 22, "ssh-ed25519", "SHA256:new")
		}},
		"replaced with the key": {accept: true, how: func(db *store.Store) error {
			_, err := db.KnownHostAcceptWithKey(ctx, "db", 22, "ssh-ed25519", "SHA256:new", "")
			return err
		}},
	} {
		for _, plain := range []bool{false, true} { // the two ways to remove a key
			w := newSwitchWorld(t)
			desk, other := w.newcomer(t), w.newcomer(t)
			enableAllKinds(t, desk, w.account.userID)
			enableAllKinds(t, other, w.account.userID)
			old := ids.New()
			putDeviceKnownHost(t, other.testDevice, old, "db", 22, "ssh-ed25519", "SHA256:old", ahead)
			other.round(t)
			desk.round(t)
			if act.remove && plain {
				if err := desk.db.KnownHostRemove(ctx, old); err != nil {
					t.Fatal(err)
				}
			} else if act.remove {
				deleteHere(t, desk, old, localObject{kind: KindKnownHost})
			}
			want := ""
			if act.accept {
				want = "SHA256:new"
				if err := act.how(desk.db); err != nil {
					t.Fatal(err)
				}
			}
			// Another device gets the same objects in either order.
			sent := must(desk.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), w.account.userID))
			for _, deletionFirst := range []bool{true, false} {
				third := newTestInstance(t, true)
				device := &testDevice{db: third.db, vault: third.vault, engine: third.service.engine}
				putDeviceKnownHost(t, device, old, "db", 22, "ssh-ed25519", "SHA256:old", ahead)
				for _, deletions := range []bool{deletionFirst, !deletionFirst} {
					for id, object := range sent {
						if (object.kind == KindTombstone) == deletions {
							device.engine.applyDecryptedObject(ctx, id, object.kind, object.plaintext, &SyncReport{}, w.account.userID)
						}
					}
				}
				if row, _, err := device.db.KnownHostGet(ctx, "db", 22, "ssh-ed25519"); err != nil || row.Fingerprint != want {
					t.Errorf("%s, deletion first %v: a third device trusts %q, %v", name, deletionFirst, row.Fingerprint, err)
				}
			}
			for range 3 {
				desk.round(t)
				other.round(t)
			}
			for where, client := range map[string]*e2eeClient{"here": desk, "there": other} {
				if row, _, err := client.db.KnownHostGet(ctx, "db", 22, "ssh-ed25519"); err != nil || row.Fingerprint != want {
					t.Errorf("%s: trusted %s: %q, %v", name, where, row.Fingerprint, err)
				}
			}
		}
	}
}

// A deletion dated a year ahead by a broken clock does not date every new key.
func TestNewHostKeysIgnoreADeletionFarAhead(t *testing.T) {
	ctx := context.Background()
	device := newTestInstance(t, true)
	if err := device.db.SyncTombstoneRecord(ctx, ids.New(), KindKnownHost, time.Now().Add(365*24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := device.db.KnownHostAccept(ctx, "db", 22, "ssh-ed25519", "SHA256:new"); err != nil {
		t.Fatal(err)
	}
	if row, _, err := device.db.KnownHostGet(ctx, "db", 22, "ssh-ed25519"); err != nil || row.AddedAt > time.Now().Add(time.Hour).UnixMilli() {
		t.Fatalf("dated %d, %v", row.AddedAt, err)
	}
}

// The same clock for everything else that is dated now and removed here.
func TestDeletionsFollowAClockThatIsAhead(t *testing.T) {
	ctx := context.Background()
	ahead := time.Now().Add(5 * time.Minute).UnixMilli()
	w := newSwitchWorld(t)
	desk, other := w.newcomer(t), w.newcomer(t)
	enableAllKinds(t, desk, w.account.userID)
	enableAllKinds(t, other, w.account.userID)
	granted, limited, model := ids.New(), ids.New(), ids.New()
	for _, host := range []string{granted, limited} {
		putDeviceAsset(t, other.testDevice, store.AssetRow{ID: host, Kind: "ssh", Name: host, OptionsJSON: "{}", CreatedAt: 1, UpdatedAt: 100})
	}
	putDeviceSealedAIProfile(t, other.testDevice, model, "model", "sk", ahead)
	voiceProfile := configureVoice(t, other.testDevice)
	spoken := must(voiceStore(other.testDevice).Load(ctx, "")).Profiles
	for index := range spoken {
		spoken[index].UpdatedAt = ahead
	}
	putPreferenceSetting(t, other.testDevice, voice.ProfilesKeyForUser(""), must(voice.EncodeProfiles(spoken)), ahead)
	report := &SyncReport{}
	rule := ids.New()
	for id, payload := range map[string]any{
		aiGrantDevicePrefix + granted: aiGrantDeviceObject{ID: aiGrantDevicePrefix + granted, DeviceID: granted, Kinds: []string{string(guard.GrantKindTerminalWrite)}, UpdatedAt: ahead},
		aiGrantModePrefix + limited:   aiGrantModeObject{ID: aiGrantModePrefix + limited, DeviceID: limited, Mode: string(guard.ReadOnly), UpdatedAt: ahead},
		aiGrantRulePrefix + rule: aiGrantRuleObjectFor(aiGrantRulePrefix+rule, guard.GrantRule{ID: rule, DeviceID: granted, Action: "write_file", Path: "/var/log/**",
			CreatedAt: ahead, UpdatedAt: ahead}),
	} {
		if applied, _ := other.engine.applyDecryptedObject(ctx, id, KindAIGrant, must(marshalObject(payload)), report, w.account.userID); !applied {
			t.Fatalf("%s: %v", id, report.Warnings)
		}
	}
	held := func(client *e2eeClient) (left []string) {
		for id, object := range must(client.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), w.account.userID)) {
			if object.kind == KindAIGrant || object.kind == KindAIProfile || object.kind == KindVoiceProfile {
				left = append(left, id)
			}
		}
		return left
	}
	rounds := func() {
		for range 3 {
			desk.round(t)
			other.round(t)
		}
	}
	rounds()
	if left := held(desk); len(left) != 5 {
		t.Fatalf("this computer got %v", left)
	}
	grants, modes := must(guard.NewGrants(ctx, desk.db, nil)), must(guard.NewManager(ctx, desk.db))
	if err := errors.Join(grants.Revoke(ctx, granted), grants.RevokeRule(ctx, rule), modes.SetDeviceMode(ctx, limited, "")); err != nil {
		t.Fatal(err)
	}
	deleteHere(t, desk, model, localObject{kind: KindAIProfile})
	deleteHere(t, desk, voiceProfile.ID, localObject{kind: KindVoiceProfile})
	rounds()
	if here, there := held(desk), held(other); len(here) != 0 || len(there) != 0 {
		t.Fatalf("left here %v, there %v", here, there)
	}
	// Granted and limited again, under the ids that were just removed.
	if _, err := grants.Grant(ctx, granted, []guard.GrantKind{guard.GrantKindTerminalWrite}); err != nil {
		t.Fatal(err)
	}
	if err := modes.SetDeviceMode(ctx, limited, guard.ReadOnly); err != nil {
		t.Fatal(err)
	}
	rounds()
	if here, there := held(desk), held(other); len(here) != 2 || len(there) != 2 {
		t.Fatalf("again: here %v, there %v", here, there)
	}
}

// The mode of a host is removed on one computer. Another one, whose general mode allows more, keeps it and says so; one
// whose general mode allows as much or less follows.
func TestRemovedHostModeNeverLoosensAnotherDevice(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		host, general guard.Mode
		keeps         bool
	}{
		{guard.ReadOnly, guard.FullAccess, true},
		{guard.ReadOnly, "", true}, // the default one asks
		{guard.ReadWrite, guard.Silent, true},
		{guard.ReadOnly, guard.Unattended, true},
		{guard.ReadWrite, guard.ReadWrite, false},
		{guard.FullAccess, guard.ReadOnly, false},
	} {
		w := newSwitchWorld(t)
		desk, other := w.newcomer(t), w.newcomer(t)
		off := false
		if _, err := other.service.KindOptInSet(ctx, KindOptInPatch{AIPermission: &off}); err != nil {
			t.Fatal(err)
		}
		host := ids.New()
		putDeviceAsset(t, desk.testDevice, store.AssetRow{ID: host, Kind: "ssh", Name: "prod", OptionsJSON: "{}", CreatedAt: 1, UpdatedAt: 100})
		here := must(guard.NewManager(ctx, desk.db))
		if err := here.SetDeviceMode(ctx, host, test.host); err != nil {
			t.Fatal(err)
		}
		if test.general != "" {
			if err := must(guard.NewManager(ctx, other.db)).Set(ctx, guard.Config{Mode: test.general}); err != nil {
				t.Fatal(err)
			}
		}
		desk.round(t)
		other.round(t)
		mode := func(client *e2eeClient) guard.Mode {
			mode, _, err := must(guard.NewManager(ctx, client.db)).DeviceMode(ctx, host)
			if err != nil {
				t.Fatal(err)
			}
			return mode
		}
		if mode(other) != test.host {
			t.Fatalf("%+v: the mode did not arrive", test)
		}
		if err := here.SetDeviceMode(ctx, host, ""); err != nil {
			t.Fatal(err)
		}
		desk.round(t)
		report := other.round(t)
		want := guard.Mode("")
		if test.keeps {
			want = test.host
		}
		if mode(other) != want || (len(report.Warnings) == 1 && strings.Contains(report.Warnings[0], "prod")) != test.keeps || !test.keeps && len(report.Warnings) != 0 {
			t.Errorf("%+v: %q there, %v", test, mode(other), report.Warnings)
		}
		// The kept mode is a matter of that computer alone, and both come to rest.
		for range 2 {
			desk.round(t)
			if report := other.round(t); report.Pushed != 0 || len(report.Warnings) != 0 {
				t.Errorf("%+v: not at rest: %+v", test, report)
			}
		}
		if mode(desk) != "" || mode(other) != want {
			t.Errorf("%+v: %q here, %q there", test, mode(desk), mode(other))
		}
		// The status says so for as long as the mode is kept, not only after the round that kept it.
		says := func(client *e2eeClient) bool {
			return slices.ContainsFunc(must(client.service.Status(ctx)).Warnings, func(warning string) bool { return strings.Contains(warning, "prod") })
		}
		if says(other) != test.keeps || says(desk) {
			t.Errorf("%+v: the status here says so %v, there %v", test, says(desk), says(other))
		}
		if !test.keeps {
			continue
		}
		// Its user can still change it for everybody.
		if err := must(guard.NewManager(ctx, other.db)).SetDeviceMode(ctx, host, guard.Unattended); err != nil {
			t.Fatal(err)
		}
		other.round(t)
		desk.round(t)
		if mode(desk) != guard.Unattended {
			t.Errorf("%+v: the new mode did not arrive: %q", test, mode(desk))
		}
		if says(other) || says(desk) {
			t.Errorf("%+v: the status still names a mode that was set again", test)
		}
	}
}

// Data of an older version has no time for the mode of a host. Sync dates it by the row, so its removal follows that.
func TestRemovedHostModeWithoutATimeFollowsItsRow(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	desk := w.newcomer(t)
	enableAllKinds(t, desk, w.account.userID)
	ahead := time.Now().Add(5 * time.Minute).UnixMilli()
	putPreferenceSetting(t, desk.testDevice, guard.DevicePermissionSettingKeyForUser(ctx), `{"host":"read_only"}`, ahead)
	if err := must(guard.NewManager(ctx, desk.db)).SetDeviceMode(ctx, "host", ""); err != nil {
		t.Fatal(err)
	}
	if deleted := must(desk.db.SyncTombstoneTime(ctx, aiGrantModePrefix+"host")); deleted <= ahead {
		t.Fatalf("the removal is dated %d, the mode %d", deleted, ahead)
	}
}

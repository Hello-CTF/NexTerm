package sync

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

func (w *e2eeWorld) address() E2EEAddress { return E2EEAddress{URL: w.URL, Username: "alice"} }

func (c *e2eeClient) status(t *testing.T) Status {
	t.Helper()
	return must(c.service.Status(context.Background()))
}

// The user separated an address from the account and wants it back: the kept keys count only if the server proves to
// have the same account.
func TestKeptKeysRejoinTheSameAccountOnly(t *testing.T) {
	ctx := context.Background()
	w, evil := newE2EEWorld(t), newE2EEWorld(t)
	a := w.firstDevice(t)
	kept := a.put(t, "kept")
	a.round(t)
	home := w.address()

	// Another server claims the account id and has an encrypted account of its own.
	evil.setAnswer(renameUser(t, w.account.userID))
	evil.link(t, a)
	_, _ = a.service.Sync(ctx)
	if err := a.service.E2EEForget(ctx); err != nil {
		t.Fatal(err)
	}
	before := a.saved(t).pin
	if status := a.status(t); status.Encryption != E2EEStateNeedsApproval || !slices.Equal(status.EncryptionElsewhere, []E2EEAddress{home}) {
		t.Fatalf("status = %q, elsewhere %v", status.Encryption, status.EncryptionElsewhere)
	}
	if err := a.service.E2EERejoin(ctx); err == nil {
		t.Fatal("the other server got the kept keys")
	}
	if status := a.status(t); status.Encryption != E2EEStateNeedsApproval || len(status.EncryptionElsewhere) != 1 || a.saved(t).pin != before {
		t.Fatalf("status after the attempt = %q, elsewhere %v", status.Encryption, status.EncryptionElsewhere)
	}
	if _, err := a.service.Sync(ctx); e2eeStateOf(err) != E2EEStateNeedsApproval {
		t.Fatalf("sync = %v", err)
	}

	w.link(t, a)
	a.round(t)
	w.URL = strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
	w.link(t, a)
	if err := a.service.E2EEForget(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.service.E2EERejoin(ctx); err != nil {
		t.Fatal(err)
	}
	a.restart(t)
	a.round(t)
	if status := a.status(t); status.Encryption != E2EEStateActive || len(status.EncryptionElsewhere) != 0 || a.snippet(t, kept) != "kept" {
		t.Fatalf("status = %q, elsewhere %v", status.Encryption, status.EncryptionElsewhere)
	}
}

// While the outcome of a switch is open, another address of the account is not called downgraded, and the way back is named.
func TestSwitchIsOpenAtEveryAddress(t *testing.T) {
	ctx := context.Background()
	w, a, keys, encrypted := ordinaryWithKeys(t)
	if err := a.service.E2EEPrepare(ctx, keys); err != nil {
		t.Fatal(err)
	}
	if err := a.service.E2EEBeginSwitch(ctx, keys.Pin); err != nil {
		t.Fatal(err)
	}
	home := w.URL
	w.URL = strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
	w.link(t, a)
	if _, err := a.service.Sync(ctx); e2eeStateOf(err) != E2EEStateSwitching {
		t.Fatalf("sync = %v", err)
	}
	if state := a.status(t).Encryption; state != E2EEStateSwitching {
		t.Fatalf("status = %q", state)
	}
	if err := a.service.E2EECancelSwitch(ctx); err == nil || !strings.Contains(err.Error(), home) {
		t.Fatalf("cancel = %v, want the address %s", err, home)
	}
	w.makeEncrypted(t, encrypted)
	if done, err := a.service.E2EEResumeSwitch(ctx); err != nil || !done {
		t.Fatalf("resume = %v, %v", done, err)
	}
	a.round(t)
}

// Keys that another address uses go only after the user named that address.
func TestKeptKeysAreRemovedEverywhere(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	home := w.address()
	w.URL = strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
	w.makeOrdinary(t)
	w.encrypt(t, w.account.userID)
	w.link(t, a)
	_, _ = a.service.Sync(ctx)
	if err := a.service.E2EEForget(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.service.E2EEInstallDevice(ctx, w.firstKeys(w.serverLog(t))); err == nil || !strings.Contains(err.Error(), home.URL) {
		t.Fatalf("install = %v, want the address %s", err, home.URL)
	}
	for _, confirmed := range []*E2EEKeptAddresses{nil, {}, {Addresses: []E2EEAddress{w.address()}}, {Addresses: []E2EEAddress{home, w.address()}}, {Addresses: []E2EEAddress{home}, Unknown: true}} {
		if left := must(a.service.E2EEForgetEverywhere(ctx, confirmed)); left == nil || left.Unknown || !slices.Equal(left.Addresses, []E2EEAddress{home}) || len(a.rows(settingE2EEDevice)) != 1 {
			t.Fatalf("confirmed %v: left %v, keys %d", confirmed, left, len(a.rows(settingE2EEDevice)))
		}
	}
	if left := must(a.service.E2EEForgetEverywhere(ctx, &E2EEKeptAddresses{Addresses: []E2EEAddress{home}})); left != nil || len(a.rows(settingE2EEDevice)) != 0 {
		t.Fatalf("left %v, keys %d", left, len(a.rows(settingE2EEDevice)))
	}
	if err := a.service.E2EEInstallDevice(ctx, w.firstKeys(w.serverLog(t))); err != nil {
		t.Fatal(err)
	}
	a.round(t)
}

// The memory that a separated account is encrypted outlives the mark of the account it was separated from.
func TestSeparatedAccountStaysEncrypted(t *testing.T) {
	ctx := context.Background()
	for _, everywhere := range []bool{false, true} {
		good, other := newE2EEWorld(t), newE2EEWorld(t)
		a := good.firstDevice(t)
		a.put(t, "secret")
		a.round(t)
		other.setAnswer(renameUser(t, good.account.userID))
		other.link(t, a)
		_, _ = a.service.Sync(ctx)
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := a.service.Sync(ctx); e2eeStateOf(err) != E2EEStateNeedsApproval {
			t.Fatalf("sync = %v", err)
		}
		// The first server does not call its account encrypted any more, so nothing but the claim is left to remember.
		good.makeOrdinary(t)
		good.link(t, a)
		if everywhere {
			if left := must(a.service.E2EEForgetEverywhere(ctx, &E2EEKeptAddresses{})); left != nil {
				t.Fatalf("left = %v", left)
			}
		} else if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		if keys := a.rows(settingE2EEDevice); len(keys) != 0 {
			t.Fatalf("keys = %d", len(keys))
		}
		other.makeOrdinary(t)
		other.link(t, a)
		if report, err := a.service.Sync(ctx); e2eeStateOf(err) != E2EEStateDowngraded || report.Pushed != 0 {
			t.Fatalf("sync = %+v, %v", report, err)
		}
		// The user can still decide otherwise.
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		a.round(t)
	}
}

// A damaged record can hide addresses, so the keys do not go before the user confirmed that.
func TestKeptKeysWithADamagedRecord(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	if err := a.db.SettingSet(ctx, settingE2EEAccount+w.account.userID, "{"); err != nil {
		t.Fatal(err)
	}
	for _, confirmed := range []*E2EEKeptAddresses{nil, {}} {
		if left := must(a.service.E2EEForgetEverywhere(ctx, confirmed)); left == nil || !left.Unknown || len(a.rows(settingE2EEDevice)) != 1 {
			t.Fatalf("confirmed %+v: left %+v, keys %d", confirmed, left, len(a.rows(settingE2EEDevice)))
		}
	}
	if left := must(a.service.E2EEForgetEverywhere(ctx, &E2EEKeptAddresses{Unknown: true})); left != nil || len(a.rows(settingE2EEDevice)) != 0 {
		t.Fatalf("left %+v, keys %d", left, len(a.rows(settingE2EEDevice)))
	}
}

// A failed attempt with the kept keys changes nothing for the address they belong to, whatever the server proves.
func TestFailedRejoinKeepsTheAccountAtHome(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	a.round(t)
	b.round(t)
	home := w.URL
	w.URL = strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
	w.link(t, a)
	if err := a.service.E2EEForget(ctx); err != nil {
		t.Fatal(err)
	}
	backup, before := w.backup(t), a.rows(settingE2EEPrefix)
	saved := b.saved(t)
	entry := must(saved.state.Disable(saved.device.Signer(), must(saved.state.Unlock(saved.device)), 20))
	head := entry.State.Point()
	if err := w.db.GORM().Create(&store.UserE2EELog{UserID: w.account.userID, Idx: int64(head.Length) - 1, Entry: entry.Entry, EntryHash: head.Head[:], CreatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", w.account.userID).
		Updates(map[string]any{"log_length": int64(head.Length), "log_head": head.Head[:], "mode": "disabling"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.service.E2EERejoin(ctx); e2eeStateOf(err) != E2EEStateDisabled {
		t.Fatalf("rejoin = %v", err)
	}
	for key, value := range a.rows(settingE2EEPrefix) {
		if strings.HasPrefix(key, settingE2EEAccount) {
			continue // it also remembers that the separated account is encrypted
		}
		if before[key] != value {
			t.Errorf("%s was changed", key)
		}
	}
	w.restore(t, backup) // the server at home never saw the entry
	w.URL = home
	w.link(t, a)
	a.round(t)
}

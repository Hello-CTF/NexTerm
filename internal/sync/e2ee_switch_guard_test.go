package sync

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// A batch of the first run arrives after the app was restarted and copied everything with a new data key.
func TestE2EEDisableLateStageOfAnEarlierRun(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one", "two", "three")
	want := w.encrypted(t, a)
	var late *E2EESwitchStageRequest
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeSwitchStagePath {
			var request E2EESwitchStageRequest
			if err := json.Unmarshal(r.body, &request); err != nil {
				t.Error(err)
			}
			if !request.Restart {
				late = &request
				return cutBefore
			}
		}
		return cutNever
	})
	done := a.startDisable(t, a.prepareDisable(t).ID).Done
	w.setCut(nil) // its lock hands late over
	if done || late == nil {
		t.Fatal("setup")
	}
	a.restart(t)
	delivered := false
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeSwitchDisablePath && !delivered {
			delivered = true
			if err := newE2EEStore(w.db.GORM()).stage(ctx, w.account.userID, late.OperationID, late.Generation, late.Objects, late.Deletes); err == nil {
				t.Error("the late batch was stored")
			}
		}
		return cutNever
	})
	requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
	w.setCut(nil)
	if !delivered {
		t.Fatal("nothing was late")
	}
	w.ordinaryAgain(t)
	requireSameObjects(t, "after the switch", want, w.ordinary(t))
	a.round(t)
	requireSameObjects(t, "after the next round", want, w.ordinary(t))
}

// The switch request of the first run arrives when the second run has staged its copy with another data key.
func TestE2EEDisableLateCommitOfAnEarlierRun(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one", "two", "three")
	want := w.encrypted(t, a)
	var late E2EESwitchDisableRequest
	first := true
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path != e2eePathPrefix+e2eeSwitchDisablePath {
			return cutNever
		}
		if first {
			first = false
			if err := json.Unmarshal(r.body, &late); err != nil {
				t.Error(err)
			}
			return cutBefore
		}
		hash, _, err := w.accounts.VerifyPassword(ctx, w.account.userID, late.Password)
		if err != nil {
			t.Error(err)
		}
		request := e2eeDisable{Operation: late.OperationID, Run: late.Generation, CopyHash: late.CopyHash, ManifestVersion: late.ManifestVersion,
			Skipped: late.Skipped, Entry: late.Entry, PasswordHash: hash, Envelopes: &vault.UserDEKEnvelopes{DEKEnvelope: late.DEKEnvelope, KDFSalt: late.KDFSalt,
				KDFParams: late.KDFParams, RecoveryEnvelope: late.RecoveryEnvelope, RecoveryHash: late.RecoveryHash}}
		if _, err := newE2EEStore(w.db.GORM()).disable(ctx, w.account.userID, request); err == nil {
			t.Error("the late request switched the account")
		}
		var row store.UserE2EE
		if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&row).Error; err != nil {
			t.Error(err)
		}
		request.Run = row.StagingGeneration // even with the number of the new run
		if _, err := newE2EEStore(w.db.GORM()).disable(ctx, w.account.userID, request); err == nil {
			t.Error("the data key of the first run was accepted for the copy of the second")
		}
		return cutNever
	})
	if a.startDisable(t, a.prepareDisable(t).ID).Done {
		t.Fatal("setup")
	}
	a.restart(t)
	a.askAgain(t)
	requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
	w.setCut(nil)
	w.ordinaryAgain(t)
	requireSameObjects(t, "after the switch", want, w.ordinary(t))
}

// Encryption is turned off with the copy of this run, but by another signed entry.
func TestE2EEDisableByAnotherRequest(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path != e2eePathPrefix+e2eeSwitchDisablePath {
			return cutNever
		}
		var sent E2EESwitchDisableRequest
		if err := json.Unmarshal(r.body, &sent); err != nil {
			t.Error(err)
		}
		hash, _, err := w.accounts.VerifyPassword(ctx, w.account.userID, sent.Password)
		if err != nil {
			t.Error(err)
		}
		saved := a.saved(t)
		other := must(saved.state.Disable(saved.device.Signer(), must(saved.state.Unlock(saved.device)), 7))
		if _, err := newE2EEStore(w.db.GORM()).disable(ctx, w.account.userID, e2eeDisable{Operation: sent.OperationID, Run: sent.Generation, CopyHash: sent.CopyHash,
			ManifestVersion: sent.ManifestVersion, Entry: other.Entry, PasswordHash: hash, Envelopes: &vault.UserDEKEnvelopes{DEKEnvelope: sent.DEKEnvelope,
				KDFSalt: sent.KDFSalt, KDFParams: sent.KDFParams, RecoveryEnvelope: sent.RecoveryEnvelope, RecoveryHash: sent.RecoveryHash}}); err != nil {
			t.Error(err)
		}
		return cutNever
	})
	result := a.startDisable(t, a.prepareDisable(t).ID)
	w.setCut(nil)
	if result.Done || len(a.rows(settingE2EEDevice)) != 1 {
		t.Fatalf("result = %+v", result)
	}
	requireReason(t, result.Problem, E2EEReasonSwitchedByOther)
	a.stopped(t, w.e2eeWorld, E2EEStateDisabled)
	if err := a.service.E2EEConfirmDisabled(ctx); err != nil {
		t.Fatal(err)
	}
	a.round(t)
}

// The server loses or damages the copy after the switch. The device keeps its keys, and the sealed objects are still there.
func TestE2EEDisableChecksTheCopyAfterwards(t *testing.T) {
	for name, damage := range map[string]func(w *switchWorld) error{
		"missing": func(w *switchWorld) error {
			return w.db.GORM().Where("user_id = ?", w.account.userID).Delete(&store.UserSyncObject{}).Error
		},
		"changed": func(w *switchWorld) error {
			blob := randomBlob(90)
			hash := hashBlob(blob)
			return w.db.GORM().Model(&store.UserSyncObject{}).Where("user_id = ?", w.account.userID).Updates(map[string]any{"blob": blob, "blob_hash": hash[:]}).Error
		},
		"changed behind its hash": func(w *switchWorld) error {
			return w.db.GORM().Model(&store.UserSyncObject{}).Where("user_id = ?", w.account.userID).Updates(map[string]any{"blob": randomBlob(90)}).Error
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, a := newEncryptedSwitchWorld(t, "one", "two")
			want := w.encrypted(t, a)
			damaged := false
			w.setCut(func(r proxiedRequest) cutConnection {
				if !damaged && !w.mode(t).Encrypted() {
					damaged = true
					if err := damage(w); err != nil {
						t.Error(err)
					}
				}
				return cutNever
			})
			result := a.startDisable(t, a.prepareDisable(t).ID)
			w.setCut(nil)
			if result.Done || len(a.rows(settingE2EEDevice)) != 1 {
				t.Fatalf("result = %+v", result)
			}
			requireReason(t, result.Problem, E2EEReasonCopyDamaged)
			a.stopped(t, w.e2eeWorld, E2EEStateDisabled)
			requireSameObjects(t, "sealed objects", want, w.encrypted(t, a))
		})
	}
}

// An older server version stored changes in the old format after the switch. Nothing deletes them unasked.
func TestE2EEDisableAsksAboutUnexpectedObjects(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	want := w.encrypted(t, a)
	stray := func(seq int64) {
		t.Helper()
		if err := w.db.GORM().Create(&store.UserSyncObject{UserID: w.account.userID, ID: ids.New(), Seq: seq, Blob: []byte("stray"), BlobHash: make([]byte, 32)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	strays := func() int64 { return w.count(t, &store.UserSyncObject{}, "user_id = ? AND length(blob) = 5") }
	stray(1) // the old server found an empty table
	if check := must(a.service.E2EEDisableCheck(ctx)); check.Unexpected != 1 || check.Problem != nil {
		t.Fatalf("check = %+v", check)
	}
	if status := a.switchStatus(t); status.Unexpected != 1 || status.Mode != "active" {
		t.Fatalf("status = %+v", status)
	}
	requireReason(t, a.startDisable(t, a.prepareDisable(t).ID).Problem, E2EEReasonUnexpectedObjects)
	if strays() != 1 || w.mode(t) != account.E2EEActive {
		t.Fatalf("%d left, mode %q", strays(), w.mode(t))
	}
	start := func(discard int64) E2EESwitchResult {
		t.Helper()
		return must(a.service.E2EEDisableStart(ctx, E2EEDisableStartRequest{ID: a.prepareDisable(t).ID, Password: e2eeTestPassword, DiscardUnexpected: discard}))
	}
	// Another one arrives before the user agreed to lose one.
	stray(2)
	requireReason(t, start(1).Problem, E2EEReasonUnexpectedObjects)

	// During an attempt, too: the cancellation deletes the copy only.
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeSwitchDisablePath {
			var row store.UserE2EE
			if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&row).Error; err != nil {
				t.Error(err)
			}
			stray(row.MaxSeq + 1)
		}
		return cutNever
	})
	if start(2).Done {
		t.Fatal("switched with a foreign object in the copy")
	}
	w.setCut(nil)
	if result := must(a.service.E2EEDisableCancel(ctx)); !result.Cancelled || result.Problem != nil {
		t.Fatalf("cancel = %+v", result)
	}
	if n := w.count(t, &store.UserSyncObject{}, "user_id = ?"); n != strays() || n == 0 {
		t.Fatalf("%d objects left, %d of them unexpected", n, strays())
	}
	// One that arrives in the emptied table gets a number below those of the copy.
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path != e2eePathPrefix+e2eeSwitchDisablePath {
			return cutNever
		}
		return cutBefore
	})
	if start(strays()).Done || w.mode(t) != account.E2EEDisabling || strays() != 0 {
		t.Fatalf("%d left, mode %q", strays(), w.mode(t))
	}
	w.setCut(nil)
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).Delete(&store.UserSyncObject{}).Error; err != nil {
		t.Fatal(err)
	}
	stray(1)
	a.askAgain(t)
	if check := must(a.service.E2EEDisableCheck(ctx)); strays() != 1 || check.Unexpected != 1 || !check.Own {
		t.Fatalf("check = %+v", check)
	}
	requireReason(t, start(0).Problem, E2EEReasonUnexpectedObjects)
	if result := must(a.service.E2EEDisableCancel(ctx)); !result.Cancelled || strays() != 1 {
		t.Fatalf("cancel = %+v, %d left", result, strays())
	}
	requireDone(t, start(1))
	w.ordinaryAgain(t)
	requireSameObjects(t, "after the switch", want, w.ordinary(t))
}

// After a lost request and giving up, the next attempt goes on only with the account key of the kept keys.
func TestE2EEEnableAgainNeedsTheAccountKey(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "x")
	a.round(t)
	w.prepare(t, a)
	accountKey := w.account.key.Text()
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeSwitchCommitPath {
			return cutBefore
		}
		return cutNever
	})
	a.start(t)
	giveUp := func() {
		t.Helper()
		if problem, err := a.service.E2EESwitchGiveUp(ctx); problem != nil || err != nil {
			t.Fatal(problem, err)
		}
	}
	giveUp()
	a.restart(t)
	start := func(key string) E2EESwitchResult {
		t.Helper()
		return must(a.service.E2EEEnableStart(ctx, E2EEEnableStartRequest{Password: e2eeTestPassword, AccountKey: key}))
	}
	if again := must(a.service.E2EEEnablePrepare(ctx, "laptop")); !again.KeyKept {
		t.Fatalf("prepare = %+v", again)
	}
	requireReason(t, start("").Problem, E2EEReasonAccountKeyNeeded)
	requireReason(t, start("not a key").Problem, E2EEReasonInvalidKey)
	requireReason(t, start(e2ee.NewAccountKey().Text()).Problem, E2EEReasonWrongKey)
	if w.mode(t) != account.E2EEOrdinary {
		t.Fatalf("mode %q", w.mode(t))
	}
	start(accountKey) // its request is lost as well
	giveUp()
	requireReason(t, start("").Problem, E2EEReasonAccountKeyNeeded)
	w.setCut(nil)
	requireDone(t, start(accountKey))
}

// The server lists less than it did.
func TestE2EEEnableCheckReportsMissingObjects(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "one")
	gone := a.put(t, "two")
	a.round(t)
	if check := must(a.service.E2EEEnableCheck(ctx)); len(check.Missing) != 0 {
		t.Fatalf("missing = %v", check.Missing)
	}
	if err := w.db.GORM().Where("user_id = ? AND id = ?", w.account.userID, gone).Delete(&store.UserSyncObject{}).Error; err != nil {
		t.Fatal(err)
	}
	if check := must(a.service.E2EEEnableCheck(ctx)); !slices.Equal(check.Missing, []string{gone}) {
		t.Fatalf("missing = %v, want %s", check.Missing, gone)
	}
}

// Sealing can push an object over the limit of the server. It is named instead of failing the upload.
func TestE2EECopyNamesObjectsThatGrowTooLarge(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "one")
	a.round(t)
	created := must(e2ee.CreateLog(e2ee.NewAccountKey(), must(e2ee.NewDevice()), "x", 1))
	uploads := 0
	copying := newE2EECopy(a.service, must(a.service.ordinaryPlace(ctx)))
	copying.convert = sealedCopy(created.Keys)
	copying.upload = func(context.Context, *remoteSession, []WireObject, []string) error { uploads++; return nil }
	copying.maxBlob = 64
	if err := copying.catchUp(ctx); err != nil {
		t.Fatal(err)
	}
	if list := copying.unreadable(); len(list) != 1 || !list[0].TooLarge || uploads != 0 {
		t.Fatalf("unreadable = %+v after %d uploads", list, uploads)
	}
}

// The session ends right before the start. The app signs in again, and the server asks which device the new session
// belongs to.
func TestE2EEDisableLinksANewSession(t *testing.T) {
	w, a := newEncryptedSwitchWorld(t, "one")
	want := w.encrypted(t, a)
	prepared, ended := a.prepareDisable(t), false
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeSwitchBeginPath && !ended {
			ended = true
			if err := w.db.GORM().Where("user_id = ?", w.account.userID).Delete(&store.UserSession{}).Error; err != nil {
				t.Error(err)
			}
		}
		return cutNever
	})
	requireDone(t, a.startDisable(t, prepared.ID))
	w.setCut(nil)
	w.ordinaryAgain(t)
	requireSameObjects(t, "after the switch", want, w.ordinary(t))
}

// A switch request that cannot succeed must not hold up the whole server.
func TestE2EESwitchRefusesBeforeTheLock(t *testing.T) {
	ctx := context.Background()
	for _, disable := range []bool{false, true} {
		w := newSwitchWorld(t)
		a := w.newcomer(t)
		a.put(t, "x")
		a.round(t)
		w.prepare(t, a)
		path := e2eeSwitchCommitPath
		if disable {
			requireDone(t, a.start(t))
			path = e2eeSwitchDisablePath
		}
		// The body is one no operation of the account knows.
		revocation := w.accounts.RevocationMu()
		revocation.Lock()
		answered := make(chan error, 1)
		go func() {
			answered <- a.service.withLinkedSession(ctx, func(_ RemoteConfig, session *remoteSession) error {
				return switchPost(ctx, session.client, e2eePathPrefix+path, map[string]any{"protocol": E2EEProtocolVersion, "operation_id": "somebody-elses-operation", "generation": 1}, &E2EESwitchCommitResponse{})
			})
		}()
		var err error
		select {
		case err = <-answered:
			revocation.Unlock()
		case <-time.After(10 * time.Second):
			revocation.Unlock()
			t.Fatalf("%s waits for the lock", path)
		}
		if err == nil {
			t.Fatalf("%s was accepted", path)
		}
	}
}

// The refusal arrives as itself and not as an outdated server, although both are a 404.
func TestE2EESwitchNamesTheNotMemberRefusal(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	if err := w.db.GORM().Model(&store.UserSession{}).Where("user_id = ?", w.account.userID).Update("e2ee_member", "").Error; err != nil {
		t.Fatal(err)
	}
	err := a.service.withLinkedSession(ctx, func(_ RemoteConfig, session *remoteSession) error {
		return switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStagePath, E2EESwitchStageRequest{Protocol: E2EEProtocolVersion, OperationID: "somebody-elses-operation"}, &E2EESwitchStageResponse{})
	})
	requireReason(t, e2eeProblemOf(err), E2EEReasonNotMember)
}

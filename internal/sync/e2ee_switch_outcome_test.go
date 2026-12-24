package sync

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// loseAnswer cuts the connection at the first request to path and keeps it down until the returned function runs.
func (w *switchWorld) loseAnswer(path string, cut cutConnection) (online func()) {
	dead := false
	w.setCut(func(r proxiedRequest) cutConnection {
		if dead {
			return cutBefore
		}
		if r.path == e2eePathPrefix+path {
			dead = true
			return cut
		}
		return cutNever
	})
	return func() { w.setCut(nil) }
}

func (c *e2eeClient) switchStatus(t *testing.T) E2EESwitchStatus {
	t.Helper()
	return must(c.service.E2EESwitchStatus(context.Background()))
}

// The user saved the first key. Another one must not take its place in the password manager.
func TestE2EEEnablePrepareKeepsTheConfirmedKey(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "one")
	a.round(t)
	w.prepare(t, a)
	second := must(a.service.E2EEEnablePrepare(ctx, "laptop"))
	requireReason(t, second.Problem, E2EEReasonKeyStored)
	if second.AccountKey != "" || a.switchStatus(t).Phase != string(e2eePhasePrepared) {
		t.Fatalf("second prepare = %+v", second)
	}
	if problem, err := a.service.E2EEEnableCancel(ctx); problem != nil || err != nil {
		t.Fatal(problem, err)
	}
	w.prepare(t, a)
	requireDone(t, a.start(t))
	a.round(t)
	if check := must(a.service.E2EECheckKey(ctx, w.account.key.Text())); check.Problem != nil || !check.Current {
		t.Fatalf("the saved key = %+v", check.Problem)
	}
}

func TestE2EEEnableLostAnswerIsUnconfirmed(t *testing.T) {
	ctx := context.Background()
	for _, cut := range []cutConnection{cutBefore, cutAfter} {
		w := newSwitchWorld(t)
		a := w.newcomer(t)
		a.put(t, "one")
		a.round(t)
		w.prepare(t, a)
		online := w.loseAnswer(e2eeSwitchCommitPath, cut)
		requireReason(t, a.start(t).Problem, E2EEReasonUnconfirmed)
		a.restart(t)
		if status := a.switchStatus(t); !status.Unconfirmed || status.Disable || status.Phase != string(e2eePhaseSwitching) {
			t.Fatalf("status = %+v", status)
		}
		requireReason(t, must(a.service.E2EESwitchResume(ctx)).Problem, E2EEReasonUnconfirmed)
		online()
		requireDone(t, a.start(t)) // it asks about the open request first
		if status := a.switchStatus(t); status.Unconfirmed || w.mode(t) != account.E2EEActive {
			t.Fatalf("status = %+v", status)
		}
	}
}

func TestE2EEDisableLostAnswerIsUnconfirmed(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T, cut cutConnection) (*switchWorld, *e2eeClient, E2EEDisablePrepareResult, map[string]string, func()) {
		w, a := newEncryptedSwitchWorld(t, "one", "two")
		want := w.encrypted(t, a)
		prepared := a.prepareDisable(t)
		online := w.loseAnswer(e2eeSwitchDisablePath, cut)
		requireReason(t, a.startDisable(t, prepared.ID).Problem, E2EEReasonUnconfirmed)
		// Nothing the user can press while the server is away claims to know more.
		requireReason(t, a.startDisable(t, prepared.ID).Problem, E2EEReasonUnconfirmed)
		requireReason(t, must(a.service.E2EEDisablePrepare(ctx)).Problem, E2EEReasonUnconfirmed)
		if result := must(a.service.E2EEDisableCancel(ctx)); result.Cancelled || result.Off {
			t.Fatalf("cancel = %+v", result)
		} else {
			requireReason(t, result.Problem, E2EEReasonUnconfirmed)
		}
		a.restart(t)
		if status := a.switchStatus(t); !status.Unconfirmed || !status.Disable {
			t.Fatalf("status = %+v", status)
		}
		return w, a, prepared, want, online
	}
	off := func(t *testing.T, w *switchWorld, a *e2eeClient, prepared E2EEDisablePrepareResult, want map[string]string) {
		t.Helper()
		w.ordinaryAgain(t)
		requireSameObjects(t, "after the switch", want, w.ordinary(t))
		if status := a.switchStatus(t); status.Unconfirmed || status.Started || len(a.rows(settingE2EEDevice)) != 0 {
			t.Fatalf("status = %+v", status)
		}
		a.round(t)
	}
	t.Run("switched, asked again", func(t *testing.T) {
		w, a, prepared, want, online := open(t, cutAfter)
		online()
		requireDone(t, must(a.service.E2EESwitchResume(ctx)))
		off(t, w, a, prepared, want)
	})
	t.Run("switched, sync noticed it first", func(t *testing.T) {
		w, a, prepared, want, online := open(t, cutAfter)
		online()
		a.stopped(t, w.e2eeWorld, E2EEStateDisabled)
		if status := a.switchStatus(t); !status.Unconfirmed || !status.Disable {
			t.Fatalf("the end of encryption looks like that of another device: %+v", status)
		}
		// The preparation is gone with the restart, and still the start finds out that it had worked.
		requireDone(t, a.startDisable(t, prepared.ID))
		off(t, w, a, prepared, want)
	})
	t.Run("switched, cancelled too late", func(t *testing.T) {
		w, a, prepared, want, online := open(t, cutAfter)
		online()
		if result := must(a.service.E2EEDisableCancel(ctx)); !result.Off || result.Cancelled || result.Problem != nil {
			t.Fatalf("cancel = %+v, %+v", result, result.Problem)
		}
		off(t, w, a, prepared, want)
	})
	for name, damage := range map[string]string{"all lost": "user_id = ?", "one lost": "user_id = ? AND id = (SELECT MAX(id) FROM user_sync_object)"} {
		t.Run("switched, "+name+", asked again", func(t *testing.T) {
			w, a, _, _, online := open(t, cutAfter)
			online()
			if err := w.db.GORM().Exec("DELETE FROM user_sync_object WHERE "+damage, w.account.userID).Error; err != nil {
				t.Fatal(err)
			}
			requireReason(t, must(a.service.E2EESwitchResume(ctx)).Problem, E2EEReasonCopyDamaged)
			requireReason(t, must(a.service.E2EEDisableCancel(ctx)).Problem, E2EEReasonCopyDamaged)
			if status := a.switchStatus(t); !status.Unconfirmed || len(a.rows(settingE2EEDevice)) != 1 {
				t.Fatalf("the keys are gone: %+v", status)
			}
			// Only the user can go on without it.
			confirm := func(accept bool) E2EEConfirmDisabledResult {
				return must(a.service.confirmDisabledCommand(ctx, E2EEConfirmDisabledRequest{Account: w.address(), AcceptDamage: accept}))
			}
			requireReason(t, confirm(false).Problem, E2EEReasonCopyDamaged)
			requireReason(t, must(a.service.E2EEEnablePrepare(ctx, "")).Problem, E2EEReasonCopyDamaged)
			if len(a.rows(settingE2EEDevice)) != 1 {
				t.Fatal("the keys are gone")
			}
			if result := confirm(true); result.Problem != nil || len(a.rows(settingE2EEDevice)) != 0 {
				t.Fatalf("confirm = %+v", result)
			}
		})
	}
	t.Run("not switched, asked again", func(t *testing.T) {
		w, a, _, want, online := open(t, cutBefore)
		online()
		requireReason(t, must(a.service.E2EESwitchResume(ctx)).Problem, E2EEReasonStillEncrypted)
		if status := a.switchStatus(t); status.Unconfirmed || !status.Started || status.Mode != "disabling" || status.Elsewhere {
			t.Fatalf("status = %+v", status)
		}
		requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
		w.ordinaryAgain(t)
		requireSameObjects(t, "second attempt", want, w.ordinary(t))
	})
	t.Run("not switched, cancelled", func(t *testing.T) {
		w, a, _, want, online := open(t, cutBefore)
		online()
		if result := must(a.service.E2EEDisableCancel(ctx)); !result.Cancelled || result.Off || result.EntryValid || result.Problem != nil {
			t.Fatalf("cancel = %+v, %+v", result, result.Problem)
		}
		if status := a.switchStatus(t); status.Unconfirmed || status.Started || status.Mode != "active" {
			t.Fatalf("status = %+v", status)
		}
		requireSameObjects(t, "cancelled", want, w.encrypted(t, a))
	})
}

// The request that got no answer reaches the server only after the user asked again.
func TestE2EEDisableAskingAgainEndsTheLostRequest(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	online := w.loseAnswer(e2eeSwitchDisablePath, cutBefore)
	a.startDisable(t, a.prepareDisable(t).ID)
	online()
	var before store.UserE2EE
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&before).Error; err != nil {
		t.Fatal(err)
	}
	requireReason(t, must(a.service.E2EESwitchResume(ctx)).Problem, E2EEReasonStillEncrypted)
	if err := newE2EEStore(w.db.GORM()).ready(ctx, w.account.userID, before.OperationID, before.StagingGeneration); err == nil {
		t.Fatal("the lost request can still switch the account")
	}
}

// Another device sees that its changes are refused, and by what, and can end that.
func TestE2EEDisableIsVisibleOnEveryDevice(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	b := w.approve(t, a, "phone")
	b.round(t)
	if status := must(b.service.Status(ctx)); status.EncryptionEnding || b.switchStatus(t).Mode != "active" {
		t.Fatalf("status = %+v", status)
	}
	prepared := b.prepareDisable(t)
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeSwitchDisablePath {
			return cutBefore
		}
		return cutNever
	})
	a.startDisable(t, a.prepareDisable(t).ID)
	w.setCut(nil)
	b.put(t, "refused meanwhile")
	if _, err := b.service.Sync(ctx); err == nil {
		t.Fatal("the change was accepted")
	}
	if status := must(b.service.Status(ctx)); !status.EncryptionEnding || status.Encryption != E2EEStateActive {
		t.Fatalf("status = %+v", status)
	}
	if status := b.switchStatus(t); status.Mode != "disabling" || !status.Elsewhere || status.Started {
		t.Fatalf("switch status = %+v", status)
	}
	if result := must(b.service.E2EEDisableCancel(ctx)); !result.Cancelled || result.Problem != nil {
		t.Fatalf("cancel = %+v", result)
	}
	b.round(t)
	if status := must(b.service.Status(ctx)); status.EncryptionEnding || b.switchStatus(t).Elsewhere {
		t.Fatalf("status = %+v", status)
	}
	// What was prepared here before is still good.
	requireDone(t, b.startDisable(t, prepared.ID))
}

func TestE2EEEnableCancelOfAnotherDeviceKeepsThePreparedKey(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a, b := w.newcomer(t), w.newcomer(t)
	a.put(t, "one")
	a.round(t)
	b.round(t)
	w.prepare(t, b)
	key := w.account.key
	w.prepare(t, a)
	w.setCut(func(r proxiedRequest) cutConnection {
		if r.path == e2eePathPrefix+e2eeSwitchStagePath {
			return cutBefore
		}
		return cutNever
	})
	a.start(t)
	w.setCut(nil)
	if status := b.switchStatus(t); status.Mode != "enabling" || !status.Elsewhere {
		t.Fatalf("status = %+v", status)
	}
	cancel := func() {
		t.Helper()
		if problem, err := b.service.E2EEEnableCancel(ctx); problem != nil || err != nil {
			t.Fatal(problem, err)
		}
	}
	cancel()
	if status := b.switchStatus(t); status.Phase != string(e2eePhasePrepared) || status.Elsewhere || w.mode(t) != account.E2EEOrdinary {
		t.Fatalf("status = %+v", status)
	}
	w.account.key = key
	requireDone(t, b.start(t))
}

func TestE2EESwitchStatusSaysWhyEarly(t *testing.T) {
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.round(t)
	if status := a.switchStatus(t); status.Refusal != nil || status.Mode != "ordinary" {
		t.Fatalf("status = %+v", status)
	}
	w.switches.mu.Lock()
	w.switches.refusal = E2EEReasonForbidden
	w.switches.mu.Unlock()
	w.takeRequests()
	if status := a.switchStatus(t); status.Refusal != nil || len(w.takePaths()) != 0 {
		t.Fatalf("asked again at once: %+v", status)
	}
	expire := func() {
		known := *a.service.switching.server.Load()
		known.at = time.Now().Add(-serverSwitchMaxAge)
		a.service.switching.server.Store(&known)
	}
	expire()
	requireReason(t, a.switchStatus(t).Refusal, E2EEReasonForbidden)
	// Offline, the last answer stays and nothing fails.
	expire()
	w.setCut(func(proxiedRequest) cutConnection { return cutBefore })
	requireReason(t, a.switchStatus(t).Refusal, E2EEReasonForbidden)
	w.setCut(nil)
}

// Confirming the end of encryption reads the copy back first when this device asked for it and got no answer.
func TestE2EEConfirmDisabledChecksTheOwnRequest(t *testing.T) {
	ctx := context.Background()
	for _, damaged := range []bool{false, true} {
		w, a := newEncryptedSwitchWorld(t, "one", "two")
		online := w.loseAnswer(e2eeSwitchDisablePath, cutAfter)
		a.startDisable(t, a.prepareDisable(t).ID)
		online()
		if damaged {
			if err := w.db.GORM().Exec("DELETE FROM user_sync_object").Error; err != nil {
				t.Fatal(err)
			}
		}
		a.stopped(t, w.e2eeWorld, E2EEStateDisabled)
		// Nobody has reported damage yet, so there is nothing to accept.
		if _, err := a.service.confirmDisabledCommand(ctx, E2EEConfirmDisabledRequest{Account: w.address(), AcceptDamage: true}); err == nil || len(a.rows(settingE2EEDevice)) != 1 {
			t.Fatalf("accepted unseen damage: %v", err)
		}
		result := must(a.service.confirmDisabledCommand(ctx, E2EEConfirmDisabledRequest{Account: w.address()}))
		if damaged {
			requireReason(t, result.Problem, E2EEReasonCopyDamaged)
		} else if result.Problem != nil || result.EarlierKey {
			t.Fatalf("confirm = %+v", result)
		}
		if kept := len(a.rows(settingE2EEDevice)) == 1; kept != damaged {
			t.Fatalf("damaged %v, keys kept %v", damaged, kept)
		}
	}
}

// Another request was faster. After the user was told, the confirmation goes on.
func TestE2EEConfirmDisabledByAnotherRequest(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	b := w.approve(t, a, "phone")
	b.round(t)
	a.loseDisable(t, w)
	requireDone(t, b.takeOverDisable(t))
	confirm := func() E2EEConfirmDisabledResult {
		return must(a.service.confirmDisabledCommand(ctx, E2EEConfirmDisabledRequest{Account: w.address()}))
	}
	requireReason(t, confirm().Problem, E2EEReasonSwitchedByOther)
	if result := confirm(); result.Problem != nil || len(a.rows(settingE2EEDevice)) != 0 {
		t.Fatalf("confirm = %+v", result)
	}
}

func (c *e2eeClient) loseDisable(t *testing.T, w *switchWorld) {
	t.Helper()
	online := w.loseAnswer(e2eeSwitchDisablePath, cutBefore)
	requireReason(t, c.startDisable(t, c.prepareDisable(t).ID).Problem, E2EEReasonUnconfirmed)
	online()
}

func (c *e2eeClient) takeOverDisable(t *testing.T) E2EESwitchResult {
	t.Helper()
	if result := must(c.service.E2EEDisableCancel(context.Background())); !result.Cancelled || result.Problem != nil {
		t.Fatalf("cancel = %+v", result)
	}
	return c.startDisable(t, c.prepareDisable(t).ID)
}

// The server says that it refused a request, and it takes effect later. Meanwhile the user was shown a second recovery key.
func TestE2EEDisableNamesTheValidRecoveryKey(t *testing.T) {
	ctx := context.Background()
	for _, confirm := range []bool{false, true} {
		w, a := newEncryptedSwitchWorld(t, "one", "two")
		want := w.encrypted(t, a)
		var late E2EESwitchDisableRequest
		w.setCut(func(r proxiedRequest) cutConnection {
			if r.path == e2eePathPrefix+e2eeSwitchDisablePath {
				if err := json.Unmarshal(r.body, &late); err != nil {
					t.Error(err)
				}
				w.db.GORM().Exec("UPDATE user_e2ee SET staging_generation = staging_generation + 1")
			}
			return cutNever
		})
		requireReason(t, a.startDisable(t, a.prepareDisable(t).ID).Problem, E2EEReasonSwitchExpired)
		w.setCut(nil)
		w.db.GORM().Exec("UPDATE user_e2ee SET staging_generation = staging_generation - 1")
		second := a.prepareDisable(t)
		hash, _, err := w.accounts.VerifyPassword(ctx, w.account.userID, late.Password)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := newE2EEStore(w.db.GORM()).disable(ctx, w.account.userID, e2eeDisable{Operation: late.OperationID, Run: late.Generation, CopyHash: late.CopyHash,
			ManifestVersion: late.ManifestVersion, Skipped: late.Skipped, Entry: late.Entry, PasswordHash: hash, Envelopes: &vault.UserDEKEnvelopes{DEKEnvelope: late.DEKEnvelope,
				KDFSalt: late.KDFSalt, KDFParams: late.KDFParams, RecoveryEnvelope: late.RecoveryEnvelope, RecoveryHash: late.RecoveryHash}}); err != nil {
			t.Fatal(err)
		}
		earlier, text := false, ""
		if confirm {
			a.stopped(t, w.e2eeWorld, E2EEStateDisabled)
			result := must(a.service.confirmDisabledCommand(ctx, E2EEConfirmDisabledRequest{Account: w.address()}))
			earlier, text = result.Problem == nil && result.EarlierKey, result.Message
		} else {
			result := a.startDisable(t, second.ID)
			requireDone(t, result)
			earlier, text = result.EarlierKey, result.Message
		}
		if !earlier || text == "" {
			t.Fatalf("confirm %v: nobody says that the first recovery key is the valid one", confirm)
		}
		w.ordinaryAgain(t)
		requireSameObjects(t, "after the switch", want, w.ordinary(t))
	}
}

// A begin that comes after its cancellation does not make the account read-only again.
func TestE2EEDisableLateBeginAfterCancel(t *testing.T) {
	ctx := context.Background()
	for _, arrived := range []bool{true, false} {
		w, a := newEncryptedSwitchWorld(t, "one")
		cancels := a
		var begin E2EESwitchBeginRequest
		if arrived {
			cancels = w.approve(t, a, "phone")
			cancels.round(t)
		}
		w.setCut(func(r proxiedRequest) cutConnection {
			switch {
			case r.path == e2eePathPrefix+e2eeSwitchBeginPath:
				if err := json.Unmarshal(r.body, &begin); err != nil {
					t.Error(err)
				}
				if !arrived {
					return cutBefore
				}
			case r.path == e2eePathPrefix+e2eeSwitchDisablePath:
				return cutBefore
			}
			return cutNever
		})
		a.startDisable(t, a.prepareDisable(t).ID)
		w.setCut(nil)
		if result := must(cancels.service.E2EEDisableCancel(ctx)); !result.Cancelled || result.Problem != nil {
			t.Fatalf("cancel = %+v", result)
		}
		err := newE2EEStore(w.db.GORM()).beginDisable(ctx, w.account.userID, begin.OperationID, 0)
		var refused *ipc.Error
		if !errors.As(err, &refused) || refused.Detail != (e2eeSwitchRefusal{Reason: E2EEReasonSwitchExpired}) || w.mode(t) != account.E2EEActive {
			t.Fatalf("arrived %v: late begin = %v, mode %q", arrived, err, w.mode(t))
		}
		// A device that was cancelled starts a new operation.
		if arrived {
			a.askAgain(t)
		}
		requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
	}
}

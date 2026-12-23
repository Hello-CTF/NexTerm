package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	gosync "sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// ordinaryAgain opens the data key the disable switch stored, with the password as any app does.
func (w *switchWorld) ordinaryAgain(t *testing.T) {
	t.Helper()
	var row store.UserDEK
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	w.dek = must(vault.UnwrapUserDEK(e2eeTestPassword, row.DEKEnvelope, row.KDFSalt, row.KDFParams))
}

func (c *e2eeClient) prepareDisable(t *testing.T) E2EEDisablePrepareResult {
	t.Helper()
	prepared, err := c.service.E2EEDisablePrepare(context.Background())
	if err != nil || prepared.Problem != nil || prepared.RecoveryKey == "" {
		t.Fatalf("prepare = %+v, %v", prepared.Problem, err)
	}
	return prepared
}

// askAgain settles a request whose answer was lost and that did not take effect.
func (c *e2eeClient) askAgain(t *testing.T) {
	t.Helper()
	requireReason(t, must(c.service.E2EESwitchResume(context.Background())).Problem, E2EEReasonStillEncrypted)
}

func (c *e2eeClient) startDisable(t *testing.T, id string, giveUp ...E2EEUnreadable) E2EESwitchResult {
	t.Helper()
	result, err := c.service.E2EEDisableStart(context.Background(), E2EEDisableStartRequest{ID: id, Password: e2eeTestPassword, GiveUp: giveUp})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// newEncryptedSwitchWorld is an account whose encryption the returned device has turned on.
func newEncryptedSwitchWorld(t *testing.T, names ...string) (*switchWorld, *e2eeClient) {
	t.Helper()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	for _, name := range names {
		a.put(t, name)
	}
	a.round(t)
	w.prepare(t, a)
	requireDone(t, a.start(t))
	a.round(t)
	return w, a
}

// The way back with every kind, an object of a later version and one nobody can read, while another device looks on.
func TestE2EEDisableEveryKind(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t)
	b := w.approve(t, a, "phone")
	enableAllKinds(t, a, w.account.userID)
	enableAllKinds(t, b, w.account.userID)
	deleted, _ := putEveryKind(t, a, w.account.userID)
	a.round(t)
	if err := a.engine.syncTombstonePut(ctx, deleted, KindSnippet, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.GORM().Where("id = ?", deleted).Delete(&store.SnippetRow{}).Error; err != nil {
		t.Fatal(err)
	}
	a.round(t)
	b.round(t)
	want := w.encrypted(t, a)
	unknown, unreadable := ids.New(), ids.New()
	w.store(t, a, func(keys *e2ee.Keyring) []WireObject {
		broken := sealed(keys, KindSnippet, unreadable, []byte("{}"))
		broken.Blob[len(broken.Blob)-1] ^= 1
		return []WireObject{sealed(keys, "hologram", unknown, []byte(`{"from":"3.0"}`)), broken}
	})
	var sources []store.UserE2EEObject
	if err := w.db.GORM().Order("wire_id").Find(&sources).Error; err != nil {
		t.Fatal(err)
	}

	check := must(a.service.E2EEDisableCheck(ctx))
	if check.Problem != nil || len(check.Unreadable) != 1 || check.Running || check.Kinds["hologram"] != 1 {
		t.Fatalf("check = %+v, %+v", check, check.Problem)
	}
	for _, kind := range objectKinds {
		if check.Kinds[kind] == 0 {
			t.Errorf("no object of kind %s was tested", kind)
		}
	}
	requireReason(t, a.startDisable(t, "").Problem, E2EEReasonSwitchExpired)
	prepared := a.prepareDisable(t)
	refused := a.startDisable(t, prepared.ID)
	requireReason(t, refused.Problem, E2EEReasonUnreadableObjects)
	if !slices.Equal(refused.Unreadable, check.Unreadable) || w.mode(t) != account.E2EEDisabling {
		t.Fatalf("unreadable = %+v, mode %q", refused.Unreadable, w.mode(t))
	}
	// Until the switch nothing readable can be fetched, and the encrypted objects are untouched.
	if _, _, _, _, _, err := newObjectStore(w.db.GORM()).pull(ctx, w.account.userID, 0, nil, maxPullBytes); err == nil {
		t.Fatal("the unfinished copy can be pulled")
	}
	var left []store.UserE2EEObject
	if err := w.db.GORM().Order("wire_id").Find(&left).Error; err != nil || !reflect.DeepEqual(sources, left) {
		t.Fatalf("the encrypted objects changed: %v", err)
	}
	requireDone(t, a.startDisable(t, prepared.ID, check.Unreadable...))
	w.ordinaryAgain(t)
	got := w.ordinary(t)
	if got[unknown] != "unreadable " { // no kind of this version
		t.Fatalf("unknown object = %q", got[unknown])
	}
	var row store.UserSyncObject
	if err := w.db.GORM().Where("user_id = ? AND id = ?", w.account.userID, unknown).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if content := must(openObject(w.dek, row.Blob, unknown, "hologram")); string(content) != `{"from":"3.0"}` {
		t.Fatalf("unknown object = %q", content)
	}
	delete(got, unknown)
	requireSameObjects(t, "switched back", want, got)
	if rows := a.rows(settingE2EEPrefix); w.mode(t) != account.E2EEOrdinary || len(rows) != 1 || rows[settingE2EEOrdinary] == "" {
		t.Fatalf("mode %q, rows %v", w.mode(t), slices.Collect(maps.Keys(rows)))
	}
	if opened := must(vault.UnwrapUserDEKWithRecovery(prepared.RecoveryKey, must(w.dekRow()).RecoveryEnvelope)); !bytes.Equal(opened, w.dek) {
		t.Fatal("the recovery key does not open the account")
	}
	if n := w.count(t, &store.UserSession{}, "user_id = ? AND e2ee_member <> ''"); n != 0 {
		t.Fatalf("%d sessions still belong to a member", n)
	}

	// The other device stops until its user agrees, and sends nothing readable before.
	local := b.objects(t, w.account.userID)
	name := b.put(t, "written meanwhile")
	w.takeRequests()
	b.stopped(t, w.e2eeWorld, E2EEStateDisabled)
	requireNoOrdinaryRequests(t, w.takePaths())
	if err := b.service.E2EEConfirmDisabled(ctx); err != nil {
		t.Fatal(err)
	}
	b.round(t)
	a.round(t)
	if a.snippet(t, name) != "written meanwhile" {
		t.Fatal("the change of the other device did not arrive")
	}
	after := b.objects(t, w.account.userID)
	delete(after, name)
	requireSameObjects(t, "other device", local, after)
	report := a.round(t)
	if report.Pulled != 0 || report.Pushed != 0 {
		t.Fatalf("the account does not settle: %+v", report)
	}

	// Turning it on again starts a new log, so the other device needs a new approval.
	before := w.ordinary(t)
	delete(before, unknown)
	w.prepare(t, a)
	requireDone(t, a.start(t, must(a.service.E2EEEnableCheck(ctx)).Unreadable...))
	requireSameObjects(t, "encrypted again", before, w.encrypted(t, a))
	b.stopped(t, w.e2eeWorld, E2EEStateNeedsApproval)
}

// A device was shown the end of encryption, and its user confirms only after the account was encrypted again.
func TestE2EEConfirmDisabledAfterTheNextEncryption(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	b := w.approve(t, a, "phone")
	b.round(t)
	requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
	b.stopped(t, w.e2eeWorld, E2EEStateDisabled)
	w.prepare(t, a)
	requireDone(t, a.start(t))
	want := w.encrypted(t, a)
	b.restart(t)
	b.put(t, "secret")
	w.takeRequests()
	b.stopped(t, w.e2eeWorld, E2EEStateDisabled)
	if err := b.service.E2EEConfirmDisabled(ctx); err != nil {
		t.Fatal(err)
	}
	b.stopped(t, w.e2eeWorld, E2EEStateNeedsApproval)
	requireNoOrdinaryRequests(t, w.takePaths())
	requireSameObjects(t, "new encryption", want, w.encrypted(t, a))
}

func (w *switchWorld) dekRow() (store.UserDEK, error) {
	var row store.UserDEK
	err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&row).Error
	return row, err
}

// The connection breaks at every request of the way back, and the app is closed each time.
func TestE2EEDisableInterruptedAtEveryRequest(t *testing.T) {
	ctx := context.Background()
	for _, cut := range []cutConnection{cutBefore, cutAfter} {
		for step := 1; ; step++ {
			finished := false
			t.Run(fmt.Sprintf("%v/%d", cut, step), func(t *testing.T) {
				w, a := newEncryptedSwitchWorld(t, "one", "two", "three")
				want := w.encrypted(t, a)
				prepared, requests := a.prepareDisable(t), 0
				w.setCut(func(proxiedRequest) cutConnection {
					if requests++; requests >= step {
						return cut
					}
					return cutNever
				})
				result := a.startDisable(t, prepared.ID)
				w.setCut(nil)
				finished = requests < step
				if finished && !result.Done {
					t.Fatalf("result = %+v", result.Problem)
				}
				// Signing in to the ordinary account comes last and may fail without a consequence.
				if _, stored := a.rows(settingE2EEPrefix)[settingE2EEOrdinary]; result.Done && (w.mode(t).Encrypted() || !stored) {
					t.Fatal("done too early")
				}
				switched := !w.mode(t).Encrypted()
				if switched {
					w.ordinaryAgain(t)
					requireSameObjects(t, "interrupted after the switch", want, w.ordinary(t))
				} else {
					requireSameObjects(t, "interrupted", want, w.encrypted(t, a))
				}
				a.restart(t)
				switch {
				case result.Done:
				case switched:
					a.stopped(t, w.e2eeWorld, E2EEStateDisabled)
					if err := a.service.E2EEConfirmDisabled(ctx); err != nil {
						t.Fatal(err)
					}
				default:
					a.round(t) // the account syncs encrypted as before
					if a.switchStatus(t).Unconfirmed {
						a.askAgain(t)
					}
					requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
				}
				w.ordinaryAgain(t)
				requireSameObjects(t, "finished", want, w.ordinary(t))
				a.round(t)
				if state := must(a.service.Status(ctx)).Encryption; state != "" || w.mode(t) != account.E2EEOrdinary {
					t.Fatalf("state %q, mode %q", state, w.mode(t))
				}
			})
			if finished || t.Failed() {
				if step < 6 && !t.Failed() {
					t.Fatalf("the switch took only %d requests", step)
				}
				break
			}
		}
	}
}

func TestE2EEDisableCancel(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	b := w.approve(t, a, "phone")
	want := w.encrypted(t, a)
	var sent []byte
	w.setCut(func(request proxiedRequest) cutConnection {
		if request.path == e2eePathPrefix+e2eeSwitchDisablePath {
			sent = request.body
			return cutBefore
		}
		return cutNever
	})
	if result := a.startDisable(t, a.prepareDisable(t).ID); result.Done || w.mode(t) != account.E2EEDisabling {
		t.Fatalf("result = %+v, mode %q", result, w.mode(t))
	}
	w.setCut(nil)
	status := must(a.service.E2EESwitchStatus(ctx))
	if !status.Started || !status.Disable {
		t.Fatalf("status = %+v", status)
	}
	requireReason(t, b.startDisable(t, b.prepareDisable(t).ID).Problem, E2EEReasonSwitchBusy)
	// Any device can stop it, also when the operator allows no encryption any more.
	w.switches.refusal = E2EEReasonForbidden
	var signed E2EESwitchDisableRequest
	if err := json.Unmarshal(sent, &signed); err != nil {
		t.Fatal(err)
	}
	lost := false
	w.setCut(func(request proxiedRequest) cutConnection {
		if lost = lost || request.path == e2eePathPrefix+"commit"; lost {
			return cutBefore
		}
		return cutNever
	})
	if result, err := b.service.E2EEDisableCancel(ctx); err != nil || !result.Cancelled || !result.EntryValid || result.Problem == nil {
		t.Fatalf("cancel = %+v, %v", result, err)
	}
	w.setCut(nil)
	if result, err := b.service.E2EEDisableCancel(ctx); err != nil || !result.Cancelled || result.EntryValid || result.Problem != nil {
		t.Fatalf("cancel = %+v, %v", result, err)
	}
	if len(b.rows(settingE2EEOperation)) != 0 {
		t.Fatal("the cancelled operation is still stored")
	}
	// The signed entry of the first device does not continue the log any more.
	a.round(t)
	for _, client := range []*e2eeClient{a, b} {
		if _, err := client.saved(t).state.Append(signed.Entry); err == nil {
			t.Fatal("the signed end of encryption is still valid")
		}
	}
	if w.mode(t) != account.E2EEActive || w.count(t, &store.UserSyncObject{}, "user_id = ?") != 0 {
		t.Fatalf("mode %q", w.mode(t))
	}
	b.put(t, "after the cancellation")
	b.round(t)
	requireSameObjects(t, "cancelled", want, withoutKeys(w.encrypted(t, a), want))
	a.askAgain(t) // it does not know yet that its request can do nothing any more
	requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
	w.ordinaryAgain(t)
	if len(w.ordinary(t)) != len(want)+1 {
		t.Fatal("the later object is missing")
	}
}

// withoutKeys keeps the objects of got that want names.
func withoutKeys(got, want map[string]string) map[string]string {
	got = maps.Clone(got)
	maps.DeleteFunc(got, func(id, _ string) bool { _, ok := want[id]; return !ok })
	return got
}

// The server believes the signed entry and its own rows, and an app the signed entry alone.
func TestE2EEDisableChecks(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one", "two")
	want := w.encrypted(t, a)
	var captured E2EESwitchDisableRequest
	w.setCut(func(request proxiedRequest) cutConnection {
		if request.path != e2eePathPrefix+e2eeSwitchDisablePath {
			return cutNever
		}
		if err := json.Unmarshal(request.body, &captured); err != nil {
			t.Error(err)
		}
		return cutBefore
	})
	a.startDisable(t, a.prepareDisable(t).ID)
	w.setCut(nil)
	if row := a.rows(settingE2EEOperation); strings.Contains(fmt.Sprint(row), e2eeTestPassword) {
		t.Fatal("the password is stored")
	}
	hash, _, err := w.accounts.VerifyPassword(ctx, w.account.userID, e2eeTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	o := newE2EEStore(w.db.GORM())
	request := e2eeDisable{Operation: captured.OperationID, Run: captured.Generation, CopyHash: captured.CopyHash, ManifestVersion: captured.ManifestVersion, Entry: captured.Entry, PasswordHash: hash,
		Envelopes: &vault.UserDEKEnvelopes{DEKEnvelope: captured.DEKEnvelope, KDFSalt: captured.KDFSalt, KDFParams: captured.KDFParams,
			RecoveryEnvelope: captured.RecoveryEnvelope, RecoveryHash: captured.RecoveryHash}}
	_, otherEnvelopes, _, err := vault.GenerateUserDEKEnvelopes(e2eeTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	saved := a.saved(t)
	keys := must(saved.state.Unlock(saved.device))
	rotated, err := saved.state.ReplaceAccountKey(saved.device.Signer(), keys, e2ee.NewAccountKey(), 5)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*e2eeDisable){
		"another operation":     func(r *e2eeDisable) { r.Operation = "somebody-elses-operation" },
		"another run":           func(r *e2eeDisable) { r.Run-- },
		"another copy":          func(r *e2eeDisable) { r.CopyHash = make([]byte, 32) },
		"no copy hash":          func(r *e2eeDisable) { r.CopyHash = nil },
		"another data key":      func(r *e2eeDisable) { r.Envelopes = otherEnvelopes },
		"another version":       func(r *e2eeDisable) { r.ManifestVersion++ },
		"an unknown skipped id": func(r *e2eeDisable) { r.Skipped = []string{strings.Repeat("a", 64)} },
		"a skipped copy":        func(r *e2eeDisable) { r.Skipped = []string{keys.WireID(slices.Sorted(maps.Keys(want))[0])} },
		"no entry":              func(r *e2eeDisable) { r.Entry = nil },
		"another entry":         func(r *e2eeDisable) { r.Entry = rotated.Entry },
		"a changed entry": func(r *e2eeDisable) {
			r.Entry = bytes.Clone(r.Entry)
			r.Entry[len(r.Entry)-1] ^= 1
		},
		"an older password": func(r *e2eeDisable) { r.PasswordHash = "x" },
		"no envelopes":      func(r *e2eeDisable) { r.Envelopes = &vault.UserDEKEnvelopes{} },
	} {
		bad := request
		change(&bad)
		if _, err := o.disable(ctx, w.account.userID, bad); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if w.mode(t) != account.E2EEDisabling {
			t.Fatalf("%s: mode %q", name, w.mode(t))
		}
		requireSameObjects(t, name, want, w.encrypted(t, a))
	}
	// Without the signed entry a server that calls the account ordinary is not believed.
	set := func(values map[string]any) {
		t.Helper()
		if err := w.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", w.account.userID).Updates(values).Error; err != nil {
			t.Fatal(err)
		}
	}
	set(map[string]any{"mode": account.StoredE2EEOff})
	a.stopped(t, w.e2eeWorld, E2EEStateDowngraded)
	if err := a.service.E2EEConfirmDisabled(ctx); err == nil {
		t.Fatal("confirmed without a proof")
	}
	set(map[string]any{"mode": string(account.E2EEDisabling)})
	// A missing copy is noticed.
	var one store.UserSyncObject
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&one).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.db.GORM().Where("user_id = ? AND id = ?", one.UserID, one.ID).Delete(&store.UserSyncObject{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := o.disable(ctx, w.account.userID, request); err == nil {
		t.Fatal("a missing copy was accepted")
	}
	if err := w.db.GORM().Create(&one).Error; err != nil {
		t.Fatal(err)
	}
	if result, err := o.disable(ctx, w.account.userID, request); err != nil || result.Repeated || result.Objects != int64(len(want)) {
		t.Fatalf("disable = %+v, %v", result, err)
	}
	if result, err := o.disable(ctx, w.account.userID, request); err != nil || !result.Repeated {
		t.Fatalf("repeated = %+v, %v", result, err)
	}
	a.stopped(t, w.e2eeWorld, E2EEStateDisabled)
}

// Another device commits all the time while encryption is turned off. What the server accepted is in the ordinary account.
func TestE2EEDisableRacesWithCommits(t *testing.T) {
	ctx := context.Background()
	w, a := newEncryptedSwitchWorld(t, "one")
	b := w.approve(t, a, "phone")
	b.round(t)
	stop, pushed := make(chan struct{}), make(chan []string, 1)
	var wait gosync.WaitGroup
	wait.Go(func() {
		accepted := []string{}
		defer func() { pushed <- accepted }()
		for i := range 40 {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(i%5) * time.Millisecond):
			}
			id, now := ids.New(), time.Now().UnixMilli()
			if err := b.db.GORM().Create(&store.SnippetRow{ID: id, Name: "n", Body: "true", CreatedAt: now, UpdatedAt: now}).Error; err != nil {
				continue
			}
			if _, err := b.service.Sync(ctx); err != nil {
				_ = b.db.GORM().Where("id = ?", id).Delete(&store.SnippetRow{}).Error
				continue
			}
			accepted = append(accepted, id)
		}
	})
	var result E2EESwitchResult
	for try := 0; try < 20 && !result.Done; try++ {
		result = a.startDisable(t, a.prepareDisable(t).ID)
		if !result.Done && result.Problem.Reason != E2EEReasonConflict && result.Problem.Reason != E2EEReasonSwitchMoved {
			t.Errorf("problem = %+v", result.Problem)
			break
		}
	}
	close(stop)
	wait.Wait()
	accepted := <-pushed
	if !result.Done {
		t.Fatalf("result = %+v", result.Problem)
	}
	w.ordinaryAgain(t)
	got := w.ordinary(t)
	for _, id := range accepted {
		if !strings.HasPrefix(got[id], KindSnippet+" ") {
			t.Errorf("the accepted object %s is lost", id)
		}
	}
}

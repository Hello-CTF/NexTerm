package sync

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	gosync "sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// switchWorld is a server with one ordinary account, "alice".
type switchWorld struct {
	*e2eeWorld
	dek []byte
}

func newSwitchWorld(t *testing.T) *switchWorld {
	t.Helper()
	server := newTestSyncServer(t)
	userID, dek := seedTestSyncUser(t, server.db, "alice", e2eeTestPassword)
	return &switchWorld{e2eeWorld: &e2eeWorld{testSyncServer: server, account: &e2eeAccount{userID: userID}}, dek: dek}
}

// ordinary opens every object of the ordinary account.
func (w *switchWorld) ordinary(t *testing.T) map[string]string {
	t.Helper()
	var rows []store.UserSyncObject
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		if len(row.Blob) == 0 {
			continue
		}
		kind, plaintext, err := tryOpenObject(w.dek, row.Blob, row.ID)
		if err != nil {
			kind, plaintext = "unreadable", nil
		}
		out[row.ID] = kind + " " + string(plaintext)
	}
	return out
}

// encrypted opens every object of the encrypted account with the keys of a device.
func (w *switchWorld) encrypted(t *testing.T, client *e2eeClient) map[string]string {
	t.Helper()
	var state store.UserE2EE
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&state).Error; err != nil {
		t.Fatal(err)
	}
	var rows []store.UserE2EEObject
	if err := w.db.GORM().Where("user_id = ? AND generation = ?", w.account.userID, state.Generation).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	saved := client.saved(t)
	codec := &encryptedAccount{keys: must(saved.state.Unlock(saved.device))}
	out := map[string]string{}
	for _, row := range rows {
		opened, err := codec.open(WireObjectSeq{ID: wireAliasPrefix + row.WireID, Blob: row.Blob})
		if err != nil {
			t.Fatalf("open %s: %v", row.WireID, err)
		}
		out[opened.id] = opened.kind + " " + string(opened.plaintext)
	}
	return out
}

func requireSameObjects(t *testing.T, stage string, want, got map[string]string) {
	t.Helper()
	for id, object := range want {
		if got[id] != object {
			t.Errorf("%s: object %s is %.60q, want %.60q", stage, id, got[id], object)
		}
	}
	for id, object := range got {
		if _, ok := want[id]; !ok {
			t.Errorf("%s: unexpected object %s %.60q", stage, id, object)
		}
	}
}

// putOrdinary stores blobs as another build of the app would.
func (w *switchWorld) putOrdinary(t *testing.T, objects ...WireObject) {
	t.Helper()
	o := newObjectStore(w.db.GORM())
	head := must(o.currentHead(context.Background(), w.account.userID))
	if _, _, _, _, err := o.push(context.Background(), w.account.userID, head, objects); err != nil {
		t.Fatal(err)
	}
}

func (w *switchWorld) mode(t *testing.T) account.E2EEMode {
	t.Helper()
	return must(w.accounts.E2EEMode(context.Background(), w.account.userID))
}

func (w *switchWorld) count(t *testing.T, model any, where string) int64 {
	t.Helper()
	var count int64
	if err := w.db.GORM().Model(model).Where(where, w.account.userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

// prepare creates and confirms the account key.
func (w *switchWorld) prepare(t *testing.T, client *e2eeClient) {
	t.Helper()
	ctx := context.Background()
	prepared, err := client.service.E2EEEnablePrepare(ctx, "laptop")
	if err != nil || prepared.Problem != nil || len(prepared.AskGroups) != accountKeyAskSize {
		t.Fatalf("prepare = %+v, %v", prepared.Problem, err)
	}
	groups, typed := strings.Split(prepared.AccountKey, "-"), []string{}
	for _, group := range prepared.AskGroups {
		typed = append(typed, strings.ToLower(groups[group-1]))
	}
	if problem, err := client.service.E2EEEnableConfirmKey(ctx, prepared.ID, typed); problem != nil || err != nil {
		t.Fatalf("confirm = %+v, %v", problem, err)
	}
	w.account.key = must(e2ee.ParseAccountKey(prepared.AccountKey))
}

// startAgain goes on after an attempt that was given up.
func (w *switchWorld) startAgain(t *testing.T, client *e2eeClient) E2EESwitchResult {
	t.Helper()
	return must(client.service.E2EEEnableStart(context.Background(), E2EEEnableStartRequest{Password: e2eeTestPassword, AccountKey: w.account.key.Text()}))
}

func (c *e2eeClient) start(t *testing.T, giveUp ...E2EEUnreadable) E2EESwitchResult {
	t.Helper()
	result, err := c.service.E2EEEnableStart(context.Background(), E2EEEnableStartRequest{Password: e2eeTestPassword, GiveUp: giveUp})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func requireDone(t *testing.T, result E2EESwitchResult) {
	t.Helper()
	if !result.Done || result.Problem != nil {
		t.Fatalf("result = %+v, problem = %+v", result, result.Problem)
	}
}

func requireReason(t *testing.T, problem *E2EEProblem, want E2EEReason) {
	t.Helper()
	if problem == nil || problem.Reason != want {
		t.Fatalf("problem = %+v, want %q", problem, want)
	}
}

func randomBlob(size int) []byte {
	blob := make([]byte, size)
	_, _ = rand.Read(blob)
	return blob
}

// One account with every kind of object, a deletion, a large recording, an object of a later version, one that nobody can
// read and one of a retired kind.
func TestE2EEEnableEveryKind(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a, old := w.newcomer(t), w.newcomer(t)
	enableAllKinds(t, a, w.account.userID)
	deleted, _ := putEveryKind(t, a, w.account.userID)
	a.round(t)
	if err := a.engine.syncTombstonePut(ctx, deleted, KindSnippet, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.GORM().Where("id = ?", deleted).Delete(&store.SnippetRow{}).Error; err != nil {
		t.Fatal(err)
	}
	a.round(t)
	old.round(t)
	unknown, unreadable, retired := ids.New(), ids.New(), ids.New()
	w.putOrdinary(t, WireObject{ID: unknown, Blob: must(sealObject(w.dek, []byte(`{"from":"3.0"}`), unknown, "hologram"))},
		WireObject{ID: unreadable, Blob: randomBlob(80)},
		WireObject{ID: retired, Blob: must(sealObject(w.dek, []byte(`{"name":"restart api"}`), retired, retiredKinds[0]))})
	before := w.ordinary(t)

	check, err := a.service.E2EEEnableCheck(ctx)
	if err != nil || check.Problem != nil {
		t.Fatalf("check = %+v, %v", check.Problem, err)
	}
	if len(check.Unreadable) != 3 || check.Running || check.VaultUnprotected {
		t.Fatalf("check = %+v", check)
	}
	for _, object := range check.Unreadable {
		if (object.Kind == retiredKinds[0]) != (object.ID == retired) {
			t.Fatalf("unreadable = %+v", object)
		}
	}
	kept, err := a.service.E2EEEnableRetired(ctx)
	if err != nil || kept.Problem != nil || len(kept.Objects) != 1 || kept.Objects[0].ID != retired || string(kept.Objects[0].Content) != `{"name":"restart api"}` {
		t.Fatalf("retired = %+v, %v", kept, err)
	}
	for _, kind := range objectKinds {
		if check.Kinds[kind] == 0 {
			t.Errorf("no object of kind %s was tested", kind)
		}
	}
	requireReason(t, a.start(t).Problem, E2EEReasonKeyNotPrepared)
	w.prepare(t, a)
	refused := a.start(t)
	requireReason(t, refused.Problem, E2EEReasonUnreadableObjects)
	if !slices.Equal(refused.Unreadable, check.Unreadable) || w.mode(t) != account.E2EEEnabling {
		t.Fatalf("unreadable = %+v, mode %q", refused.Unreadable, w.mode(t))
	}
	requireSameObjects(t, "refused", before, w.ordinary(t))
	// A decision about another content of the object does not count.
	changed := slices.Clone(check.Unreadable)
	changed[0].BlobHash = strings.Repeat("0", 64)
	if refused = a.start(t, changed...); len(refused.Unreadable) != 1 {
		t.Fatalf("unreadable = %+v", refused.Unreadable)
	}
	requireReason(t, refused.Problem, E2EEReasonUnreadableObjects)

	w.takeRequests()
	done := a.start(t, check.Unreadable...)
	requireDone(t, done)
	if done.LeftOut != 3 || done.Retired != 1 || done.Copied != len(before)-3 {
		t.Fatalf("counts = %+v of %d objects", done, len(before))
	}
	want := maps.Clone(before)
	for _, id := range []string{unknown, unreadable, retired} {
		delete(want, id)
	}
	requireSameObjects(t, "switched", want, w.encrypted(t, a))
	if w.mode(t) != account.E2EEActive || w.count(t, &store.UserSyncObject{}, "user_id = ?") != 0 {
		t.Fatalf("mode %q with %d ordinary objects left", w.mode(t), w.count(t, &store.UserSyncObject{}, "user_id = ?"))
	}
	if len(a.rows(settingE2EEOperation)) != 0 {
		t.Fatal("the finished operation is still stored")
	}
	a.round(t)
	requireSameObjects(t, "first round", want, w.encrypted(t, a))
	requireSameObjects(t, "local copy", want, a.objects(t, w.account.userID))

	// The other device lost its session and nothing else.
	local := old.objects(t, w.account.userID)
	old.stopped(t, w.e2eeWorld, E2EEStateNeedsApproval)
	requireSameObjects(t, "device without approval", local, old.objects(t, w.account.userID))
	b := w.approve(t, a, "phone")
	enableAllKinds(t, b, w.account.userID)
	b.round(t)
	requireSameObjects(t, "approved device", a.objects(t, w.account.userID), b.objects(t, w.account.userID))
	requireSameObjects(t, "after approval", want, w.encrypted(t, b))
	a.revoke(t, b.deviceID(t))
	b.stopped(t, w.e2eeWorld, E2EEStateRemoved)
	a.round(t)
	requireSameObjects(t, "after removal", want, w.encrypted(t, a))
	if a.saved(t).state.Epoch() == 1 {
		t.Fatal("the removal did not change the keys")
	}

	// The way back opens objects of both keys.
	requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
	w.ordinaryAgain(t)
	requireSameObjects(t, "switched back", want, w.ordinary(t))
	// The removed device learns about it as well. Its user has to confirm, and the login password protects the account again.
	b.stopped(t, w.e2eeWorld, E2EEStateDisabled)
	a.round(t)
	requireSameObjects(t, "first ordinary round", want, w.ordinary(t))
	requireSameObjects(t, "local copy after the way back", want, a.objects(t, w.account.userID))
}

func TestE2EEEnableCheckReportsUnprotectedVault(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	instance := newMasterTestInstance(t)
	a := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
	w.link(t, a)
	if check := must(a.service.E2EEEnableCheck(ctx)); check.Problem != nil || check.VaultUnprotected {
		t.Fatalf("with a password: %+v", check)
	}
	if err := a.vault.ChangeMasterPassword(ctx, "sync-test-master", ""); err != nil {
		t.Fatal(err)
	}
	if check := must(a.service.E2EEEnableCheck(ctx)); check.Problem != nil || !check.VaultUnprotected {
		t.Fatalf("without a password: %+v", check)
	}
}

// The connection breaks at every request of the switch, before the server gets it and after it handled it, and the app
// is closed each time. Every object is there afterwards, and going on completes the switch.
func TestE2EEEnableInterruptedAtEveryRequest(t *testing.T) {
	ctx := context.Background()
	for _, cut := range []cutConnection{cutBefore, cutAfter} {
		for step := 1; ; step++ {
			finished := false
			t.Run(fmt.Sprintf("cut %d at request %d", cut, step), func(t *testing.T) {
				w := newSwitchWorld(t)
				a := w.newcomer(t)
				for i := range 3 {
					a.put(t, fmt.Sprintf("snippet %d", i))
				}
				a.round(t)
				w.prepare(t, a)
				want := w.ordinary(t)
				requests := 0
				w.setCut(func(proxiedRequest) cutConnection {
					if requests++; requests >= step {
						return cut // and nothing gets through until the app starts again
					}
					return cutNever
				})
				result := a.start(t)
				w.setCut(nil)
				if finished = requests < step; finished {
					requireDone(t, result)
				} else if result.Done {
					t.Fatal("done without an answer")
				}
				if mode := w.mode(t); mode.Encrypted() {
					requireSameObjects(t, "interrupted after the switch", want, w.encrypted(t, a))
				} else {
					requireSameObjects(t, "interrupted", want, w.ordinary(t))
				}
				a.restart(t)
				status, err := a.service.E2EESwitchStatus(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if status.Phase == string(e2eePhaseSwitching) {
					// Nothing readable leaves the device while the outcome is open.
					name := a.put(t, "written meanwhile")
					w.takeRequests()
					_, _ = a.service.Sync(ctx)
					requireNoOrdinaryRequests(t, w.takePaths())
					if err := a.db.GORM().Where("id = ?", name).Delete(&store.SnippetRow{}).Error; err != nil {
						t.Fatal(err)
					}
				}
				if status = must(a.service.E2EESwitchStatus(ctx)); status.Phase == string(e2eePhaseSwitching) {
					result, err := a.service.E2EESwitchResume(ctx)
					if err != nil {
						t.Fatal(err)
					}
					requireDone(t, result)
				} else if status.Phase == string(e2eePhasePrepared) {
					requireDone(t, a.start(t))
				}
				a.round(t)
				if state := must(a.service.Status(ctx)).Encryption; state != E2EEStateActive || w.mode(t) != account.E2EEActive {
					t.Fatalf("state %q, mode %q", state, w.mode(t))
				}
			})
			if finished || t.Failed() {
				if step < 8 && !t.Failed() {
					t.Fatalf("the switch took only %d requests", step)
				}
				break
			}
		}
	}
}

// Another device pushes in the moment before the server gets the switch request.
func TestE2EEEnableRefusesChangedAccount(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a, b := w.newcomer(t), w.newcomer(t)
	a.put(t, "from a")
	a.round(t)
	b.round(t)
	w.prepare(t, a)
	raced := false
	w.setCut(func(request proxiedRequest) cutConnection {
		if request.path == e2eePathPrefix+e2eeSwitchCommitPath && !raced {
			raced = true
			id := ids.New()
			// The proxy lock is held, so the object goes straight into the store.
			w.putOrdinary(t, WireObject{ID: id, Blob: must(sealObject(w.dek, []byte(`{"id":"`+id+`","name":"late","body":"true","sort":0,"createdAt":1,"updatedAt":1}`), id, KindSnippet))})
		}
		return cutNever
	})
	refused := a.start(t)
	requireReason(t, refused.Problem, E2EEReasonSwitchMoved)
	if w.mode(t) != account.E2EEEnabling || must(a.service.Status(ctx)).Encryption != E2EEStateSwitching {
		t.Fatalf("mode %q", w.mode(t))
	}
	before := w.ordinary(t)
	// The same request is refused again, and an ordinary sync round stays barred until the user decides.
	again, err := a.service.E2EESwitchResume(ctx)
	if err != nil {
		t.Fatal(err)
	}
	requireReason(t, again.Problem, E2EEReasonSwitchMoved)
	a.stopped(t, w.e2eeWorld, E2EEStateSwitching)
	if problem, err := a.service.E2EESwitchGiveUp(ctx); problem != nil || err != nil {
		t.Fatalf("give up = %+v, %v", problem, err)
	}
	if w.mode(t) != account.E2EEOrdinary {
		t.Fatalf("mode %q", w.mode(t))
	}
	prepared, err := a.service.E2EEEnablePrepare(ctx, "")
	if err != nil || prepared.Problem != nil || !prepared.KeyKept || prepared.AccountKey != "" {
		t.Fatalf("prepare = %+v, %v", prepared, err)
	}
	requireDone(t, w.startAgain(t, a))
	requireSameObjects(t, "second attempt", before, w.encrypted(t, a))
}

// Pushes of another device run all the time while the account is switched. Each one is either in the switched account or
// was refused.
func TestE2EEEnableRacesWithPushes(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "first")
	a.round(t)
	w.prepare(t, a)
	stop, pushed := make(chan struct{}), make(chan map[string]string, 1)
	var wait gosync.WaitGroup
	wait.Go(func() {
		accepted, o := map[string]string{}, newObjectStore(w.db.GORM())
		defer func() { pushed <- accepted }()
		for i := range 150 {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(i%7) * time.Millisecond):
			}
			id := ids.New()
			content := []byte(`{"id":"` + id + `","name":"n","body":"true","sort":0,"createdAt":1,"updatedAt":1}`)
			head, err := o.currentHead(ctx, w.account.userID)
			if err != nil {
				continue
			}
			if _, _, _, _, err := o.push(ctx, w.account.userID, head, []WireObject{{ID: id, Blob: must(sealObject(w.dek, content, id, KindSnippet))}}); err == nil {
				accepted[id] = KindSnippet + " " + string(content)
			}
		}
	})
	for {
		result := w.startAgain(t, a)
		if result.Done {
			break
		}
		switch result.Problem.Reason {
		case E2EEReasonSwitchMoved:
			if problem, err := a.service.E2EESwitchGiveUp(ctx); problem != nil || err != nil {
				t.Fatalf("give up = %+v, %v", problem, err)
			}
		case E2EEReasonConflict:
		default:
			t.Fatalf("problem = %+v", result.Problem)
		}
	}
	close(stop)
	wait.Wait()
	got := w.encrypted(t, a)
	for id, object := range <-pushed {
		if got[id] != object {
			t.Errorf("the accepted object %s is lost", id)
		}
	}
	if w.count(t, &store.UserSyncObject{}, "user_id = ?") != 0 {
		t.Error("ordinary objects are left")
	}
}

// Another device adds an object before every page, so the copy never catches up. The run ends and says so.
func TestE2EECopyEndsBehindABusyDevice(t *testing.T) {
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "one")
	a.round(t)
	w.prepare(t, a)
	w.setCut(func(request proxiedRequest) cutConnection {
		if strings.HasSuffix(request.path, "/ids") {
			id := ids.New()
			w.putOrdinary(t, WireObject{ID: id, Blob: must(sealObject(w.dek, []byte(`{"id":"`+id+`","name":"n","body":"true","sort":0,"createdAt":1,"updatedAt":1}`), id, KindSnippet))})
		}
		return cutNever
	})
	requireReason(t, a.start(t).Problem, E2EEReasonConflict)
	w.setCut(nil)
	want := w.ordinary(t)
	requireDone(t, a.start(t))
	requireSameObjects(t, "after the other device paused", want, w.encrypted(t, a))
}

func TestE2EEEnableRefusals(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a, b := w.newcomer(t), w.newcomer(t)
	a.put(t, "one")
	a.round(t)
	w.prepare(t, a)
	w.prepare(t, b)
	w.switches.refusal = E2EEReasonForbidden
	requireReason(t, a.start(t).Problem, E2EEReasonForbidden)
	check, err := a.service.E2EEEnableCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	requireReason(t, check.Problem, E2EEReasonForbidden)
	w.switches.refusal = ""
	try := func(password, code string) *E2EEProblem {
		result, err := a.service.E2EEEnableStart(ctx, E2EEEnableStartRequest{Password: password, Code: code})
		if err != nil {
			t.Fatal(err)
		}
		return result.Problem
	}
	requireReason(t, try("", ""), E2EEReasonSwitchExpired) // nothing was begun
	requireReason(t, try("wrong", ""), E2EEReasonWrongPassword)
	w.switches.code = "123456"
	requireReason(t, try(e2eeTestPassword, ""), E2EEReasonCodeRequired)
	requireReason(t, try(e2eeTestPassword, "1"), E2EEReasonWrongTwoFactorCode)
	if w.mode(t) != account.E2EEOrdinary {
		t.Fatalf("mode %q", w.mode(t))
	}
	w.switches.code = ""

	// One operation at a time; any device may cancel it, and its app finds out.
	must(newE2EEStore(w.db.GORM()).beginEnable(ctx, w.account.userID, "somebody-elses-operation"))
	requireReason(t, a.start(t).Problem, E2EEReasonSwitchBusy)
	if problem, err := b.service.E2EEEnableCancel(ctx); problem != nil || err != nil {
		t.Fatalf("cancel = %+v, %v", problem, err)
	}
	if len(b.rows(settingE2EEPrefix)) != 0 || w.mode(t) != account.E2EEOrdinary {
		t.Fatalf("rows left: %v, mode %q", slices.Collect(maps.Keys(b.rows(settingE2EEPrefix))), w.mode(t))
	}
	b.round(t)
	// The operator can still stop it at the last moment.
	w.setCut(func(request proxiedRequest) cutConnection {
		if request.path == e2eePathPrefix+e2eeSwitchCommitPath {
			w.switches.mu.Lock()
			w.switches.refusal = E2EEReasonForbidden
			w.switches.mu.Unlock()
		}
		return cutNever
	})
	requireReason(t, a.start(t).Problem, E2EEReasonForbidden)
	if w.mode(t) != account.E2EEEnabling {
		t.Fatalf("mode %q", w.mode(t))
	}
}

// The server checks a switch request itself and does not rely on the app.
func TestE2EESwitchCommitChecks(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "one")
	a.put(t, "two")
	a.round(t)
	w.prepare(t, a)
	var captured E2EESwitchCommitRequest
	w.setCut(func(request proxiedRequest) cutConnection {
		if request.path == e2eePathPrefix+e2eeSwitchCommitPath {
			if err := json.Unmarshal(request.body, &captured); err != nil {
				t.Error(err)
			}
			return cutBefore
		}
		return cutNever
	})
	a.start(t)
	w.setCut(nil)
	o := newE2EEStore(w.db.GORM())
	var session store.UserSession
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&session).Error; err != nil {
		t.Fatal(err)
	}
	request := e2eeEnable{Operation: captured.OperationID, Generation: captured.Generation, KnownHead: captured.KnownHead, Entry: captured.Entry,
		Manifest: captured.Manifest, ResetTokenHash: captured.ResetTokenHash, SessionID: session.ID}
	want := w.ordinary(t)
	other := must(e2ee.CreateLog(e2ee.NewAccountKey(), must(e2ee.NewDevice()), "x", 1))
	for name, change := range map[string]func(*e2eeEnable){
		"another operation":     func(r *e2eeEnable) { r.Operation = "somebody-elses-operation" },
		"another generation":    func(r *e2eeEnable) { r.Generation++ },
		"another head":          func(r *e2eeEnable) { r.KnownHead = genesisHead("x") },
		"an unknown skipped id": func(r *e2eeEnable) { r.Skipped = []string{ids.New()} },
		"a skipped copy":        func(r *e2eeEnable) { r.Skipped = slices.Collect(maps.Keys(want))[:1] },
		"another log":           func(r *e2eeEnable) { r.Entry = other.Entry },
		"no manifest":           func(r *e2eeEnable) { r.Manifest = nil },
		"no reset hash":         func(r *e2eeEnable) { r.ResetTokenHash = "" },
	} {
		bad := request
		change(&bad)
		if _, err := o.enable(ctx, w.account.userID, bad); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if w.mode(t) != account.E2EEEnabling {
			t.Fatalf("%s: mode %q", name, w.mode(t))
		}
		requireSameObjects(t, name, want, w.ordinary(t))
	}
	// A copy that is missing on the server is noticed.
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).Limit(1).Delete(&store.UserE2EEObject{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := o.enable(ctx, w.account.userID, request); err == nil {
		t.Fatal("a missing copy was accepted")
	}
	requireSameObjects(t, "missing copy", want, w.ordinary(t))
}

// What the switch leaves behind for an app of an older version, and what it revokes.
func TestE2EESwitchClosesTheOrdinaryAccount(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a, old := w.newcomer(t), w.newcomer(t)
	old.put(t, "only on the old device")
	a.round(t)
	bob, _ := seedTestSyncUser(t, w.db, "bob", "bob-pw-123")
	for _, row := range []any{
		&model.MCPToken{ID: "t1", OwnerID: w.account.userID, Name: "mine", NameKey: "n", Scope: "read", Hash: "h1", CreatedAt: 1},
		&model.MCPToken{ID: "t2", OwnerID: bob, Name: "his", NameKey: "n", Scope: "read", Hash: "h2", CreatedAt: 1},
	} {
		if err := w.db.GORM().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	head := must(newObjectStore(w.db.GORM()).currentHead(ctx, w.account.userID))
	w.prepare(t, a)
	requireDone(t, a.start(t))
	var dek store.UserDEK
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&dek).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := vault.UnwrapUserDEK(e2eeTestPassword, dek.DEKEnvelope, dek.KDFSalt, dek.KDFParams); err == nil {
		t.Fatal("the closed envelope opens")
	}
	if n := w.count(t, &model.MCPToken{}, "owner_id = ?"); n != 0 {
		t.Fatalf("%d MCP tokens are left", n)
	}
	var tokens int64
	if err := w.db.GORM().Model(&model.MCPToken{}).Count(&tokens).Error; err != nil || tokens != 1 {
		t.Fatalf("tokens of others = %d, %v", tokens, err)
	}
	if n := w.count(t, &store.UserSession{}, "user_id = ? AND revoked_at IS NULL"); n != 1 {
		t.Fatalf("%d sessions are left", n)
	}
	// A push the old app had in flight is refused and stays on the device.
	o := newObjectStore(w.db.GORM())
	id := ids.New()
	if _, _, _, _, err := o.push(ctx, w.account.userID, head, []WireObject{{ID: id, Blob: must(sealObject(w.dek, []byte("{}"), id, KindSnippet))}}); !errors.Is(err, account.ErrE2EEAccount) {
		t.Fatalf("a readable object was accepted: %v", err)
	}
	old.stopped(t, w.e2eeWorld, E2EEStateNeedsApproval)
	if len(old.objects(t, w.account.userID)) == 0 {
		t.Fatal("the old device lost its data")
	}
}

// The server ends between the switch and the deletion of the old objects.
func TestE2EECleanupResumes(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	a.put(t, "one")
	a.round(t)
	var rows []store.UserSyncObject
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	w.prepare(t, a)
	requireDone(t, a.start(t))
	restore := func(mode, cleanup string) {
		t.Helper()
		if err := w.db.GORM().Create(rows).Error; err != nil {
			t.Fatal(err)
		}
		if err := w.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", w.account.userID).Updates(map[string]any{"mode": mode, "cleanup_state": cleanup, "cleanup_seq": rows[0].Seq}).Error; err != nil {
			t.Fatal(err)
		}
	}
	handler := NewObjectHandler(w.db.GORM(), nil)
	restore(string(account.E2EEActive), store.E2EECleanupOrdinaryObjects)
	if err := handler.ResumeE2EECleanups(ctx); err != nil || w.count(t, &store.UserSyncObject{}, "user_id = ?") != 0 {
		t.Fatalf("cleanup: %v", err)
	}
	for _, mode := range []string{account.StoredE2EEOff, string(account.E2EEDisabling), string(account.E2EEEnabling)} {
		restore(mode, store.E2EECleanupOrdinaryObjects)
		if err := handler.ResumeE2EECleanups(ctx); err != nil {
			t.Fatal(err)
		}
		if w.count(t, &store.UserSyncObject{}, "user_id = ?") != int64(len(rows)) {
			t.Fatalf("mode %s: the objects of the account were deleted", mode)
		}
		if err := w.db.GORM().Where("user_id = ?", w.account.userID).Delete(&store.UserSyncObject{}).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestE2EEEnableConfirmKey(t *testing.T) {
	ctx := context.Background()
	w := newSwitchWorld(t)
	a := w.newcomer(t)
	prepared := must(a.service.E2EEEnablePrepare(ctx, ""))
	for _, typed := range [][]string{nil, {"AAAA"}, {"AAAA", "BBBB", "CCCC"}, {"", "", ""}} {
		problem, err := a.service.E2EEEnableConfirmKey(ctx, prepared.ID, typed)
		if err != nil {
			t.Fatal(err)
		}
		requireReason(t, problem, E2EEReasonKeyNotConfirmed)
	}
	if len(a.rows(settingE2EEPrefix)) != 0 {
		t.Fatal("keys were stored before the confirmation")
	}
	if strings.Contains(fmt.Sprint(a.dump(t)), prepared.AccountKey) {
		t.Fatal("the account key is stored")
	}
	if problem := must(a.service.E2EEEnableCancel(ctx)); problem != nil {
		t.Fatalf("cancel = %+v", problem)
	}
	requireReason(t, must(a.service.E2EEEnableConfirmKey(ctx, prepared.ID, nil)), E2EEReasonKeyNotPrepared)
	// A server without these routes is named as such.
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if strings.HasPrefix(request.path, e2eePathPrefix+"switch/") {
			response.Code = http.StatusNotFound
			response.Body.Reset()
		}
	})
	requireReason(t, must(a.service.E2EEEnableCheck(ctx)).Problem, E2EEReasonServerOutdated)
}

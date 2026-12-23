package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"gorm.io/gorm"
)

// e2eeAccount is an encrypted account on a server.
type e2eeAccount struct {
	db      *gorm.DB
	handler *ObjectHandler
	ctx     context.Context
	userID  string
	key     *e2ee.AccountKey
}

// e2eeView is what one device knows. The build methods return the view after the server accepted the request.
type e2eeView struct {
	device *e2ee.Device
	state  *e2ee.State
	keys   *e2ee.Keyring
	pin    e2ee.Pin
	refs   map[string][32]byte
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func (v e2eeView) list() []e2ee.BlobRef {
	out := []e2ee.BlobRef{}
	for id, hash := range v.refs {
		out = append(out, e2ee.BlobRef{WireID: id, Hash: hash})
	}
	return out
}

func newE2EEAccount(t *testing.T, db *gorm.DB) (*e2eeAccount, e2eeView) {
	t.Helper()
	userID := ids.New()
	if err := db.Create(&store.AppUser{ID: userID, Username: userID, Role: "user", PasswordHash: "x", State: "active", CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	return encryptE2EEAccount(t, db, userID)
}

// encryptE2EEAccount turns an existing user into an encrypted account with one device.
func encryptE2EEAccount(t *testing.T, db *gorm.DB, userID string) (*e2eeAccount, e2eeView) {
	t.Helper()
	a := &e2eeAccount{db: db, handler: NewObjectHandler(db, slog.New(slog.DiscardHandler)), userID: userID, key: e2ee.NewAccountKey()}
	a.ctx = WithUserID(context.Background(), a.userID)
	device := must(e2ee.NewDevice())
	created := must(e2ee.CreateLog(a.key, device, "first", 1))
	manifest, pin, err := created.State.SignManifest(device, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	head := created.State.Point().Head
	for _, row := range []any{
		&store.UserE2EE{UserID: a.userID, Mode: string(account.E2EEActive), Generation: 3, LogLength: 1, LogHead: head[:], Manifest: manifest,
			ManifestVersion: 1, ResetTokenHash: e2ee.ResetTokenHash(a.key.ResetToken()), CreatedAt: 1, UpdatedAt: 1},
		&store.UserE2EELog{UserID: a.userID, Entry: created.Entry, EntryHash: head[:], CreatedAt: 1},
		&store.UserE2EEManifest{UserID: a.userID, Version: 1, Manifest: manifest, CreatedAt: 1},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	return a, e2eeView{device: device, state: created.State, keys: created.Keys, pin: pin, refs: map[string][32]byte{}}
}

func (a *e2eeAccount) post(t *testing.T, action string, payload, out any) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	a.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, e2eePathPrefix+action, bytes.NewReader(must(json.Marshal(payload)))).WithContext(a.ctx))
	if recorder.Code == http.StatusOK && out != nil {
		if err := json.Unmarshal(recorder.Body.Bytes(), out); err != nil {
			t.Error(err)
		}
	}
	return recorder.Code
}

func (a *e2eeAccount) accept(t *testing.T, request E2EECommitRequest) E2EECommitResponse {
	t.Helper()
	var response E2EECommitResponse
	if status := a.post(t, "commit", request, &response); status != http.StatusOK {
		t.Fatalf("commit status = %d, want 200", status)
	}
	return response
}

// rows returns everything stored for the account, so a refused commit can be shown to have written nothing.
func (a *e2eeAccount) rows(t *testing.T) string {
	t.Helper()
	out := []any{}
	for _, query := range []struct {
		rows  any
		order string
	}{
		{&[]store.UserE2EE{}, "user_id"}, {&[]store.UserE2EELog{}, "idx"},
		{&[]store.UserE2EEManifest{}, "version"}, {&[]store.UserE2EEObject{}, "generation, wire_id"},
	} {
		if err := a.db.Where("user_id = ?", a.userID).Order(query.order).Find(query.rows).Error; err != nil {
			t.Fatal(err)
		}
		out = append(out, query.rows)
	}
	return string(must(json.Marshal(out)))
}

func (a *e2eeAccount) refuse(t *testing.T, name string, want int, request E2EECommitRequest) {
	t.Helper()
	before := a.rows(t)
	if status := a.post(t, "commit", request, nil); status != want {
		t.Errorf("%s: status = %d, want %d", name, status, want)
	}
	if a.rows(t) != before {
		t.Errorf("%s: the refused commit changed the stored rows", name)
	}
}

func (v e2eeView) seal(id, content string) WireObject {
	wireID, blob, err := v.keys.Seal(e2ee.Object{Kind: "test", ID: id, Content: []byte(content)})
	if err != nil {
		panic(err)
	}
	return WireObject{ID: wireID, Blob: blob}
}

// change builds a commit with an optional log change. Objects are given as real ids and get a random ciphertext.
func (v e2eeView) change(log *e2ee.Change, put, remove []string) (E2EECommitRequest, e2eeView) {
	next := v
	request := E2EECommitRequest{Protocol: E2EEProtocolVersion, Generation: 3}
	if log != nil {
		request.Log, next.state, next.keys = [][]byte{log.Entry}, log.State, log.Keys
	}
	next.refs = maps.Clone(v.refs)
	for _, id := range put {
		object := next.seal(id, "content of "+id)
		request.Objects = append(request.Objects, object)
		next.refs[object.ID] = e2ee.BlobHash(object.Blob)
	}
	for _, id := range remove {
		wireID := v.keys.WireID(id)
		request.Deletes = append(request.Deletes, wireID)
		delete(next.refs, wireID)
	}
	var err error
	if request.Manifest, next.pin, err = next.state.SignManifest(next.device, &v.pin, next.list()); err != nil {
		panic(err)
	}
	return request, next
}

// add lets the device of v approve a new one with a log entry only and returns both views.
func (a *e2eeAccount) add(t *testing.T, v e2eeView, label string) (own, added e2eeView) {
	t.Helper()
	device := must(e2ee.NewDevice())
	change := must(v.state.Add(v.device.Signer(), v.keys, device.Member(label), 2))
	a.accept(t, E2EECommitRequest{Protocol: 1, Generation: 3, Log: [][]byte{change.Entry}})
	own, added = v, v
	own.state, added.state = change.State, change.State
	added.device, added.keys = device, must(change.State.Unlock(device))
	return own, added
}

// verify compares the server's list with its newest manifest, as a client does before it applies anything.
func (a *e2eeAccount) verify(t *testing.T, v e2eeView) E2EEIDsResponse {
	t.Helper()
	var state E2EEStateResponse
	var listed E2EEIDsResponse
	if status := a.post(t, "state", E2EEStateRequest{Protocol: 1, KnownManifestVersion: int64(v.pin.Version()) - 1}, &state); status != http.StatusOK {
		t.Fatalf("state status = %d", status)
	}
	if status := a.post(t, "ids", E2EEIDsRequest{Protocol: 1, Generation: 3}, &listed); status != http.StatusOK {
		t.Fatalf("ids status = %d", status)
	}
	_, manifest, err := must(e2ee.OpenLog(state.Log)).Trust(state.Manifests[len(state.Manifests)-1].Manifest)
	if err != nil {
		t.Fatal(err)
	}
	refs := []e2ee.BlobRef{}
	for _, entry := range listed.Entries {
		refs = append(refs, e2ee.BlobRef{WireID: entry.ID, Hash: [32]byte(must(hex.DecodeString(entry.BlobHash)))})
	}
	if err := manifest.Check(refs); err != nil || int64(manifest.Version) != listed.ManifestVersion {
		t.Fatalf("list of version %d: %v; newest manifest is %d", listed.ManifestVersion, err, manifest.Version)
	}
	return listed
}

func TestDatabaseE2EECommitAndPull(t *testing.T) {
	db := newDatabaseSyncStore(t).GORM()
	a, view := newE2EEAccount(t, db)
	other, _ := newE2EEAccount(t, db)
	untouched := other.rows(t)
	events := make(chan ipc.Topic, 1)
	a.handler.events = ipc.EmitterFunc(func(_ context.Context, event ipc.Event) error {
		events <- event.Event
		return nil
	})
	request, view := view.change(nil, []string{"a", "b", "c"}, nil)
	if got := a.accept(t, request); got != (E2EECommitResponse{Protocol: 1, LogLength: 1, ManifestVersion: 2, MaxSeq: 3, Applied: 3}) {
		t.Fatalf("first commit = %+v", got)
	}
	if topic := <-events; topic != ipc.TopicSyncStatus {
		t.Fatalf("event = %q", topic)
	}
	a.handler.events = nil
	// The same bytes again keep their sequence; a client may include unchanged objects.
	again := request.Objects[0]
	request, view = view.change(nil, []string{"b"}, nil)
	request.Objects = append(request.Objects, again)
	if got := a.accept(t, request); got.Applied != 1 || got.Skipped != 1 || got.MaxSeq != 4 {
		t.Fatalf("second commit = %+v", got)
	}
	// Removing the newest object must not free its sequence number.
	request, view = view.change(nil, nil, []string{"b", "never stored"})
	if got := a.accept(t, request); got.Deleted != 1 || got.MaxSeq != 4 {
		t.Fatalf("delete = %+v", got)
	}
	request, view = view.change(nil, []string{"d"}, nil)
	if got := a.accept(t, request); got.MaxSeq != 5 {
		t.Fatalf("commit after a delete = %+v", got)
	}
	if listed := a.verify(t, view); len(listed.Entries) != 3 || listed.MaxSeq != 5 {
		t.Fatalf("list = %+v", listed)
	}

	pull := func(request E2EEPullRequest) (out E2EEPullResponse) {
		t.Helper()
		request.Protocol, request.Generation = 1, 3
		if status := a.post(t, "pull", request, &out); status != http.StatusOK {
			t.Fatalf("pull status = %d", status)
		}
		return out
	}
	names := func(objects []WireObjectSeq) (out []string) {
		for _, object := range objects {
			if e2ee.BlobHash(object.Blob) != view.refs[object.ID] {
				t.Errorf("pulled object %d differs from the signed list", object.Seq)
			}
			out = append(out, must(view.keys.Open(object.ID, object.Blob)).ID)
		}
		return out
	}
	all := pull(E2EEPullRequest{})
	if got := names(all.Objects); !slices.Equal(got, []string{"a", "c", "d"}) || !all.CursorDone || all.NextSeq != 5 || all.ManifestVersion != 5 {
		t.Fatalf("pull = %v, %+v", got, all)
	}
	// One object always fits, so a small limit still makes progress.
	var paged []string
	for cursor, done := int64(0), false; !done; {
		page := pull(E2EEPullRequest{SinceSeq: cursor, MaxBytes: 1})
		if len(page.Objects) > 1 {
			t.Fatalf("page of %d objects over the byte limit", len(page.Objects))
		}
		paged = append(paged, names(page.Objects)...)
		cursor, done = page.NextSeq, page.CursorDone
	}
	if !slices.Equal(paged, []string{"a", "c", "d"}) {
		t.Fatalf("paged pull = %v", paged)
	}
	a.handler.e2ee.pullPage = 2
	if page := pull(E2EEPullRequest{}); len(page.Objects) != 2 || page.CursorDone || page.NextSeq != 3 {
		t.Fatalf("page over the row limit = %+v", page)
	}
	byID := pull(E2EEPullRequest{SinceSeq: 5, IDs: []string{view.keys.WireID("c"), view.keys.WireID("missing")}})
	if got := names(byID.Objects); !slices.Equal(got, []string{"c"}) || !byID.CursorDone {
		t.Fatalf("pull by id = %v", got)
	}
	if status := a.post(t, "pull", E2EEPullRequest{Protocol: 1, Generation: 3, IDs: make([]string, maxPullIDLookup+1)}, nil); status != http.StatusBadRequest {
		t.Fatalf("too many ids: status = %d", status)
	}
	for _, action := range []string{"ids", "pull"} {
		if status := a.post(t, action, E2EEIDsRequest{Protocol: 1, Generation: 2}, nil); status != http.StatusConflict {
			t.Errorf("%s of another generation: status = %d", action, status)
		}
	}
	if other.rows(t) != untouched {
		t.Error("commits changed another account")
	}
}

func TestDatabaseE2EECommitRefusals(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	request, view := view.change(nil, []string{"a", "b"}, nil)
	a.accept(t, request)

	good, next := view.change(nil, []string{"a", "c"}, []string{"b"})
	with := func(edit func(*E2EECommitRequest)) E2EECommitRequest {
		bad := good
		bad.Objects, bad.Manifest = slices.Clone(good.Objects), slices.Clone(good.Manifest)
		edit(&bad)
		return bad
	}
	foreignKey, foreignDevice := e2ee.NewAccountKey(), must(e2ee.NewDevice())
	foreignLog := must(e2ee.CreateLog(foreignKey, foreignDevice, "foreign", 1))
	foreign, _, err := foreignLog.State.SignManifest(foreignDevice, nil, next.list())
	if err != nil {
		t.Fatal(err)
	}
	stored := request.Manifest
	disable := must(view.state.Disable(view.device.Signer(), view.keys, 2))
	adding := must(view.state.Add(view.device.Signer(), view.keys, foreignDevice.Member("added"), 2))
	badEntry := slices.Clone(adding.Entry)
	badEntry[len(badEntry)-1] ^= 1
	outsider := must(foreignLog.State.Add(foreignDevice.Signer(), foreignLog.Keys, must(e2ee.NewDevice()).Member("x"), 2))
	for _, test := range []struct {
		name string
		want int
		edit func(*E2EECommitRequest)
	}{
		{"objects without a manifest", 400, func(r *E2EECommitRequest) { r.Manifest = nil }},
		{"objects with a log entry but no manifest", 400, func(r *E2EECommitRequest) { r.Manifest, r.Log = nil, [][]byte{adding.Entry} }},
		{"nothing", 400, func(r *E2EECommitRequest) { *r = E2EECommitRequest{Protocol: 1, Generation: 3} }},
		{"manifest of another log", 409, func(r *E2EECommitRequest) { r.Manifest = foreign }},
		{"manifest of another log as a restore", 403, func(r *E2EECommitRequest) { r.Manifest, r.Restore = foreign, true }},
		{"stored manifest again", 409, func(r *E2EECommitRequest) { r.Manifest = stored }},
		{"stored manifest again as a restore", 409, func(r *E2EECommitRequest) { r.Manifest, r.Restore = stored, true }},
		{"broken manifest signature", 403, func(r *E2EECommitRequest) { r.Manifest[len(r.Manifest)-1] ^= 1 }},
		{"broken manifest signature as a restore", 403, func(r *E2EECommitRequest) { r.Manifest[len(r.Manifest)-1] ^= 1; r.Restore = true }},
		{"malformed manifest", 400, func(r *E2EECommitRequest) { r.Manifest = []byte("x") }},
		{"oversized manifest", 400, func(r *E2EECommitRequest) { r.Manifest = make([]byte, e2ee.MaxManifestBytes+1) }},
		{"other generation", 409, func(r *E2EECommitRequest) { r.Generation = 4 }},
		{"missing object", 409, func(r *E2EECommitRequest) { r.Objects = r.Objects[:1] }},
		{"missing delete", 409, func(r *E2EECommitRequest) { r.Deletes = nil }},
		{"other content", 409, func(r *E2EECommitRequest) { r.Objects[0] = view.seal("a", "other") }},
		{"object that is not sealed", 400, func(r *E2EECommitRequest) { r.Objects[0].Blob = []byte("plain") }},
		{"empty object", 400, func(r *E2EECommitRequest) { r.Objects[0].Blob = nil }},
		{"real id", 400, func(r *E2EECommitRequest) { r.Objects[0].ID = "a" }},
		{"uppercase id", 400, func(r *E2EECommitRequest) { r.Objects[0].ID = strings.Repeat("A", 64) }},
		{"object twice", 400, func(r *E2EECommitRequest) { r.Objects = append(r.Objects, r.Objects[0]) }},
		{"object stored and deleted", 400, func(r *E2EECommitRequest) { r.Deletes = []string{r.Objects[0].ID} }},
		{"too many objects", 400, func(r *E2EECommitRequest) { r.Objects = make([]WireObject, maxPushObjects+1) }},
		{"too many deletes", 400, func(r *E2EECommitRequest) { r.Deletes = make([]string, maxPushObjects+1) }},
		{"too many log entries", 400, func(r *E2EECommitRequest) { r.Log = make([][]byte, maxCommitLogEntries+1) }},
		{"reset token hash without a new account key", 400, func(r *E2EECommitRequest) { r.ResetTokenHash = strings.Repeat("0", 64) }},
		{"disable entry", 400, func(r *E2EECommitRequest) { r.Log = [][]byte{disable.Entry} }},
		{"disable entry alone", 400, func(r *E2EECommitRequest) {
			*r = E2EECommitRequest{Protocol: 1, Generation: 3, Log: [][]byte{disable.Entry}}
		}},
		{"log entry with a broken signature", 403, func(r *E2EECommitRequest) { r.Log = [][]byte{badEntry} }},
		{"malformed log entry", 400, func(r *E2EECommitRequest) { r.Log = [][]byte{[]byte("x")} }},
		{"log entry of another account", 409, func(r *E2EECommitRequest) { r.Log = [][]byte{outsider.Entry} }},
		{"valid log entry with a bad list", 409, func(r *E2EECommitRequest) { r.Log, r.Objects = [][]byte{adding.Entry}, nil }},
		{"other protocol", 400, func(r *E2EECommitRequest) { r.Protocol = 2 }},
	} {
		a.refuse(t, test.name, test.want, with(test.edit))
	}
	// The unedited request is accepted, so each refusal above comes from its edit; a repeat is a conflict.
	a.accept(t, good)
	a.refuse(t, "the same commit again", 409, good)
	a.verify(t, next)
}

// stolenPin moves an old log position to the newest manifest: what a removed device can do with the server's data.
func stolenPin(old, newest e2ee.Pin) e2ee.Pin {
	const logPart = 4 + 1 + 32 + 8 + 32
	return must(e2ee.ParsePin(append(old.Marshal()[:logPart:logPart], newest.Marshal()[logPart:]...)))
}

func TestDatabaseE2EELogChanges(t *testing.T) {
	a, first := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	request, first := first.change(nil, []string{"a", "b"}, nil)
	a.accept(t, request)
	alone := first
	first, second := a.add(t, first, "second")

	// Another device added an entry meanwhile: the log forked.
	fork := must(alone.state.Add(alone.device.Signer(), alone.keys, must(e2ee.NewDevice()).Member("late"), 3))
	a.refuse(t, "fork of the log", 409, E2EECommitRequest{Protocol: 1, Generation: 3, Log: [][]byte{fork.Entry}})
	// A manifest from before the added entry is still a valid next step, since the epoch is the same.
	request, alone = alone.change(nil, []string{"c"}, nil)
	a.accept(t, request)
	first.pin, first.refs, second.pin, second.refs = alone.pin, alone.refs, alone.pin, alone.refs
	request, second = second.change(nil, []string{"d"}, nil)
	a.accept(t, request)
	first.pin, first.refs = second.pin, second.refs

	revoke := must(first.state.Revoke(first.device.Signer(), first.keys, second.device.ID(), 4))
	a.refuse(t, "revoke without a manifest", 400, E2EECommitRequest{Protocol: 1, Generation: 3, Log: [][]byte{revoke.Entry}})
	oldEpoch, _ := first.change(nil, nil, nil)
	oldEpoch.Log = [][]byte{revoke.Entry}
	a.refuse(t, "revoke with a manifest of the old epoch", 403, oldEpoch)
	request, after := first.change(revoke, []string{"a"}, nil)
	a.accept(t, request)

	stale := first.seal("e", "sealed before the removal")
	signed := after
	signed.refs = maps.Clone(after.refs)
	signed.refs[stale.ID] = e2ee.BlobHash(stale.Blob)
	request, _ = signed.change(nil, nil, nil)
	request.Objects = []WireObject{stale}
	a.refuse(t, "object of the old epoch", 400, request)

	removed := second
	removed.pin, removed.refs = stolenPin(second.pin, after.pin), after.refs
	request, _ = removed.change(nil, []string{"a"}, nil)
	a.refuse(t, "manifest of a removed device", 403, request)
	request.Restore = true
	a.refuse(t, "manifest of a removed device as a restore", 403, request)
	request, _ = second.change(nil, []string{"a"}, nil)
	a.refuse(t, "push that raced the removal", 409, request)

	newKey := e2ee.NewAccountKey()
	replace := must(after.state.ReplaceAccountKey(after.device.Signer(), after.keys, newKey, 5))
	hash := e2ee.ResetTokenHash(newKey.ResetToken())
	request, replaced := after.change(replace, nil, nil)
	a.refuse(t, "new account key without the token hash", 400, request)
	request.ResetTokenHash = "short"
	a.refuse(t, "malformed token hash", 400, request)
	request.ResetTokenHash = e2ee.ResetTokenHash(a.key.ResetToken())
	a.refuse(t, "token hash of the old account key", 400, request)
	request.ResetTokenHash = hash
	a.accept(t, request)
	var row store.UserE2EE
	if err := a.db.Where("user_id = ?", a.userID).First(&row).Error; err != nil || row.ResetTokenHash != hash {
		t.Fatalf("reset token hash = %q, %v; want the new one", row.ResetTokenHash, err)
	}
	if state, err := newE2EEStore(a.db).state(context.Background(), a.userID, 0, 0); err != nil || state.ResetToken != hash {
		t.Fatalf("state returned the reset token hash %q, %v; want the new one", state.ResetToken, err)
	}

	// Several entries in one commit, one of them signed with the account key, covered by one manifest.
	third := must(e2ee.NewDevice())
	enrol := must(replaced.state.Add(must(newKey.Signer()), must(replaced.state.UnlockWithAccountKey(newKey)), third.Member("third"), 6))
	remove := must(enrol.State.Revoke(third.Signer(), enrol.Keys, replaced.device.ID(), 7))
	last := replaced
	last.device = third
	request, last = last.change(remove, []string{"f"}, nil)
	request.Log = [][]byte{enrol.Entry, remove.Entry}
	if got := a.accept(t, request); got.LogLength != 6 {
		t.Fatalf("log length = %d, want 6", got.LogLength)
	}
	a.verify(t, last)
}

func TestDatabaseE2EEStatePages(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	reader, err := view.pin, error(nil)
	// The reader's own device is added later, so its pin is the only thing it trusts.
	view, second := a.add(t, view, "second")
	for i := range 3 {
		request, next := view.change(nil, []string{fmt.Sprint("before", i)}, nil)
		a.accept(t, request)
		view = next
	}
	request, view := view.change(must(view.state.Revoke(view.device.Signer(), view.keys, second.device.ID(), 3)), nil, nil)
	a.accept(t, request)
	view, _ = a.add(t, view, "third")
	request, view = view.change(nil, []string{"after"}, nil)
	a.accept(t, request)

	for _, limit := range []struct {
		name string
		set  func(*e2eeStore)
	}{
		{"count", func(o *e2eeStore) { o.logPageEntries, o.manifestPage = 1, 2 }},
		{"bytes", func(o *e2eeStore) { o.logPageEntries, o.logPageBytes, o.manifestPage = 100, 1, 1 }},
	} {
		limit.set(a.handler.e2ee)
		var log [][]byte
		chain, pages := reader.Chain(), 0
		for cursor, more := int64(reader.Version()), true; more; pages++ {
			var page E2EEStateResponse
			if status := a.post(t, "state", E2EEStateRequest{Protocol: 1, KnownLogLength: int64(len(log)), KnownManifestVersion: cursor}, &page); status != http.StatusOK {
				t.Fatalf("%s: state status = %d", limit.name, status)
			}
			if len(page.Log) > 1 || len(page.Manifests) > 2 {
				t.Fatalf("%s: page of %d entries and %d manifests", limit.name, len(page.Log), len(page.Manifests))
			}
			log = append(log, page.Log...)
			for _, manifest := range page.Manifests {
				if manifest.Version == cursor { // the newest one again, while the log still has pages
					continue
				}
				if err := chain.Add(manifest.Manifest); err != nil {
					t.Fatalf("%s: manifest %d: %v", limit.name, manifest.Version, err)
				}
				cursor = manifest.Version
			}
			more = page.LogMore || page.ManifestsMore
			if !more && (page.LogLength != int64(len(log)) || page.ManifestVersion != cursor) {
				t.Fatalf("%s: last page ends at %d/%d of %d/%d", limit.name, len(log), cursor, page.LogLength, page.ManifestVersion)
			}
		}
		if pages < 3 {
			t.Fatalf("%s: only %d pages", limit.name, pages)
		}
		var manifest *e2ee.Manifest
		if _, manifest, err = chain.Finish(must(e2ee.OpenLog(log))); err != nil {
			t.Fatalf("%s: %v", limit.name, err)
		}
		if err := manifest.Check(view.list()); err != nil {
			t.Fatalf("%s: %v", limit.name, err)
		}
	}

	a.handler.e2ee = newE2EEStore(a.db)
	var all E2EEStateResponse
	a.post(t, "state", E2EEStateRequest{Protocol: 1, KnownManifestVersion: int64(reader.Version())}, &all)
	manifests := [][]byte{}
	for _, manifest := range all.Manifests {
		manifests = append(manifests, manifest.Manifest)
	}
	if _, _, err := reader.Advance(must(e2ee.OpenLog(all.Log)), manifests); err != nil {
		t.Fatalf("advance over all manifests: %v", err)
	}
	// Nothing newer, or a client that has seen more than a restored server: no log, and the newest manifest again.
	for _, ahead := range []int64{0, 5} {
		var page E2EEStateResponse
		if status := a.post(t, "state", E2EEStateRequest{Protocol: 1, KnownLogLength: all.LogLength + ahead, KnownManifestVersion: all.ManifestVersion + ahead}, &page); status != http.StatusOK {
			t.Fatalf("state status = %d", status)
		}
		if len(page.Log) != 0 || len(page.Manifests) != 1 || page.LogMore || page.ManifestsMore {
			t.Fatalf("state of a client %d ahead = %+v", ahead, page)
		}
		if _, _, err := view.pin.Advance(view.state, [][]byte{page.Manifests[0].Manifest}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDatabaseE2EERestore(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	request, view := view.change(nil, []string{"a"}, nil)
	a.accept(t, request)
	var state store.UserE2EE
	var log []store.UserE2EELog
	var manifests []store.UserE2EEManifest
	var objects []store.UserE2EEObject
	backup := []any{&state, &log, &manifests, &objects}
	for _, rows := range backup {
		if err := a.db.Where("user_id = ?", a.userID).Find(rows).Error; err != nil {
			t.Fatal(err)
		}
	}
	behind := view
	view, second := a.add(t, view, "second")
	missingLog := must(view.state.Revoke(view.device.Signer(), view.keys, second.device.ID(), 3))
	request, view = view.change(missingLog, []string{"b"}, nil)
	a.accept(t, request)
	missing := request.Objects
	var entries E2EEStateResponse
	a.post(t, "state", E2EEStateRequest{Protocol: 1, KnownLogLength: 1}, &entries)
	for i, model := range []any{&store.UserE2EE{}, &store.UserE2EELog{}, &store.UserE2EEManifest{}, &store.UserE2EEObject{}} {
		if err := a.db.Where("user_id = ?", a.userID).Delete(model).Error; err != nil {
			t.Fatal(err)
		}
		if err := a.db.Create(backup[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	request, after := view.change(nil, []string{"c"}, nil)
	request.Log, request.Objects = entries.Log, append(request.Objects, missing...)
	a.refuse(t, "skipped versions without the restore flag", 409, request)
	request.Restore = true
	short := request
	short.Objects = request.Objects[:1]
	a.refuse(t, "restore without a missing object", 409, short)
	short = request
	short.Log = nil
	a.refuse(t, "restore without the missing log entries", 403, short)
	if got := a.accept(t, request); got.ManifestVersion != 4 || got.LogLength != 3 {
		t.Fatalf("restore = %+v", got)
	}
	// A device that saw everything continues; one that only knows the backup has to ask the user.
	var page E2EEStateResponse
	a.post(t, "state", E2EEStateRequest{Protocol: 1, KnownManifestVersion: int64(view.pin.Version())}, &page)
	if _, _, err := view.pin.Advance(must(e2ee.OpenLog(page.Log)), [][]byte{page.Manifests[0].Manifest}); err != nil {
		t.Fatalf("advance after the restore: %v", err)
	}
	if _, _, err := behind.pin.AcceptRestored(must(e2ee.OpenLog(page.Log)), page.Manifests[0].Manifest); err != nil {
		t.Fatalf("accept the restored server: %v", err)
	}
	request, after = after.change(nil, []string{"d"}, nil)
	a.accept(t, request)
	a.verify(t, after)
}

func TestDatabaseE2EEModes(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	request, _ := view.change(nil, []string{"a"}, nil)
	calls := map[string]any{"state": E2EEStateRequest{Protocol: 1}, "ids": E2EEIDsRequest{Protocol: 1, Generation: 3},
		"pull": E2EEPullRequest{Protocol: 1, Generation: 3}, "wait": E2EEWaitRequest{Protocol: 1}, "commit": request}
	for _, test := range []struct {
		mode         string
		read, commit int
	}{
		{"enabling", 403, 403}, {"disabling", 200, 403}, {"from-a-later-version", 403, 403}, {"active", 200, 200}, {"no row", 403, 403},
	} {
		query := a.db.Model(&store.UserE2EE{}).Where("user_id = ?", a.userID)
		if test.mode == "no row" {
			query = query.Delete(&store.UserE2EE{})
		} else {
			query = query.Update("mode", test.mode)
		}
		if query.Error != nil {
			t.Fatal(query.Error)
		}
		for action, payload := range calls {
			want := test.read
			if action == "commit" {
				want = test.commit
			}
			if test.mode == "enabling" && (action == "state" || action == "wait") {
				want = 200 // the log of an earlier encryption stays readable; see e2eeHistory
			}
			if status := a.post(t, action, payload, nil); status != want {
				t.Errorf("%s in mode %s: status = %d, want %d", action, test.mode, status, want)
			}
		}
	}
	if err := a.db.Create(&store.UserE2EE{UserID: a.userID, Mode: "enabling"}).Error; err != nil {
		t.Fatal(err)
	}
	for action, payload := range calls { // the first encryption of an account has no log to show
		if status := a.post(t, action, payload, nil); status != 403 {
			t.Errorf("%s while encryption is turned on for the first time: status = %d", action, status)
		}
	}
	for action := range calls {
		if status := a.post(t, action, map[string]any{"protocol": 2}, nil); status != http.StatusBadRequest {
			t.Errorf("%s with protocol 2: status = %d", action, status)
		}
		recorder := httptest.NewRecorder()
		a.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, e2eePathPrefix+action, strings.NewReader(`{"protocol":1}`)))
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s without an account: status = %d", action, recorder.Code)
		}
	}
	if status := a.post(t, "unknown", nil, nil); status != http.StatusNotFound {
		t.Errorf("unknown action: status = %d", status)
	}
}

func TestDatabaseE2EEGzipAndLogs(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	var logs bytes.Buffer
	a.handler.logger = captureLogger(&logs)
	request, view := view.change(nil, []string{"a", "b", "c", "d", "e", "f", "g", "h"}, nil)
	var body bytes.Buffer
	writer := gzip.NewWriter(&body)
	if err := json.NewEncoder(writer).Encode(request); err != nil || writer.Close() != nil {
		t.Fatal(err)
	}
	commit := httptest.NewRequest(http.MethodPost, e2eePathPrefix+"commit", &body).WithContext(a.ctx)
	commit.Header.Set("Content-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	a.handler.ServeHTTP(recorder, commit)
	if recorder.Code != http.StatusOK {
		t.Fatalf("compressed commit: status = %d", recorder.Code)
	}
	list := httptest.NewRequest(http.MethodPost, e2eePathPrefix+"ids", strings.NewReader(`{"protocol":1,"generation":3}`)).WithContext(a.ctx)
	list.Header.Set("Accept-Encoding", "gzip")
	recorder = httptest.NewRecorder()
	a.handler.ServeHTTP(recorder, list)
	var listed E2EEIDsResponse
	if recorder.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("the list was not compressed")
	}
	if err := json.Unmarshal(must(io.ReadAll(must(gzip.NewReader(recorder.Body)))), &listed); err != nil || len(listed.Entries) != 8 {
		t.Fatalf("compressed list = %d entries, %v", len(listed.Entries), err)
	}
	a.post(t, "pull", E2EEPullRequest{Protocol: 1, Generation: 3}, nil)
	a.post(t, "commit", request, nil)
	a.add(t, view, "secret-label")
	for _, line := range []string{"encrypted sync commit failed", "encrypted sync pull", "log_entries=1"} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("the log misses %q", line)
		}
	}
	for id := range view.refs {
		if strings.Contains(logs.String(), id) {
			t.Error("the log contains an object id")
		}
	}
	if strings.Contains(logs.String(), "secret-label") {
		t.Error("the log contains a device name")
	}
}

func TestDatabaseE2EEWait(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	wait := func(request E2EEWaitRequest) (out E2EEWaitResponse) {
		t.Helper()
		request.Protocol = 1
		if status := a.post(t, "wait", request, &out); status != http.StatusOK {
			t.Errorf("wait status = %d", status)
		}
		return out
	}
	if got := wait(E2EEWaitRequest{KnownLogLength: 1, KnownManifestVersion: 1, TimeoutMS: 1}); got.Changed || got.Mode != "active" || got.LogLength != 1 || got.ManifestVersion != 1 {
		t.Fatalf("wait without a change = %+v", got)
	}
	for _, known := range []E2EEWaitRequest{{KnownLogLength: 0, KnownManifestVersion: 1}, {KnownLogLength: 1, KnownManifestVersion: 9}} {
		if got := wait(known); !got.Changed {
			t.Fatalf("wait of %+v = %+v", known, got)
		}
	}
	waiting := func() bool {
		headWatchers.Lock()
		defer headWatchers.Unlock()
		return len(headWatchers.byUser[a.userID]) > 0
	}
	during := func(known E2EEWaitRequest, change func()) E2EEWaitResponse {
		t.Helper()
		result := make(chan E2EEWaitResponse, 1)
		go func() { result <- wait(known) }()
		for !waiting() {
			time.Sleep(time.Millisecond)
		}
		change()
		return <-result
	}
	// A commit through another handler of this process wakes the poll.
	if got := during(E2EEWaitRequest{KnownLogLength: 1, KnownManifestVersion: 1}, func() {
		request, _ := view.change(nil, []string{"a"}, nil)
		other := *a
		other.handler = NewObjectHandler(a.db, slog.New(slog.DiscardHandler))
		other.accept(t, request)
	}); !got.Changed || got.ManifestVersion != 2 {
		t.Fatalf("wait during a commit = %+v", got)
	}
	setMode := func(mode string) {
		if err := a.db.Model(&store.UserE2EE{}).Where("user_id = ?", a.userID).Update("mode", mode).Error; err != nil {
			t.Error(err)
		}
		notifyHeadChanged(a.userID)
	}
	known := E2EEWaitRequest{KnownLogLength: 1, KnownManifestVersion: 2, KnownMode: "active"}
	if got := during(known, func() { setMode("disabling") }); !got.Changed || got.Mode != "disabling" {
		t.Fatalf("wait during a change of the mode = %+v", got)
	}
}

func TestDatabaseE2EEConcurrentCommits(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	view, second := a.add(t, view, "second")
	const workers = 6
	for round := range 3 {
		requests := make([]E2EECommitRequest, workers)
		views := make([]e2eeView, workers)
		for i := range workers {
			var log *e2ee.Change
			if round == 2 && i == 0 { // the last round races a removal against pushes
				log = must(view.state.Revoke(view.device.Signer(), view.keys, second.device.ID(), 3))
			}
			requests[i], views[i] = view.change(log, []string{"shared", fmt.Sprint("own", i)}, nil)
		}
		statuses := make([]int, workers)
		var group gosync.WaitGroup
		for i := range workers {
			group.Go(func() { statuses[i] = a.post(t, "commit", requests[i], nil) })
		}
		group.Wait()
		winner := slices.Index(statuses, http.StatusOK)
		if winner < 0 {
			t.Fatalf("round %d: statuses = %v, want one 200", round, statuses)
		}
		for i, status := range statuses {
			if i != winner && status != http.StatusConflict {
				t.Fatalf("round %d: statuses = %v, want one 200 and 409 otherwise", round, statuses)
			}
		}
		view = views[winner]
		if listed := a.verify(t, view); len(listed.Entries) != len(view.refs) || listed.ManifestVersion != int64(round)+2 {
			t.Fatalf("round %d: %d entries at version %d", round, len(listed.Entries), listed.ManifestVersion)
		}
	}
}

// Every answer of ids belongs to exactly the manifest it names, also while commits run.
func TestDatabaseE2EEReadsAreSnapshots(t *testing.T) {
	a, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	const commits = 12
	requests := make([]E2EECommitRequest, commits)
	want := map[int64]int{1: 0}
	manifests := map[int64][]byte{}
	for i := range commits {
		requests[i], view = view.change(nil, []string{"same", fmt.Sprint("new", i)}, nil)
		want[int64(i)+2] = i + 2
		manifests[int64(i)+2] = requests[i].Manifest
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, request := range requests {
			if status := a.post(t, "commit", request, nil); status != http.StatusOK {
				t.Errorf("commit status = %d", status)
				return
			}
		}
	}()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		var listed E2EEIDsResponse
		if status := a.post(t, "ids", E2EEIDsRequest{Protocol: 1, Generation: 3}, &listed); status != http.StatusOK {
			t.Fatalf("ids status = %d", status)
		}
		refs := []e2ee.BlobRef{}
		for _, entry := range listed.Entries {
			refs = append(refs, e2ee.BlobRef{WireID: entry.ID, Hash: [32]byte(must(hex.DecodeString(entry.BlobHash)))})
		}
		if len(refs) != want[listed.ManifestVersion] {
			t.Fatalf("%d entries with manifest %d, want %d", len(refs), listed.ManifestVersion, want[listed.ManifestVersion])
		}
		if listed.ManifestVersion > 1 {
			if err := must(view.state.VerifyManifest(manifests[listed.ManifestVersion])).Check(refs); err != nil {
				t.Fatalf("list at version %d: %v", listed.ManifestVersion, err)
			}
		}
		var state E2EEStateResponse
		if status := a.post(t, "state", E2EEStateRequest{Protocol: 1}, &state); status != http.StatusOK {
			t.Fatalf("state status = %d", status)
		}
		if newest := state.Manifests[len(state.Manifests)-1].Version; newest != state.ManifestVersion {
			t.Fatalf("state names manifest %d and ends with %d", state.ManifestVersion, newest)
		}
	}
}

// A purge that starts while a commit holds the account's lock waits for it and then removes its rows too.
func TestDatabaseE2EECommitDuringPurge(t *testing.T) {
	db := newDatabaseSyncStore(t).GORM()
	accounts := account.New(db)
	a, view := newE2EEAccount(t, db)
	request, _ := view.change(nil, []string{"a", "b"}, nil)
	locked, purged := make(chan struct{}, 1), make(chan error, 1)
	a.handler.e2ee.now = func() time.Time { // called under the lock, before the first write
		select {
		case locked <- struct{}{}:
			go func() { purged <- accounts.PurgeUserData(context.Background(), a.userID) }()
			time.Sleep(100 * time.Millisecond) // let the purge reach the lock
		default:
		}
		return time.UnixMilli(2)
	}
	a.accept(t, request)
	if err := <-purged; err != nil {
		t.Fatal(err)
	}
	if rows := a.rows(t); rows != "[[],[],[],[]]" {
		t.Fatalf("%d bytes of rows remain after the purge", len(rows))
	}
	a.refuse(t, "commit after the purge", http.StatusForbidden, request)
}

// TestDatabaseE2EESwitchThereAndBack runs both switches on the store alone, so that every database backend sees their
// statements. The engine tests cover the content.
func TestDatabaseE2EESwitchThereAndBack(t *testing.T) {
	ctx := context.Background()
	db := newDatabaseSyncStore(t).GORM()
	userID, o, plain := ids.New(), newE2EEStore(db), newObjectStore(db)
	if err := db.Create(&store.AppUser{ID: userID, Username: userID, Role: "user", PasswordHash: "x", State: "active", CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	session := store.UserSession{ID: ids.New(), UserID: userID, TokenHash: ids.New(), CreatedAt: 1, TouchedAt: 1, ExpiresAt: 1 << 50}
	if err := db.Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	_, _, head, _, err := plain.push(ctx, userID, genesisHead(userID), []WireObject{{ID: "a", Blob: []byte("1")}, {ID: "b", Blob: []byte("2")}, {ID: "c", Blob: []byte("3")}})
	if err != nil {
		t.Fatal(err)
	}
	key, device := e2ee.NewAccountKey(), must(e2ee.NewDevice())
	created := must(e2ee.CreateLog(key, device, "first", 1))
	seal := func(id string) WireObject { return sealed(created.Keys, KindSnippet, id, []byte(id)) }

	// An abandoned attempt, a restart, a replaced and a deleted copy.
	must(o.beginEnable(ctx, userID, "op-1"))
	if cancelled, _, err := o.cancelSwitch(ctx, userID, ""); err != nil || !cancelled {
		t.Fatalf("cancel = %v, %v", cancelled, err)
	}
	replaced := must(o.beginEnable(ctx, userID, "op-2"))
	if err := o.stage(ctx, userID, "op-2", replaced, []WireObject{seal("a")}, nil); err != nil {
		t.Fatal(err)
	}
	generation := must(o.restartStaging(ctx, userID, "op-2"))
	if err := o.stage(ctx, userID, "op-2", generation, []WireObject{seal("a"), seal("b"), seal("x")}, nil); err != nil {
		t.Fatal(err)
	}
	if err := o.stage(ctx, userID, "op-2", generation, []WireObject{seal("a")}, []string{created.Keys.WireID("x")}); err != nil {
		t.Fatal(err)
	}
	var rows []store.UserE2EEObject
	if err := db.Where("user_id = ? AND generation = ?", userID, replaced).Find(&rows).Error; err != nil || len(rows) != 0 {
		t.Fatalf("the replaced run left %d objects, %v", len(rows), err)
	}
	if err := db.Where("user_id = ? AND generation = ?", userID, generation).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	refs := []e2ee.BlobRef{}
	for _, row := range rows {
		refs = append(refs, e2ee.BlobRef{WireID: row.WireID, Hash: e2ee.BlobHash(row.Blob)})
	}
	manifest, pin, err := created.State.SignManifest(device, nil, refs)
	if err != nil {
		t.Fatal(err)
	}
	enable := e2eeEnable{Operation: "op-2", Generation: generation, KnownHead: head, Entry: created.Entry, Manifest: manifest,
		ResetTokenHash: e2ee.ResetTokenHash(key.ResetToken()), SessionID: session.ID}
	if _, err := o.enable(ctx, userID, enable); err == nil {
		t.Fatal("the missing object was not noticed")
	}
	enable.Skipped = []string{"c"}
	if result, err := o.enable(ctx, userID, enable); err != nil || result.Repeated || result.Objects != 2 {
		t.Fatalf("enable = %+v, %v", result, err)
	}
	if result, err := o.enable(ctx, userID, enable); err != nil || !result.Repeated {
		t.Fatalf("repeated = %+v, %v", result, err)
	}
	if _, _, _, _, err := plain.push(ctx, userID, head, []WireObject{{ID: "late", Blob: []byte("4")}}); !errors.Is(err, account.ErrE2EEAccount) {
		t.Fatalf("late push: %v", err)
	}
	if err := o.dropOrdinaryObjects(ctx, userID); err != nil {
		t.Fatal(err)
	}

	// The way back, also with an attempt that is cancelled first.
	_, envelopes, _, err := vault.GenerateUserDEKEnvelopes("a password")
	if err != nil {
		t.Fatal(err)
	}
	count := func(model any) int64 {
		t.Helper()
		var n int64
		if err := db.Model(model).Where("user_id = ?", userID).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	run := int64(0)
	for _, operation := range []string{"op-3", "op-4"} {
		if err := o.beginDisable(ctx, userID, operation, 0); err != nil {
			t.Fatal(err)
		}
		earlier := must(o.restartStaging(ctx, userID, operation))
		if run = must(o.restartStaging(ctx, userID, operation)); run <= earlier {
			t.Fatalf("run %d after %d", run, earlier)
		}
		if err := o.stage(ctx, userID, operation, earlier, []WireObject{{ID: "a", Blob: []byte("5")}}, nil); err == nil {
			t.Fatal("a batch of an earlier run was stored")
		}
		if err := o.stage(ctx, userID, operation, run, []WireObject{{ID: "a", Blob: []byte("5")}, {ID: "b", Blob: []byte("6")}, {ID: "x", Blob: []byte("7")}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := o.stage(ctx, userID, operation, run, []WireObject{{ID: "a", Blob: []byte("8")}}, []string{"x"}); err != nil {
			t.Fatal(err)
		}
		if operation == "op-4" {
			break
		}
		if cancelled, mode, err := o.cancelSwitch(ctx, userID, ""); err != nil || !cancelled || mode != account.E2EEActive {
			t.Fatalf("cancel = %v, %q, %v", cancelled, mode, err)
		}
		if err := o.dropOrdinaryObjects(ctx, userID); err != nil || count(&store.UserSyncObject{}) != 0 {
			t.Fatalf("the cancelled copy stays: %v", err)
		}
	}
	entry := must(created.State.Disable(device.Signer(), created.Keys, 2))
	copied := []e2ee.BlobRef{{WireID: "b", Hash: hashBlob([]byte("6"))}, {WireID: "a", Hash: hashBlob([]byte("8"))}}
	disable := e2eeDisable{Operation: "op-4", Run: run, CopyHash: plainCopyHash("op-4", run, envelopes, copied), ManifestVersion: int64(pin.Version()), Entry: entry.Entry, Envelopes: envelopes, PasswordHash: "x"}
	if result, err := o.disable(ctx, userID, disable); err != nil || result.Repeated || result.Objects != 2 {
		t.Fatalf("disable = %+v, %v", result, err)
	}
	if result, err := o.disable(ctx, userID, disable); err != nil || !result.Repeated {
		t.Fatalf("repeated = %+v, %v", result, err)
	}
	entries, next, _, err := plain.idList(ctx, userID)
	if err != nil || len(entries) != 2 || next == head {
		t.Fatalf("ids = %+v, %q, %v", entries, next, err)
	}
	if _, _, _, _, err := plain.push(ctx, userID, next, []WireObject{{ID: "a", Blob: []byte("9")}}); err != nil {
		t.Fatal(err)
	}
	if n := count(&store.UserE2EELog{}); n != 2 {
		t.Fatalf("%d log entries, want 2", n)
	}
	// The next encryption starts a new log.
	must(o.beginEnable(ctx, userID, "op-5"))
}

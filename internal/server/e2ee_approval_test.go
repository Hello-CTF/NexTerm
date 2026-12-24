package server

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// These tests run native apps (sync services with their own database and vault) against the real server with every
// route and the encrypted gate. Everything passes through a proxy that can play a dishonest server.

func need[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

// serverClock is the time of the accounts, which the tests of the second factor move.
func serverClock() time.Time {
	return time.Now().Add(time.Duration(testTOTPClockOffset.Load()) * time.Second)
}

type memoryProtector struct{ aead cipher.AEAD }

func (p memoryProtector) Protect(data []byte) ([]byte, error) {
	nonce := make([]byte, p.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return p.aead.Seal(nonce, nonce, data, nil), nil
}

func (p memoryProtector) Unprotect(sealed []byte) ([]byte, error) {
	if len(sealed) < p.aead.NonceSize() {
		return nil, errors.New("short envelope")
	}
	return p.aead.Open(nil, sealed[:p.aead.NonceSize()], sealed[p.aead.NonceSize():], nil)
}

type syncBuffer struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (b *syncBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.Write(data)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.String()
}

// tamper sees every request to the server and returns the answer; next asks the honest server.
type tamper func(r *http.Request, body []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder

type approvalWorld struct {
	*closedFixture
	url    string
	userID string
	key    *e2ee.AccountKey
	hook   atomic.Pointer[tamper]
	log    syncBuffer
	ended  chan string
	// cleaned gets the sessions whose running work was stopped.
	cleaned chan string
}

type endedConnections struct{ sessions chan string }

func (c endedConnections) CloseAccountSession(sessionID string) error {
	c.sessions <- sessionID
	return nil
}

func newApprovalWorld(t *testing.T, mutate ...func(*Config)) *approvalWorld {
	t.Helper()
	w := &approvalWorld{ended: make(chan string, 64), cleaned: make(chan string, 64)}
	w.closedFixture = newClosedFixture(t, append([]func(*Config){func(config *Config) {
		config.AccountConnections = endedConnections{w.ended}
		config.AccountCleanup = func(_ context.Context, ownerID, _ string, sessionIDs ...string) error {
			for _, id := range sessionIDs {
				w.cleaned <- ownerID + " " + id
			}
			return nil
		}
		config.AccountCleanupPrepare = func(context.Context, string, string) (func(...string), func(), error) {
			return func(...string) {}, func() {}, nil
		}
	}}, mutate...)...)
	w.userID, _ = w.createKeyedUser(t, "alice")
	w.createKeyedUser(t, "bob")
	proxy := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		next := func() *httptest.ResponseRecorder {
			inner := r.Clone(r.Context())
			inner.Body = io.NopCloser(bytes.NewReader(body))
			recorder := httptest.NewRecorder()
			w.server.Handler().ServeHTTP(recorder, inner)
			return recorder
		}
		var answer *httptest.ResponseRecorder
		if hook := w.hook.Load(); hook != nil {
			answer = (*hook)(r, body, next)
		} else {
			answer = next()
		}
		if answer == nil { // the answer is lost
			panic(http.ErrAbortHandler)
		}
		for name, values := range answer.Header() {
			out.Header()[name] = values
		}
		out.WriteHeader(answer.Code)
		_, _ = out.Write(answer.Body.Bytes())
	}))
	proxy.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	t.Cleanup(proxy.Close)
	w.url = proxy.URL
	return w
}

func (w *approvalWorld) tamper(t *testing.T, hook tamper) {
	w.hook.Store(&hook)
	t.Cleanup(func() { w.hook.Store(nil) })
}

func (w *approvalWorld) honest() { w.hook.Store(nil) }

type nativeApp struct {
	*syncservice.Service
	db    *store.Store
	vault *vault.Vault
	flow  string // the id of the last flow
}

func (w *approvalWorld) app(t *testing.T, username string) *nativeApp {
	t.Helper()
	ctx := context.Background()
	db := need(store.OpenInMemory(ctx))
	t.Cleanup(func() { _ = db.Close() })
	need(db.AssetEnsureBuiltinLocal(ctx))
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	secrets := vault.Load(ctx, db, vault.WithProtector(memoryProtector{need(cipher.NewGCM(need(aes.NewCipher(key))))}))
	if err := secrets.InitDPAPI(ctx, ""); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(&w.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	app := &nativeApp{syncservice.New(db, secrets, syncservice.WithMetadata("test", true), syncservice.WithLogger(logger)), db, secrets, ""}
	w.server.accountThrottle.login = account.NewLoginThrottle()
	password := e2eePassword
	if result, err := app.LinkSet(ctx, syncservice.LinkPatch{URL: &w.url, Username: &username, Password: &password}); err != nil || result.Connect != syncservice.LinkConnectConnected {
		t.Fatalf("link = %+v, %v", result, err)
	}
	return app
}

// firstApp encrypts the account and holds its first keys.
func (w *approvalWorld) firstApp(t *testing.T) *nativeApp {
	t.Helper()
	w.key = e2ee.NewAccountKey()
	first := w.encrypt(t, w.userID, w.key, "first")
	app := w.app(t, "alice")
	if err := app.E2EEInstallDevice(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	app.sync(t)
	return app
}

// encrypt turns encryption on for an account and returns its first device.
func (w *approvalWorld) encrypt(t *testing.T, userID string, key *e2ee.AccountKey, label string) syncservice.E2EEDevice {
	t.Helper()
	device := need(e2ee.NewDevice())
	created := need(e2ee.CreateLog(key, device, label, 1))
	manifest, pin, err := created.State.SignManifest(device, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	head, hash := created.State.Point().Head, e2ee.ResetTokenHash(key.ResetToken())
	db := w.database.GORM()
	if err := db.Where("user_id = ?", userID).Delete(&store.UserDEK{}).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&store.UserE2EE{UserID: userID, Mode: "active", Generation: 1, LogLength: 1, LogHead: head[:], Manifest: manifest, ManifestVersion: 1, ResetTokenHash: hash, CreatedAt: 1, UpdatedAt: 1},
		&store.UserE2EELog{UserID: userID, Entry: created.Entry, EntryHash: head[:], CreatedAt: 1},
		&store.UserE2EEManifest{UserID: userID, Version: 1, Manifest: manifest, CreatedAt: 1},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	return syncservice.E2EEDevice{Keys: device, Pin: pin, Log: [][]byte{created.Entry}, ResetTokenHash: hash}
}

func (a *nativeApp) sync(t *testing.T) {
	t.Helper()
	if report, err := a.Sync(context.Background()); err != nil {
		t.Fatalf("sync: %v (%v)", err, report.Warnings)
	}
}

func (a *nativeApp) memberID(t *testing.T) string {
	t.Helper()
	for _, member := range a.members(t) {
		if member.ThisDevice {
			return member.ID
		}
	}
	t.Fatal("this device is not listed")
	return ""
}

func (a *nativeApp) members(t *testing.T) []syncservice.E2EEMember {
	t.Helper()
	result, err := a.E2EEDevices(context.Background())
	if err != nil || result.Problem != nil {
		t.Fatalf("devices = %+v, %v", result.Problem, err)
	}
	return result.Members
}

func labels(members []syncservice.E2EEMember) string {
	names := []string{}
	for _, member := range members {
		names = append(names, member.Label)
	}
	return strings.Join(names, ",")
}

// expectPair checks the state of a flow and the reason it reports, of the flow or of the call.
func expectPair(t *testing.T, state syncservice.E2EEPairState, reason syncservice.E2EEReason) func(syncservice.E2EEPairResult, error) syncservice.E2EEPairResult {
	return func(result syncservice.E2EEPairResult, err error) syncservice.E2EEPairResult {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		got, problem := syncservice.E2EEPairState(""), result.Problem
		if result.Pairing != nil {
			got = result.Pairing.State
			if problem == nil {
				problem = result.Pairing.Problem
			}
		}
		if gotReason := reasonOf(problem); got != state || gotReason != reason {
			t.Fatalf("flow = %q reason %q, want %q reason %q", got, gotReason, state, reason)
		}
		return result
	}
}

func reasonOf(problem *syncservice.E2EEProblem) syncservice.E2EEReason {
	if problem == nil {
		return ""
	}
	return problem.Reason
}

// approveByCode runs the honest code flow up to the end and returns the codes that were shown.
func (w *approvalWorld) approveByCode(t *testing.T, member, joiner *nativeApp, label string) []string {
	t.Helper()
	ctx := context.Background()
	expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", label))
	expectPair(t, "waiting", "")(member.E2EEPairCode(ctx, w.onlyRequest(t, member), ""))
	shown := expectPair(t, "show_code", "")(joiner.E2EEPairPoll(ctx)).Pairing.Code
	expectPair(t, "enter_code", "")(member.E2EEPairPoll(ctx))
	done := expectPair(t, "done", "")(member.E2EEPairEnterCode(ctx, member.flow, shown[:4]+" "+shown[4:]))
	if len(shown) != 8 || len(done.Pairing.Code) != 4 || done.Pairing.Label != label {
		t.Fatalf("codes %q and %+v", shown, done.Pairing)
	}
	expectPair(t, "enter_code", "")(joiner.E2EEPairPoll(ctx))
	expectPair(t, "done", "")(joiner.E2EEPairEnterCode(ctx, joiner.flow, done.Pairing.Code))
	return []string{shown, done.Pairing.Code}
}

func (w *approvalWorld) onlyRequest(t *testing.T, member *nativeApp) string {
	t.Helper()
	list, err := member.E2EERequests(context.Background())
	if err != nil || list.Problem != nil || len(list.Requests) != 1 {
		t.Fatalf("requests = %+v, %v", list, err)
	}
	return list.Requests[0].ID
}

func (w *approvalWorld) logLength(t *testing.T) int {
	t.Helper()
	var count int64
	if err := w.database.GORM().Model(&store.UserE2EELog{}).Where("user_id = ?", w.userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return int(count)
}

func TestApproveDevices(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	snippet := need(first.db.SnippetCreate(ctx, "shared", "true", nil, 0))
	first.sync(t)
	secrets := []string{w.key.Text(), w.key.ResetToken()}

	byCode := w.app(t, "alice")
	for _, code := range w.approveByCode(t, first, byCode, "by code") {
		secrets = append(secrets, `"`+code+`"`)
	}

	// The second device, itself approved a moment ago, shows a code to the third one.
	scanned := w.app(t, "alice")
	shown := expectPair(t, "waiting", "")(byCode.E2EEPairShow(ctx, ""))
	expectPair(t, "waiting", "")(scanned.E2EEPairScan(ctx, shown.QRText, "scanned"))
	if got := expectPair(t, "confirm_device", "")(byCode.E2EEPairPoll(ctx)); got.Pairing.Label != "scanned" || got.QRText != "" {
		t.Fatalf("to confirm = %+v", got)
	}
	if w.logLength(t) != 2 {
		t.Fatal("the device was added before the user confirmed it")
	}
	expectPair(t, "done", "")(byCode.E2EEPairConfirm(ctx, byCode.flow))
	expectPair(t, "done", "")(scanned.E2EEPairPoll(ctx))
	secrets = append(secrets, shown.QRText)

	// The other direction: the new device shows the code.
	shows := w.app(t, "alice")
	shown = expectPair(t, "waiting", "")(shows.E2EEPairShow(ctx, "shows"))
	expectPair(t, "confirm_device", "")(scanned.E2EEPairScan(ctx, shown.QRText, ""))
	expectPair(t, "done", "")(scanned.E2EEPairConfirm(ctx, scanned.flow))
	expectPair(t, "done", "")(shows.E2EEPairPoll(ctx))
	secrets = append(secrets, shown.QRText)

	for _, app := range []*nativeApp{first, byCode, scanned, shows} {
		app.sync(t)
		if got := labels(app.members(t)); got != "first,by code,scanned,shows" {
			t.Fatalf("members = %s", got)
		}
		if row, err := app.db.SnippetGet(ctx, snippet.ID); err != nil || row.Name != "shared" {
			t.Fatalf("snippet = %+v, %v", row, err)
		}
	}
	for _, member := range first.members(t) {
		if member.Sessions != 1 {
			t.Fatalf("the server links %d sessions to %s, want 1", member.Sessions, member.Label)
		}
	}
	added := 0
	for _, row := range w.rows(t) {
		if row.kind == "e2ee_device_add" {
			added++
			if row.owner != w.userID || row.payload["member_id"] == "" {
				t.Fatalf("audit = %+v", row)
			}
		}
	}
	if added != 3 {
		t.Fatalf("audited approvals = %d, want 3", added)
	}
	stored := need(json.Marshal(w.dumpRequests(t)))
	for _, secret := range secrets {
		for place, text := range map[string]string{"log": w.log.String(), "audit": fmt.Sprint(w.rows(t)), "request rows": string(stored)} {
			if strings.Contains(text, secret) {
				t.Errorf("the %s holds the secret %q", place, secret)
			}
		}
	}
}

func (w *approvalWorld) dumpRequests(t *testing.T) []store.UserE2EERequest {
	t.Helper()
	var rows []store.UserE2EERequest
	if err := w.database.GORM().Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

// The gate and the handler refuse a web session on their own: each is asked without the other.
func TestBrowserTakesNoPartInApprovals(t *testing.T) {
	w := newApprovalWorld(t)
	w.firstApp(t)
	id := strings.Repeat("ab", 16)
	web, bob := w.loginAs(t, "alice", "browser"), w.loginAs(t, "bob", "desktop")
	routes := [][2]string{{"POST", "/auth/e2ee/requests"}, {"GET", "/auth/e2ee/requests"}, {"GET", "/auth/e2ee/requests/" + id},
		{"POST", "/auth/e2ee/requests/" + id}, {"DELETE", "/auth/e2ee/requests/" + id}, {"POST", "/sync/e2ee/session"}}
	ungated := httptest.NewServer(w.server.accountGuard(w.server.routes(w.config)))
	defer ungated.Close()
	gated := w.http.URL
	for _, route := range routes {
		pattern := route[0] + " " + strings.Replace(route[1], id, "{id}", 1)
		if policy, _ := routePolicyFor(pattern); policy != routeNative {
			t.Errorf("%s has policy %d, want routeNative", pattern, policy)
		}
		body := map[string]map[string]any{
			"POST /auth/e2ee/requests":      {"id": id, "kind": "code", "message": []byte("x")},
			"POST /auth/e2ee/requests/{id}": {"step": "offer", "message": []byte("x")},
			"POST /sync/e2ee/session":       {"protocol": 1, "member": "x"},
		}[pattern]
		for name, url := range map[string]string{"gate": gated, "handler": ungated.URL} {
			w.http.URL = url
			if call := w.call(t, route[0], route[1], body, web, web.csrf, nil); !closedByEncryption(call) {
				t.Errorf("%s: %v of a web session = %d %v", name, route, call.status, call.body)
			}
		}
		w.http.URL = gated
		if route[1] != "/sync/e2ee/session" {
			if call := w.call(t, route[0], route[1], body, bob, bob.csrf, nil); call.status == http.StatusOK || strings.Contains(fmt.Sprint(call.body), "requests") {
				t.Errorf("%v of an ordinary account = %d %v", route, call.status, call.body)
			}
		}
	}
	if len(w.dumpRequests(t)) != 0 {
		t.Fatal("a refused request was stored")
	}
}

func TestOrdinaryAccountHasNoDeviceFlows(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	bob := w.app(t, "bob")
	expectPair(t, "", "not_encrypted")(bob.E2EEPairShow(ctx, ""))
	expectPair(t, "", "not_encrypted")(bob.E2EEPairCode(ctx, "", ""))
	if result, err := bob.E2EEDevices(ctx); err != nil || reasonOf(result.Problem) != "not_encrypted" {
		t.Fatalf("devices = %+v, %v", result, err)
	}
	if result, err := bob.E2EENewAccountKey(ctx); err != nil || reasonOf(result.Problem) != "not_encrypted" || result.AccountKey != "" {
		t.Fatalf("new key = %+v, %v", result, err)
	}
	bob.sync(t)
}

func TestApprovalRequestRules(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	newID := func() string {
		raw := make([]byte, 16)
		_, _ = rand.Read(raw)
		return fmt.Sprintf("%x", raw)
	}
	sessions := []*accountTestSession{}
	for range 4 {
		w.server.accountThrottle.login = account.NewLoginThrottle()
		sessions = append(sessions, w.loginAs(t, "alice", "desktop"))
	}
	joiner, member, other := sessions[0], sessions[1], sessions[2]
	bob := w.loginAs(t, "bob", "desktop")
	w.linkSessions(t, first.memberID(t), member, other)
	create := func(session *accountTestSession, id, kind string, message []byte) int {
		return w.call(t, "POST", "/auth/e2ee/requests", map[string]any{"id": id, "kind": kind, "message": message}, session, session.csrf, nil).status
	}
	answer := func(session *accountTestSession, id, step, message string) int {
		return w.call(t, "POST", "/auth/e2ee/requests/"+id, map[string]any{"step": step, "message": []byte(message)}, session, session.csrf, nil).status
	}
	expect := func(what string, got, want int) {
		t.Helper()
		if got != want {
			t.Fatalf("%s = %d, want %d", what, got, want)
		}
	}
	id := newID()
	expect("id of the client's own making", create(joiner, "short", "code", []byte("c")), 400)
	expect("unknown kind", create(joiner, id, "other", []byte("c")), 400)
	expect("large message", create(joiner, id, "code", make([]byte, 9<<10)), 400)
	expect("create", create(joiner, id, "code", []byte("c")), 200)
	expect("the same again", create(joiner, id, "code", []byte("c")), 200)
	expect("another session takes the id", create(member, id, "code", []byte("c")), 409)
	expect("the maker answers itself", answer(joiner, id, "offer", "o"), 409)
	expect("offer of a session without a device", answer(sessions[3], id, "offer", "o"), 412)
	expect("refusal of a session without a device", w.call(t, "DELETE", "/auth/e2ee/requests/"+id, nil, sessions[3], sessions[3].csrf, nil).status, 412)
	expect("reveal before an offer", answer(joiner, id, "reveal", "r"), 409)
	expect("approve before the reveal", answer(member, id, "approve", "a"), 409)
	expect("offer", answer(member, id, "offer", "o"), 200)
	expect("the same offer again", answer(member, id, "offer", "o"), 200)
	expect("another offer", answer(member, id, "offer", "p"), 409)
	expect("offer of a third session", answer(other, id, "offer", "o"), 409)
	expect("third session refuses", w.call(t, "DELETE", "/auth/e2ee/requests/"+id, nil, other, other.csrf, nil).status, 409)
	if call := w.call(t, "GET", "/auth/e2ee/requests/"+id, nil, other, "", nil); call.status != 200 || call.body["offer"] != nil {
		t.Fatalf("third session reads %v", call.body)
	}
	expect("another account", w.call(t, "GET", "/auth/e2ee/requests/"+id, nil, bob, "", nil).status, 403)
	expect("reveal", answer(joiner, id, "reveal", "r"), 200)
	expect("approve", answer(member, id, "approve", "a"), 200)
	expect("use after the end", answer(member, id, "approve", "b"), 409)

	// The new request of a session takes the place of its last one.
	next := newID()
	expect("second request", create(joiner, next, "code", []byte("c")), 200)
	expect("the first one", w.call(t, "GET", "/auth/e2ee/requests/"+id, nil, joiner, "", nil).status, 404)
	db := w.database.GORM()
	age := func(id string, by time.Duration) {
		t.Helper()
		if err := db.Model(&store.UserE2EERequest{}).Where("id = ?", id).Update("expires_at", serverClock().Add(-by).UnixMilli()).Error; err != nil {
			t.Fatal(err)
		}
	}
	age(next, time.Second)
	expect("answer to an expired request", answer(member, next, "offer", "o"), 404)
	if call := w.call(t, "GET", "/auth/e2ee/requests/"+next, nil, joiner, "", nil); call.body["state"] != "expired" {
		t.Fatalf("expired request = %v", call.body)
	}
	// Answered in time, it can still be finished for a short while, and not later.
	third := newID()
	expect("third request", create(joiner, third, "code", []byte("c")), 200)
	expect("offer in time", answer(member, third, "offer", "o"), 200)
	age(third, time.Minute)
	expect("reveal within the grace", answer(joiner, third, "reveal", "r"), 200)
	age(third, account.E2EERequestGrace+time.Second)
	expect("approve after the grace", answer(member, third, "approve", "a"), 404)

	// A request ends with the session that made it.
	fourth := newID()
	expect("fourth request", create(joiner, fourth, "code", []byte("c")), 200)
	expect("sign out", w.call(t, "POST", "/auth/logout", nil, joiner, joiner.csrf, nil).status, 200)
	expect("answer after the sign-out", answer(member, fourth, "offer", "o"), 404)
	if list, err := first.E2EERequests(ctx); err != nil || len(list.Requests) != 0 {
		t.Fatalf("requests = %+v, %v", list, err)
	}

	// The number of waiting devices is bounded.
	for i := range 12 {
		row := store.UserE2EERequest{ID: fmt.Sprintf("filler-%d", i), UserID: w.userID, Kind: "code", SessionID: fmt.Sprint(i), Payload: []byte("x"), State: "open", CreatedAt: 1, ExpiresAt: serverClock().Add(time.Minute).UnixMilli()}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	expect("one request too many", create(member, newID(), "code", []byte("c")), 429)
	expect("an approved device shows its code all the same", create(member, newID(), "member_shown", nil), 200)
	expect("a session without a device shows a code as a member", create(sessions[3], newID(), "member_shown", nil), 412)
	if err := db.Where("1 = 1").Delete(&store.UserE2EERequest{}).Error; err != nil {
		t.Fatal(err)
	}
	statuses := []int{}
	for range approvalSessionPolicy.WindowLimit + 1 {
		statuses = append(statuses, create(member, newID(), "code", []byte("c")))
	}
	if statuses[len(statuses)-1] != 429 {
		t.Fatalf("requests in a row = %v, want a limit", statuses)
	}
}

// linkSessions records that the sessions belong to a device, as its signature would.
func (w *approvalWorld) linkSessions(t *testing.T, member string, sessions ...*accountTestSession) {
	t.Helper()
	for _, session := range sessions {
		if err := w.database.GORM().Model(&store.UserSession{}).Where("id = ?", currentAccountSessionID(t, w.accountFixture, session)).Update("e2ee_member", member).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// Somebody who only knows the password cannot keep the devices of the account from approving each other.
func TestPasswordAloneDoesNotBlockApprovals(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first, joiner := w.firstApp(t), w.app(t, "alice")
	thief := w.loginAs(t, "alice", "desktop")
	post := func(session *accountTestSession, body map[string]any) int {
		return w.call(t, http.MethodPost, "/auth/e2ee/requests", body, session, session.csrf, nil).status
	}
	for range approvalAccountPolicy.WindowLimit + 5 {
		if status := post(thief, map[string]any{"id": "bad"}); status != http.StatusBadRequest {
			t.Fatalf("invalid request = %d", status)
		}
	}
	for i := range approvalAccountPolicy.WindowLimit + 5 {
		post(thief, map[string]any{"id": fmt.Sprintf("%032x", i), "kind": "code", "message": []byte("c")})
	}
	expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
	need(joiner.E2EEPairCancel(ctx, ""))
	// Enough sessions to use up what is there for new devices.
	for i := range 10 {
		w.server.accountThrottle.login = account.NewLoginThrottle()
		post(w.loginAs(t, "alice", "desktop"), map[string]any{"id": fmt.Sprintf("%032x", 1000+i), "kind": "code", "message": []byte("c")})
	}
	w.server.accountThrottle.login = account.NewLoginThrottle()
	expectPair(t, "", "too_many_requests")(w.app(t, "alice").E2EEPairShow(ctx, "late"))
	shown := expectPair(t, "waiting", "")(first.E2EEPairShow(ctx, ""))
	w.approveScan(t, first, joiner, shown.QRText, "new")
	joiner.sync(t)
}

func TestApprovalCodesAndRefusals(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	joiner := w.app(t, "alice")
	open := func() string {
		t.Helper()
		expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
		expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, w.onlyRequest(t, first), ""))
		code := expectPair(t, "show_code", "")(joiner.E2EEPairPoll(ctx)).Pairing.Code
		expectPair(t, "enter_code", "")(first.E2EEPairPoll(ctx))
		return code
	}
	wrong := func(code string) string {
		return string('0'+(code[0]-'0'+1)%10) + code[1:]
	}

	// Three wrong codes on the approving device end the request on both sides.
	code := open()
	expectPair(t, "enter_code", "wrong_code")(first.E2EEPairEnterCode(ctx, first.flow, wrong(code)))
	expectPair(t, "enter_code", "wrong_code")(first.E2EEPairEnterCode(ctx, first.flow, wrong(code)))
	expectPair(t, "failed", "too_many_attempts")(first.E2EEPairEnterCode(ctx, first.flow, wrong(code)))
	expectPair(t, "failed", "no_request")(first.E2EEPairEnterCode(ctx, first.flow, code))
	expectPair(t, "failed", "refused")(joiner.E2EEPairPoll(ctx))
	if w.logLength(t) != 1 {
		t.Fatal("a wrong code added a device")
	}

	// A second flow cannot start next to an open one.
	code = open()
	expectPair(t, "enter_code", "busy")(first.E2EEPairShow(ctx, ""))
	expectPair(t, "show_code", "busy")(joiner.E2EEPairCode(ctx, "", ""))
	// The approver answers with its code; the new device does not take a wrong one.
	done := expectPair(t, "done", "")(first.E2EEPairEnterCode(ctx, first.flow, code))
	expectPair(t, "enter_code", "")(joiner.E2EEPairPoll(ctx))
	for range 2 {
		expectPair(t, "enter_code", "wrong_code")(joiner.E2EEPairEnterCode(ctx, joiner.flow, wrong(done.Pairing.Code)))
	}
	expectPair(t, "failed", "too_many_attempts")(joiner.E2EEPairEnterCode(ctx, joiner.flow, wrong(done.Pairing.Code)))
	if state := need(joiner.Status(ctx)).Encryption; state != syncservice.E2EEStateNeedsApproval {
		t.Fatalf("state = %q", state)
	}

	// Either side can give up.
	open()
	need(joiner.E2EEPairCancel(ctx, ""))
	expectPair(t, "failed", "cancelled")(first.E2EEPairPoll(ctx))
	shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
	expectPair(t, "confirm_device", "")(first.E2EEPairScan(ctx, shown.QRText, ""))
	need(first.E2EEPairCancel(ctx, ""))
	expectPair(t, "failed", "refused")(joiner.E2EEPairPoll(ctx))
	expectPair(t, "", "refused")(first.E2EEPairScan(ctx, shown.QRText, ""))

	// Codes that do not fit.
	expectPair(t, "", "invalid_qr")(first.E2EEPairScan(ctx, "https://example.com", ""))
	shown = expectPair(t, "waiting", "")(first.E2EEPairShow(ctx, ""))
	second := w.app(t, "alice")
	w.approveScan(t, first, second, shown.QRText, "second")
	expectPair(t, "failed", "used")(joiner.E2EEPairScan(ctx, shown.QRText, ""))
	shown = expectPair(t, "waiting", "")(first.E2EEPairShow(ctx, ""))
	expectPair(t, "done", "wrong_role")(second.E2EEPairScan(ctx, shown.QRText, ""))
	need(first.E2EEPairCancel(ctx, ""))

	// An expired request. The clock of the device does not matter: the server says how much is left.
	shown = expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
	if err := w.database.GORM().Model(&store.UserE2EERequest{}).Where("state = ?", "open").Update("expires_at", serverClock().Add(-time.Second).UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	expectPair(t, "failed", "expired")(joiner.E2EEPairPoll(ctx))
	expectPair(t, "", "expired")(first.E2EEPairScan(ctx, shown.QRText, ""))
}

func (w *approvalWorld) approveScan(t *testing.T, member, joiner *nativeApp, qrText, label string) {
	t.Helper()
	ctx := context.Background()
	expectPair(t, "waiting", "")(joiner.E2EEPairScan(ctx, qrText, label))
	expectPair(t, "confirm_device", "")(member.E2EEPairPoll(ctx))
	expectPair(t, "done", "")(member.E2EEPairConfirm(ctx, member.flow))
	expectPair(t, "done", "")(joiner.E2EEPairPoll(ctx))
}

func (w *approvalWorld) approve(t *testing.T, member *nativeApp, label string) *nativeApp {
	t.Helper()
	joiner := w.app(t, "alice")
	shown := expectPair(t, "waiting", "")(member.E2EEPairShow(context.Background(), ""))
	w.approveScan(t, member, joiner, shown.QRText, label)
	joiner.sync(t)
	return joiner
}

func TestSeveralDevicesWaitSeparately(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	one, two := w.app(t, "alice"), w.app(t, "alice")
	expectPair(t, "waiting", "")(one.E2EEPairCode(ctx, "", "one"))
	chosen := w.onlyRequest(t, first)
	expectPair(t, "waiting", "")(two.E2EEPairCode(ctx, "", "two"))
	list, err := first.E2EERequests(ctx)
	if err != nil || len(list.Requests) != 2 {
		t.Fatalf("requests = %+v, %v", list, err)
	}
	expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, chosen, ""))
	expectPair(t, "waiting", "")(two.E2EEPairPoll(ctx))
	code := expectPair(t, "show_code", "")(one.E2EEPairPoll(ctx)).Pairing.Code
	expectPair(t, "enter_code", "")(first.E2EEPairPoll(ctx))
	expectPair(t, "done", "")(first.E2EEPairEnterCode(ctx, first.flow, code))
	if got := labels(first.members(t)); got != "first,one" {
		t.Fatalf("members = %s", got)
	}
	if problem, err := first.E2EEPairRefuse(ctx, w.onlyRequest(t, first)); err != nil || problem != nil {
		t.Fatalf("refuse = %+v, %v", problem, err)
	}
	expectPair(t, "failed", "refused")(two.E2EEPairPoll(ctx))
}

// editRequest changes what the server says about approval requests.
func (w *approvalWorld) editRequest(t *testing.T, change func(r *http.Request, view map[string]any)) {
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		answer := next()
		if !strings.HasPrefix(r.URL.Path, "/auth/e2ee/requests/") || answer.Code != http.StatusOK {
			return answer
		}
		view := map[string]any{}
		if json.Unmarshal(answer.Body.Bytes(), &view) == nil {
			change(r, view)
			answer.Body = bytes.NewBuffer(need(json.Marshal(view)))
			answer.Header().Del("Content-Length")
		}
		return answer
	})
}

func attacker(label string) e2ee.Member { return need(e2ee.NewDevice()).Member(label) }

func TestDishonestServerCannotGetADeviceApproved(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (w *approvalWorld, first, joiner *nativeApp) {
		w = newApprovalWorld(t)
		return w, w.firstApp(t), w.app(t, "alice")
	}
	unchanged := func(t *testing.T, w *approvalWorld) {
		t.Helper()
		if w.logLength(t) != 1 {
			t.Fatal("the key log changed")
		}
	}

	t.Run("other keys behind an invite", func(t *testing.T) {
		w, first, joiner := setup(t)
		shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
		w.editRequest(t, func(_ *http.Request, view map[string]any) {
			forged := need(e2ee.NewInvite(view["id"].(string)))
			view["payload"] = forged.Join(attacker("new"))
		})
		expectPair(t, "", "not_verified")(first.E2EEPairScan(ctx, shown.QRText, ""))
		unchanged(t, w)
	})

	t.Run("other keys in the code flow", func(t *testing.T) {
		w, first, joiner := setup(t)
		expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
		id := w.onlyRequest(t, first)
		// The server runs its own exchange with the approver, with keys of its own.
		mine, commitment := e2ee.NewCodeJoiner(id, attacker("new"))
		w.editRequest(t, func(r *http.Request, view map[string]any) {
			if view["mine"] == true {
				return
			}
			view["payload"] = commitment
			if view["state"] == "revealed" {
				var row store.UserE2EERequest
				if err := w.database.GORM().Where("id = ?", id).First(&row).Error; err != nil {
					t.Error(err)
				}
				if reveal, _, err := mine.Accept(row.Offer); err == nil {
					view["reveal"] = reveal
				}
			}
		})
		expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, id, ""))
		code := expectPair(t, "show_code", "")(joiner.E2EEPairPoll(ctx)).Pairing.Code
		expectPair(t, "enter_code", "")(first.E2EEPairPoll(ctx))
		expectPair(t, "enter_code", "wrong_code")(first.E2EEPairEnterCode(ctx, first.flow, code))
		unchanged(t, w)
	})

	t.Run("other keys after the commitment", func(t *testing.T) {
		w, first, joiner := setup(t)
		expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
		id := w.onlyRequest(t, first)
		expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, id, ""))
		expectPair(t, "show_code", "")(joiner.E2EEPairPoll(ctx))
		other, _ := e2ee.NewCodeJoiner(id, attacker("new"))
		w.editRequest(t, func(_ *http.Request, view map[string]any) {
			var row store.UserE2EERequest
			_ = w.database.GORM().Where("id = ?", id).First(&row).Error
			if reveal, _, err := other.Accept(row.Offer); err == nil {
				view["reveal"] = reveal
			}
		})
		expectPair(t, "failed", "not_verified")(first.E2EEPairPoll(ctx))
		unchanged(t, w)
	})

	t.Run("a second request in place of the chosen one", func(t *testing.T) {
		w, first, joiner := setup(t)
		other := w.app(t, "alice")
		expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
		chosen := w.onlyRequest(t, first)
		expectPair(t, "waiting", "")(other.E2EEPairCode(ctx, "", "other"))
		var second store.UserE2EERequest
		if err := w.database.GORM().Where("id <> ?", chosen).First(&second).Error; err != nil {
			t.Fatal(err)
		}
		// The approver talks to the other device, under the id the user chose.
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			r.URL.Path = strings.Replace(r.URL.Path, chosen, second.ID, 1)
			return next()
		})
		expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, chosen, ""))
		expectPair(t, "show_code", "")(other.E2EEPairPoll(ctx))
		expectPair(t, "failed", "not_verified")(first.E2EEPairPoll(ctx))
		unchanged(t, w)
	})

	t.Run("messages out of order", func(t *testing.T) {
		w, first, joiner := setup(t)
		expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
		id := w.onlyRequest(t, first)
		// The approver is told that the exchange is over, with the commitment in the place of the reveal.
		w.editRequest(t, func(r *http.Request, view map[string]any) {
			if view["mine"] != true && r.Method == http.MethodGet && view["state"] == "offered" {
				view["state"], view["reveal"] = "revealed", view["payload"]
			}
		})
		expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, id, ""))
		expectPair(t, "failed", "not_verified")(first.E2EEPairPoll(ctx))
		unchanged(t, w)
	})

	t.Run("a request that never ends", func(t *testing.T) {
		w, _, joiner := setup(t)
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			answer := next()
			view := map[string]any{}
			if r.URL.Path == "/auth/e2ee/requests" && json.Unmarshal(answer.Body.Bytes(), &view) == nil {
				view["expires_in_ms"] = int64(1 << 50)
				answer.Body = bytes.NewBuffer(need(json.Marshal(view)))
				answer.Header().Del("Content-Length")
			}
			return answer
		})
		shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
		if left := shown.Pairing.ExpiresInMS; left <= 0 || left > account.E2EERequestTTL.Milliseconds() {
			t.Fatalf("the flow lasts %d ms", left)
		}
	})

	t.Run("messages of an earlier exchange", func(t *testing.T) {
		w, first, joiner := setup(t)
		old := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
		_ = old
		replay := w.dumpRequests(t)[0].Payload
		need(joiner.E2EEPairCancel(ctx, ""))
		shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
		w.editRequest(t, func(_ *http.Request, view map[string]any) { view["payload"] = replay })
		expectPair(t, "", "not_verified")(first.E2EEPairScan(ctx, shown.QRText, ""))
		unchanged(t, w)
	})
}

func TestDishonestServerCannotMoveANewDeviceToItsLog(t *testing.T) {
	ctx := context.Background()
	stillNew := func(t *testing.T, joiner *nativeApp) {
		t.Helper()
		if state := need(joiner.Status(ctx)).Encryption; state != syncservice.E2EEStateNeedsApproval {
			t.Fatalf("state = %q", state)
		}
	}
	t.Run("a forged answer to an invite", func(t *testing.T) {
		w := newApprovalWorld(t)
		first, joiner := w.firstApp(t), w.app(t, "alice")
		shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
		w.editRequest(t, func(_ *http.Request, view map[string]any) {
			_, _, pin, _ := first.E2EESnapshot(ctx)
			forged := need(e2ee.NewInvite(view["id"].(string)))
			view["state"], view["reply"] = "approved", forged.Approve(attacker("new"), pin)
		})
		_ = shown
		expectPair(t, "failed", "not_verified")(joiner.E2EEPairPoll(ctx))
		stillNew(t, joiner)
	})
	t.Run("a claimed approval in the code flow", func(t *testing.T) {
		w := newApprovalWorld(t)
		first, joiner := w.firstApp(t), w.app(t, "alice")
		expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
		id := w.onlyRequest(t, first)
		// The server answers in the approver's name, with a pin of its choice.
		_, _, pin, err := first.E2EESnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, offer, err := e2ee.NewCodeApprover(id, w.dumpRequests(t)[0].Payload, pin)
		if err != nil {
			t.Fatal(err)
		}
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path != "/auth/e2ee/requests/"+id || r.Method == http.MethodDelete {
				return next()
			}
			answer := httptest.NewRecorder()
			_ = json.NewEncoder(answer).Encode(map[string]any{"id": id, "kind": "code", "state": "approved", "offer": offer, "expires_in_ms": 60000})
			return answer
		})
		expectPair(t, "show_code", "")(joiner.E2EEPairPoll(ctx))
		expectPair(t, "enter_code", "")(joiner.E2EEPairPoll(ctx))
		// The user has nothing to type: no device shows the second code. A guess does not get far.
		for i := range 2 {
			expectPair(t, "enter_code", "wrong_code")(joiner.E2EEPairEnterCode(ctx, joiner.flow, fmt.Sprintf("%d", i)))
		}
		expectPair(t, "failed", "too_many_attempts")(joiner.E2EEPairEnterCode(ctx, joiner.flow, "12"))
		stillNew(t, joiner)
	})
	t.Run("a hidden approval", func(t *testing.T) {
		w := newApprovalWorld(t)
		first, joiner := w.firstApp(t), w.app(t, "alice")
		shown := expectPair(t, "waiting", "")(first.E2EEPairShow(ctx, ""))
		expectPair(t, "waiting", "")(joiner.E2EEPairScan(ctx, shown.QRText, "new"))
		var before *httptest.ResponseRecorder
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path == "/sync/e2ee/state" && before != nil {
				copied := httptest.NewRecorder()
				copied.Code, copied.Body = before.Code, bytes.NewBuffer(bytes.Clone(before.Body.Bytes()))
				return copied
			}
			return next()
		})
		expectPair(t, "confirm_device", "")(first.E2EEPairPoll(ctx))
		var old store.UserE2EE
		if err := w.database.GORM().First(&old).Error; err != nil {
			t.Fatal(err)
		}
		oldLog := [][]byte{}
		var rows []store.UserE2EELog
		if err := w.database.GORM().Order("idx").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			oldLog = append(oldLog, row.Entry)
		}
		expectPair(t, "done", "")(first.E2EEPairConfirm(ctx, first.flow))
		stale := httptest.NewRecorder()
		_ = json.NewEncoder(stale).Encode(syncservice.E2EEStateResponse{Protocol: 1, Mode: "active", Generation: old.Generation, LogLength: old.LogLength,
			ManifestVersion: old.ManifestVersion, Log: oldLog, Manifests: []syncservice.E2EEManifest{{Version: old.ManifestVersion, Manifest: old.Manifest}}})
		before = stale
		expectPair(t, "failed", "not_verified")(joiner.E2EEPairPoll(ctx))
		stillNew(t, joiner)
	})
}

// Every message of an exchange may be lost once, before or after the server took it. The flows go on with the next poll.
func TestApprovalSurvivesLostAnswers(t *testing.T) {
	ctx := context.Background()
	for _, delivered := range []bool{false, true} {
		for lost := 1; lost <= 12; lost++ {
			t.Run(fmt.Sprintf("%d delivered=%t", lost, delivered), func(t *testing.T) {
				w := newApprovalWorld(t)
				first, joiner := w.firstApp(t), w.app(t, "alice")
				expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
				id := w.onlyRequest(t, first)
				count := atomic.Int32{}
				w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
					if r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/auth/e2ee/") || count.Add(1) != int32(lost) {
						return next()
					}
					if delivered {
						next()
					}
					return nil
				})
				code, confirm := "", ""
				for step := 0; ; step++ {
					if step == 40 {
						t.Fatal("the exchange did not finish")
					}
					var member, device syncservice.E2EEPairResult
					var err error
					if member, err = first.E2EEPairPoll(ctx); err != nil {
						t.Fatal(err)
					}
					switch {
					case member.Pairing == nil:
						member, err = first.E2EEPairCode(ctx, id, "")
					case member.Pairing.State == "enter_code" && code != "":
						member, err = first.E2EEPairEnterCode(ctx, first.flow, code)
					}
					if err != nil {
						t.Fatal(err)
					}
					if member.Pairing != nil && member.Pairing.State == "failed" {
						t.Fatalf("approver failed: %+v", member.Pairing.Problem)
					}
					if member.Pairing != nil && member.Pairing.Code != "" {
						confirm = member.Pairing.Code
					}
					if device, err = joiner.E2EEPairPoll(ctx); err != nil {
						t.Fatal(err)
					}
					if device.Pairing.State == "enter_code" && confirm != "" {
						if device, err = joiner.E2EEPairEnterCode(ctx, joiner.flow, confirm); err != nil {
							t.Fatal(err)
						}
					}
					if device.Pairing.Code != "" {
						code = device.Pairing.Code
					}
					if device.Pairing.State == "failed" {
						t.Fatalf("new device failed: %+v", device.Pairing.Problem)
					}
					if device.Pairing.State == "done" {
						break
					}
				}
				w.honest()
				joiner.sync(t)
				if got := labels(joiner.members(t)); got != "first,new" {
					t.Fatalf("members = %s", got)
				}
			})
		}
	}
}

func (w *approvalWorld) newKey(t *testing.T, app *nativeApp) syncservice.E2EENewKeyResult {
	t.Helper()
	result, err := app.E2EENewAccountKey(context.Background())
	if err != nil || result.Problem != nil || result.ID == "" || result.AccountKey == "" {
		t.Fatalf("new key = %+v, %v", result, err)
	}
	return result
}

func expectReason(t *testing.T, want syncservice.E2EEReason) func(*syncservice.E2EEProblem, error) {
	return func(problem *syncservice.E2EEProblem, err error) {
		t.Helper()
		if err != nil || reasonOf(problem) != want {
			t.Fatalf("problem = %+v, %v; want reason %q", problem, err, want)
		}
	}
}

func (w *approvalWorld) liveSessions(t *testing.T) map[string]string {
	t.Helper()
	var rows []store.UserSession
	if err := w.database.GORM().Where("user_id = ? AND revoked_at IS NULL", w.userID).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	live := map[string]string{}
	for _, row := range rows {
		live[row.ID] = row.E2EEMember
	}
	return live
}

func (w *approvalWorld) endedNow() []string {
	ids := []string{}
	for {
		select {
		case id := <-w.ended:
			ids = append(ids, id)
		default:
			return ids
		}
	}
}

func TestRetiredDeviceIsRemoved(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	second, third := w.approve(t, first, "second"), w.approve(t, first, "third")
	web := w.loginAs(t, "alice", "browser")
	secondID := second.memberID(t)
	expectReason(t, "this_device")(first.E2EERemoveDevice(ctx, first.memberID(t), first.seen(), "", true))
	expectReason(t, "key_not_prepared")(first.E2EERemoveDevice(ctx, secondID, first.seen(), "", false))
	expectReason(t, "unknown_device")(first.E2EERemoveDevice(ctx, "unknown", first.seen(), "", true))
	if w.logLength(t) != 3 {
		t.Fatal("a refused removal changed the key log")
	}
	secondSession := ""
	for id, member := range w.liveSessions(t) {
		if member == secondID {
			secondSession = id
		}
	}
	if secondSession == "" {
		t.Fatal("no session is linked to the second device")
	}
	w.endedNow()
	expectReason(t, "")(first.E2EERemoveDevice(ctx, secondID, first.seen(), "", true))
	if ended := w.endedNow(); !slices.Equal(ended, []string{secondSession}) {
		t.Fatalf("ended connections = %v, want those of %s", ended, secondSession)
	}
	select {
	case got := <-w.cleaned:
		if got != w.userID+" "+secondSession {
			t.Fatalf("stopped the work of %s", got)
		}
	default:
		t.Fatal("the work of the removed device goes on")
	}
	if _, alive := w.liveSessions(t)[secondSession]; alive {
		t.Fatal("the session of the removed device is alive")
	}
	if call := w.call(t, http.MethodGet, "/auth/me", nil, web, "", nil); call.status != http.StatusOK {
		t.Fatalf("the web session = %d", call.status)
	}
	expectAudit(t, w.only(t, "e2ee_device_remove"), w.userID, map[string]any{"member_id": secondID, "sessions_ended": 1})
	third.sync(t)
	if got := labels(third.members(t)); got != "first,third" {
		t.Fatalf("members = %s", got)
	}
	// The password still signs the removed device in. It learns that it was removed and gets nothing linked to it.
	if _, err := second.Sync(ctx); err == nil {
		t.Fatal("the removed device still syncs")
	}
	if state := need(second.Status(ctx)).Encryption; state != syncservice.E2EEStateRemoved {
		t.Fatalf("state of the removed device = %q", state)
	}
	for _, member := range w.liveSessions(t) {
		if member == secondID {
			t.Fatal("a session is linked to a removed device")
		}
	}
	if check, err := first.E2EECheckKey(ctx, w.key.Text()); err != nil || !check.Current {
		t.Fatalf("the kept account key = %+v, %v", check, err)
	}
	// The user takes it back with fresh keys.
	w.approveScan(t, first, second, expectPair(t, "waiting", "")(first.E2EEPairShow(ctx, "")).QRText, "again")
	second.sync(t)
}

func TestLostDeviceIsRemovedWithItsAccountKey(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	lost, third := w.approve(t, first, "lost"), w.approve(t, first, "third")
	web, unnamed := w.loginAs(t, "alice", "browser"), w.loginAs(t, "alice", "desktop")
	lostID := lost.memberID(t)
	key := w.newKey(t, first)
	if w.logLength(t) != 3 {
		t.Fatal("preparing a key changed the key log")
	}
	var before store.UserE2EE
	if err := w.database.GORM().First(&before).Error; err != nil {
		t.Fatal(err)
	}
	expectReason(t, "")(first.E2EERemoveDevice(ctx, lostID, first.seen(), key.ID, false))
	var after store.UserE2EE
	if err := w.database.GORM().First(&after).Error; err != nil {
		t.Fatal(err)
	}
	// Both entries and the reset token came with one manifest, so no failure can leave half of it.
	if after.LogLength != before.LogLength+2 || after.ManifestVersion != before.ManifestVersion+1 || after.ResetTokenHash == before.ResetTokenHash {
		t.Fatalf("before %+v, after %+v", before, after)
	}
	// Sessions the server cannot assign to a remaining device end too: one of them may be the lost device's.
	for name, session := range map[string]*accountTestSession{"web": web, "unnamed": unnamed} {
		if call := w.call(t, http.MethodGet, "/auth/me", nil, session, "", nil); call.status != http.StatusUnauthorized {
			t.Fatalf("%s session = %d, want 401", name, call.status)
		}
	}
	for _, app := range []*nativeApp{first, third} {
		app.sync(t)
		if check, err := app.E2EECheckKey(ctx, key.AccountKey); err != nil || !check.Current {
			t.Fatalf("new key = %+v, %v", check, err)
		}
		if check := need(app.E2EECheckKey(ctx, w.key.Text())); check.Current {
			t.Fatal("the old key is still valid")
		}
	}
	w.only(t, "e2ee_key_replace")
	if strings.Contains(fmt.Sprint(w.rows(t))+w.log.String(), key.AccountKey) {
		t.Fatal("the new account key was written to a log")
	}
	// The key is used up, and it was shown once.
	expectReason(t, "key_not_prepared")(first.E2EEReplaceKey(ctx, key.ID))
}

// A removal while the device to remove, or another one, changes the account goes through in the end.
func TestRemovalRacesOtherChanges(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	second, third := w.approve(t, first, "second"), w.approve(t, first, "third")
	secondID := second.memberID(t)
	// Just before the first removal arrives, the device itself pushes and the third one replaces the account key.
	raced := atomic.Bool{}
	key, own := w.newKey(t, third), w.newKey(t, first)
	need(second.db.SnippetCreate(ctx, "pushed in between", "true", nil, 0))
	w.tamper(t, func(r *http.Request, body []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" && raced.CompareAndSwap(false, true) {
			if _, err := second.Sync(ctx); err != nil {
				t.Error(err)
			}
			if problem, err := third.E2EEReplaceKey(ctx, key.ID); err != nil || problem != nil {
				t.Errorf("replace = %+v, %v", problem, err)
			}
		}
		return next()
	})
	expectReason(t, "")(first.E2EERemoveDevice(ctx, secondID, first.seen(), own.ID, false))
	if !raced.Load() {
		t.Fatal("nothing raced")
	}
	w.honest()
	for _, app := range []*nativeApp{first, third} {
		app.sync(t)
		if got := labels(app.members(t)); got != "first,third" {
			t.Fatalf("members = %s", got)
		}
		if rows := need(app.db.SnippetList(ctx)); len(rows) != 1 {
			t.Fatalf("snippets = %d, want the one pushed in between", len(rows))
		}
	}
	if !need(first.E2EECheckKey(ctx, own.AccountKey)).Current {
		t.Fatal("the key of the removal is not the current one")
	}
}

// The removed device pushes all the time while it is removed. Nothing it seals after that may stay on the server.
func TestRemovalDuringPushes(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	second := w.approve(t, first, "second")
	secondID, key := second.memberID(t), w.newKey(t, first)
	started, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			if _, err := second.db.SnippetCreate(ctx, fmt.Sprint(i), "true", nil, 0); err != nil {
				stopped <- err
				return
			}
			if _, err := second.Sync(ctx); err != nil {
				stopped <- nil
				return
			}
			if i == 1 {
				close(started)
			}
		}
	}()
	<-started
	for {
		problem, err := first.E2EERemoveDevice(ctx, secondID, first.seen(), key.ID, false)
		if err == nil && problem == nil {
			break
		}
		if err != nil || problem.Reason != "conflict" {
			t.Fatalf("removal = %+v, %v", problem, err)
		}
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if state := need(second.Status(ctx)).Encryption; state != syncservice.E2EEStateRemoved {
		t.Fatalf("state = %q", state)
	}
	first.sync(t)
	if !need(first.E2EECheckKey(ctx, key.AccountKey)).Current {
		t.Fatal("the new key is not current")
	}
}

func TestLostAnswerToAKeyReplacement(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	second := w.approve(t, first, "second")
	secondID, key := second.memberID(t), w.newKey(t, first)
	// The server takes the change and then cannot be reached.
	down := atomic.Bool{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" {
			next()
			down.Store(true)
		}
		if down.Load() {
			return nil
		}
		return next()
	})
	expectReason(t, "unconfirmed")(first.E2EERemoveDevice(ctx, secondID, first.seen(), key.ID, false))
	expectReason(t, "offline")(first.E2EERemoveDevice(ctx, secondID, first.seen(), key.ID, false))
	w.honest()
	length := w.logLength(t)
	expectReason(t, "")(first.E2EERemoveDevice(ctx, secondID, first.seen(), key.ID, false))
	if w.logLength(t) != length {
		t.Fatal("the change was made twice")
	}
	if !need(first.E2EECheckKey(ctx, key.AccountKey)).Current {
		t.Fatal("the key that was shown is not the current one")
	}

	// Lost before the server saw it: the same call makes the change.
	key = w.newKey(t, first)
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		return nil
	})
	expectReason(t, "offline")(first.E2EEReplaceKey(ctx, key.ID))
	w.honest()
	expectReason(t, "")(first.E2EEReplaceKey(ctx, key.ID))
	if !need(first.E2EECheckKey(ctx, key.AccountKey)).Current {
		t.Fatal("the key was not replaced")
	}
}

func TestJoinWithTheTypedAccountKey(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	joiner := w.app(t, "alice")
	expect := func(what string, result syncservice.E2EEKeyJoinResult, err error, reason syncservice.E2EEReason, members string) syncservice.E2EEKeyJoinResult {
		t.Helper()
		if err != nil || reasonOf(result.Problem) != reason || labels(result.Members) != members {
			t.Fatalf("%s = %+v (%+v), %v", what, result, result.Problem, err)
		}
		return result
	}
	typed := w.key.Text()
	result, err := joiner.E2EEKeyJoinCheck(ctx, typed[:len(typed)-1]+"?")
	expect("mistyped key", result, err, "invalid_key", "")
	result, err = joiner.E2EEKeyJoinCheck(ctx, e2ee.NewAccountKey().Text())
	expect("another key", result, err, "wrong_key", "")
	result, err = first.E2EEKeyJoinCheck(ctx, typed)
	expect("a member", result, err, "already_member", "")

	writes := atomic.Int32{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" {
			writes.Add(1)
		}
		return next()
	})
	result, err = joiner.E2EEKeyJoinCheck(ctx, strings.ToLower(typed))
	shown := expect("the current key", result, err, "", "first")
	if writes.Load() != 0 {
		t.Fatal("the device wrote before the user saw the members")
	}
	w.honest()
	w.approve(t, first, "in between")
	result, err = joiner.E2EEKeyJoinConfirm(ctx, shown.ID, "typed")
	changed := expect("after a change", result, err, "members_changed", "first,in between")
	// A second press of the button the user saw with the old list adds nothing.
	result, err = joiner.E2EEKeyJoinConfirm(ctx, shown.ID, "typed")
	expect("the old list again", result, err, "no_request", "")
	if w.logLength(t) != 2 || changed.ID == shown.ID {
		t.Fatalf("key log = %d entries, id changed %v", w.logLength(t), changed.ID != shown.ID)
	}
	// The answer to the entry gets lost, and then the connection.
	down := atomic.Bool{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" {
			next()
			down.Store(true)
		}
		if down.Load() {
			return nil
		}
		return next()
	})
	if result, err = joiner.E2EEKeyJoinConfirm(ctx, changed.ID, "typed"); err != nil || reasonOf(result.Problem) != "offline" || result.Joined {
		t.Fatalf("lost answer = %+v, %v", result, err)
	}
	w.honest()
	result, err = joiner.E2EEKeyJoinConfirm(ctx, changed.ID, "typed")
	if expect("the same call again", result, err, "", "first,in between,typed"); !result.Joined {
		t.Fatal("not joined")
	}
	if w.logLength(t) != 3 {
		t.Fatalf("key log = %d entries, want 3", w.logLength(t))
	}
	joiner.sync(t)
	// A background round is all the other device sees of this, so its status has to tell that the list changed.
	known := func(app *nativeApp) string {
		t.Helper()
		return need(app.Status(ctx)).EncryptionMembers
	}
	before := known(first)
	first.sync(t)
	after := known(first)
	if before == "" || after == before || after != known(joiner) {
		t.Fatalf("members in the status = %q, then %q, on the new device %q", before, after, known(joiner))
	}
	first.sync(t)
	if got := known(first); got != after {
		t.Fatalf("members changed without a change: %q, want %q", got, after)
	}
	if got := labels(first.members(t)); got != "first,in between,typed" {
		t.Fatalf("members = %s", got)
	}
}

func TestResetPasswordWithTheAccountKey(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	second := w.approve(t, first, "second")
	fresh := func() {
		w.server.accountThrottle.recovery = account.NewLoginThrottle()
		w.server.accountThrottle.login = account.NewLoginThrottle()
	}
	reset := func(app *nativeApp, username, key, password string) syncservice.E2EEResetPasswordResult {
		t.Helper()
		result, err := app.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{Username: username, AccountKey: key, NewPassword: password})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	// A wrong key, an ordinary account and an unknown name get the same answer.
	answers := map[string]bool{}
	other := w.app(t, "bob")
	for _, username := range []string{"alice", "bob", "nobody"} {
		fresh()
		result := reset(other, username, e2ee.NewAccountKey().Text(), "password-new-1")
		if result.Reset || reasonOf(result.Problem) != "wrong_key" {
			t.Fatalf("%s = %+v", username, result)
		}
		answers[result.Problem.Message] = true
	}
	if len(answers) != 1 {
		t.Fatalf("answers differ: %v", answers)
	}
	if result := reset(other, "alice", e2ee.NewAccountKey().Text(), "password-new-1"); reasonOf(result.Problem) != "wrong_key" {
		t.Fatalf("one more guess = %+v", result.Problem)
	}
	if result := reset(other, "nobody", e2ee.NewAccountKey().Text(), "password-new-1"); reasonOf(result.Problem) != "too_many_requests" {
		t.Fatalf("guess without a pause = %+v", result.Problem)
	}

	fresh()
	key := w.newKey(t, first)
	expectReason(t, "")(first.E2EEReplaceKey(ctx, key.ID))
	if result := reset(second, "", w.key.Text(), "password-new-1"); reasonOf(result.Problem) != "wrong_key" {
		t.Fatalf("replaced key = %+v", result)
	}
	fresh()
	result := reset(second, "", key.AccountKey, "password-new-1")
	if !result.Reset || result.Link == nil || result.Link.Connect != syncservice.LinkConnectConnected {
		t.Fatalf("reset = %+v", result)
	}
	second.sync(t) // its keys are untouched
	if _, err := first.Sync(ctx); err == nil {
		t.Fatal("another device still has a session or the password")
	}
	if strings.Contains(w.log.String()+fmt.Sprint(w.rows(t)), "password-new-1") {
		t.Fatal("the password was logged")
	}
}

func TestDeviceFlowsWithoutAnAnswer(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	joiner := w.app(t, "alice")
	shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "new"))
	w.tamper(t, func(*http.Request, []byte, func() *httptest.ResponseRecorder) *httptest.ResponseRecorder { return nil })
	expectPair(t, "waiting", "offline")(joiner.E2EEPairPoll(ctx))
	expectPair(t, "", "offline")(first.E2EEPairScan(ctx, shown.QRText, ""))
	w.honest()
	expectPair(t, "confirm_device", "")(first.E2EEPairScan(ctx, shown.QRText, ""))
}

// restart ends the app without any warning and starts it again on the same data.
func (w *approvalWorld) restart(app *nativeApp) *nativeApp {
	return &nativeApp{syncservice.New(app.db, app.vault, syncservice.WithMetadata("test", true)), app.db, app.vault, ""}
}

// The app of one side ends right after the approval is in the key log. The account then lists a device without keys,
// which can be removed, and the new device enrols again.
func TestAppEndsDuringAnApproval(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first, joiner := w.firstApp(t), w.app(t, "alice")
	shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(ctx, "ghost"))
	expectPair(t, "confirm_device", "")(first.E2EEPairScan(ctx, shown.QRText, ""))
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/auth/e2ee/requests/") {
			return nil // the approver never gets to send its last message
		}
		return next()
	})
	expectPair(t, "finishing", "offline")(first.E2EEPairConfirm(ctx, first.flow))
	first, joiner = w.restart(first), w.restart(joiner)
	w.honest()
	expectPair(t, "", "")(first.E2EEPairPoll(ctx))
	if _, err := joiner.Sync(ctx); err == nil {
		t.Fatal("a device without keys syncs")
	}
	if got := labels(first.members(t)); got != "first,ghost" {
		t.Fatalf("members = %s", got)
	}
	ghost := first.members(t)[1]
	if ghost.ThisDevice || ghost.Sessions != 0 {
		t.Fatalf("ghost = %+v", ghost)
	}
	expectReason(t, "")(first.E2EERemoveDevice(ctx, ghost.ID, first.seen(), "", true))
	w.approveByCode(t, first, joiner, "again")
	joiner.sync(t)
	if got := labels(joiner.members(t)); got != "first,again" {
		t.Fatalf("members = %s", got)
	}
}

// The app ends after the server took a new account key and before it learnt so. The key the user wrote down is current,
// and the app finds out.
func TestAppEndsDuringAKeyReplacement(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	key := w.newKey(t, first)
	down := atomic.Bool{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" {
			next()
			down.Store(true)
		}
		if down.Load() {
			return nil
		}
		return next()
	})
	expectReason(t, "unconfirmed")(first.E2EEReplaceKey(ctx, key.ID))
	first = w.restart(first)
	w.honest()
	if old := need(first.E2EECheckKey(ctx, w.key.Text())); old.Current {
		t.Fatal("the old key passes for the current one")
	}
	if check := need(first.E2EECheckKey(ctx, key.AccountKey)); !check.Current {
		t.Fatalf("new key = %+v", check)
	}
	expectReason(t, "key_not_prepared")(first.E2EEReplaceKey(ctx, key.ID))
	first.sync(t)
	// The reset token of the new key is the one that counts.
	if result, err := first.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{AccountKey: key.AccountKey, NewPassword: "password-new-1"}); err != nil || !result.Reset {
		t.Fatalf("reset = %+v, %v", result, err)
	}
}

func TestResetPasswordWithASecondFactor(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	session := w.loginAs(t, "alice", "desktop")
	w.enableTOTP(t, session)
	result, err := first.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{AccountKey: w.key.Text(), NewPassword: "password-new-1"})
	if err != nil || !result.Reset || result.Problem != nil || result.Link == nil || result.Link.Connect != syncservice.LinkConnectMFARequired {
		t.Fatalf("reset = %+v, %v", result, err)
	}
}

// A key whose own replacement arrived unnoticed must not make a later removal look done.
func TestUsedKeyDoesNotPassForARemoval(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	secondID, key := w.approve(t, first, "second").memberID(t), w.newKey(t, first)
	down := atomic.Bool{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" {
			next()
			down.Store(true)
		}
		if down.Load() {
			return nil
		}
		return next()
	})
	expectReason(t, "unconfirmed")(first.E2EEReplaceKey(ctx, key.ID))
	w.honest()
	expectReason(t, "key_not_prepared")(first.E2EERemoveDevice(ctx, secondID, first.seen(), key.ID, false))
	if got := labels(first.members(t)); got != "first,second" {
		t.Fatalf("members = %s", got)
	}
	expectReason(t, "")(first.E2EERemoveDevice(ctx, secondID, first.seen(), w.newKey(t, first).ID, false))
	if got := labels(first.members(t)); got != "first" {
		t.Fatalf("members = %s", got)
	}
}

// Whoever knows only the password cannot pass for a device, and a lost device cannot pass for another one.
func TestSessionCannotClaimADeviceWithoutItsKeys(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	lostID := w.approve(t, first, "lost").memberID(t)
	thief := w.loginAs(t, "alice", "desktop")
	for _, signature := range [][]byte{nil, make([]byte, 64)} {
		body := map[string]any{"protocol": 1, "member": first.memberID(t), "signature": signature}
		if call := w.call(t, http.MethodPost, "/sync/e2ee/session", body, thief, thief.csrf, nil); call.status != http.StatusForbidden {
			t.Errorf("claim = %d %v", call.status, call.body)
		}
	}
	expectReason(t, "")(first.E2EERemoveDevice(ctx, lostID, first.seen(), w.newKey(t, first).ID, false))
	if call := w.call(t, http.MethodGet, "/auth/me", nil, thief, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("the session after the removal of the lost device = %d", call.status)
	}
}

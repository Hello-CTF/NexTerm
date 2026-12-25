package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// These tests replay the requests of released 2.0.x apps and web pages (internal/sync/remote_client.go,
// link_connect.go and src/ipc/authApi.ts at v2.0.0) against an account in each stored mode.

const e2eePassword = "password-e2ee1"

var (
	e2eeClient   = map[string]string{e2eeHeaderName: "1"}
	oldAppClient = map[string]string{"Accept": "application/json", "X-NexTerm-Client": "desktop"}
	// The parts of a server text that make released clients retry or switch the page to the shared workspace.
	releasedClientTriggers = regexp.MustCompile(`CSRF|--auth=off|Shared workspace mode is active`)
)

func newE2EEFixture(t *testing.T, auth string) *authAuditFixture {
	t.Helper()
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	config := testConfig(t, false)
	config.Options.Auth = auth
	if auth == AuthPlatform {
		config.GatewayAuthKey = testGatewayKey
	}
	config.Accounts = account.New(database.GORM(), account.WithTOTPKeyFile(filepath.Join(t.TempDir(), "totp.key")), withTestTOTPClock())
	config.Settings = database
	config.SyncObjects = syncservice.NewObjectHandler(database.GORM(), testLogger())
	config.AuditFunc = func(ctx context.Context, source, kind string, payload map[string]any) error {
		return database.AuditInsert(ctx, store.AuditInput{Source: source, Kind: kind, Payload: payload})
	}
	server, httpServer := newTestHTTP(t, config)
	return &authAuditFixture{
		accountFixture: &accountFixture{server: server, http: httpServer, accounts: config.Accounts, db: database.DB(), client: &http.Client{}},
		database:       database,
	}
}

// createKeyedUser creates an account as registration does, with a data key.
func (f *authAuditFixture) createKeyedUser(t *testing.T, username string) (userID, recoveryKey string) {
	t.Helper()
	_, envelopes, recoveryKey, err := vault.GenerateUserDEKEnvelopes(e2eePassword)
	if err != nil {
		t.Fatal(err)
	}
	user, err := f.accounts.CreateUserWithEnvelopes(context.Background(), username, "", e2eePassword, envelopes)
	if err != nil {
		t.Fatal(err)
	}
	return user.ID, recoveryKey
}

func testResetTokenHash(token string) string {
	digest := sha256.Sum256([]byte("nexterm/e2ee/reset-token-hash/v1\x00" + token))
	return hex.EncodeToString(digest[:])
}

func (f *authAuditFixture) setMode(t *testing.T, userID, mode string) {
	t.Helper()
	db := f.database.GORM()
	if err := db.Save(&store.UserE2EE{UserID: userID, Mode: mode, Manifest: []byte("manifest"), ResetTokenHash: testResetTokenHash("token-" + userID), CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Save(&store.UserSyncHead{UserID: userID, HeadHash: strings.Repeat("ab", 32), Sealed: mode != string(account.E2EEEnabling)}).Error; err != nil {
		t.Fatal(err)
	}
}

// dump returns the rows of every table a refused request could touch, except the activity stamps of sessions.
func (f *authAuditFixture) dump(t *testing.T) string {
	t.Helper()
	out := map[string]any{}
	for _, table := range []string{"app_user", "user_dek", "user_device", "user_totp", "user_totp_recovery_code", "user_e2ee", "user_e2ee_log", "user_e2ee_object", "user_sync_object", "user_sync_head", "audit_log"} {
		rows := []map[string]any{}
		if err := f.database.GORM().Table(table).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		out[table] = rows
	}
	sessions := []map[string]any{}
	if err := f.database.GORM().Table("user_session").Select("id", "revoked_at").Order("id").Find(&sessions).Error; err != nil {
		t.Fatal(err)
	}
	out["user_session"] = sessions
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func requireRefusal(t *testing.T, name string, call accountCall) {
	t.Helper()
	requireRefusalText(t, name, call, account.ErrE2EEAccount.Message)
}

func requireRefusalText(t *testing.T, name string, call accountCall, text string) {
	t.Helper()
	failure, _ := call.body["error"].(map[string]any)
	message, _ := failure["message"].(string)
	if call.status != http.StatusForbidden || failure["code"] != string(ipc.CodeForbidden) || message != text {
		t.Errorf("%s = %d %v, want the 403 refusal", name, call.status, call.body)
	}
	if len(call.cookies) != 0 || call.body["ticket"] != nil {
		t.Errorf("%s handed out cookies %v or a ticket: %v", name, call.cookies, call.body)
	}
}

func oldLoginBody(username string) map[string]any {
	return map[string]any{"username": username, "password": e2eePassword}
}

func TestE2EEAccountRefusesReleasedClients(t *testing.T) {
	for _, mode := range []string{"active", "disabling", "from-a-later-version"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newE2EEFixture(t, AuthOn)
			userID, recoveryKey := fixture.createKeyedUser(t, "alice")
			// A page or app that was signed in before the switch.
			session := fixture.login(t, "alice", e2eePassword)
			fixture.setMode(t, userID, mode)
			envelopes, _, _ := envelopeBody(t, "password-e2ee2")
			before := fixture.dump(t)

			requireRefusal(t, "app login", fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", oldAppClient))
			requireRefusalText(t, "web login", fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", map[string]string{"X-NexTerm-Client": "browser"}), account.ErrE2EEAccountBrowser.Message)
			requireRefusalText(t, "GET /auth/dek of a page", fixture.call(t, http.MethodGet, "/auth/dek", nil, session, "", map[string]string{"User-Agent": "Mozilla/5.0"}), account.ErrE2EEAccountBrowser.Message)
			requireRefusal(t, "login with another header value", fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", map[string]string{e2eeHeaderName: "0"}))
			requireRefusal(t, "GET /auth/dek", fixture.call(t, http.MethodGet, "/auth/dek", nil, session, "", oldAppClient))
			requireRefusal(t, "POST /auth/dek", fixture.call(t, http.MethodPost, "/auth/dek", envelopes, session, session.csrf, nil))
			requireRefusal(t, "POST /auth/password", fixture.call(t, http.MethodPost, "/auth/password",
				mergeBody(envelopes, map[string]any{"old_password": e2eePassword, "new_password": "password-e2ee2"}), session, session.csrf, nil))
			requireRefusal(t, "POST /auth/recovery/reset", fixture.call(t, http.MethodPost, "/auth/recovery/reset",
				mergeBody(envelopes, map[string]any{"username": "alice", "recovery_key": recoveryKey, "new_password": "password-e2ee2"}), nil, "", nil))
			head := strings.Repeat("ab", 32)
			for path, body := range map[string]any{
				"/sync/v2/ids":    syncservice.IDsRequest{Protocol: syncservice.ProtocolVersion, KnownHead: head},
				"/sync/v2/pull":   syncservice.PullRequest{Protocol: syncservice.ProtocolVersion},
				"/sync/v2/push":   syncservice.PushRequest{Protocol: syncservice.ProtocolVersion, KnownHead: head, Objects: []syncservice.WireObject{{ID: "a", Blob: []byte("a")}}},
				"/sync/v2/delete": syncservice.DeleteRequest{Protocol: syncservice.ProtocolVersion, KnownHead: head, ID: "a", BlobHash: head},
				"/sync/v2/wait":   syncservice.WaitRequest{Protocol: syncservice.ProtocolVersion, KnownHead: head},
			} {
				requireRefusal(t, path, fixture.call(t, http.MethodPost, path, body, session, session.csrf, oldAppClient))
				// The header is a hint for the sign-in only; it opens nothing.
				requireRefusal(t, path+" with the header", fixture.call(t, http.MethodPost, path, body, session, session.csrf, e2eeClient))
			}
			requireRefusal(t, "GET /auth/dek with the header", fixture.call(t, http.MethodGet, "/auth/dek", nil, session, "", e2eeClient))

			if after := fixture.dump(t); after != before {
				t.Fatalf("a refused request wrote something:\n before %s\n after  %s", before, after)
			}

			if err := fixture.database.GORM().Where("user_id = ?", userID).Delete(&store.UserDEK{}).Error; err != nil {
				t.Fatal(err)
			}
			requireRefusal(t, "GET /auth/dek without a data key row", fixture.call(t, http.MethodGet, "/auth/dek", nil, session, "", nil))
			requireRefusal(t, "POST /auth/dek without a data key row", fixture.call(t, http.MethodPost, "/auth/dek", envelopes, session, session.csrf, nil))
		})
	}
}

func TestE2EELoginWithTheHeaderAndWrongPassword(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	userID, _ := fixture.createKeyedUser(t, "alice")
	fixture.setMode(t, userID, "active")

	call := fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", e2eeClient)
	if call.status != http.StatusOK {
		t.Fatalf("login with the header = %d %v", call.status, call.body)
	}
	captureSession(t, call)

	// Without the password nobody learns the mode.
	wrong := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "alice", "password": "wrong"}, nil, "", nil)
	unknown := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "nobody", "password": "wrong"}, nil, "", nil)
	if wrong.status != unknown.status || fmt.Sprint(wrong.body) != fmt.Sprint(unknown.body) {
		t.Fatalf("a wrong password reveals the account: %v, unknown user: %v", wrong.body, unknown.body)
	}
	if countKind(fixture.rows(t), "login_failure") != 2 {
		t.Fatalf("wrong passwords must still be audited: %+v", fixture.rows(t))
	}
}

func TestE2EERefusedLoginsNeitherLockOutNorUnlock(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	userID, _ := fixture.createKeyedUser(t, "alice")
	fixture.setMode(t, userID, "active")
	now := time.Now()
	clock := func() time.Time { return now }
	fixture.server.accountThrottle.login.SetNowForTest(clock)
	fixture.server.accountThrottle.loginIP.SetNowForTest(clock)
	fixture.server.accountThrottle.loginUser.SetNowForTest(clock)
	login := func(password string, headers map[string]string) int {
		t.Helper()
		return fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "alice", "password": password}, nil, "", headers).status
	}

	// More refusals than any window admits, all within one minute.
	for i := range account.LoginIPThrottlePolicy.WindowLimit + 5 {
		if status := login(e2eePassword, nil); status != http.StatusForbidden {
			t.Fatalf("refusal %d = %d, want 403", i, status)
		}
	}
	if rows := fixture.rows(t); len(rows) != 0 {
		t.Fatalf("refused logins wrote %d audit rows: %+v", len(rows), rows)
	}
	if status := login(e2eePassword, e2eeClient); status != http.StatusOK {
		t.Fatalf("an updated device behind the same address = %d, want 200", status)
	}

	// An old device's correct password does not shorten the backoff of somebody guessing from its address.
	login("wrong", nil)
	login("wrong-1", nil) // the first failure is free
	if status := login(e2eePassword, nil); status != http.StatusTooManyRequests {
		t.Fatalf("login during the backoff = %d, want 429", status)
	}
	now = now.Add(31 * time.Second)
	if status := login(e2eePassword, nil); status != http.StatusForbidden {
		t.Fatalf("refusal after the backoff = %d, want 403", status)
	}
	login("wrong-2", nil) // the same one again would not count
	now = now.Add(31 * time.Second)
	if status := login("wrong-3", nil); status != http.StatusTooManyRequests {
		t.Fatalf("the refusal cleared the failure streak: %d, want 429", status)
	}
}

func TestE2EELoginWithTOTP(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	userID, _ := fixture.createKeyedUser(t, "alice")
	session := fixture.login(t, "alice", e2eePassword)
	setup := fixture.call(t, http.MethodPost, "/auth/totp/setup", map[string]any{}, session, session.csrf, nil)
	secret, _ := setup.body["secret"].(string)
	confirm := fixture.call(t, http.MethodPost, "/auth/totp/confirm", map[string]any{"code": testTOTPCode(t, secret, time.Now().Unix())}, session, session.csrf, nil)
	if confirm.status != http.StatusOK {
		t.Fatalf("totp confirm = %d %v", confirm.status, confirm.body)
	}
	recoveryCode := confirm.body["recovery_codes"].([]any)[0].(string)
	ticketFor := func(headers map[string]string) string {
		t.Helper()
		call := fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", headers)
		ticket, _ := call.body["ticket"].(string)
		if call.status != http.StatusOK || ticket == "" {
			t.Fatalf("password step = %d %v", call.status, call.body)
		}
		return ticket
	}

	// The account is switched while an old app waits for the code.
	oldTicket := ticketFor(nil)
	fixture.setMode(t, userID, "active")
	before := fixture.dump(t)
	requireRefusal(t, "TOTP step after the switch", fixture.call(t, http.MethodPost, "/auth/totp/login", map[string]any{"ticket": oldTicket, "code": recoveryCode}, nil, "", oldAppClient))
	requireRefusal(t, "password step", fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", oldAppClient))
	if after := fixture.dump(t); after != before {
		t.Fatalf("a refused step wrote something, for example a used recovery code:\n before %s\n after  %s", before, after)
	}
	if len(fixture.server.mfaTickets.entries) != 1 {
		t.Fatalf("%d tickets, want only the one from before the switch", len(fixture.server.mfaTickets.entries))
	}

	ticket := ticketFor(e2eeClient)
	requireRefusal(t, "TOTP step without the header", fixture.call(t, http.MethodPost, "/auth/totp/login", map[string]any{"ticket": ticket, "code": recoveryCode}, nil, "", nil))
	call := fixture.call(t, http.MethodPost, "/auth/totp/login", map[string]any{"ticket": ticket, "code": recoveryCode}, nil, "", e2eeClient)
	if call.status != http.StatusOK {
		t.Fatalf("TOTP step with the header = %d %v", call.status, call.body)
	}
	captureSession(t, call)
}

// The issuance itself checks the mode, for a switch that lands after the earlier checks and for other routes.
func TestE2EESessionIssuanceChecksTheMode(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	userID, _ := fixture.createKeyedUser(t, "alice")
	fixture.setMode(t, userID, "active")
	user, err := fixture.accounts.GetUser(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	before := fixture.dump(t)
	recorder := httptest.NewRecorder()
	id := fixture.server.writeAccountSession(recorder, httptest.NewRequest(http.MethodPost, "/auth/totp/login", nil), user, "", fixture.accounts.Epoch(userID))
	if id != "" || recorder.Code != http.StatusForbidden || len(recorder.Result().Cookies()) != 0 || fixture.dump(t) != before {
		t.Fatalf("issuance = %q %d %s", id, recorder.Code, recorder.Body)
	}
}

func TestE2EEPlatformSessionIsRefused(t *testing.T) {
	fixture := newE2EEFixture(t, AuthPlatform)
	gateway := map[string]string{GatewayAuthHeader: testGatewayKey}
	first := captureSession(t, fixture.call(t, http.MethodPost, "/auth/platform-session", nil, nil, "", gateway))
	fixture.setMode(t, first.user["id"].(string), "active")
	before := fixture.dump(t)
	requireRefusal(t, "platform session", fixture.call(t, http.MethodPost, "/auth/platform-session", nil, nil, "", gateway))
	if after := fixture.dump(t); after != before {
		t.Fatalf("the refused platform session wrote something:\n before %s\n after  %s", before, after)
	}
}

func TestE2EEEnvelopeFreePasswordChange(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	aliceID, _ := fixture.createKeyedUser(t, "alice")
	fixture.createKeyedUser(t, "bob")
	bare := map[string]any{"old_password": e2eePassword, "new_password": "password-e2ee2"}

	bob := fixture.login(t, "bob", e2eePassword)
	if call := fixture.call(t, http.MethodPost, "/auth/password", bare, bob, bob.csrf, e2eeClient); call.status != http.StatusBadRequest {
		t.Fatalf("an ordinary account without envelopes = %d %v, want 400", call.status, call.body)
	}

	fixture.setMode(t, aliceID, "active")
	if _, err := fixture.accounts.AdminResetUserKeeping(context.Background(), aliceID); err != nil {
		t.Fatal(err)
	}
	alice := captureSession(t, fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", e2eeClient))
	if alice.user["state"] != string(account.StateResetRequired) {
		t.Fatalf("state = %v, want reset_required", alice.user["state"])
	}
	if call := fixture.call(t, http.MethodPost, "/auth/password", bare, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("change in reset_required = %d %v", call.status, call.body)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, alice, "", nil); call.status != http.StatusOK || call.body["user"].(map[string]any)["state"] != string(account.StateActive) {
		t.Fatalf("me after the change = %d %v", call.status, call.body)
	}
}

func TestE2EEResetEndpoint(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	aliceID, _ := fixture.createKeyedUser(t, "alice")
	bobID, _ := fixture.createKeyedUser(t, "bob")
	fixture.setMode(t, aliceID, "active")
	fixture.setMode(t, bobID, "enabling")
	reset := func(username, token string) accountCall {
		t.Helper()
		return fixture.call(t, http.MethodPost, "/auth/e2ee/reset", map[string]any{"username": username, "reset_token": token, "new_password": "password-e2ee2"}, nil, "", nil)
	}
	session := captureSession(t, fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", e2eeClient))

	wrong := reset("alice", "wrong")
	for name, call := range map[string]accountCall{"unknown user": reset("nobody", "wrong"), "account that is not encrypted": reset("bob", "token-"+bobID)} {
		if call.status != http.StatusForbidden || fmt.Sprint(call.body) != fmt.Sprint(wrong.body) {
			t.Fatalf("%s = %d %v, want the answer of a wrong token: %v", name, call.status, call.body, wrong.body)
		}
	}
	for range 4 {
		reset("alice", "wrong")
	}
	if call := reset("alice", "token-"+aliceID); call.status != http.StatusTooManyRequests {
		t.Fatalf("reset during the backoff = %d, want 429", call.status)
	}
	fixture.server.accountThrottle.recovery = account.NewLoginThrottle()
	if call := reset("alice", "token-"+aliceID); call.status != http.StatusOK {
		t.Fatalf("reset = %d %v", call.status, call.body)
	}
	expectAudit(t, fixture.only(t, "password_recovery_reset"), aliceID, map[string]any{"method": "account_key", "target_user_id": aliceID})
	if strings.Contains(fmt.Sprint(fixture.rows(t)), "token-"+aliceID) {
		t.Fatal("the audit log holds the reset token")
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, session, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("a session from before the reset = %d, want 401", call.status)
	}
	call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "alice", "password": "password-e2ee2"}, nil, "", e2eeClient)
	if call.status != http.StatusOK {
		t.Fatalf("login with the new password = %d %v", call.status, call.body)
	}
	if mode, err := fixture.accounts.E2EEMode(context.Background(), aliceID); err != nil || mode != account.E2EEActive {
		t.Fatalf("mode after the reset = %q, %v", mode, err)
	}
}

func TestE2EEAdminResetAuditsKeptData(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	admin, _ := fixture.initSuperadmin(t, "root", "password-root1")
	adminID := admin.user["id"].(string)
	aliceID, _ := fixture.createKeyedUser(t, "alice")
	bobID, _ := fixture.createKeyedUser(t, "bob")
	fixture.setMode(t, aliceID, "active")
	for _, id := range []string{aliceID, bobID} {
		if call := fixture.call(t, http.MethodPost, "/admin/users/"+id+"/reset", map[string]any{}, admin, admin.csrf, nil); call.status != http.StatusOK || call.body["ok"] != true || call.body["encrypted_data_kept"] != (id == aliceID) {
			t.Fatalf("reset = %d %v", call.status, call.body)
		}
	}
	for _, row := range fixture.rows(t) {
		switch row.payload["target_user_id"] {
		case aliceID:
			expectAudit(t, row, adminID, map[string]any{"encrypted_data_kept": true, "fields": []string{"must_change_password", "sessions", "state", "totp"}})
		case bobID:
			expectAudit(t, row, adminID, map[string]any{"encrypted_data_kept": nil, "fields": []string{"data_key", "must_change_password", "sessions", "state", "totp"}})
		}
	}
	if countKind(fixture.rows(t), "admin_reset_user") != 2 {
		t.Fatalf("audit rows = %+v", fixture.rows(t))
	}
}

// A supporting client learns the mode at sign-in and from /auth/me; other accounts get no such field.
func TestE2EESessionAnswersNameTheMode(t *testing.T) {
	for _, test := range []struct{ mode, want string }{{"", ""}, {"enabling", ""}, {"active", "active"}, {"disabling", "disabling"}, {"from-a-later-version", "active"}} {
		fixture := newE2EEFixture(t, AuthOn)
		userID, _ := fixture.createKeyedUser(t, "alice")
		if test.mode != "" {
			fixture.setMode(t, userID, test.mode)
		}
		login := fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", e2eeClient)
		me := fixture.call(t, http.MethodGet, "/auth/me", nil, captureSession(t, login), "", nil)
		for name, call := range map[string]accountCall{"login": login, "me": me} {
			if got, sent := call.body["e2ee_mode"]; call.status != http.StatusOK || sent != (test.want != "") || sent && got != test.want {
				t.Errorf("mode %q: %s = %d %v", test.mode, name, call.status, call.body)
			}
		}
	}
}

// Ordinary and enabling accounts keep working with released clients.
func TestE2EEOrdinaryAccountsAreUnchanged(t *testing.T) {
	for _, mode := range []string{"", "enabling"} {
		t.Run("mode "+mode, func(t *testing.T) {
			fixture := newE2EEFixture(t, AuthOn)
			userID, recoveryKey := fixture.createKeyedUser(t, "alice")
			known := ""
			if mode != "" {
				fixture.setMode(t, userID, mode)
				known = strings.Repeat("ab", 32)
			}
			session := captureSession(t, fixture.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", oldAppClient))
			if call := fixture.call(t, http.MethodGet, "/auth/dek", nil, session, "", oldAppClient); call.status != http.StatusOK || len(call.body) != 5 {
				t.Fatalf("GET /auth/dek = %d %v", call.status, call.body)
			}
			envelopes, _, _ := envelopeBody(t, "password-e2ee2")
			if call := fixture.call(t, http.MethodPost, "/auth/dek", envelopes, session, session.csrf, nil); call.status != http.StatusConflict {
				t.Fatalf("second data key = %d %v, want 409", call.status, call.body)
			}
			ids := fixture.call(t, http.MethodPost, "/sync/v2/ids", syncservice.IDsRequest{Protocol: syncservice.ProtocolVersion}, session, "", nil)
			head, _ := ids.body["head"].(string)
			if ids.status != http.StatusOK || known != "" && head != known {
				t.Fatalf("ids = %d %v", ids.status, ids.body)
			}
			push := fixture.call(t, http.MethodPost, "/sync/v2/push", syncservice.PushRequest{Protocol: syncservice.ProtocolVersion, KnownHead: head, Objects: []syncservice.WireObject{{ID: "a", Blob: []byte("a")}}}, session, session.csrf, nil)
			if push.status != http.StatusOK || push.body["applied"] != float64(1) {
				t.Fatalf("push = %d %v", push.status, push.body)
			}
			if call := fixture.call(t, http.MethodPost, "/sync/v2/pull", syncservice.PullRequest{Protocol: syncservice.ProtocolVersion}, session, "", nil); call.status != http.StatusOK || len(call.body["objects"].([]any)) != 1 {
				t.Fatalf("pull = %d %v", call.status, call.body)
			}
			reset := mergeBody(envelopes, map[string]any{"username": "alice", "recovery_key": recoveryKey, "new_password": "password-e2ee2"})
			if call := fixture.call(t, http.MethodPost, "/auth/recovery/reset", reset, nil, "", nil); call.status != http.StatusOK {
				t.Fatalf("recovery reset = %d %v", call.status, call.body)
			}
			if row := fixture.only(t, "password_recovery_reset"); row.payload["method"] != nil {
				t.Fatalf("recovery reset audit = %v", row.payload)
			}
		})
	}
}

func TestAccountStatusAdvertisesE2EE(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	response, err := fixture.client.Get(fixture.http.URL + "/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(body), `{"initialized":false,"registration_open":false,"auth":"on","e2ee":1}`+"\n"; got != want {
		t.Fatalf("status = %s, want %s", got, want)
	}
}

func TestE2EERefusalTextDoesNotTriggerReleasedClients(t *testing.T) {
	refusals := []string{account.ErrE2EEAccount.Message, account.ErrE2EEAccountBrowser.Message, account.ErrE2EEServerClosed.Message}
	texts := map[string]string{}
	for _, refusal := range refusals {
		texts["source: "+refusal] = refusal
	}
	catalogs, err := filepath.Glob("../../src/i18n/locales/*/server.json")
	if err != nil || len(catalogs) != 9 {
		t.Fatalf("server catalogs = %v, %v", catalogs, err)
	}
	for _, path := range catalogs {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		catalog := map[string]any{}
		if err := json.Unmarshal(raw, &catalog); err != nil {
			t.Fatal(err)
		}
		for _, refusal := range refusals {
			texts[path+": "+refusal], _ = catalog[refusal].(string)
		}
	}
	for path, text := range texts {
		if text == "" || releasedClientTriggers.MatchString(text) {
			t.Errorf("%s: refusal text %q is missing or triggers a released client", path, text)
		}
	}
}

// The administrator sees which accounts are encrypted, and what a reset leaves behind.
func TestAdminSeesTheEncryptionOfAccounts(t *testing.T) {
	fixture := newE2EEFixture(t, AuthOn)
	admin, _ := fixture.initSuperadmin(t, "root", "root-password-123")
	want := map[string]string{"root": "ordinary"}
	ids := map[string]string{}
	for username, mode := range map[string]string{"plain": "", "enabling": "enabling", "active": "active", "disabling": "disabling", "off": "off"} {
		ids[username], _ = fixture.createKeyedUser(t, username)
		want[username] = "ordinary"
		if mode != "" {
			fixture.setMode(t, ids[username], mode)
			if mode != "off" {
				want[username] = mode
			}
		}
	}
	list := fixture.call(t, http.MethodGet, "/admin/users", nil, admin, "", nil)
	users, _ := list.body["users"].([]any)
	if list.status != http.StatusOK || len(users) != len(want) {
		t.Fatalf("users = %d %v", list.status, list.body)
	}
	for _, entry := range users {
		user, _ := entry.(map[string]any)
		if name, _ := user["username"].(string); user["e2ee_mode"] != want[name] {
			t.Errorf("%s: mode %v, want %s", name, user["e2ee_mode"], want[name])
		}
	}
	for username, kept := range map[string]bool{"plain": false, "active": true} {
		if call := fixture.call(t, http.MethodPost, "/admin/users/"+ids[username]+"/reset", nil, admin, admin.csrf, nil); call.status != http.StatusOK || call.body["encrypted_data_kept"] != kept {
			t.Errorf("reset %s = %d %v", username, call.status, call.body)
		}
	}
}

func TestBrowserOfAnEncryptedAccountIsNotToldToUpdate(t *testing.T) {
	w := newApprovalWorld(t)
	w.firstApp(t)
	message := func(headers map[string]string) string {
		t.Helper()
		w.server.accountThrottle.login = account.NewLoginThrottle()
		call := w.call(t, http.MethodPost, "/auth/login", oldLoginBody("alice"), nil, "", headers)
		failure, _ := call.body["error"].(map[string]any)
		text, _ := failure["message"].(string)
		if call.status != http.StatusForbidden || failure["code"] != "forbidden" || !strings.Contains(text, "end-to-end encrypted") {
			t.Fatalf("login = %d %v", call.status, call.body)
		}
		return text
	}
	for _, headers := range []map[string]string{{"X-NexTerm-Client": "browser"}, {"X-NexTerm-Client": "mobile"}, {"User-Agent": "Mozilla/5.0"}} {
		if text := message(headers); text != account.ErrE2EEAccountBrowser.Message {
			t.Errorf("%v is told %q", headers, text)
		}
	}
	for _, headers := range []map[string]string{{"X-NexTerm-Client": "desktop"}, {"X-NexTerm-Client": "desktop", "User-Agent": "Mozilla/5.0"}, nil} {
		if text := message(headers); text != account.ErrE2EEAccount.Message {
			t.Errorf("%v is told %q", headers, text)
		}
	}
}

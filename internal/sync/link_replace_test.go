package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

type linkReplaceFixture struct {
	*remoteAPIFixture
	userID   string
	instance *testInstance
	// cut names the path whose connections end without an answer.
	cut atomic.Value
}

func newLinkReplaceFixture(t *testing.T) *linkReplaceFixture {
	t.Helper()
	f := &linkReplaceFixture{remoteAPIFixture: newRemoteAPIFixture(t), instance: newTestInstance(t, true)}
	f.cut.Store("")
	next := f.Config.Handler
	f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == f.cut.Load() {
			panic(http.ErrAbortHandler)
		}
		next.ServeHTTP(w, r)
	})
	f.userID = f.createUser(t, "alice", "alice-pw-123")
	f.set(t, linkPatch(f.URL, "alice", "alice-pw-123"), LinkConnectConnected)
	return f
}

func (f *linkReplaceFixture) set(t *testing.T, patch LinkPatch, connect string) LinkResult {
	t.Helper()
	result, err := f.instance.service.LinkSet(context.Background(), patch)
	if err != nil || result.Connect != connect || (connect == "") != (result.LastError != "") {
		t.Fatalf("link set = %+v, %v, want %q", result, err, connect)
	}
	return result
}

func (f *linkReplaceFixture) code(t *testing.T, secret string) {
	t.Helper()
	result, err := f.instance.service.LinkMFA(context.Background(), testTOTPCode(t, secret, time.Now()))
	if err != nil || result.Connect != LinkConnectConnected {
		t.Fatalf("second factor = %+v, %v", result, err)
	}
}

func (f *linkReplaceFixture) open(t *testing.T) []string {
	t.Helper()
	live := []string{}
	if err := f.db.GORM().Model(&store.UserSession{}).Where("user_id = ? AND revoked_at IS NULL", f.userID).Order("id").Pluck("id", &live).Error; err != nil {
		t.Fatal(err)
	}
	return live
}

// changePassword changes it elsewhere, and keeps the session of the app open.
func (f *linkReplaceFixture) changePassword(t *testing.T, password string) {
	t.Helper()
	ctx := context.Background()
	kept := f.open(t)
	_, envelopes, _, err := vault.GenerateUserDEKEnvelopes(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.accounts.ChangePassword(ctx, f.userID, "alice-pw-123", password, envelopes, kept[0]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.open(t), kept) {
		t.Fatal("the session of the app is gone")
	}
}

// state is what an attempt must not change: the link, the session, the login device and what is saved for the next start.
func (f *linkReplaceFixture) state(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	engine := f.instance.service.engine
	secret, err := f.instance.service.readLinkSecret(ctx)
	if err != nil {
		t.Fatal(err)
	}
	saved, _, err := f.instance.db.SettingGet(ctx, settingLinkSession)
	if err != nil {
		t.Fatal(err)
	}
	cookie := ""
	if session := engine.cachedSession(remoteConfigFromSecret(secret)); session != nil {
		cookie, _ = session.client.sessionTokens()
	}
	text, err := json.Marshal([]any{secret, saved, cookie, engine.loadDeviceToken(ctx, remoteConfigFromSecret(secret))})
	if err != nil || cookie == "" {
		t.Fatalf("no session, %v", err)
	}
	return string(text)
}

func (f *linkReplaceFixture) requireUsable(t *testing.T) {
	t.Helper()
	logins := f.logins.Load()
	if _, err := f.instance.service.Remote().ListDevices(context.Background()); err != nil || f.logins.Load() != logins {
		t.Fatalf("the session does not work: %v, %d sign-ins more", err, f.logins.Load()-logins)
	}
}

func TestNewPasswordIsCheckedBeforeItReplacesTheLink(t *testing.T) {
	password := func(value string) LinkPatch { return LinkPatch{Password: testPtr(value)} }
	for name, attempt := range map[string]func(t *testing.T, f *linkReplaceFixture){
		"wrong password": func(t *testing.T, f *linkReplaceFixture) { f.set(t, password("wrong"), "") },
		"no connection": func(t *testing.T, f *linkReplaceFixture) {
			f.cut.Store("/auth/login")
			f.set(t, password("alice-pw-456"), "")
			f.cut.Store("")
		},
		"connection lost after the sign-in": func(t *testing.T, f *linkReplaceFixture) {
			f.changePassword(t, "alice-pw-456")
			before := f.open(t)
			f.cut.Store("/auth/dek")
			f.set(t, password("alice-pw-456"), "")
			f.cut.Store("")
			if !slices.Equal(f.open(t), before) {
				t.Error("the session that was not taken over stays open")
			}
		},
		"no second factor": func(t *testing.T, f *linkReplaceFixture) {
			f.bindTOTP(t, "alice", "alice-pw-123")
			f.changePassword(t, "alice-pw-456")
			f.set(t, password("alice-pw-456"), LinkConnectMFARequired)
			if _, err := f.instance.service.LinkMFA(context.Background(), "000000"); err == nil {
				t.Fatal("a wrong code passed")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLinkReplaceFixture(t)
			before, device := f.state(t), f.instance.service.engine.device.Token
			attempt(t, f)
			after := f.state(t)
			if name == "connection lost after the sign-in" { // the server has issued another login device by then
				before, after = before[:strings.LastIndex(before, ",")], after[:strings.LastIndex(after, ",")]
			}
			if after != before {
				t.Fatalf("changed:\n before %s\n after  %s", before, after)
			}
			if link, err := f.instance.service.LinkGet(context.Background()); err != nil || link.LastError != "" || device == "" {
				t.Fatalf("link = %+v, %v", link, err)
			}
			f.requireUsable(t)
			// The next start goes on with the saved session.
			f.instance.service.engine.resetSession()
			f.instance.service.probeSavedLink(context.Background())
			f.requireUsable(t)
		})
	}
}

func TestNewPasswordReplacesTheLinkAndEndsTheOldSession(t *testing.T) {
	for _, mfa := range []bool{false, true} {
		t.Run(map[bool]string{false: "password", true: "second factor"}[mfa], func(t *testing.T) {
			f := newLinkReplaceFixture(t)
			secret := ""
			if mfa {
				secret = f.bindTOTP(t, "alice", "alice-pw-123")
			}
			old := f.open(t)
			f.changePassword(t, "alice-pw-456")
			if mfa {
				f.set(t, LinkPatch{Password: testPtr("alice-pw-456")}, LinkConnectMFARequired)
				f.code(t, secret)
			} else {
				f.set(t, LinkPatch{Password: testPtr("alice-pw-456")}, LinkConnectConnected)
			}
			if live := f.open(t); len(live) != 1 || slices.Contains(old, live[0]) {
				t.Fatalf("sessions = %v, before %v", live, old)
			}
			if saved, err := f.instance.service.readLinkSecret(context.Background()); err != nil || saved.Password != "alice-pw-456" || saved.LastError != "" {
				t.Fatalf("saved = %+v, %v", saved, err)
			}
			f.state(t)
			f.requireUsable(t)
			f.instance.service.engine.resetSession()
			f.instance.service.probeSavedLink(context.Background())
			f.requireUsable(t)
		})
	}
}

func TestSigningInAgainEndsTheOldSession(t *testing.T) {
	same := LinkPatch{Password: testPtr("alice-pw-123")}
	route := LinkPatch{Insecure: testPtr(true)}
	for name, run := range map[string]func(t *testing.T, f *linkReplaceFixture){
		"password": func(t *testing.T, f *linkReplaceFixture) { f.set(t, same, LinkConnectConnected) },
		"second factor": func(t *testing.T, f *linkReplaceFixture) {
			secret := f.bindTOTP(t, "alice", "alice-pw-123")
			f.set(t, same, LinkConnectMFARequired)
			f.requireUsable(t)
			f.code(t, secret)
		},
		"new route and second factor": func(t *testing.T, f *linkReplaceFixture) {
			secret := f.bindTOTP(t, "alice", "alice-pw-123")
			f.set(t, route, LinkConnectMFARequired)
			f.code(t, secret)
		},
		"session saved by the last start": func(t *testing.T, f *linkReplaceFixture) {
			f.instance.service.engine.resetSession()
			f.set(t, same, LinkConnectConnected)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLinkReplaceFixture(t)
			old := f.open(t)
			run(t, f)
			if live := f.open(t); len(old) != 1 || len(live) != 1 || live[0] == old[0] {
				t.Fatalf("sessions = %v, before %v", live, old)
			}
			f.requireUsable(t)
		})
	}
}

// A second factor that is still asked for belongs to one account. Signing in to another one leaves nothing of it.
func TestAnotherAccountTakesEffectAtOnce(t *testing.T) {
	ctx := context.Background()
	f := newLinkReplaceFixture(t)
	secret := f.bindTOTP(t, "alice", "alice-pw-123")
	f.createUser(t, "bob", "bob-pw-123")
	f.changePassword(t, "alice-pw-456")
	f.set(t, LinkPatch{Password: testPtr("alice-pw-456")}, LinkConnectMFARequired)
	alice := f.open(t)
	f.set(t, linkPatch(f.URL, "bob", "wrong"), "")
	if link, err := f.instance.service.LinkGet(ctx); err != nil || link.Username != "bob" || link.LastError == "" || f.instance.service.engine.hasSession() {
		t.Fatalf("link = %+v, %v", link, err)
	}
	if _, err := f.instance.service.LinkMFA(ctx, testTOTPCode(t, secret, time.Now())); err == nil {
		t.Fatal("the code of alice signed in")
	}
	f.set(t, linkPatch(f.URL, "bob", "bob-pw-123"), LinkConnectConnected)
	if status, err := f.instance.service.Status(ctx); err != nil || status.Username != "bob" || !status.LoggedIn {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if !slices.Equal(f.open(t), alice) {
		t.Fatal("the session of another account was ended")
	}
}

// The first thing after a start is a sign-in when no session is saved. A password that was refused before is not tried.
func TestStartWithARefusedPassword(t *testing.T) {
	ctx := context.Background()
	f := newLinkReplaceFixture(t)
	f.changePassword(t, "alice-pw-456")
	service := f.instance.service
	service.engine.resetSession()
	service.engine.clearPersistedSession(ctx)
	before := f.logins.Load()
	for range 3 {
		service.probeSavedLink(ctx)
		if status, err := service.Status(ctx); err != nil || !status.SignInAgain || status.LoggedIn || status.LastError == "" {
			t.Fatalf("status = %+v, %v", status, err)
		}
	}
	if tried := f.logins.Load() - before; tried != 1 {
		t.Fatalf("%d sign-ins", tried)
	}
	if value, _, err := f.instance.db.SettingGet(ctx, settingLink); err != nil || strings.Contains(value, "refused") || strings.Contains(value, "alice") {
		t.Fatalf("readable link: %q, %v", value, err)
	}
	f.set(t, LinkPatch{Password: testPtr("alice-pw-456")}, LinkConnectConnected)
	f.requireUsable(t)
}

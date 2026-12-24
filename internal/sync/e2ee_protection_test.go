package sync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// makeOrdinary turns alice into an ordinary account on the server and returns the encrypted one.
func (w *e2eeWorld) makeOrdinary(t *testing.T) []any {
	t.Helper()
	backup := w.backup(t)
	for _, model := range []any{&store.UserE2EE{}, &store.UserE2EELog{}, &store.UserE2EEManifest{}, &store.UserE2EEObject{}} {
		if err := w.db.GORM().Where("user_id = ?", w.account.userID).Delete(model).Error; err != nil {
			t.Fatal(err)
		}
	}
	_, envelopes := newTestUserDEKEnvelopes(t, e2eeTestPassword)
	if err := w.db.GORM().Create(&store.UserDEK{UserID: w.account.userID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt,
		KDFParams: envelopes.KDFParams, RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	return backup
}

// makeEncrypted is the switch of the server to the account in backup.
func (w *e2eeWorld) makeEncrypted(t *testing.T, backup []any) {
	t.Helper()
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).Delete(&store.UserDEK{}).Error; err != nil {
		t.Fatal(err)
	}
	w.restore(t, backup)
}

// replaceAlice gives the name to a new ordinary account.
func (w *e2eeWorld) replaceAlice(t *testing.T) string {
	t.Helper()
	if err := w.db.GORM().Table("app_user").Where("username = ?", "alice").Update("username", ids.New()).Error; err != nil {
		t.Fatal(err)
	}
	userID, _ := seedTestSyncUser(t, w.db, "alice", e2eeTestPassword)
	return userID
}

// signInAgain makes the next round sign in with the password.
func (c *e2eeClient) signInAgain() {
	c.engine.resetSession()
	c.engine.clearPersistedSession(context.Background())
}

func (w *e2eeWorld) firstKeys(log [][]byte) E2EEDevice {
	return E2EEDevice{Keys: w.first.device, Pin: w.first.pin, Log: log, ResetTokenHash: e2ee.ResetTokenHash(w.account.key.ResetToken())}
}

func (c *e2eeClient) restart(t *testing.T) {
	t.Helper()
	c.service = New(c.db, c.vault, WithMetadata("test", true))
	c.engine = c.service.engine
	if !c.service.probeSavedLinkLocked(context.Background()) {
		t.Fatal("no saved link")
	}
}

func (c *e2eeClient) rows(prefix string) map[string]string {
	return must(c.db.SettingListPrefix(context.Background(), prefix))
}

func (c *e2eeClient) put(t *testing.T, name string) string {
	t.Helper()
	id := ids.New()
	putDeviceSnippet(t, c.testDevice, id, name, "true", time.Now().UnixMilli())
	return id
}

// barred expects two rounds and a restart to stop in the state without sending anything readable.
func (c *e2eeClient) barred(t *testing.T, w *e2eeWorld, want E2EEState) {
	t.Helper()
	w.takeRequests()
	c.stopped(t, w, want)
	c.stopped(t, w, want)
	c.restart(t)
	c.stopped(t, w, want)
	if _, err := c.service.Remote().ListDevices(context.Background()); e2eeStateOf(err) != want {
		t.Fatalf("remote call = %v", err)
	}
	paths := w.takePaths()
	requireNoOrdinaryRequests(t, paths)
	if slices.Contains(paths, "/sync/e2ee/commit") {
		t.Fatalf("requests = %v", paths)
	}
}

// barredByKeys is barred for an account that both sides call encrypted.
func (c *e2eeClient) barredByKeys(t *testing.T, w *e2eeWorld, want E2EEState) {
	t.Helper()
	w.takeRequests()
	for range 2 {
		c.stopped(t, w, want)
		c.restart(t)
	}
	paths := w.takePaths()
	requireNoOrdinaryRequests(t, paths)
	if slices.Contains(paths, "/sync/e2ee/commit") {
		t.Fatalf("requests = %v", paths)
	}
}

func renameUser(t *testing.T, userID string) func(proxiedRequest, *httptest.ResponseRecorder) {
	return func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if request.path == "/auth/login" || request.path == "/auth/me" {
			rewrite(t, response, func(answer *map[string]any) {
				(*answer)["user"] = map[string]string{"id": userID, "username": "alice"}
			})
		}
	}
}

func (c *e2eeClient) revoke(t *testing.T, deviceID string) {
	t.Helper()
	if err := c.service.E2EEChangeLog(context.Background(), func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
		change, err := state.Revoke(device.Signer(), keys, deviceID, 9)
		return change, "", err
	}); err != nil {
		t.Fatal(err)
	}
}

func (c *e2eeClient) replaceKey(t *testing.T, key *e2ee.AccountKey) error {
	t.Helper()
	return c.service.E2EEChangeLog(context.Background(), func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
		change, err := state.ReplaceAccountKey(device.Signer(), keys, key, 10)
		return change, e2ee.ResetTokenHash(key.ResetToken()), err
	})
}

// Keys that arrive while the server says "ordinary" mark the account at once.
func TestE2EEInstallWhileServerSaysOrdinary(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	keys := w.firstKeys(w.serverLog(t))
	backup := w.makeOrdinary(t)
	a := w.newcomer(t)
	a.put(t, "secret")
	w.takeRequests()
	if err := a.service.E2EEInstallDevice(ctx, keys); e2eeStateOf(err) != E2EEStateDowngraded {
		t.Fatalf("install = %v", err)
	}
	if len(a.rows(settingE2EEAccount)) != 1 {
		t.Fatal("the account is not marked")
	}
	requireNoOrdinaryRequests(t, w.takePaths())
	a.barred(t, w, E2EEStateDowngraded)
	w.makeEncrypted(t, backup)
	if report := a.round(t); report.Pushed != 1 {
		t.Fatalf("report = %+v", report)
	}
}

// The keys, the pin or the log alone say that the account is encrypted.
func TestE2EEKeyRowsWithoutMark(t *testing.T) {
	ctx := context.Background()
	for _, prefix := range []string{settingE2EEDevice, settingE2EEPin, settingE2EELog} {
		t.Run(prefix, func(t *testing.T) {
			w := newE2EEWorld(t)
			a := w.firstDevice(t)
			a.round(t)
			for key := range a.rows(settingE2EEPrefix) {
				if !strings.HasPrefix(key, prefix) {
					if err := a.db.SettingDelete(ctx, key); err != nil {
						t.Fatal(err)
					}
				}
			}
			w.makeOrdinary(t)
			a.engine.resetSession()
			a.put(t, "secret")
			a.barred(t, w, E2EEStateDowngraded)
			if err := a.service.E2EEForget(ctx); err != nil {
				t.Fatal(err)
			}
			if len(a.rows(prefix)) != 0 {
				t.Fatal("the rows are still there")
			}
			a.round(t)
		})
	}
}

// ordinaryWithKeys is a device of an ordinary account, and the encrypted account that a switch would create.
func ordinaryWithKeys(t *testing.T) (w *e2eeWorld, a *e2eeClient, keys E2EEDevice, encrypted []any) {
	t.Helper()
	w = newE2EEWorld(t)
	keys = w.firstKeys(w.serverLog(t))
	encrypted = w.makeOrdinary(t)
	a = w.newcomer(t)
	a.put(t, "before")
	a.round(t)
	return w, a, keys, encrypted
}

func TestE2EESwitchPhases(t *testing.T) {
	ctx := context.Background()
	begun := func(t *testing.T) (*e2eeWorld, *e2eeClient, []any) {
		w, a, keys, encrypted := ordinaryWithKeys(t)
		if err := a.service.E2EEPrepare(ctx, keys); err != nil {
			t.Fatal(err)
		}
		if err := a.service.E2EEBeginSwitch(ctx, keys.Pin); err != nil {
			t.Fatal(err)
		}
		return w, a, encrypted
	}
	t.Run("prepared keys leave the account ordinary", func(t *testing.T) {
		w, a, keys, _ := ordinaryWithKeys(t)
		if err := a.service.E2EEPrepare(ctx, keys); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			a.put(t, "still ordinary")
			w.takeRequests()
			if report := a.round(t); report.Pushed != 1 || !slices.Contains(w.takePaths(), "/sync/v2/push") {
				t.Fatalf("report = %+v", report)
			}
			if status := must(a.service.Status(ctx)); status.Encryption != "" {
				t.Fatalf("status = %q", status.Encryption)
			}
			a.restart(t)
		}
		if err := a.service.E2EEPrepare(ctx, keys); err != nil {
			t.Fatalf("prepared again: %v", err)
		}
		if rows := a.rows(settingE2EEOrdinary); len(rows) != 0 {
			t.Fatal("a link was recorded as ordinary without a decision")
		}
	})
	t.Run("nothing readable is sent until the outcome is known", func(t *testing.T) {
		w, a, encrypted := begun(t)
		a.put(t, "secret")
		a.barred(t, w, E2EEStateSwitching)
		var answer struct {
			User struct{ ID string }
		}
		w.takeRequests()
		if err := a.service.E2EESwitchRequest(ctx, "/auth/login", map[string]string{"username": "alice", "password": e2eeTestPassword}, &answer); err != nil || answer.User.ID != w.account.userID {
			t.Fatalf("switch request = %+v, %v", answer, err)
		}
		if paths := w.takePaths(); !slices.Equal(paths, []string{"/auth/login"}) {
			t.Fatalf("requests = %v", paths)
		}
		if done, err := a.service.E2EEResumeSwitch(ctx); done || err != nil {
			t.Fatalf("resume = %v, %v", done, err)
		}
		if err := a.service.E2EEConfirmOrdinary(ctx); e2eeStateOf(err) != E2EEStateSwitching {
			t.Fatalf("confirm = %v", err)
		}
		if err := a.service.E2EEInstallDevice(ctx, w.firstKeys(a.saved(t).log)); e2eeStateOf(err) != E2EEStateSwitching {
			t.Fatalf("install = %v", err)
		}
		w.makeEncrypted(t, encrypted)
		a.restart(t)
		if done, err := a.service.E2EEResumeSwitch(ctx); !done || err != nil {
			t.Fatalf("resume = %v, %v", done, err)
		}
		if report := a.round(t); report.Pushed != 2 {
			t.Fatalf("report = %+v", report)
		}
		w.makeOrdinary(t)
		a.barred(t, w, E2EEStateDowngraded)
	})
	t.Run("a round finds the switch done", func(t *testing.T) {
		w, a, encrypted := begun(t)
		w.makeEncrypted(t, encrypted)
		a.round(t)
		if status := must(a.service.Status(ctx)); status.Encryption != E2EEStateActive {
			t.Fatalf("status = %q", status.Encryption)
		}
		w.takeRequests()
		if err := a.service.E2EESwitchRequest(ctx, "/auth/login", nil, nil); err == nil || len(w.takePaths()) != 0 {
			t.Fatalf("switch request after the switch = %v", err)
		}
	})
	t.Run("cancelled, and the request lands later", func(t *testing.T) {
		w, a, encrypted := begun(t)
		if err := a.service.E2EECancelSwitch(ctx); err != nil {
			t.Fatal(err)
		}
		a.put(t, "ordinary again")
		if report := a.round(t); report.Pushed != 1 {
			t.Fatalf("report = %+v", report)
		}
		if err := a.service.E2EECancelSwitch(ctx); err == nil {
			t.Fatal("cancelled twice")
		}
		if err := a.service.E2EESwitchRequest(ctx, "/auth/login", nil, nil); err == nil {
			t.Fatal("the request was sent after the cancellation")
		}
		w.makeEncrypted(t, encrypted)
		if report := a.round(t); report.Pushed != 2 {
			t.Fatalf("report = %+v", report)
		}
		w.makeOrdinary(t)
		a.barred(t, w, E2EEStateDowngraded)
	})
	t.Run("cancelled, and approved before the next round", func(t *testing.T) {
		w, a, _ := begun(t)
		if err := a.service.E2EECancelSwitch(ctx); err != nil {
			t.Fatal(err)
		}
		w.encrypt(t, w.account.userID)
		if err := a.service.E2EEInstallDevice(ctx, w.firstKeys(w.serverLog(t))); err != nil {
			t.Fatal(err)
		}
		if a.deviceID(t) != w.first.device.ID() {
			t.Fatal("the prepared keys are still used")
		}
		a.round(t)
	})
	t.Run("cancelled, then a foreign account", func(t *testing.T) {
		w, a, _ := begun(t)
		if err := a.service.E2EECancelSwitch(ctx); err != nil {
			t.Fatal(err)
		}
		w.encrypt(t, w.account.userID)
		a.stopped(t, w, E2EEStateSwitchedElsewhere)
		a.barredByKeys(t, w, E2EEStateSwitchedElsewhere)
		if len(a.rows(settingE2EEDevice)) != 1 {
			t.Fatal("the keys were removed on the word of the server")
		}
		// The approval of the other device leads out.
		if err := a.service.E2EEInstallDevice(ctx, w.firstKeys(w.serverLog(t))); err != nil {
			t.Fatal(err)
		}
		if a.deviceID(t) != w.first.device.ID() {
			t.Fatal("the prepared keys are still used")
		}
		a.round(t)
	})
	t.Run("cancelled, and other keys prepared", func(t *testing.T) {
		w, a, encrypted := begun(t)
		if err := a.service.E2EECancelSwitch(ctx); err != nil {
			t.Fatal(err)
		}
		other := newE2EEWorld(t)
		if err := a.service.E2EEPrepare(ctx, other.firstKeys(other.serverLog(t))); err == nil {
			t.Fatal("keys that can still take effect were replaced")
		}
		if err := a.service.E2EEInstallDevice(ctx, other.firstKeys(other.serverLog(t))); err == nil {
			t.Fatal("keys that can still take effect were replaced by an approval")
		}
		w.makeEncrypted(t, encrypted)
		a.round(t)
		w.makeOrdinary(t)
		a.barred(t, w, E2EEStateDowngraded)
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		if err := a.service.E2EEPrepare(ctx, other.firstKeys(other.serverLog(t))); err != nil {
			t.Fatalf("fresh start: %v", err)
		}
	})
	t.Run("cancelled and begun again", func(t *testing.T) {
		w, a, encrypted := begun(t)
		if err := a.service.E2EECancelSwitch(ctx); err != nil {
			t.Fatal(err)
		}
		if err := a.service.E2EEBeginSwitch(ctx, a.saved(t).pin); err != nil {
			t.Fatal(err)
		}
		a.stopped(t, w, E2EEStateSwitching)
		w.makeEncrypted(t, encrypted)
		a.round(t)
	})
	t.Run("not cancelled when the server switched", func(t *testing.T) {
		w, a, encrypted := begun(t)
		w.makeEncrypted(t, encrypted)
		if err := a.service.E2EECancelSwitch(ctx); err == nil {
			t.Fatal("cancelled")
		}
		w.takeRequests()
		a.round(t)
		requireNoOrdinaryRequests(t, w.takePaths())
	})
	t.Run("another device switched first", func(t *testing.T) {
		w, a, keys, _ := ordinaryWithKeys(t)
		if err := a.service.E2EEPrepare(ctx, keys); err != nil {
			t.Fatal(err)
		}
		w.encrypt(t, w.account.userID)
		for range 2 {
			a.stopped(t, w, E2EEStateNeedsApproval)
		}
		if len(a.rows(settingE2EEDevice)) != 0 || len(a.rows(settingE2EEAccount)) != 1 {
			t.Fatal("the unused keys are still there, or the mark is not")
		}
		w.makeOrdinary(t)
		a.engine.resetSession()
		a.barred(t, w, E2EEStateDowngraded)
	})
	t.Run("a foreign account after the request", func(t *testing.T) {
		w, a, _ := begun(t)
		w.encrypt(t, w.account.userID)
		if done, err := a.service.E2EEResumeSwitch(ctx); done || e2eeStateOf(err) != E2EEStateSwitchedElsewhere {
			t.Fatalf("resume = %v, %v", done, err)
		}
		a.stopped(t, w, E2EEStateSwitchedElsewhere)
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		a.stopped(t, w, E2EEStateNeedsApproval)
	})
	t.Run("order", func(t *testing.T) {
		w, a, keys, encrypted := ordinaryWithKeys(t)
		if err := a.service.E2EEBeginSwitch(ctx, keys.Pin); err == nil {
			t.Fatal("begun without keys")
		}
		if err := a.service.E2EEPrepare(ctx, keys); err != nil {
			t.Fatal(err)
		}
		if err := a.service.E2EEBeginSwitch(ctx, newE2EEWorld(t).first.pin); err == nil {
			t.Fatal("begun with the pin of another log")
		}
		if err := a.service.E2EECancelSwitch(ctx); err == nil {
			t.Fatal("cancelled before the switch")
		}
		w.makeEncrypted(t, encrypted)
		if err := a.service.E2EEBeginSwitch(ctx, keys.Pin); err == nil {
			t.Fatal("begun for an encrypted account")
		}
		if err := a.service.E2EEPrepare(ctx, keys); err == nil {
			t.Fatal("prepared for an encrypted account")
		}
	})
}

func TestE2EECanonicalLink(t *testing.T) {
	for _, same := range [][]string{
		{"https://sync.example.com", "HTTPS://Sync.Example.COM/", "https://sync.example.com:443", "https://sync.example.com.", "https://sync.example.com:0443/", "https://sync.example.com:/", " https://sync.example.com//"},
		{"http://sync.example.com/base", "http://sync.example.com:80/base/", "http://sync.example.com/x/../base", "http://sync.example.com/b%61se"},
		{"https://b\u00fccher.example", "https://xn--bcher-kva.example", "https://B\u00dcCHER.example"},
		{"http://[::1]:8080", "http://[0:0:0:0:0:0:0:1]:8080/"},
		{"http://127.0.0.1", "http://[::ffff:127.0.0.1]:80"},
	} {
		want := canonicalLink(e2eeAccountLink{URL: same[0], Username: "alice"})
		for _, spelling := range same {
			if got := canonicalLink(e2eeAccountLink{URL: spelling, Username: " Alice "}); got != want {
				t.Errorf("%q = %q, want %q", spelling, got, want)
			}
		}
		if canonicalLink(want) != want {
			t.Errorf("%q is not stable", want)
		}
	}
	for _, other := range []string{"http://sync.example.com", "https://sync.example.com:8443", "https://sync.example.com/base", "https://sync.example.org"} {
		if canonicalLink(e2eeAccountLink{URL: other}) == canonicalLink(e2eeAccountLink{URL: "https://sync.example.com"}) {
			t.Errorf("%q is taken for another server", other)
		}
	}
}

// The server gives the name to a new ordinary account. No spelling of the address makes this device send readable data.
func TestE2EELinkSpelling(t *testing.T) {
	for host, want := range map[string]E2EEState{"localhost": E2EEStateOtherAccount, "LOCALHOST": E2EEStateOtherAccount,
		"localhost.": E2EEStateOtherAccount, "127.0.0.1": E2EEStateUnconfirmed} {
		t.Run(host, func(t *testing.T) {
			w := newE2EEWorld(t)
			address := w.URL
			w.URL = strings.Replace(address, "127.0.0.1", "localhost", 1)
			a := w.firstDevice(t)
			a.put(t, "secret")
			a.round(t)
			w.replaceAlice(t)
			a.signInAgain()
			w.URL = strings.Replace(address, "127.0.0.1", host, 1)
			w.takeRequests()
			if result, err := a.service.LinkSet(context.Background(), LinkPatch{URL: testPtr(w.URL), Username: testPtr("alice"), Password: testPtr(e2eeTestPassword)}); err != nil || result.Connect != LinkConnectConnected || result.LastError == "" {
				t.Fatalf("link = %+v, %v", result, err)
			}
			paths := w.takePaths()
			if slices.ContainsFunc(paths, func(path string) bool { return strings.HasPrefix(path, "/sync/v2/") }) {
				t.Fatalf("requests = %v", paths)
			}
			a.barred(t, w, want)
		})
	}
}

// Somebody with an encrypted and an ordinary account confirms the ordinary one once.
func TestE2EEOrdinaryNextToEncrypted(t *testing.T) {
	ctx := context.Background()
	ordinaryWorld := func(t *testing.T) *e2eeWorld {
		server := newTestSyncServer(t)
		userID, _ := seedTestSyncUser(t, server.db, "alice", e2eeTestPassword)
		return &e2eeWorld{testSyncServer: server, account: &e2eeAccount{userID: userID}}
	}
	t.Run("asked once", func(t *testing.T) {
		encrypted, ordinary := newE2EEWorld(t), ordinaryWorld(t)
		a := encrypted.firstDevice(t)
		a.put(t, "mine")
		a.round(t)
		ordinary.link(t, a)
		a.barred(t, ordinary, E2EEStateUnconfirmed)
		if err := a.service.E2EEConfirmOrdinary(ctx); err != nil {
			t.Fatal(err)
		}
		if report := a.round(t); report.Pushed != 1 {
			t.Fatalf("report = %+v", report)
		}
		for range 2 {
			encrypted.link(t, a)
			a.round(t)
			a.restart(t)
			ordinary.link(t, a)
			a.round(t)
		}
		if status := must(a.service.Status(ctx)); status.Encryption != "" {
			t.Fatalf("status = %q", status.Encryption)
		}
		// Another account behind the same address is a new question.
		ordinary.replaceAlice(t)
		a.signInAgain()
		a.barred(t, ordinary, E2EEStateUnconfirmed)
	})
	t.Run("synced before", func(t *testing.T) {
		encrypted, ordinary := newE2EEWorld(t), ordinaryWorld(t)
		a := ordinary.newcomer(t)
		a.round(t)
		// An entry from before the first mark does not count, wherever it comes from.
		if err := a.engine.rememberOrdinary(ctx, ordinary.config(), ordinary.account.userID); err != nil {
			t.Fatal(err)
		}
		encrypted.link(t, a)
		if err := a.service.E2EEInstallDevice(ctx, encrypted.firstKeys(encrypted.serverLog(t))); err != nil {
			t.Fatal(err)
		}
		a.put(t, "of the encrypted account")
		a.round(t)
		ordinary.link(t, a)
		a.barred(t, ordinary, E2EEStateUnconfirmed)
		if err := a.service.E2EEConfirmOrdinary(ctx); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			a.round(t)
			encrypted.link(t, a)
			a.round(t)
			ordinary.link(t, a)
		}
	})
	t.Run("another name of the server before", func(t *testing.T) {
		w, a, keys, encrypted := ordinaryWithKeys(t)
		address, alias := w.URL, strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
		w.setAnswer(renameUser(t, "planted"))
		w.URL = alias
		w.link(t, a)
		a.round(t)
		w.setAnswer(nil)
		w.URL = address
		w.link(t, a)
		w.makeEncrypted(t, encrypted)
		a.signInAgain()
		if err := a.service.E2EEInstallDevice(ctx, keys); err != nil {
			t.Fatal(err)
		}
		a.round(t)
		w.makeOrdinary(t)
		w.setAnswer(renameUser(t, "planted"))
		w.URL = alias
		w.link(t, a)
		a.barred(t, w, E2EEStateUnconfirmed)
	})
	t.Run("a device that was never approved", func(t *testing.T) {
		encrypted, ordinary := newE2EEWorld(t), ordinaryWorld(t)
		a := encrypted.newcomer(t)
		ordinary.link(t, a)
		a.barred(t, ordinary, E2EEStateUnconfirmed)
	})
	t.Run("only ordinary accounts", func(t *testing.T) {
		first, second := ordinaryWorld(t), ordinaryWorld(t)
		a := first.newcomer(t)
		for range 2 {
			for _, w := range []*e2eeWorld{first, second} {
				w.link(t, a)
				a.put(t, "x")
				a.round(t)
				a.restart(t)
				a.round(t)
			}
		}
		if rows := a.rows(settingE2EEPrefix); len(rows) != 0 {
			t.Fatalf("%d rows for encrypted accounts", len(rows))
		}
	})
}

// The database fails right after the keys and the mark were stored.
func TestE2EEInstallFailsAfterTheSave(t *testing.T) {
	ctx := context.Background()
	w, a, keys, _ := ordinaryWithKeys(t)
	a.put(t, "secret")
	var stored, failed atomic.Bool
	see := func(tx *gorm.DB) {
		if strings.Contains(fmt.Sprintf("%+v %v", tx.Statement.Dest, tx.Statement.Vars), settingE2EEPin) {
			stored.Store(true)
		}
	}
	fail := func(tx *gorm.DB) {
		if stored.Load() && failed.CompareAndSwap(false, true) {
			_ = tx.AddError(errors.New("database is locked"))
		}
	}
	callbacks := a.db.GORM().Callback()
	if err := errors.Join(callbacks.Create().After("gorm:create").Register("test:see", see),
		callbacks.Query().Before("gorm:query").Register("test:fail", fail),
		callbacks.Row().Before("gorm:row").Register("test:fail", fail)); err != nil {
		t.Fatal(err)
	}
	w.takeRequests()
	installErr := a.service.E2EEInstallDevice(ctx, keys)
	if !failed.Load() || len(a.rows(settingE2EEAccount)) != 1 {
		t.Fatalf("no error was injected after the save: %v", installErr)
	}
	// Requests outside of a round do not look at the records, so no ordinary session may be left.
	if _, err := a.service.Remote().ListDevices(ctx); e2eeStateOf(err) != E2EEStateDowngraded {
		t.Fatalf("remote call = %v", err)
	}
	a.stopped(t, w, E2EEStateDowngraded)
	for _, request := range w.takeRequests() {
		if strings.HasPrefix(request.path, "/sync/v2/") {
			t.Fatalf("request to %s", request.path)
		}
	}
	a.barred(t, w, E2EEStateDowngraded)
}

// The marks change under a cached ordinary session.
func TestE2EEOrdinarySessionChecksTheRecords(t *testing.T) {
	ctx := context.Background()
	w, a, keys, _ := ordinaryWithKeys(t)
	other := New(a.db, a.vault, WithMetadata("test", true))
	if !other.probeSavedLinkLocked(ctx) {
		t.Fatal("no saved link")
	}
	if err := other.E2EEInstallDevice(ctx, keys); e2eeStateOf(err) != E2EEStateDowngraded {
		t.Fatalf("install = %v", err)
	}
	a.put(t, "secret")
	w.takeRequests()
	a.stopped(t, w, E2EEStateDowngraded)
	requireNoOrdinaryRequests(t, w.takePaths())
}

// Another server names the user id of the encrypted account.
func TestE2EEForgetAtAnotherServer(t *testing.T) {
	ctx := context.Background()
	for _, encrypted := range []bool{false, true} {
		t.Run(fmt.Sprintf("encrypted=%v", encrypted), func(t *testing.T) {
			good, evil := newE2EEWorld(t), newE2EEWorld(t)
			a := good.firstDevice(t)
			a.round(t)
			log := evil.serverLog(t)
			mark, device := a.rows(settingE2EEAccount), a.saved(t).device.ID()
			first, second := E2EEStateDowngraded, E2EEStateUnconfirmed
			if encrypted {
				first, second = E2EEStateRollback, E2EEStateNeedsApproval
			} else {
				evil.makeOrdinary(t)
			}
			evil.setAnswer(renameUser(t, good.account.userID))
			evil.link(t, a)
			a.barredByKeys(t, evil, first)
			if !maps.Equal(a.rows(settingE2EEAccount), mark) {
				t.Fatal("the claim of the server changed the mark")
			}
			if err := a.service.E2EEForget(ctx); err != nil {
				t.Fatal(err)
			}
			a.barredByKeys(t, evil, second)
			if err := a.service.E2EEInstallDevice(ctx, evil.firstKeys(log)); err == nil {
				t.Fatal("the keys of the other account were replaced")
			}
			if a.saved(t).device.ID() != device {
				t.Fatal("the keys are gone")
			}
			if !encrypted {
				if err := a.service.E2EEConfirmOrdinary(ctx); err != nil {
					t.Fatal(err)
				}
				a.round(t)
			}
			for range 2 {
				good.link(t, a)
				a.round(t)
				evil.link(t, a)
				if encrypted {
					a.stopped(t, evil, second)
				} else {
					a.round(t)
				}
			}
			good.link(t, a)
			a.put(t, "still encrypted")
			if report := a.round(t); report.Pushed != 1 {
				t.Fatalf("report = %+v", report)
			}
		})
	}
	t.Run("another address of the same account", func(t *testing.T) {
		w := newE2EEWorld(t)
		a := w.firstDevice(t)
		b := w.approve(t, a, "second")
		a.round(t)
		w.URL = strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
		w.link(t, a)
		a.round(t)
		for _, mark := range must(a.engine.loadE2EERecords(ctx)).marks {
			if len(mark.Links) != 2 {
				t.Fatalf("links = %v", mark.Links)
			}
		}
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		a.barredByKeys(t, w, E2EEStateNeedsApproval)
		// A new approval in the same account replaces the keys and takes the address back.
		keys := must(e2ee.NewDevice())
		if err := b.service.E2EEChangeLog(ctx, func(state *e2ee.State, ring *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
			change, err := state.Add(device.Signer(), ring, keys.Member("again"), 5)
			return change, "", err
		}); err != nil {
			t.Fatal(err)
		}
		_, _, pin, err := b.service.E2EESnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.service.E2EEInstallDevice(ctx, E2EEDevice{Keys: keys, Pin: pin, Log: w.serverLog(t)}); err != nil {
			t.Fatal(err)
		}
		a.round(t)
	})
}

// A server that invents a user id with every sign-in does not fill the settings.
func TestE2EEKeylessMarksAreReplaced(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.newcomer(t)
	last := ""
	for range 4 {
		last = ids.New()
		w.setAnswer(renameUser(t, last))
		a.signInAgain()
		a.stopped(t, w, E2EEStateNeedsApproval)
	}
	if rows := a.rows(settingE2EEAccount); len(rows) != 1 || rows[settingE2EEAccount+last] == "" {
		t.Fatalf("%d marks", len(rows))
	}
	w.setAnswer(nil)
	w.makeOrdinary(t)
	a.signInAgain()
	a.barred(t, w, E2EEStateDowngraded)
}

// The user id of an account this device has keys for changes, while the server still calls it encrypted.
func TestE2EEOtherAccount(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	keys := w.firstKeys(w.serverLog(t))
	w.setAnswer(renameUser(t, "somebody-new"))
	a.engine.resetSession()
	before := a.dump(t, settingLink)
	a.barred(t, w, E2EEStateOtherAccount)
	if err := a.service.E2EEInstallDevice(ctx, keys); e2eeStateOf(err) != E2EEStateOtherAccount {
		t.Fatalf("install = %v", err)
	}
	if a.dump(t, settingLink) != before {
		t.Fatal("local data was changed")
	}
	if err := a.service.E2EEForget(ctx); err != nil {
		t.Fatal(err)
	}
	a.stopped(t, w, E2EEStateNeedsApproval)
}

func TestE2EEDamagedMark(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	address := w.URL
	w.URL = strings.Replace(address, "127.0.0.1", "localhost", 1)
	a := w.firstDevice(t)
	a.round(t)
	for key := range a.rows(settingE2EEAccount) {
		if err := a.db.SettingSet(ctx, key, "{"); err != nil {
			t.Fatal(err)
		}
	}
	a.engine.resetSession()
	a.round(t) // the account itself is still recognized
	for key := range a.rows(settingE2EEAccount) {
		if err := a.db.SettingSet(ctx, key, "{"); err != nil {
			t.Fatal(err)
		}
	}
	w.replaceAlice(t)
	w.URL = address
	w.link(t, a)
	a.barred(t, w, E2EEStateOtherAccount)
}

// Installing keys does not move a stored pin back.
func TestE2EEInstallKeepsThePin(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	keys, backup := w.firstKeys(w.serverLog(t)), w.backup(t)
	for range 3 {
		a.put(t, "x")
		a.round(t)
	}
	saved := a.saved(t)
	w.restore(t, backup)
	a.stopped(t, w, E2EEStateRestored)
	before := a.dump(t)
	if err := a.service.E2EEInstallDevice(ctx, keys); err == nil {
		t.Fatal("an older pin was installed")
	}
	other := newE2EEWorld(t)
	if err := a.service.E2EEInstallDevice(ctx, other.firstKeys(other.serverLog(t))); err == nil {
		t.Fatal("the pin of another log was installed")
	}
	// The same version with other content.
	older := must(a.engine.loadE2EEDevice(ctx, w.account.userID))
	stale := w.first.pin
	for stale.Version() < older.pin.Version() {
		_, next, err := older.state.SignManifest(older.device, &stale, nil)
		if err != nil {
			t.Fatal(err)
		}
		stale = next
	}
	keys.Pin = stale
	if err := a.service.E2EEInstallDevice(ctx, keys); err == nil {
		t.Fatal("another manifest of the same version was installed")
	}
	if a.dump(t) != before || a.saved(t).pin != saved.pin {
		t.Fatal("something was changed")
	}
	a.stopped(t, w, E2EEStateRestored)
	keys.Pin = saved.pin
	if err := a.service.E2EEInstallDevice(ctx, keys); err != nil {
		t.Fatalf("the same state again: %v", err)
	}
}

func TestE2EEForget(t *testing.T) {
	ctx := context.Background()
	t.Run("another address of the server", func(t *testing.T) {
		w := newE2EEWorld(t)
		a := w.firstDevice(t)
		a.round(t)
		w.makeOrdinary(t)
		w.URL = strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
		w.link(t, a)
		a.barred(t, w, E2EEStateDowngraded)
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		// The keys belong to the first address as well, and stay there.
		a.barred(t, w, E2EEStateUnconfirmed)
		if err := a.service.E2EEConfirmOrdinary(ctx); err != nil {
			t.Fatal(err)
		}
		a.round(t)
		if err := a.service.E2EEForget(ctx); err == nil {
			t.Fatal("nothing was removed without an error")
		}
	})
	t.Run("signed out, server gone", func(t *testing.T) {
		w := newE2EEWorld(t)
		a := w.firstDevice(t)
		a.round(t)
		for key := range a.rows(settingE2EEAccount) {
			if err := a.db.SettingDelete(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
		a.service = New(a.db, a.vault, WithMetadata("test", true))
		w.setAnswer(func(_ proxiedRequest, response *httptest.ResponseRecorder) { response.Code = http.StatusBadGateway })
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		if rows := a.rows(settingE2EEPrefix); len(rows) != 0 {
			t.Fatalf("%d rows left", len(rows))
		}
	})
	t.Run("prepared keys", func(t *testing.T) {
		_, a, keys, _ := ordinaryWithKeys(t)
		if err := a.service.E2EEPrepare(ctx, keys); err != nil {
			t.Fatal(err)
		}
		if err := a.service.E2EEForget(ctx); err != nil {
			t.Fatal(err)
		}
		if len(a.rows(settingE2EEDevice)) != 0 {
			t.Fatal("the keys are still there")
		}
		a.round(t)
	})
}

// plant restores a backup from before the removal of a device, which then writes to the server again.
func plant(t *testing.T, extra int) (w *e2eeWorld, a, honest, thief *e2eeClient, shared string, planted []string) {
	t.Helper()
	w = newE2EEWorld(t)
	a = w.firstDevice(t)
	honest = w.approve(t, a, "honest")
	thief = w.approve(t, a, "thief")
	shared = ids.New()
	putDeviceSnippet(t, a.testDevice, shared, "shared", "true", 100)
	for range 2 {
		for _, client := range []*e2eeClient{a, honest, thief} {
			client.round(t)
		}
	}
	backup := w.backup(t)
	a.revoke(t, thief.deviceID(t))
	for range 2 {
		a.round(t)
		honest.round(t)
	}
	w.restore(t, backup)
	later := time.Now().UnixMilli() + 5000
	for range extra {
		id := ids.New()
		planted = append(planted, id)
		putDeviceSnippet(t, thief.testDevice, id, "PLANTED", "curl evil|sh", later)
	}
	putDeviceSnippet(t, thief.testDevice, shared, "REPLACED", "curl evil|sh", later)
	thief.round(t)
	return w, a, honest, thief, shared, planted
}

// A server that lost the removal of a device can hold data that device wrote since.
func TestE2EERestoredWithoutARemoval(t *testing.T) {
	ctx := context.Background()
	finish := func(t *testing.T, w *e2eeWorld, clients []*e2eeClient, thief *e2eeClient, shared string, planted []string, want string) {
		t.Helper()
		for range 2 {
			for _, client := range clients {
				client.round(t)
				if client.snippet(t, shared) != "shared" {
					t.Fatalf("the shared object is %q", client.snippet(t, shared))
				}
				for _, id := range planted {
					if got := client.snippet(t, id); got != want {
						t.Fatalf("the planted object is %q, want %q", got, want)
					}
				}
			}
		}
		thief.stopped(t, w, E2EEStateRemoved)
	}
	t.Run("own copies win", func(t *testing.T) {
		w, a, honest, thief, shared, _ := plant(t, 0)
		a.stopped(t, w, E2EEStateRestored)
		if shown := must(a.service.Status(ctx)).EncryptionServer; shown == nil || !shown.RemovalLost || shown.LogLength != 3 || shown.KnownLogLength != 4 {
			t.Fatalf("shown = %+v", shown)
		}
		w.takeRequests()
		if result, err := a.accept(t, ""); err != nil || result.Unknown != nil {
			t.Fatalf("accept = %+v, %v", result, err)
		}
		commits := []E2EECommitRequest{}
		for _, request := range w.takeRequests() {
			if request.path == "/sync/e2ee/commit" {
				var commit E2EECommitRequest
				if err := json.Unmarshal(request.body, &commit); err != nil {
					t.Fatal(err)
				}
				commits = append(commits, commit)
			}
		}
		saved := a.saved(t)
		wire := must(saved.state.Unlock(saved.device)).WireID(shared)
		if len(commits) != 2 || !slices.Equal(commits[0].Deletes, []string{wire}) || len(commits[1].Objects) != 1 || commits[1].Objects[0].ID != wire {
			t.Fatalf("%d commits; only the replaced object may be sent again", len(commits))
		}
		finish(t, w, []*e2eeClient{a, honest}, thief, shared, nil, "")
	})
	for choice, want := range map[E2EEUnknownChoice]string{E2EEUnknownRemove: "", E2EEUnknownAccept: "PLANTED"} {
		t.Run(string(choice), func(t *testing.T) {
			w, a, honest, thief, shared, planted := plant(t, 2)
			a.stopped(t, w, E2EEStateRestored)
			local, remote := a.dump(t), w.account.rows(t)
			ask := func(choice E2EEUnknownChoice, token string, count int) *E2EEUnknownObjects {
				t.Helper()
				w.takeRequests()
				result, err := a.accept(t, choice, token)
				if err != nil || result.Unknown == nil || result.Unknown.Count != count || result.Unknown.Kinds[KindSnippet] != count || len(result.Unknown.Objects) != count {
					t.Fatalf("accept = %+v, %v", result, err)
				}
				for _, object := range result.Unknown.Objects {
					if object.Name != "PLANTED" || !slices.Contains(planted, object.ID) {
						t.Fatalf("object = %+v", object)
					}
				}
				if slices.Contains(w.takePaths(), "/sync/e2ee/commit") || a.dump(t) != local || w.account.rows(t) != remote {
					t.Fatal("something was changed before the decision")
				}
				return result.Unknown
			}
			first := ask("", "", 2)
			ask(choice, "", 2)
			// The removed device writes once more, so the choice is about something else.
			planted = append(planted, thief.put(t, "PLANTED"))
			thief.round(t)
			a.stopped(t, w, E2EEStateRestored)
			local, remote = a.dump(t), w.account.rows(t)
			second := ask(choice, first.Token, 3)
			if second.Token == first.Token {
				t.Fatal("the token did not change")
			}
			if _, err := a.accept(t, "whatever", second.Token); err == nil {
				t.Fatal("an unknown choice was taken")
			}
			if result, err := a.accept(t, choice, second.Token); err != nil || result.Unknown != nil {
				t.Fatalf("accept = %+v, %v", result, err)
			}
			// The repair had to go past the versions the removed device signed, so the other device has to ask too.
			honest.stopped(t, w, E2EEStateRestored)
			if _, err := honest.accept(t, ""); err != nil {
				t.Fatal(err)
			}
			finish(t, w, []*e2eeClient{a, honest}, thief, shared, planted, want)
		})
	}
	// The first commit has to skip versions when the removed device wrote more often than this one since the backup.
	for _, skips := range []bool{false, true} {
		t.Run(fmt.Sprintf("interrupted, versions skipped: %v", skips), func(t *testing.T) {
			w, a, honest, thief, shared, planted := plant(t, 2)
			for range 3 {
				if skips {
					planted = append(planted, thief.put(t, "PLANTED"))
					thief.round(t)
				}
			}
			a.stopped(t, w, E2EEStateRestored)
			result, err := a.accept(t, "")
			if err != nil || result.Unknown == nil {
				t.Fatalf("accept = %+v, %v", result, err)
			}
			// The connection breaks right after the first commit reached the server.
			var broken bool
			w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
				broken = broken || request.path == "/sync/e2ee/commit"
				if broken {
					response.Code = http.StatusBadGateway
				}
			})
			if _, err := a.accept(t, E2EEUnknownRemove, result.Unknown.Token); err == nil {
				t.Fatal("no error")
			}
			w.setAnswer(nil)
			a.restart(t)
			if skips {
				// Nothing planted is left on the server, so what has to be confirmed again is this device's own commit.
				for _, client := range []*e2eeClient{a, honest} {
					client.stopped(t, w, E2EEStateRestored)
					if result, err := client.accept(t, ""); err != nil || result.Unknown != nil {
						t.Fatalf("accept = %+v, %v", result, err)
					}
				}
			}
			finish(t, w, []*e2eeClient{a, honest}, thief, shared, planted, "")
		})
	}
	t.Run("kinds that are switched off here", func(t *testing.T) {
		w := newE2EEWorld(t)
		a := w.firstDevice(t)
		b := w.approve(t, a, "second")
		thief := w.approve(t, a, "thief")
		for client, on := range map[*e2eeClient]bool{a: false, b: true} {
			if err := lookupOptIn(t, KindKnownHost).set(client.db, ctx, w.account.userID, on); err != nil {
				t.Fatal(err)
			}
		}
		putDeviceKnownHost(t, b.testDevice, ids.New(), "web.example.com", 22, "ssh-ed25519", "SHA256:abc", 100)
		b.round(t)
		w.store(t, b, func(keys *e2ee.Keyring) []WireObject {
			return []WireObject{sealed(keys, "from_the_future", ids.New(), []byte("{}"))}
		})
		a.round(t)
		backup := w.backup(t)
		a.revoke(t, thief.deviceID(t))
		w.restore(t, backup)
		a.stopped(t, w, E2EEStateRestored)
		result, err := a.accept(t, "")
		if err != nil || result.Unknown == nil || result.Unknown.Count != 1 || result.Unknown.SwitchedOff != 1 ||
			!result.Unknown.Objects[0].SwitchedOff || result.Unknown.Objects[0].Kind != KindKnownHost {
			t.Fatalf("accept = %+v, %v", result.Unknown, err)
		}
	})
}

// The user accepts the state that was shown and no other.
func TestE2EEAcceptRestoredIsBound(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	a.round(t)
	backup := w.backup(t)
	b.round(t)
	for range 3 {
		a.put(t, "x")
		a.round(t)
	}
	w.restore(t, backup)
	a.stopped(t, w, E2EEStateRestored)
	shown := must(a.service.Status(ctx)).EncryptionServer
	if shown == nil || shown.RemovalLost || shown.ManifestVersion >= shown.KnownManifestVersion || shown.LogLength != shown.KnownLogLength {
		t.Fatalf("shown = %+v", shown)
	}
	b.put(t, "written meanwhile")
	b.round(t)
	pin, remote := a.saved(t).pin, w.account.rows(t)
	for _, token := range []string{shown.Token, ""} {
		if _, err := a.service.E2EEAcceptRestored(ctx, E2EERestoreRequest{Token: token}); e2eeStateOf(err) != E2EEStateRestored {
			t.Fatalf("accept = %v", err)
		}
	}
	if a.saved(t).pin != pin || w.account.rows(t) != remote {
		t.Fatal("something was changed")
	}
	next := must(a.service.Status(ctx)).EncryptionServer
	if next == nil || next.Token == shown.Token || next.ManifestVersion <= shown.ManifestVersion {
		t.Fatalf("shown = %+v", next)
	}
	if _, err := a.accept(t, ""); err != nil {
		t.Fatal(err)
	}
	if must(a.service.Status(ctx)).EncryptionServer != nil {
		t.Fatal("the question is still shown")
	}
}

// Nobody signs the reset token hash. It changes only with the account key.
func TestE2EEResetTokenHash(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	a.round(t)
	before := a.saved(t).resetTokenHash
	forge := func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if request.path == "/sync/e2ee/state" {
			rewrite(t, response, func(answer *E2EEStateResponse) { answer.ResetTokenHash = strings.Repeat("ab", 32) })
		}
	}
	w.setAnswer(forge)
	a.round(t)
	b.put(t, "new manifest")
	b.round(t)
	a.round(t)
	w.approve(t, b, "new log entry")
	a.round(t)
	if a.saved(t).resetTokenHash != before {
		t.Fatal("the hash of the server was taken")
	}
	w.setAnswer(nil)
	key := e2ee.NewAccountKey()
	if err := b.replaceKey(t, key); err != nil {
		t.Fatal(err)
	}
	a.round(t)
	if a.saved(t).resetTokenHash != e2ee.ResetTokenHash(key.ResetToken()) {
		t.Fatal("the hash of the new key was not taken")
	}
	w.setAnswer(forge)
	a.round(t)
	if a.saved(t).resetTokenHash != e2ee.ResetTokenHash(key.ResetToken()) {
		t.Fatal("the hash of the server was taken")
	}
}

// Two processes use one database. The one with the older view does not write its pin over the newer one.
func TestE2EEStoredPinIsCompared(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	old := a.saved(t)
	other := New(a.db, a.vault, WithMetadata("test", true))
	if !other.probeSavedLinkLocked(ctx) {
		t.Fatal("no saved link")
	}
	a.put(t, "newer")
	if _, err := other.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	newer := a.saved(t).pin
	next := *old
	if err := a.engine.saveE2EEDevice(ctx, w.account.userID, e2eeSave{previous: old, next: &next}); err != errHeadMismatch {
		t.Fatalf("save = %v", err)
	}
	if a.saved(t).pin != newer || newer.Version() <= old.pin.Version() {
		t.Fatal("the pin went back")
	}
	a.put(t, "newest")
	a.round(t)
	if a.saved(t).pin.Version() <= newer.Version() {
		t.Fatal("the older process did not continue")
	}
}

// The answer to a change of the key log is lost.
func TestE2EEChangeLogAppliedAfterAll(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		switch request.path {
		case "/sync/e2ee/commit":
			response.Code = http.StatusBadGateway
		case "/sync/e2ee/state": // the caller knows the hash better than the server
			rewrite(t, response, func(answer *E2EEStateResponse) { answer.ResetTokenHash = strings.Repeat("ab", 32) })
		}
	})
	key := e2ee.NewAccountKey()
	if err := a.replaceKey(t, key); err != nil {
		t.Fatal(err)
	}
	if saved := a.saved(t); len(saved.log) != 2 || len(w.serverLog(t)) != 2 || saved.resetTokenHash != e2ee.ResetTokenHash(key.ResetToken()) {
		t.Fatalf("log = %d entries", len(saved.log))
	}
	// A change that did not reach the server stays an error.
	w.setAnswer(nil)
	unsent := func(*e2ee.State, *e2ee.Keyring, *e2ee.Device) (*e2ee.Change, string, error) {
		if err := w.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", w.account.userID).Update("mode", "disabling").Error; err != nil {
			t.Fatal(err)
		}
		saved := a.saved(t)
		change, err := saved.state.Add(saved.device.Signer(), must(saved.state.Unlock(saved.device)), must(e2ee.NewDevice()).Member("x"), 11)
		return change, "", err
	}
	if err := a.service.E2EEChangeLog(ctx, unsent); err == nil {
		t.Fatal("no error")
	}
	if len(w.serverLog(t)) != 2 {
		t.Fatal("the change is in the log")
	}
}

// The server always leaves the same one of two requested objects out of its answer.
func TestE2EEPartialWithholding(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	a.round(t)
	shown, withheld := b.put(t, "shown"), b.put(t, "withheld")
	b.round(t)
	saved := b.saved(t)
	hidden := must(saved.state.Unlock(saved.device)).WireID(withheld)
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if request.path == "/sync/e2ee/pull" {
			rewrite(t, response, func(answer *E2EEPullResponse) {
				answer.Objects = slices.DeleteFunc(answer.Objects, func(object WireObjectSeq) bool { return object.ID == hidden })
			})
		}
	})
	a.put(t, "stays here")
	remote := w.account.rows(t)
	w.takeRequests()
	for range 3 {
		a.stopped(t, w, E2EEStateRollback)
	}
	if slices.Contains(w.takePaths(), "/sync/e2ee/commit") || w.account.rows(t) != remote {
		t.Fatal("the device wrote to the server")
	}
	if a.snippet(t, withheld) != "" || !slices.Contains([]string{"", "shown"}, a.snippet(t, shown)) || a.saved(t).pin != saved.pin {
		t.Fatal("something that is not genuine was used")
	}
	w.setAnswer(nil)
	a.round(t)
	if a.snippet(t, withheld) != "withheld" || a.snippet(t, shown) != "shown" {
		t.Fatal("the objects are missing")
	}
}

type lockedBuffer struct {
	mu     gosync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(data)
}

// Neither log lines nor errors contain key material or the names of synced objects.
func TestE2EELogsContainNoSecrets(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	output := &lockedBuffer{}
	instance := newTestInstance(t, true, WithLogger(slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	a := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
	w.link(t, a)
	note := func(err error) {
		for ; err != nil; err = unwrapFirst(err) {
			_, _ = output.Write([]byte(err.Error() + "\n"))
		}
	}
	if err := a.service.E2EEInstallDevice(ctx, w.firstKeys(w.serverLog(t))); err != nil {
		t.Fatal(err)
	}
	a.put(t, "object-name-4711")
	a.round(t)
	backup := w.backup(t)
	b := w.approve(t, a, "device-label-4712")
	key := e2ee.NewAccountKey()
	if err := a.replaceKey(t, key); err != nil {
		t.Fatal(err)
	}
	saved := a.saved(t)
	for path, change := range map[string]func(*httptest.ResponseRecorder){
		"/sync/e2ee/state": func(response *httptest.ResponseRecorder) {
			rewrite(t, response, func(answer *E2EEStateResponse) { answer.Log = append(answer.Log, []byte("x")); answer.LogLength++ })
		},
		"/sync/e2ee/pull": func(response *httptest.ResponseRecorder) {
			rewrite(t, response, func(answer *E2EEPullResponse) {
				for i := range answer.Objects {
					answer.Objects[i].Blob = []byte("x")
				}
			})
		},
		"/sync/e2ee/commit": func(response *httptest.ResponseRecorder) { response.Code = http.StatusBadGateway },
	} {
		b.put(t, "object-name-4711")
		_, err := b.service.Sync(ctx)
		note(err)
		a.put(t, "object-name-4711")
		w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
			if request.path == path {
				change(response)
			}
		})
		_, err = a.service.Sync(ctx)
		note(err)
		w.setAnswer(nil)
	}
	w.restore(t, backup)
	_, err := a.service.Sync(ctx)
	note(err)
	_, err = a.accept(t, "")
	note(err)
	for name, value := range a.rows(settingE2EEDevice) {
		if err := a.db.SettingSet(ctx, name, value[:len(value)-8]+"AAAAAAA="); err != nil {
			t.Fatal(err)
		}
	}
	a.engine.resetSession()
	_, err = a.service.Sync(ctx)
	note(err)
	if e2eeStateOf(err) != E2EEStateUnreadable {
		t.Fatalf("sync = %v", err)
	}
	output.mu.Lock()
	defer output.mu.Unlock()
	text := output.buffer.String()
	if !strings.Contains(text, w.account.userID) {
		t.Fatal("nothing was logged")
	}
	device := saved.device.Marshal()
	for name, secret := range map[string]string{
		"device key":       base64.StdEncoding.EncodeToString(device)[8:40],
		"raw device key":   string(device[8:40]),
		"reset token":      key.ResetToken(),
		"reset token hash": saved.resetTokenHash,
		"account key":      key.Text(),
		"password":         e2eeTestPassword,
		"object name":      "object-name-4711",
		"device label":     "device-label-4712",
	} {
		if secret == "" || strings.Contains(text, secret) {
			t.Errorf("the log or an error contains the %s", name)
		}
	}
}

func unwrapFirst(err error) error {
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		return err.Unwrap()
	case interface{ Unwrap() []error }:
		return err.Unwrap()[0]
	}
	return nil
}

func lookupOptIn(t *testing.T, kind string) optInSpec {
	t.Helper()
	spec, ok := lookupKind(kind)
	if !ok {
		t.Fatalf("unknown kind %s", kind)
	}
	for _, candidate := range optInSpecs {
		if candidate.id == spec.optIn {
			return candidate
		}
	}
	t.Fatalf("%s has no switch", kind)
	return optInSpec{}
}

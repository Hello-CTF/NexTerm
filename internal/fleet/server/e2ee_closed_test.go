//go:build unix

package fleetserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/relaymux"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func (f *httpFixture) nativeSession(t *testing.T, user *account.User) *httpSession {
	t.Helper()
	session := f.session(t, user)
	if err := f.service.db.Model(&store.UserSession{}).Where("id = ?", session.id).Update("native_app", true).Error; err != nil {
		t.Fatal(err)
	}
	return session
}

func (f *httpFixture) encrypt(t *testing.T, user *account.User) {
	t.Helper()
	if err := f.service.db.Save(&store.UserE2EE{UserID: user.ID, Mode: "active", Manifest: []byte("m"), ResetTokenHash: "hash-" + user.ID, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestRelayAdmitsOnlyNativeSessionsOfEncryptedAccounts(t *testing.T) {
	h := newRelayHarness(t)
	alice, bob := h.createUser(t, "relay-alice"), h.createUser(t, "relay-bob")
	web, native, other := h.session(t, alice), h.nativeSession(t, alice), h.session(t, bob)
	hello := func(session *httpSession) relaymux.Hello {
		return relaymux.Hello{Role: relaymux.RoleClient, Token: session.cookie.Value}
	}
	for _, carrier := range relayCarriers {
		h.clientLink(t, carrier, web)
	}
	h.encrypt(t, alice)
	for _, carrier := range relayCarriers {
		if link, err := h.dial(t, carrier, hello(web)); err == nil {
			t.Errorf("%s: a web session of an encrypted account was admitted: %v", carrier, link.Kind())
		}
		h.clientLink(t, carrier, native)
		h.clientLink(t, carrier, other)
	}
}

// The periodic recheck ends the open relay of a web session once its account is encrypted.
func TestBridgeRecheckClosesWebSessionsOfEncryptedAccounts(t *testing.T) {
	f, web, native := newBridgeRelayFixture(t, "relay-encrypted")
	if err := f.service.db.Model(&store.UserSession{}).Where("id = ?", native.id).Update("native_app", true).Error; err != nil {
		t.Fatal(err)
	}
	f.service.bridges.ticker = func(time.Duration) (<-chan time.Time, func()) {
		ticker := time.NewTicker(20 * time.Millisecond)
		return ticker.C, ticker.Stop
	}
	closed, kept := f.open(t, web), f.open(t, native)
	f.encrypt(t, web.user)
	closed.assertRevoked(t)
	kept.assertFlows(t)
}

func TestSharedTerminalOfAnEncryptedAccountNeedsANativeApp(t *testing.T) {
	f := newHTTPFixture(t, false, WithShareRevalidateInterval(50*time.Millisecond))
	owner, recipient := f.createUser(t, "share-owner"), f.createUser(t, "share-recipient")
	device := startShareTestAgent(t, f, owner, "share-box")
	ownerSession := f.session(t, owner)
	web, native := f.session(t, recipient), f.nativeSession(t, recipient)
	if call := f.call(t, "POST", "/share/host-shares", map[string]any{
		"device_id": device.deviceID, "recipient_username": recipient.Username, "write": true, "ttl_ms": 3600000,
	}, ownerSession, ownerSession.csrf); call.status != http.StatusOK {
		t.Fatalf("share: HTTP %d %v", call.status, call.body)
	}
	path := "/share/devices/" + device.deviceID + "/terminal"
	open := watchShareConn(dialShareViewer(t, f, path, web))
	open.expectReady(t, "read_write")

	f.encrypt(t, owner)
	open.expectTerminated(t, 10*time.Second)
	if call := f.call(t, "GET", path, nil, web, ""); call.status != http.StatusForbidden {
		t.Errorf("web viewer: HTTP %d %v", call.status, call.body)
	}
	watchShareConn(dialShareViewer(t, f, path, native)).expectReady(t, "read_write")
}

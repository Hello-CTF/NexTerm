package server

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// holdRevocationMu locks the account revocation mutex and returns a release
// func that reports false when the safety timer had to release it, that is
// when the request under test waited on the mutex.
func holdRevocationMu(fixture *accountFixture) func() bool {
	mu := fixture.server.accountRevocationMu
	mu.Lock()
	timer := time.AfterFunc(20*time.Second, mu.Unlock)
	return func() bool {
		if !timer.Stop() {
			return false
		}
		mu.Unlock()
		return true
	}
}

// Password verification and hashing run before the revocation mutex, so a
// wrong old password or recovery key is rejected while it is held.
func TestAccountPasswordChecksRunOutsideRevocationMutex(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.initSuperadmin(t, "alice", "password-alice")
	session := fixture.login(t, "alice", "password-alice")

	body, _, _ := envelopeBody(t, "password-alice-2")
	release := holdRevocationMu(fixture)
	change := fixture.call(t, http.MethodPost, "/auth/password", mergeBody(body, map[string]any{
		"old_password": "wrong-password", "new_password": "password-alice-2",
	}), session, session.csrf, nil)
	if !release() {
		t.Fatal("wrong-password change waited on the revocation mutex")
	}
	if change.status != http.StatusForbidden {
		t.Fatalf("wrong-password change status = %d body = %v", change.status, change.body)
	}

	reset, _, _ := envelopeBody(t, "password-alice-3")
	release = holdRevocationMu(fixture)
	recovery := fixture.call(t, http.MethodPost, "/auth/recovery/reset", mergeBody(reset, map[string]any{
		"username": "alice", "recovery_key": "WRONG-KEY", "new_password": "password-alice-3",
	}), nil, "", nil)
	if !release() {
		t.Fatal("wrong-key recovery reset waited on the revocation mutex")
	}
	if recovery.status != http.StatusForbidden {
		t.Fatalf("wrong-key recovery reset status = %d body = %v", recovery.status, recovery.body)
	}

	// A valid change still commits under the mutex.
	ok := fixture.call(t, http.MethodPost, "/auth/password", mergeBody(body, map[string]any{
		"old_password": "password-alice", "new_password": "password-alice-2",
	}), session, session.csrf, nil)
	if ok.status != http.StatusOK {
		t.Fatalf("password change status = %d body = %v", ok.status, ok.body)
	}
	if _, err := fixture.accounts.Authenticate(context.Background(), "alice", "password-alice-2"); err != nil {
		t.Fatalf("new password rejected: %v", err)
	}
}

package fleetserver

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
)

// A device revocation stuck on a stalled device write must not hold the
// account mutex that every login, logout and password change waits on.
func TestFleetRevokeDeviceReleasesRevocationMutexBeforeKick(t *testing.T) {
	f := newHTTPFixture(t, false)
	owner := f.createUser(t, "device-kick-owner")
	deviceID, _ := enrollAgent(t, f, owner, "device-kick-box")
	identity := &account.Identity{UserID: owner.ID}

	kicked := make(chan struct{})
	release := make(chan struct{})
	original := f.service.registry.onKick
	f.service.registry.onKick = func(id, reason string) {
		close(kicked)
		<-release
		if original != nil {
			original(id, reason)
		}
	}
	epoch := f.accounts.Epoch(owner.ID)
	revoked := make(chan error, 1)
	go func() { revoked <- f.service.RevokeDevice(context.Background(), identity, deviceID) }()
	<-kicked

	// The revocation is committed before the kick starts.
	if next := f.accounts.Epoch(owner.ID); next <= epoch {
		close(release)
		t.Fatalf("epoch not bumped before the kick: %d -> %d", epoch, next)
	}
	// A login serializes on the account mutex and completes while the kick is blocked.
	loggedIn := make(chan error, 1)
	go func() {
		mu := f.accounts.RevocationMu()
		mu.Lock()
		defer mu.Unlock()
		_, _, err := f.accounts.IssueSession(context.Background(), owner.ID, "")
		loggedIn <- err
	}()
	select {
	case err := <-loggedIn:
		if err != nil {
			close(release)
			t.Fatalf("login during a blocked revoke: %v", err)
		}
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("login waited on a device revocation blocked in the kick")
	}
	close(release)
	if err := <-revoked; err != nil {
		t.Fatalf("RevokeDevice = %v", err)
	}
	grant, err := f.service.loadGrant(context.Background(), deviceID)
	if err != nil {
		t.Fatal(err)
	}
	if !grant.revoked {
		t.Fatal("device not revoked")
	}
}

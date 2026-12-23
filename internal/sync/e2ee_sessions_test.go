package sync

import (
	"net/http"
	"slices"
	gosync "sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func (a *e2eeAccount) session(t *testing.T) string {
	t.Helper()
	id := ids.New()
	if err := a.db.Create(&store.UserSession{ID: id, UserID: a.userID, TokenHash: id, CreatedAt: 1, TouchedAt: 1, ExpiresAt: 1 << 50}).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

func (a *e2eeAccount) as(sessionID string, committed func(E2EEMembership)) *e2eeAccount {
	copied := *a
	copied.ctx = WithE2EESession(a.ctx, E2EESession{ID: sessionID, Committed: committed})
	return &copied
}

func (a *e2eeAccount) live(t *testing.T, sessionID string) bool {
	t.Helper()
	var row store.UserSession
	if err := a.db.Where("id = ?", sessionID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row.RevokedAt == nil
}

// claim links the session to the device of by; member is what the request says.
func (a *e2eeAccount) claim(t *testing.T, sessionID, member string, by e2eeView) int {
	signature := must(by.state.SignSession(by.device, a.userID, sessionID))
	return a.as(sessionID, nil).post(t, "session", E2EESessionRequest{Protocol: 1, Member: member, Signature: signature}, nil)
}

func TestDatabaseE2EERemovalEndsSessions(t *testing.T) {
	account, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	other, otherView := newE2EEAccount(t, account.db)
	view, second := account.add(t, view, "second")
	view, third := account.add(t, view, "third")
	remover, ofSecond, again, ofThird, unknown := account.session(t), account.session(t), account.session(t), account.session(t), account.session(t)
	foreign := other.session(t)
	for session, member := range map[string]e2eeView{ofSecond: second, again: second, ofThird: third, remover: view} {
		if status := account.claim(t, session, member.device.ID(), member); status != http.StatusOK {
			t.Fatalf("link = %d", status)
		}
	}
	if status := account.claim(t, unknown, otherView.device.ID(), otherView); status != http.StatusForbidden {
		t.Fatalf("link to a member of another account = %d", status)
	}
	if status := account.claim(t, foreign, second.device.ID(), second); status != http.StatusOK || !other.live(t, foreign) {
		t.Fatalf("link of a foreign session = %d", status)
	}
	var row store.UserSession
	if err := account.db.Where("id = ?", foreign).First(&row).Error; err != nil || row.E2EEMember != "" {
		t.Fatalf("a session of another account was linked: %+v, %v", row, err)
	}

	// Nobody without the keys of a member can claim one, and a statement counts for its own session only.
	stolen := must(third.state.SignSession(third.device, account.userID, ofThird))
	for name, request := range map[string]E2EESessionRequest{
		"no signature":           {Protocol: 1, Member: third.device.ID()},
		"signature of another":   {Protocol: 1, Member: view.device.ID(), Signature: must(third.state.SignSession(third.device, account.userID, unknown))},
		"signature of a session": {Protocol: 1, Member: third.device.ID(), Signature: stolen},
	} {
		if status := account.as(unknown, nil).post(t, "session", request, nil); status != http.StatusForbidden {
			t.Fatalf("%s = %d", name, status)
		}
	}

	// Removed alone: the sessions of the device end, the ones nobody is known for stay.
	seen := make(chan E2EEMembership, 1)
	request, next := view.change(must(view.state.Revoke(view.device.Signer(), view.keys, second.device.ID(), 5)), nil, nil)
	account.as(remover, func(change E2EEMembership) { seen <- change }).accept(t, request)
	view = next
	change := <-seen
	slices.Sort(change.EndedSessions)
	want := []string{ofSecond, again}
	slices.Sort(want)
	if !slices.Equal(change.EndedSessions, want) || !slices.Equal(change.Removed, []string{second.device.ID()}) || change.ReplacedKey || len(change.Added) != 0 {
		t.Fatalf("change = %+v", change)
	}
	for session, live := range map[string]bool{remover: true, ofSecond: false, again: false, ofThird: true, unknown: true} {
		if account.live(t, session) != live {
			t.Errorf("session live = %t, want %t", !live, live)
		}
	}
	if status := account.claim(t, unknown, second.device.ID(), second); status != http.StatusForbidden {
		t.Fatalf("link to the removed member = %d", status)
	}

	// Lost: both entries in one commit, and the sessions nobody is known for end too.
	removal := must(view.state.Revoke(view.device.Signer(), view.keys, third.device.ID(), 6))
	replacement := must(removal.State.ReplaceAccountKey(view.device.Signer(), removal.Keys, e2ee.NewAccountKey(), 7))
	request, _ = view.change(replacement, nil, nil)
	request.Log = [][]byte{removal.Entry, replacement.Entry}
	request.ResetTokenHash = e2ee.ResetTokenHash("token")
	account.as(remover, func(change E2EEMembership) { seen <- change }).accept(t, request)
	if change = <-seen; !change.ReplacedKey || len(change.EndedSessions) != 2 {
		t.Fatalf("change = %+v", change)
	}
	for session, live := range map[string]bool{remover: true, ofThird: false, unknown: false} {
		if account.live(t, session) != live {
			t.Errorf("session live = %t, want %t", !live, live)
		}
	}
	if !other.live(t, foreign) {
		t.Error("a session of another account ended")
	}
}

// A device names itself while it is removed. In either order no live session stays linked to it.
func TestDatabaseE2EESessionLinkRacesRemoval(t *testing.T) {
	account, view := newE2EEAccount(t, newDatabaseSyncStore(t).GORM())
	remover := account.session(t)
	for range 5 {
		next, second := account.add(t, view, "second")
		sessions := []string{account.session(t), account.session(t), account.session(t)}
		request, after := next.change(must(next.state.Revoke(next.device.Signer(), next.keys, second.device.ID(), 9)), nil, nil)
		view = after
		var group gosync.WaitGroup
		statuses := make([]int, len(sessions))
		for i, session := range sessions {
			group.Go(func() { statuses[i] = account.claim(t, session, second.device.ID(), second) })
		}
		removed := 0
		group.Go(func() { removed = account.as(remover, nil).post(t, "commit", request, nil) })
		group.Wait()
		if removed != http.StatusOK {
			t.Fatalf("removal = %d", removed)
		}
		for i, session := range sessions {
			if (statuses[i] == http.StatusOK) == account.live(t, session) || statuses[i] != http.StatusOK && statuses[i] != http.StatusForbidden {
				t.Fatalf("link = %d, live = %t", statuses[i], account.live(t, session))
			}
		}
	}
}

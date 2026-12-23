package account

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

// Two approved devices answer one request at the same time: exactly one of them gets it. More devices than allowed ask
// at the same time: the surplus is refused.
func TestDatabaseE2EERequestsAreClaimedOnce(t *testing.T) {
	ctx := context.Background()
	a, _ := testDatabaseAccounts(t)
	user, err := a.CreateUser(ctx, "alice", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.db.Create(&store.UserE2EE{UserID: user.ID, Mode: string(E2EEActive), Generation: 1, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	session := func() *Identity {
		t.Helper()
		token, _, err := a.IssueSessionWithMetadata(ctx, user.ID, "", SessionMetadata{NativeApp: true})
		if err != nil {
			t.Fatal(err)
		}
		identity, err := a.ValidateSession(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		return identity
	}
	id := func(n int) string { return fmt.Sprintf("%032x", n) }
	joiner := session()
	members := []*Identity{session(), session(), session(), session()}
	for _, member := range members {
		if err := a.db.Model(&store.UserSession{}).Where("id = ?", member.SessionID).Update("e2ee_member", "device").Error; err != nil {
			t.Fatal(err)
		}
	}
	for round := range 5 {
		if _, err := a.CreateE2EERequest(ctx, joiner, id(round), E2EERequestCode, "", []byte("commitment"), func() bool { return true }); err != nil {
			t.Fatal(err)
		}
		var group sync.WaitGroup
		results := make([]error, len(members))
		for i, member := range members {
			group.Go(func() { _, results[i] = a.AnswerE2EERequest(ctx, member, id(round), "offer", []byte{byte(i)}) })
		}
		group.Wait()
		winner := -1
		for i, err := range results {
			switch {
			case err == nil && winner < 0:
				winner = i
			case !errors.Is(err, ErrE2EERequestUsed):
				t.Fatalf("round %d: answers = %v, want one success", round, results)
			}
		}
		view, err := a.E2EERequest(ctx, joiner, id(round))
		if err != nil || winner < 0 || !bytes.Equal(view.Offer, []byte{byte(winner)}) {
			t.Fatalf("round %d: winner %d, view %+v, %v", round, winner, view, err)
		}
	}

	var group sync.WaitGroup
	var opened, refused atomic.Int32
	askers := []*Identity{}
	for range maxE2EERequests + 3 {
		askers = append(askers, session())
	}
	for i, asker := range askers {
		group.Go(func() {
			switch _, err := a.CreateE2EERequest(ctx, asker, id(100+i), E2EERequestCode, "", []byte("c"), func() bool { return true }); {
			case err == nil:
				opened.Add(1)
			case errors.Is(err, ErrE2EERequestLimit):
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	group.Wait()
	// The last request of the rounds above still counts.
	if opened.Load() != maxE2EERequests-1 || refused.Load() != 4 {
		t.Fatalf("opened %d, refused %d", opened.Load(), refused.Load())
	}
}

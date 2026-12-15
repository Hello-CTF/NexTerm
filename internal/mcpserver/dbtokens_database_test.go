package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"gorm.io/gorm"
)

func seedMCPUser(t *testing.T, db *gorm.DB, name string) string {
	t.Helper()
	id := ids.New()
	if err := db.Create(&model.AppUser{ID: id, Username: name, Role: "user", PasswordHash: "x", State: "active", CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDatabaseMCPTokensAreOwnerScoped(t *testing.T) {
	db := dbtest.NewFixture(t).OpenStore(t).GORM()
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	tokens := NewDBTokens(db, clock.Now)
	alice, bob := seedMCPUser(t, db, "alice"), seedMCPUser(t, db, "bob")

	secret, info, err := tokens.Create(ctx, alice, TokenSpec{Name: "Claude", Scope: ScopeReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tokens.Create(ctx, alice, TokenSpec{Name: "claude", Scope: ScopeOperate}); err == nil {
		t.Fatal("a second token with the same name in another case was accepted")
	}
	// Names are unique per owner only.
	if _, _, err := tokens.Create(ctx, bob, TokenSpec{Name: "claude", Scope: ScopeOperate}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tokens.Create(ctx, "", TokenSpec{Name: "anon", Scope: ScopeOperate}); err == nil {
		t.Fatal("a token without an owner was created")
	}
	var stored model.MCPToken
	if err := db.Where("id = ?", info.ID).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.Hash, secret) || stored.Hash == "" || stored.OwnerID != alice {
		t.Fatalf("stored row = %+v", stored)
	}

	token, stops, err := tokens.Verify(ctx, secret)
	if err != nil || token.ID != info.ID || token.OwnerID != alice || token.Scope != ScopeReadOnly || !stops.IsZero() {
		t.Fatalf("verify = %+v, %v, %v", token, stops, err)
	}
	if _, _, err := tokens.Verify(ctx, "nxm_unknown"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("unknown secret = %v", err)
	}

	listed, err := tokens.List(ctx, bob)
	if err != nil || len(listed) != 1 || listed[0].ID == info.ID {
		t.Fatalf("bob lists %+v, %v", listed, err)
	}
	// Another account can neither rotate nor revoke the token.
	if _, _, err := tokens.Rotate(ctx, bob, info.ID, RotationGrace); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("bob rotated alice's token: %v", err)
	}
	if err := tokens.Revoke(ctx, bob, info.ID); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("bob revoked alice's token: %v", err)
	}
	all, err := tokens.ListAll(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("all = %+v, %v", all, err)
	}
}

func TestDatabaseMCPTokensRotateExpireAndRevoke(t *testing.T) {
	db := dbtest.NewFixture(t).OpenStore(t).GORM()
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	tokens := NewDBTokens(db, clock.Now)
	alice := seedMCPUser(t, db, "alice")

	expires := clock.Now().Add(time.Hour).UnixMilli()
	if _, _, err := tokens.Create(ctx, alice, TokenSpec{Name: "past", Scope: ScopeFull, ExpiresAt: clock.Now().UnixMilli()}); err == nil {
		t.Fatal("a token expiring now was accepted")
	}
	old, info, err := tokens.Create(ctx, alice, TokenSpec{Name: "cursor", Scope: ScopeFull, ExpiresAt: expires})
	if err != nil {
		t.Fatal(err)
	}
	if _, stops, err := tokens.Verify(ctx, old); err != nil || stops.UnixMilli() != expires {
		t.Fatalf("verify = %v, %v", stops, err)
	}
	fresh, rotated, err := tokens.Rotate(ctx, alice, info.ID, RotationGrace)
	if err != nil || fresh == old || rotated.PreviousUntil == 0 {
		t.Fatalf("rotate = %+v, %v", rotated, err)
	}
	if _, stops, err := tokens.Verify(ctx, old); err != nil || stops.UnixMilli() != rotated.PreviousUntil {
		t.Fatalf("the previous secret during grace = %v, %v", stops, err)
	}
	clock.advance(RotationGrace)
	if _, _, err := tokens.Verify(ctx, old); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("the previous secret after grace = %v", err)
	}
	if _, _, err := tokens.Verify(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	listed, err := tokens.List(ctx, alice)
	if err != nil || len(listed) != 1 || listed[0].LastUsedAt != clock.Now().UnixMilli() {
		t.Fatalf("last used = %+v, %v", listed, err)
	}
	clock.advance(time.Hour)
	if _, _, err := tokens.Verify(ctx, fresh); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("an expired token = %v", err)
	}

	second, other, err := tokens.Create(ctx, alice, TokenSpec{Name: "second", Scope: ScopeOperate})
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := tokens.RevokeAny(ctx, other.ID)
	if err != nil || revoked.OwnerID != alice || revoked.ID != other.ID || revoked.Name != "second" {
		t.Fatalf("revoke any = %+v, %v", revoked, err)
	}
	if _, _, err := tokens.Verify(ctx, second); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("a revoked token = %v", err)
	}
	if exists, err := tokens.Exists(ctx, other.ID); err != nil || exists {
		t.Fatalf("exists = %v, %v", exists, err)
	}
}

func TestDatabaseMCPTokenNamesCompareAlikeOnEveryBackend(t *testing.T) {
	db := dbtest.NewFixture(t).OpenStore(t).GORM()
	ctx := context.Background()
	tokens := NewDBTokens(db, nil)
	alice := seedMCPUser(t, db, "alice")

	for _, name := range []string{"Café", "Cafe", "Laptop", "Straße", "Strasse", "trailing"} {
		if _, _, err := tokens.Create(ctx, alice, TokenSpec{Name: name, Scope: ScopeReadOnly}); err != nil {
			t.Fatalf("create %q: %v", name, err)
		}
	}
	for _, name := range []string{"laptop", "LAPTOP", "CAFÉ", "café", "trailing "} {
		if _, _, err := tokens.Create(ctx, alice, TokenSpec{Name: name, Scope: ScopeReadOnly}); err == nil {
			t.Fatalf("%q was accepted next to a token with the same name in another case", name)
		}
	}
}

func TestDatabaseMCPTokensAreCappedPerAccountAndRevokedTogether(t *testing.T) {
	db := dbtest.NewFixture(t).OpenStore(t).GORM()
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	tokens := NewDBTokens(db, clock.Now)
	alice, bob := seedMCPUser(t, db, "alice"), seedMCPUser(t, db, "bob")

	var first string
	var firstID string
	for i := range MaxTokensPerOwner {
		secret, info, err := tokens.Create(ctx, alice, TokenSpec{Name: "token " + string(rune('a'+i)), Scope: ScopeReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first, firstID = secret, info.ID
		}
	}
	if _, _, err := tokens.Create(ctx, alice, TokenSpec{Name: "one too many", Scope: ScopeReadOnly}); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("the token over the cap = %v", err)
	}
	bobSecret, _, err := tokens.Create(ctx, bob, TokenSpec{Name: "token a", Scope: ScopeReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	// A rotated-out secret goes with the rest.
	if _, _, err := tokens.Rotate(ctx, alice, firstID, RotationGrace); err != nil {
		t.Fatal(err)
	}
	revoked, err := tokens.RevokeOwner(ctx, alice)
	if err != nil || revoked != MaxTokensPerOwner {
		t.Fatalf("revoke owner = %d, %v", revoked, err)
	}
	if _, _, err := tokens.Verify(ctx, first); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("the previous secret of a revoked account = %v", err)
	}
	if listed, err := tokens.List(ctx, alice); err != nil || len(listed) != 0 {
		t.Fatalf("alice keeps %+v, %v", listed, err)
	}
	if _, _, err := tokens.Verify(ctx, bobSecret); err != nil {
		t.Fatalf("another account's token = %v", err)
	}
	if _, _, err := tokens.Create(ctx, alice, TokenSpec{Name: "again", Scope: ScopeReadOnly}); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseMCPTokenCapHoldsUnderConcurrentCreation(t *testing.T) {
	db := dbtest.NewFixture(t).OpenStore(t).GORM()
	ctx := context.Background()
	tokens := NewDBTokens(db, nil)
	alice := seedMCPUser(t, db, "alice")
	for i := range MaxTokensPerOwner - 2 {
		if _, _, err := tokens.Create(ctx, alice, TokenSpec{Name: fmt.Sprintf("existing %d", i), Scope: ScopeReadOnly}); err != nil {
			t.Fatal(err)
		}
	}
	const racers = 10
	start := make(chan struct{})
	results := make(chan error, racers)
	var wait sync.WaitGroup
	for i := range racers {
		wait.Go(func() {
			<-start
			_, _, err := tokens.Create(ctx, alice, TokenSpec{Name: fmt.Sprintf("racer %d", i), Scope: ScopeReadOnly})
			results <- err
		})
	}
	close(start)
	wait.Wait()
	close(results)
	created := 0
	for err := range results {
		switch {
		case err == nil:
			created++
		case !strings.Contains(err.Error(), "at most"):
			t.Fatalf("a concurrent creation failed otherwise: %v", err)
		}
	}
	listed, err := tokens.List(ctx, alice)
	if err != nil || created != 2 || len(listed) != MaxTokensPerOwner {
		t.Fatalf("created %d, listed %d, %v", created, len(listed), err)
	}
}

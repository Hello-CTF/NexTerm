package account

import (
	"context"
	"errors"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func TestSessionClosureDatabase(t *testing.T) {
	database := dbtest.NewFixture(t).OpenStore(t)
	accounts := New(database.GORM())
	ctx := context.Background()
	user, err := accounts.CreateUser(ctx, "alice", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	issue := func(native bool) string {
		t.Helper()
		token, _, err := accounts.IssueSessionWithMetadata(ctx, user.ID, "", SessionMetadata{NativeApp: native})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	web, native := issue(false), issue(true)
	check := func(mode string, wantWeb, wantNative SessionClosure) {
		t.Helper()
		for token, want := range map[string]SessionClosure{web: wantWeb, native: wantNative, "unknown": SessionOpen} {
			if got, err := accounts.SessionClosure(ctx, token); err != nil || got != want {
				t.Errorf("mode %q: closure = %v, %v, want %v", mode, got, err, want)
			}
		}
		if err := accounts.RefuseEncrypted(ctx, user.ID); errors.Is(err, ErrE2EEServerClosed) != (wantWeb == SessionClosed) {
			t.Errorf("mode %q: RefuseEncrypted = %v", mode, err)
		}
	}
	check("", SessionOpen, SessionOpen)
	for _, mode := range []string{"enabling", "active", "disabling", "from-a-later-version", ""} {
		if err := database.GORM().Save(&store.UserE2EE{UserID: user.ID, Mode: mode, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
			t.Fatal(err)
		}
		if mode == "enabling" {
			check(mode, SessionOpen, SessionOpen)
		} else {
			check(mode, SessionClosed, SessionNativeOnly)
		}
	}
}

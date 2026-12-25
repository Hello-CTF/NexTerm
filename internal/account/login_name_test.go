package account

import (
	"slices"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// A spelling that finds an account but has a LoginName of its own would give a guesser fresh attempts.
func TestDatabaseSpellingsOfOneAccountShareALoginName(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	for _, name := range []string{"alice", "kiss", "zoé", "straße", "ａｂ"} {
		if _, err := a.CreateUser(t.Context(), name, "", "synthetic-password-1"); err != nil {
			t.Fatal(err)
		}
	}
	for _, typed := range []string{
		"alice", "ALICE", "alice ", "Alice   ", " alice", "alice\t", "alice\u00a0", "alice\u3000", "alice\u200b", "alice\x00", "al\u00adice", "álice", "ａlice",
		"\u212aiss", "k\u0130ss", "k\u0131ss", "ki\u017fs", "ZOÉ", "zoe\u0301", "zoe", "STRASSE", "strasse", "STRA\u1e9eE", "ＡＢ", "ab",
	} {
		user, err := a.GetUserByUsername(t.Context(), typed)
		if err != nil {
			if slices.Contains([]string{"alice", "ALICE"}, typed) || ipc.NormalizeError(err).Code != ipc.CodeNotFound && typed != "alice\x00" {
				t.Errorf("%q: %v", typed, err)
			}
			continue
		}
		if LoginName(typed) != LoginName(user.Username) {
			t.Errorf("%q finds %q, but is limited as %q", typed, user.Username, LoginName(typed))
		}
	}
}

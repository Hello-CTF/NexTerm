package account

import (
	"path/filepath"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// Older versions let two accounts that differ only in the case of a letter outside ASCII into a SQLite database.
func TestOldAccountsThatDifferInCaseStayApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	open := func() (*Accounts, *store.Store) {
		db, err := store.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return New(db.GORM()), db
	}
	_, db := open()
	users := map[string]string{"Ünal": "password-capital", "ünal": "password-small"}
	for name, password := range users {
		hash, err := hashPassword(password)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.GORM().Create(&store.AppUser{ID: name, Username: name, Role: string(RoleUser), State: string(StateActive), PasswordHash: hash, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.GORM().Create(&store.UserE2EE{UserID: name, Mode: string(E2EEActive), ResetTokenHash: e2ee.ResetTokenHash("token-" + name), CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	a, _ := open()
	for name, password := range users {
		for typed := range users {
			user, err := a.Authenticate(t.Context(), typed, password)
			if typed == name && (err != nil || user.ID != name || user.Username != name) {
				t.Errorf("%s = %+v, %v", name, user, err)
			}
			if typed != name && err == nil {
				t.Errorf("the password of %s opens %s", name, user.Username)
			}
			if _, err := a.PrepareE2EEReset(t.Context(), typed, "token-"+name, "password-new"); (err == nil) != (typed == name) {
				t.Errorf("reset of %s with the token of %s = %v", typed, name, err)
			}
		}
		// Which of the two is meant is open.
		requireCode(t, authErr(a, t.Context(), "ÜNAL", password), ipc.CodeForbidden)
	}
	if _, err := a.GetUserByUsername(t.Context(), "ÜNAL"); ipc.NormalizeError(err).Code != ipc.CodeNotFound {
		t.Errorf("ÜNAL = %v", err)
	}
	_, err := a.CreateUser(t.Context(), "ÜNAL", "", "password-third")
	requireCode(t, err, ipc.CodeBadParam)
}

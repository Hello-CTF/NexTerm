package account

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"golang.org/x/crypto/argon2"
	"gorm.io/gorm"
)

type Role string

const (
	RoleSuperadmin Role = "superadmin"
	RoleUser       Role = "user"
)

type State string

const (
	StateActive        State = "active"
	StateDisabled      State = "disabled"
	StateResetRequired State = "reset_required"
)

const (
	passwordSaltBytes = 16
	argon2KeyLength   = 32
	MinPasswordLength = 8
	maxUsernameLength = 64
	maxDisplayNameLen = 128
)

var accountChangedMessage = msg.T("The account status has changed. Sign in again.")

type User struct {
	ID                 string
	Username           string
	DisplayName        string
	Role               Role
	State              State
	MustChangePassword bool
	CreatedAt          int64
	UpdatedAt          int64
	LastLoginAt        int64
	// Deleting is set while an administrator's deletion of the account has not finished purging.
	Deleting     bool
	passwordHash string
}

func (u *User) PasswordHash() string {
	return u.passwordHash
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, passwordSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", ipc.WrapError(ipc.CodeCrypto, msg.T("Encryption error: failed to generate the password salt"), err)
	}
	params := vault.PasswordArgon2()
	key := argon2.IDKey([]byte(password), salt, params.Time, params.MemoryKiB, params.Threads, argon2KeyLength)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		params.MemoryKiB, params.Time, params.Threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false
	}
	var memory, timeParam, threads uint64
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &timeParam, &threads); err != nil {
		return false
	}
	if timeParam == 0 || timeParam > 16 || memory < 8*1024 || memory > 2*1024*1024 || threads == 0 || threads > 16 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	key := argon2.IDKey([]byte(password), salt, uint32(timeParam), uint32(memory), uint8(threads), uint32(len(expected)))
	return subtle.ConstantTimeCompare(key, expected) == 1
}

// dummyPassword holds a hash with the current argon2id costs. Logins for an
// unknown username verify against it so they take as long as a wrong password
// for an existing account. It uses a fixed salt, so building it cannot fail
// and never falls back to an instant answer.
var dummyPassword struct {
	mu     sync.Mutex
	params vault.Argon2Params
	hash   string
}

var dummyPasswordSalt = []byte("nexterm/unknown-user/salt")

func dummyPasswordHash() string {
	params := vault.PasswordArgon2()
	dummyPassword.mu.Lock()
	defer dummyPassword.mu.Unlock()
	if dummyPassword.hash == "" || dummyPassword.params != params {
		key := argon2.IDKey([]byte("nexterm-unknown-user"), dummyPasswordSalt, params.Time, params.MemoryKiB, params.Threads, argon2KeyLength)
		dummyPassword.params = params
		dummyPassword.hash = fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
			params.MemoryKiB, params.Time, params.Threads,
			base64.RawStdEncoding.EncodeToString(dummyPasswordSalt),
			base64.RawStdEncoding.EncodeToString(key))
	}
	return dummyPassword.hash
}

func validateUsername(username string) error {
	if username == "" || len(username) > maxUsernameLength {
		return ipc.BadParam(msg.Errorf("The username must be 1-%d characters long", maxUsernameLength))
	}
	for _, r := range username {
		if r <= ' ' || r == 0x7f {
			return ipc.BadParam(msg.Errorf("The username cannot contain whitespace or control characters"))
		}
	}
	return nil
}

func validatePassword(password string) error {
	if len(password) < MinPasswordLength {
		return ipc.BadParam(msg.Errorf("The password must be at least %d characters", MinPasswordLength))
	}
	return nil
}

func (a *Accounts) CreateUser(ctx context.Context, username, displayName, password string) (*User, error) {
	return a.createUser(ctx, username, displayName, password, nil)
}

func (a *Accounts) CreateUserWithEnvelopes(ctx context.Context, username, displayName, password string, envelopes *vault.UserDEKEnvelopes) (*User, error) {
	if err := validateEnvelopes(envelopes); err != nil {
		return nil, err
	}
	return a.createUser(ctx, username, displayName, password, envelopes)
}

func (a *Accounts) createUser(ctx context.Context, username, displayName, password string, envelopes *vault.UserDEKEnvelopes) (*User, error) {
	if err := validateUsername(username); err != nil {
		return nil, err
	}
	if err := validatePassword(password); err != nil {
		return nil, err
	}
	if len(displayName) > maxDisplayNameLen {
		return nil, ipc.BadParam(msg.Errorf("The display name must be 0-%d characters long", maxDisplayNameLen))
	}
	hash, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	now := a.now()
	user := &User{
		ID: ids.New(), Username: username, DisplayName: displayName, Role: RoleUser, State: StateActive,
		CreatedAt: now, UpdatedAt: now, passwordHash: hash,
	}
	row := store.AppUser{
		ID: user.ID, Username: user.Username, DisplayName: user.DisplayName, Role: string(user.Role),
		PasswordHash: hash, State: string(user.State), CreatedAt: now, UpdatedAt: now,
	}
	err = a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The unique index of SQLite folds the case of ASCII letters only.
		if same, err := a.usersNamedLike(ctx, tx, username); err != nil {
			return dbError(err)
		} else if len(same) > 0 {
			return errUsernameExists
		}
		if err := store.QueryOn(a.db, tx, a.q.AppUser.WithContext(ctx)).Create(&row); err != nil {
			return translateUserWriteError(err)
		}
		if envelopes == nil {
			return nil
		}
		dek := store.UserDEK{
			UserID: user.ID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt, KDFParams: envelopes.KDFParams,
			RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash, CreatedAt: now, UpdatedAt: now,
		}
		return store.QueryOn(a.db, tx, a.q.UserDEK.WithContext(ctx)).Create(&dek)
	})
	if err != nil {
		return nil, dbError(err)
	}
	return user, nil
}

func (a *Accounts) GetUser(ctx context.Context, id string) (*User, error) {
	appUser := a.q.AppUser
	row, err := appUser.WithContext(ctx).Where(appUser.ID.Eq(id)).First()
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		return nil, dbError(err)
	}
	return userFromModel(row), nil
}

// LoginName maps the spellings of a name that find one account to one text, for limits on attempts by name. Every lookup
// compares lower case, and MySQL and MariaDB ignore spaces at the end, which no stored name has.
func LoginName(username string) string {
	return strings.TrimRight(strings.ToLower(username), " ")
}

// findByName returns the account that username names, or gorm.ErrRecordNotFound. The lower() of SQLite knows ASCII
// letters only, so other names are compared here. Older versions let accounts that differ only in the case of such a letter
// into a SQLite database: the exact spelling opens each of them, and a spelling of neither opens none.
func (a *Accounts) findByName(ctx context.Context, db *gorm.DB, username string) (*store.AppUser, error) {
	appUser := a.q.AppUser
	if strings.ContainsFunc(username, func(r rune) bool { return r > unicode.MaxASCII }) {
		same, err := a.usersNamedLike(ctx, db, username)
		if err != nil {
			return nil, err
		}
		if exact := slices.IndexFunc(same, func(user *store.AppUser) bool { return user.Username == username }); exact >= 0 {
			same = same[exact : exact+1]
		}
		if len(same) > 1 {
			return nil, gorm.ErrRecordNotFound
		}
		if len(same) == 1 {
			return store.QueryOn(a.db, db, appUser.WithContext(ctx)).Where(appUser.ID.Eq(same[0].ID)).First()
		}
	}
	return store.QueryOn(a.db, db, appUser.WithContext(ctx)).Where(appUser.Username.Lower().Eq(strings.ToLower(username))).First()
}

// usersNamedLike returns the ID and name of the accounts whose names differ from username at most in case.
func (a *Accounts) usersNamedLike(ctx context.Context, db *gorm.DB, username string) ([]*store.AppUser, error) {
	appUser := a.q.AppUser
	users, err := store.QueryOn(a.db, db, appUser.WithContext(ctx)).Select(appUser.ID, appUser.Username).Find()
	name := strings.ToLower(username)
	return slices.DeleteFunc(users, func(user *store.AppUser) bool { return strings.ToLower(user.Username) != name }), err
}

func (a *Accounts) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	row, err := a.findByName(ctx, a.db, username)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		return nil, dbError(err)
	}
	return userFromModel(row), nil
}

// ErrWrongCredentials refuses a sign-in. Apps recognize its text, which servers since 2.0.0 use, and stop signing in with
// the saved password.
var ErrWrongCredentials = ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect username or password"))

func (a *Accounts) Authenticate(ctx context.Context, username, password string) (*User, error) {
	user, err := a.GetUserByUsername(ctx, username)
	if err != nil {
		verifyPassword(dummyPasswordHash(), password)
		if ipc.NormalizeError(err).Code != ipc.CodeNotFound {
			return nil, err
		}
		return nil, ErrWrongCredentials
	}
	if !verifyPassword(user.passwordHash, password) {
		return nil, ErrWrongCredentials
	}
	if user.State == StateDisabled {
		return nil, ipc.NewError(ipc.CodeForbidden, msg.T("The account is disabled"))
	}
	return user, nil
}

// ConfirmAuthenticated re-reads a user returned by Authenticate and fails
// closed when its password, state or reset flag changed since the password was
// verified, so a login verified before a password change, reset or disable
// cannot issue a session afterwards.
func (a *Accounts) ConfirmAuthenticated(ctx context.Context, authenticated *User) (*User, error) {
	current, err := a.GetUser(ctx, authenticated.ID)
	if err != nil {
		if ipc.NormalizeError(err).Code == ipc.CodeNotFound {
			return nil, ipc.NewError(ipc.CodeForbidden, accountChangedMessage)
		}
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(current.passwordHash), []byte(authenticated.passwordHash)) != 1 ||
		current.State != authenticated.State || current.MustChangePassword != authenticated.MustChangePassword {
		return nil, ipc.NewError(ipc.CodeForbidden, accountChangedMessage)
	}
	return current, nil
}

// RecordLogin stamps last_login_at once a login has issued a session, after
// every factor passed.
func (a *Accounts) RecordLogin(ctx context.Context, user *User) error {
	now := a.now()
	appUser := a.q.AppUser
	if _, err := appUser.WithContext(ctx).Where(appUser.ID.Eq(user.ID)).UpdateColumns(map[string]any{"last_login_at": now}); err != nil {
		return dbError(err)
	}
	user.LastLoginAt = now
	return nil
}

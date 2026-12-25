package server

import (
	"net/http"
	"time"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/account"
)

// nameLimit bounds the attempts for one name from one address. All spellings of a name share the first key, whether it
// is an account or not, so the answers do not tell. A second key belongs to the account found: older versions let two
// accounts whose names differ only in case into a SQLite database, and a sign-in to one must not clear the failures of
// guesses at the other.
type nameLimit struct {
	throttle *account.LoginThrottle
	keys     []string
	known    bool // the client holds a device token of the account; see account.LoginThrottle.PeekOwn
}

func (l *nameLimit) peek() bool {
	for _, key := range l.keys {
		if l.known && !l.throttle.PeekOwn(key) || !l.known && !l.throttle.Peek(key) {
			return false
		}
	}
	return true
}

// findAccount adds the key of the account. It reads all names, so it comes after the limits that need no database.
func (l *nameLimit) findAccount(s *Server, r *http.Request, username string) {
	for _, letter := range username {
		if letter > unicode.MaxASCII {
			if user, err := s.accounts.GetUserByUsername(r.Context(), username); err == nil {
				l.keys = append(l.keys, "account|"+user.ID+"|"+throttleAddress(r))
			}
			return
		}
	}
}

func (l *nameLimit) allow() bool {
	allowed := true
	for _, key := range l.keys {
		if l.known {
			allowed = l.throttle.AllowOwn(key) && allowed
		} else {
			allowed = l.throttle.Allow(key) && allowed
		}
	}
	return allowed
}

func (l *nameLimit) wait() (wait time.Duration) {
	for _, key := range l.keys {
		if l.known {
			wait = max(wait, l.throttle.WaitOwn(key))
		} else {
			wait = max(wait, l.throttle.Wait(key))
		}
	}
	return wait
}

func (l *nameLimit) refund() {
	for _, key := range l.keys {
		l.throttle.Refund(key)
	}
}

func (l *nameLimit) failure() {
	for _, key := range l.keys {
		l.throttle.RecordFailure(key)
	}
}

// wrongPassword reports false for a password that was refused before; see account.LoginThrottle.RecordWrongPassword.
func (l *nameLimit) wrongPassword(password string) bool {
	counted := false
	for _, key := range l.keys {
		if l.throttle.RecordWrongPassword(key, password) {
			counted = true
		} else {
			l.throttle.Refund(key) // the address still pays for the hash
		}
	}
	return counted
}

func (l *nameLimit) success() {
	for _, key := range l.keys {
		l.throttle.RecordSuccess(key)
	}
}

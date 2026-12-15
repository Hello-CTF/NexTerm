package production

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/server"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// remoteTestAccounts provides a real account surface for remote proxy IPC tests: session issuing/revocation, TOTP,
// and forced password change all go through the real account.Accounts + real internal/server account routes;
// fleet/share routes are canned replicas on the outer mux (contract fidelity is jointly covered by internal/sync's
// remote_api_test and internal/server's own tests).
type remoteTestAccounts struct {
	accounts *account.Accounts
}

func newRemoteTestAccounts(t *testing.T, db *store.Store) *remoteTestAccounts {
	t.Helper()
	return &remoteTestAccounts{accounts: account.New(db.GORM(), account.WithTOTPKeyFile(filepath.Join(t.TempDir(), "totp.key")))}
}

func (f *remoteTestAccounts) createVerifiedUser(ctx context.Context, username, password string) error {
	_, envelopes, _, err := vault.GenerateUserDEKEnvelopes(password)
	if err != nil {
		return err
	}
	_, err = f.accounts.CreateUserWithEnvelopes(ctx, username, username, password, envelopes)
	return err
}

func (f *remoteTestAccounts) bindTOTP(t *testing.T, username, password string) string {
	t.Helper()
	ctx := context.Background()
	user, err := f.accounts.Authenticate(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := f.accounts.BeginTOTPSetup(ctx, user.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	// Confirm with the previous step's code: accepted codes are single-use, so the
	// current step stays free for the login that follows.
	if _, err := f.accounts.ConfirmTOTPSetup(ctx, user.ID, remoteTestTOTPCode(t, secret, time.Now().Add(-30*time.Second))); err != nil {
		t.Fatal(err)
	}
	return secret
}

func (f *remoteTestAccounts) totpCode(t *testing.T, secret string) string {
	t.Helper()
	return remoteTestTOTPCode(t, secret, time.Now())
}

func (f *remoteTestAccounts) userID(ctx context.Context, username string) (string, error) {
	users, err := f.accounts.ListUsers(ctx)
	if err != nil {
		return "", err
	}
	for _, user := range users {
		if user.Username == username {
			return user.ID, nil
		}
	}
	return "", fmt.Errorf("user %s not found", username)
}

func (f *remoteTestAccounts) adminResetUser(ctx context.Context, username string) error {
	id, err := f.userID(ctx, username)
	if err != nil {
		return err
	}
	return f.accounts.AdminResetUser(ctx, id)
}

func (f *remoteTestAccounts) revokeAllSessions(ctx context.Context, username string) error {
	id, err := f.userID(ctx, username)
	if err != nil {
		return err
	}
	_, err = f.accounts.RevokeUserSessions(ctx, id, "")
	return err
}

func remoteTestTOTPCode(t *testing.T, secretBase32 string, at time.Time) string {
	t.Helper()
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secretBase32)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha1.New, secret)
	var counterBytes [8]byte
	binary.BigEndian.PutUint64(counterBytes[:], uint64(at.Unix())/30)
	_, _ = mac.Write(counterBytes[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000)
}

type remoteTestIdentityKey struct{}

func remoteTestWriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func remoteTestWriteError(w http.ResponseWriter, status int, code ipc.Code, message string) {
	remoteTestWriteJSON(w, status, ipc.Failure(ipc.NewError(code, message)))
}

// newRemoteTestMux returns a mux layering canned fleet routes on top of the real server.Handler().
func newRemoteTestMux(t *testing.T, f *remoteTestAccounts) http.Handler {
	t.Helper()
	realServer, err := server.New(server.Config{
		Options:    server.Options{Listen: "127.0.0.1:0", DataDir: t.TempDir()},
		Dispatcher: ipc.NewDispatcher(),
		Accounts:   f.accounts,
		Version:    "9.9.9-test",
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Channels: server.ChannelBinderFunc(func(string) (server.ChannelReceiver, error) {
			return nil, errors.New("no test channel")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = realServer.Close() })

	session := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cookie, err := r.Cookie("nexterm_session")
			if err != nil || cookie.Value == "" {
				remoteTestWriteError(w, http.StatusUnauthorized, ipc.CodeForbidden, "The session is invalid or missing; sign in again")
				return
			}
			identity, err := f.accounts.ValidateSession(r.Context(), cookie.Value)
			if err != nil {
				remoteTestWriteError(w, http.StatusUnauthorized, ipc.CodeForbidden, "The session is invalid or missing; sign in again")
				return
			}
			if identity.State == account.StateResetRequired {
				remoteTestWriteError(w, http.StatusForbidden, ipc.CodeForbidden, "Complete the password reset first")
				return
			}
			ctx := context.WithValue(r.Context(), remoteTestIdentityKey{}, identity)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	csrf := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			identity, _ := r.Context().Value(remoteTestIdentityKey{}).(*account.Identity)
			if identity == nil || !f.accounts.CSRFValid(identity.SessionID, r.Header.Get("X-NexTerm-CSRF")) {
				remoteTestWriteError(w, http.StatusForbidden, ipc.CodeForbidden, "CSRF check failed: the page has expired; refresh and try again")
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	mux := http.NewServeMux()
	mux.Handle("GET /fleet/devices", session(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		remoteTestWriteJSON(w, http.StatusOK, map[string]any{"devices": []map[string]any{
			{"id": "d-1", "name": "edge-01", "kind": "agent", "state": "active", "created_at": 1, "last_seen_at": 2, "revoked_at": 0},
		}})
	})))
	mux.Handle("POST /fleet/devices/{id}/autostart", session(csrf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Desired bool `json:"desired"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			remoteTestWriteError(w, http.StatusBadRequest, ipc.CodeBadParam, "请求体不是合法 JSON")
			return
		}
		remoteTestWriteJSON(w, http.StatusOK, map[string]any{"ok": true, "desired_autostart": request.Desired})
	}))))
	mux.Handle("POST /fleet/devices/{id}/terminal-access", session(csrf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			remoteTestWriteError(w, http.StatusBadRequest, ipc.CodeBadParam, "请求体不是合法 JSON")
			return
		}
		remoteTestWriteJSON(w, http.StatusOK, map[string]any{"ok": true, "terminal_enabled": request.Enabled})
	}))))
	mux.Handle("POST /fleet/devices/{id}/p2p/key/confirm", session(csrf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			PublicKey string `json:"public_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.PublicKey != "pending-key" {
			remoteTestWriteError(w, http.StatusBadRequest, ipc.CodeBadParam, "设备没有与之匹配的待确认直连密钥")
			return
		}
		remoteTestWriteJSON(w, http.StatusOK, map[string]any{"ok": true, "state": "bound", "public_key": request.PublicKey})
	}))))
	mux.Handle("/", realServer.Handler())
	return mux
}

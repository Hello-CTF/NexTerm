package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	gosync "sync"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"golang.org/x/crypto/argon2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// testSyncServer is a minimal faithful replica of the M116 account routes + v2 sync routes, for end-to-end tests.
type testSyncServer struct {
	*httptest.Server
	db       *store.Store
	accounts *account.Accounts
	logins   atomic.Int64
	// idsFull and idsUnchanged count ids responses that listed every object
	// and responses that only confirmed an unchanged head.
	idsFull      atomic.Int64
	idsUnchanged atomic.Int64

	failNextPushWith409 bool
	dropObjectID        string
	afterIDs            func()

	// proxyMu guards the proxy between the clients and the routes: it records every request, and answer may change a
	// response before the client gets it.
	proxyMu  gosync.Mutex
	requests []proxiedRequest
	answer   func(request proxiedRequest, response *httptest.ResponseRecorder)
	// cut breaks the connection of a request, before the server gets it or after it handled it.
	cut func(request proxiedRequest) cutConnection

	// switches is what the account layer allows; see E2EESwitchAuthority.
	switches testSwitches
	// workspace serves the readable data of the browser workspace when it is set.
	workspace *workspaceServer
}

type cutConnection int

const (
	cutNever cutConnection = iota
	cutBefore
	cutAfter
)

type testSwitches struct {
	mu      gosync.Mutex
	refusal E2EEReason
	code    string
	done    []E2EESwitched
	stopErr error
	audit   []string
}

func (s *testSyncServer) switchAuthority(userID string) *E2EESwitchAuthority {
	return &E2EESwitchAuthority{
		Stop: func(context.Context) error {
			s.switches.mu.Lock()
			defer s.switches.mu.Unlock()
			return s.switches.stopErr
		},
		Audit: func(kind string, detail map[string]any) {
			s.switches.mu.Lock()
			defer s.switches.mu.Unlock()
			s.switches.audit = append(s.switches.audit, fmt.Sprint(kind, " ", detail))
		},
		Began:     func(bool) {},
		Cancelled: func(bool) {},
		Refusal: func(context.Context) (E2EEReason, error) {
			s.switches.mu.Lock()
			defer s.switches.mu.Unlock()
			return s.switches.refusal, nil
		},
		Verify: func(ctx context.Context, password, code string) (string, E2EEReason, error) {
			s.switches.mu.Lock()
			defer s.switches.mu.Unlock()
			hash, ok, err := s.accounts.VerifyPassword(ctx, userID, password)
			switch {
			case err != nil:
				return "", "", err
			case !ok:
				return "", E2EEReasonWrongPassword, nil
			case s.switches.code != "" && code == "":
				return "", E2EEReasonCodeRequired, nil
			case code != s.switches.code:
				return "", E2EEReasonWrongTwoFactorCode, nil
			}
			return hash, "", nil
		},
		VerifyPassword: func(ctx context.Context, password string) (string, E2EEReason, error) {
			hash, ok, err := s.accounts.VerifyPassword(ctx, userID, password)
			if err == nil && !ok {
				return "", E2EEReasonWrongPassword, nil
			}
			return hash, "", err
		},
		Exclusive: func(fn func() error) error {
			s.accounts.RevocationMu().Lock()
			defer s.accounts.RevocationMu().Unlock()
			return fn()
		},
		Switched: func(change E2EESwitched) {
			s.switches.mu.Lock()
			defer s.switches.mu.Unlock()
			s.switches.done = append(s.switches.done, change)
		},
	}
}

func (s *testSyncServer) setCut(cut func(request proxiedRequest) cutConnection) {
	s.proxyMu.Lock()
	defer s.proxyMu.Unlock()
	s.cut = cut
}

type proxiedRequest struct {
	path   string
	header http.Header
	body   []byte
}

func (s *testSyncServer) proxy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		request := proxiedRequest{path: r.URL.Path, header: r.Header.Clone(), body: body}
		if r.Header.Get("Content-Encoding") == "gzip" {
			if reader, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
				request.body, _ = io.ReadAll(reader)
			}
		}
		s.proxyMu.Lock()
		s.requests = append(s.requests, request)
		answer, cut := s.answer, cutNever
		if s.cut != nil {
			cut = s.cut(request)
		}
		s.proxyMu.Unlock()
		switch cut {
		case cutBefore:
			panic(http.ErrAbortHandler)
		case cutAfter:
			next.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		if answer == nil {
			next.ServeHTTP(w, r)
			return
		}
		r.Header.Del("Accept-Encoding")
		recorder := httptest.NewRecorder()
		next.ServeHTTP(recorder, r)
		answer(request, recorder)
		maps.Copy(w.Header(), recorder.Header())
		w.Header().Del("Content-Length")
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	})
}

func (s *testSyncServer) setAnswer(answer func(request proxiedRequest, response *httptest.ResponseRecorder)) {
	s.proxyMu.Lock()
	defer s.proxyMu.Unlock()
	s.answer = answer
}

// takeRequests returns the requests since the last call.
func (s *testSyncServer) takeRequests() []proxiedRequest {
	s.proxyMu.Lock()
	defer s.proxyMu.Unlock()
	requests := s.requests
	s.requests = nil
	return requests
}

func (s *testSyncServer) takePaths() []string {
	paths := []string{}
	for _, request := range s.takeRequests() {
		paths = append(paths, request.path)
	}
	return paths
}

// sessionView is the account part of a session answer; the mode is sent only for an encrypted account.
func (s *testSyncServer) sessionView(ctx context.Context, user *account.User, sessionID string) (map[string]any, error) {
	mode, err := s.accounts.E2EEMode(ctx, user.ID)
	view := map[string]any{
		"user":       map[string]string{"id": user.ID, "username": user.Username},
		"csrf_token": testCSRFToken(sessionID),
	}
	if mode.Encrypted() {
		view["e2ee_mode"] = string(mode)
	}
	return view, err
}

func testCSRFToken(sessionID string) string {
	mac := hmac.New(sha256.New, []byte(sessionID))
	mac.Write([]byte("nexterm-csrf-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func newTestSyncServer(t *testing.T) *testSyncServer {
	t.Helper()
	ctx := context.Background()
	db, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return newTestSyncServerOn(t, db)
}

func newTestSyncServerOn(t *testing.T, db *store.Store) *testSyncServer {
	t.Helper()
	server := &testSyncServer{db: db, accounts: account.New(db.GORM())}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/login", server.serveLogin)
	mux.Handle("GET /auth/me", server.requireSession(http.HandlerFunc(server.serveMe)))
	mux.Handle("GET /auth/dek", server.requireSession(http.HandlerFunc(server.serveDEK)))
	mux.Handle("POST /sync/v2/push", server.requireSession(server.requireCSRF(server.maybeFailPush(NewObjectHandler(db.GORM(), nil)))))
	mux.Handle("POST /sync/v2/delete", server.requireSession(server.requireCSRF(NewObjectHandler(db.GORM(), nil))))
	mux.Handle("POST /sync/v2/pull", server.requireSession(NewObjectHandler(db.GORM(), nil)))
	mux.Handle("POST /sync/v2/ids", server.requireSession(server.maybePostIDs(NewObjectHandler(db.GORM(), nil))))
	mux.Handle("POST /sync/v2/wait", server.requireSession(NewObjectHandler(db.GORM(), nil)))
	// As in the real server, every encrypted request names its session.
	encrypted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity, _ := r.Context().Value(testIdentityKey{}).(*account.Identity)
		handler := NewObjectHandler(db.GORM(), nil)
		handler.workspace = server.workspace
		handler.ServeHTTP(w, r.WithContext(WithE2EESession(r.Context(),
			E2EESession{ID: identity.SessionID, Switch: server.switchAuthority(identity.UserID)})))
	})
	mux.Handle("POST /sync/e2ee/", server.requireSession(encrypted))
	for _, path := range []string{"commit", "session", "switch/"} {
		mux.Handle("POST /sync/e2ee/"+path, server.requireSession(server.requireCSRF(encrypted)))
	}
	server.Server = httptest.NewServer(server.proxy(mux))
	t.Cleanup(server.Server.Close)
	return server
}

// maybePostIDs runs a one-shot action after the ids service (drop an object row / concurrent update) to construct reconciliation edge scenarios.
func (s *testSyncServer) maybePostIDs(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := httptest.NewRecorder()
		next.ServeHTTP(recorder, r)
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		body := recorder.Body.Bytes()
		_, _ = w.Write(body)
		if bytes.Contains(body, []byte(`"unchanged":true`)) {
			s.idsUnchanged.Add(1)
		} else {
			s.idsFull.Add(1)
		}
		if s.dropObjectID != "" {
			id := s.dropObjectID
			s.dropObjectID = ""
			_, _ = s.db.DB().ExecContext(r.Context(), "DELETE FROM user_sync_object WHERE id = ?", id)
		}
		if s.afterIDs != nil {
			callback := s.afterIDs
			s.afterIDs = nil
			callback()
		}
	})
}

// maybeFailPush makes the next push return 409, for verifying the engine's real conflict retry path.
func (s *testSyncServer) maybeFailPush(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.failNextPushWith409 {
			s.failNextPushWith409 = false
			writeSyncError(w, http.StatusConflict, ipc.NewError(ipc.CodeForbidden, "The server-side sync state has changed: another device updated or rolled back the data. Pull and merge first, then push the local changes."))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *testSyncServer) serveLogin(w http.ResponseWriter, r *http.Request) {
	s.logins.Add(1)
	var request struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	user, err := s.accounts.Authenticate(r.Context(), request.Username, request.Password)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	token, session, err := s.accounts.IssueSession(r.Context(), user.ID, "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: token, Path: "/"})
	view, err := s.sessionView(r.Context(), user, session.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeSyncJSON(w, http.StatusOK, view)
}

func (s *testSyncServer) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || cookie.Value == "" {
			writeSyncError(w, http.StatusUnauthorized, ipc.NewError(ipc.CodeForbidden, "会话无效或缺失"))
			return
		}
		identity, err := s.accounts.ValidateSession(r.Context(), cookie.Value)
		if err != nil {
			writeSyncError(w, http.StatusUnauthorized, ipc.NewError(ipc.CodeForbidden, "会话无效或缺失"))
			return
		}
		ctx := context.WithValue(r.Context(), testIdentityKey{}, identity)
		next.ServeHTTP(w, r.WithContext(WithUserID(ctx, identity.UserID)))
	})
}

type testIdentityKey struct{}

func (s *testSyncServer) requireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity, _ := r.Context().Value(testIdentityKey{}).(*account.Identity)
		if identity == nil || r.Header.Get(csrfHeaderName) != testCSRFToken(identity.SessionID) {
			writeSyncError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, "CSRF 校验失败"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *testSyncServer) serveMe(w http.ResponseWriter, r *http.Request) {
	userID, _ := UserIDFromContext(r.Context())
	user, err := s.accounts.GetUser(r.Context(), userID)
	if err != nil {
		writeSyncError(w, http.StatusInternalServerError, err)
		return
	}
	identity, _ := r.Context().Value(testIdentityKey{}).(*account.Identity)
	view, err := s.sessionView(r.Context(), user, identity.SessionID)
	if err != nil {
		writeSyncError(w, http.StatusInternalServerError, err)
		return
	}
	writeSyncJSON(w, http.StatusOK, view)
}

func (s *testSyncServer) serveDEK(w http.ResponseWriter, r *http.Request) {
	userID, _ := UserIDFromContext(r.Context())
	envelopes, err := s.accounts.GetUserDEKEnvelopes(r.Context(), userID)
	if err != nil {
		writeSyncError(w, http.StatusInternalServerError, err)
		return
	}
	writeSyncJSON(w, http.StatusOK, map[string]any{
		"dek_envelope": envelopes.DEKEnvelope, "kdf_salt": envelopes.KDFSalt, "kdf_params": envelopes.KDFParams,
		"recovery_envelope": envelopes.RecoveryEnvelope, "recovery_hash": envelopes.RecoveryHash,
	})
}

func (s *testSyncServer) createUser(t *testing.T, username, password string) []byte {
	_, dek := seedTestSyncUser(t, s.db, username, password)
	return dek
}

func seedTestSyncUser(t *testing.T, db *store.Store, username, password string) (string, []byte) {
	t.Helper()
	// Sync tests exercise login and DEK unwrapping; account creation is covered
	// in the account package, so seed the same rows with a valid cheaper hash.
	dek, envelopes := newTestUserDEKEnvelopes(t, password)
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		t.Fatal(err)
	}
	key := argon2.IDKey([]byte(password), salt, 1, 8*1024, 1, 32)
	hash := fmt.Sprintf("$argon2id$v=19$m=8192,t=1,p=1$%s$%s",
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
	clear(key)
	ctx := context.Background()
	userID, now := ids.New(), ids.NowMS()
	err := db.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q := query.Use(tx)
		if err := q.AppUser.WithContext(ctx).Create(&store.AppUser{
			ID: userID, Username: username, DisplayName: username, Role: string(account.RoleUser),
			PasswordHash: hash, State: string(account.StateActive), CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return q.UserDEK.WithContext(ctx).Create(&store.UserDEK{
			UserID: userID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt,
			KDFParams: envelopes.KDFParams, RecoveryEnvelope: envelopes.RecoveryEnvelope,
			RecoveryHash: envelopes.RecoveryHash, CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return userID, dek
}

func newTestUserDEKEnvelopes(t *testing.T, password string) ([]byte, *vault.UserDEKEnvelopes) {
	t.Helper()
	dek := vault.GenerateUserDEK()
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		t.Fatal(err)
	}
	key := argon2.IDKey([]byte(password), salt, 1, 8*1024, 1, 32)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	recoveryKey, err := vault.GenerateRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	recoveryEnvelope, err := vault.WrapUserDEKWithRecovery(recoveryKey, dek)
	if err != nil {
		t.Fatal(err)
	}
	envelopes := &vault.UserDEKEnvelopes{
		DEKEnvelope:      aead.Seal(nonce, nonce, dek, []byte("nexterm/go/user-dek/v1")),
		KDFSalt:          salt,
		KDFParams:        `{"t":1,"m":8192,"p":1}`,
		RecoveryEnvelope: recoveryEnvelope,
		RecoveryHash:     vault.RecoveryKeyHash(recoveryKey),
	}
	opened, err := vault.UnwrapUserDEK(password, envelopes.DEKEnvelope, envelopes.KDFSalt, envelopes.KDFParams)
	if err != nil || !bytes.Equal(opened, dek) {
		t.Fatalf("test DEK envelope roundtrip: %v", err)
	}
	clear(opened)
	return dek, envelopes
}

type testDevice struct {
	db     *store.Store
	vault  *vault.Vault
	engine *Engine
}

func newTestDevice(t *testing.T) *testDevice {
	return newTestDeviceWithMaster(t, false)
}

func newMasterTestDevice(t *testing.T) *testDevice {
	return newTestDeviceWithMaster(t, true)
}

func newTestDeviceWithMaster(t *testing.T, master bool) *testDevice {
	t.Helper()
	ctx := context.Background()
	db, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.AssetEnsureBuiltinLocal(ctx); err != nil {
		t.Fatal(err)
	}
	password := ""
	if master {
		password = "device-master-pw"
	}
	credentialVault := newSyncTestVault(t, db, password)
	return &testDevice{db: db, vault: credentialVault, engine: NewEngine(db, credentialVault, nil)}
}

func (d *testDevice) config(server *testSyncServer, username, password string) RemoteConfig {
	return RemoteConfig{URL: server.URL, Username: username, Password: password}
}

func putDeviceGroup(t *testing.T, device *testDevice, id string, parentID *string, name string, updatedAt int64) {
	t.Helper()
	if _, err := device.db.GroupUpsert(context.Background(), id, parentID, name, 0, 1, updatedAt); err != nil {
		t.Fatal(err)
	}
}

func putDeviceAsset(t *testing.T, device *testDevice, row store.AssetRow) {
	t.Helper()
	if _, err := device.db.AssetUpsert(context.Background(), row); err != nil {
		t.Fatal(err)
	}
}

func putDeviceCredential(t *testing.T, device *testDevice, id, name, secret string, updatedAt int64) {
	t.Helper()
	ctx := context.Background()
	nonce, blob, err := device.vault.EncryptCredential(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := device.db.CredentialPut(ctx, store.CredentialInput{
		ID: id, Name: name, Kind: "password", Nonce: nonce, Blob: blob, KEKHint: device.vault.KEKHint(),
	}); err != nil {
		t.Fatal(err)
	}
}

func putDeviceSnippet(t *testing.T, device *testDevice, id, name, body string, updatedAt int64) {
	t.Helper()
	if err := device.db.GORM().WithContext(context.Background()).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"name", "body", "updated_at"}),
	}).Create(&model.SnippetRow{
		ID: id, Name: name, Body: body, Sort: 0, CreatedAt: 1, UpdatedAt: updatedAt,
	}).Error; err != nil {
		t.Fatal(err)
	}
}

func putDeviceTranscript(t *testing.T, device *testDevice, id string, startedAt int64, endedAt *int64, content []byte, syncOptIn bool) {
	t.Helper()
	ctx := context.Background()
	row := store.TranscriptRow{
		ID: id, SessionID: ids.New(), AssetID: "asset-1", AssetName: "web-01", AssetKind: "ssh", StartedAt: startedAt,
	}
	if err := device.db.TranscriptStart(ctx, row); err != nil {
		t.Fatal(err)
	}
	if content != nil {
		if err := device.db.TranscriptAppendChunks(ctx, id, []store.TranscriptChunkRow{
			{Seq: 0, TabID: "tab-1", TS: startedAt, Data: content},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if endedAt != nil {
		if err := device.db.TranscriptEnd(ctx, id, *endedAt, false); err != nil {
			t.Fatal(err)
		}
	}
	if syncOptIn && endedAt != nil {
		if err := device.db.TranscriptSetSyncOptIn(ctx, id, true); err != nil {
			t.Fatal(err)
		}
	}
}

func syncDevice(t *testing.T, device *testDevice, server *testSyncServer, username, password string) SyncReport {
	t.Helper()
	report, err := device.engine.Sync(context.Background(), device.config(server, username, password))
	if err != nil {
		t.Fatalf("sync: %v (warnings=%v)", err, report.Warnings)
	}
	return report
}

func deviceAssetNames(t *testing.T, device *testDevice) map[string]string {
	t.Helper()
	assets, err := device.db.AssetList(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, asset := range assets {
		names[asset.ID] = asset.Name
	}
	return names
}

func containsFold(haystack []byte, needle string) bool {
	return strings.Contains(strings.ToLower(string(haystack)), strings.ToLower(needle))
}

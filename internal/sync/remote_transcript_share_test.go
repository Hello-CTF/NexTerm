package sync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	stdsync "sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type transcriptShareRemote struct {
	*remoteAPIFixture
	mu       stdsync.Mutex
	body     []byte
	query    map[string]string
	ctype    string
	listed   string
	revoked  string
	disabled bool
}

func newTranscriptShareRemote(t *testing.T, disabled bool) *transcriptShareRemote {
	t.Helper()
	db, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	inner := &remoteAPIFixture{db: db, accounts: account.New(db.GORM(), account.WithTOTPKeyFile(filepath.Join(t.TempDir(), "totp.key"))), mfaTickets: map[string]string{}}
	fixture := &transcriptShareRemote{remoteAPIFixture: inner, disabled: disabled}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/login", inner.serveLogin)
	mux.Handle("GET /auth/me", inner.session(http.HandlerFunc(inner.serveMe)))
	mux.Handle("GET /auth/dek", inner.session(http.HandlerFunc(inner.serveDEK)))
	mux.Handle("POST /sync/v2/push", inner.session(http.HandlerFunc(inner.serveOK)))
	if !disabled {
		mux.Handle("POST /share/transcripts", inner.session(inner.csrf(http.HandlerFunc(fixture.serveCreate))))
		mux.Handle("GET /share/transcripts", inner.session(http.HandlerFunc(fixture.serveList)))
		mux.Handle("POST /share/transcripts/{id}/revoke", inner.session(inner.csrf(http.HandlerFunc(fixture.serveRevoke))))
	}
	inner.Server = httptest.NewServer(mux)
	t.Cleanup(inner.Server.Close)
	return fixture
}

func (f *transcriptShareRemote) serveCreate(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.body = body
	f.ctype = r.Header.Get("Content-Type")
	f.query = map[string]string{"transcript_id": r.URL.Query().Get("transcript_id"), "ttl_ms": r.URL.Query().Get("ttl_ms")}
	f.mu.Unlock()
	if len(body) > 8 {
		writeSyncError(w, http.StatusRequestEntityTooLarge, ipc.NewError(ipc.CodeBadParam, "too large"))
		return
	}
	writeSyncJSON(w, http.StatusOK, map[string]any{"id": "link-1", "transcript_id": r.URL.Query().Get("transcript_id"), "token": "tok", "expires_at": 99, "size": len(body)})
}

func (f *transcriptShareRemote) serveList(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.listed = r.URL.Query().Get("transcript_id")
	f.mu.Unlock()
	writeSyncJSON(w, http.StatusOK, map[string]any{"links": []map[string]any{{"id": "link-1", "transcript_id": "t-1", "expires_at": 99}}})
}

func (f *transcriptShareRemote) serveRevoke(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.revoked = r.PathValue("id")
	f.mu.Unlock()
	writeSyncJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func TestRemoteTranscriptShareMethods(t *testing.T) {
	fixture := newTranscriptShareRemote(t, false)
	fixture.createUser(t, "alice", "alice-pw-123")
	instance := newTestInstance(t, true)
	if _, err := instance.service.LinkSet(context.Background(), linkPatch(fixture.URL, "alice", "alice-pw-123")); err != nil {
		t.Fatal(err)
	}
	remote := instance.service.Remote()
	ctx := context.Background()

	created, err := remote.CreateTranscriptLink(ctx, "t-1", "", 60_000, []byte("NXRS\x01ab"))
	if err != nil {
		t.Fatal(err)
	}
	if created.Token != "tok" || created.ID != "link-1" {
		t.Fatalf("created = %+v", created)
	}
	fixture.mu.Lock()
	if !bytes.Equal(fixture.body, []byte("NXRS\x01ab")) || fixture.ctype != "application/octet-stream" || fixture.query["transcript_id"] != "t-1" || fixture.query["ttl_ms"] != "60000" {
		t.Fatalf("upload = %q %q %v", fixture.body, fixture.ctype, fixture.query)
	}
	fixture.mu.Unlock()

	if _, err := remote.CreateTranscriptLink(ctx, "t-1", "", 60_000, []byte("NXRS\x01 too long")); err == nil || ipc.NormalizeError(err).Message != "too large" {
		t.Fatalf("oversize err = %v", err)
	}
	links, err := remote.ListTranscriptLinks(ctx, "t-1")
	if err != nil || len(links.Links) != 1 || links.Links[0].TranscriptID != "t-1" {
		t.Fatalf("list = %+v %v", links, err)
	}
	if ok, err := remote.RevokeTranscriptLink(ctx, "link-1"); err != nil || !ok.OK {
		t.Fatalf("revoke = %v %v", ok, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.listed != "t-1" || fixture.revoked != "link-1" {
		t.Fatalf("listed=%q revoked=%q", fixture.listed, fixture.revoked)
	}
}

func TestRemoteTranscriptShareUnsupportedServer(t *testing.T) {
	fixture := newTranscriptShareRemote(t, true)
	fixture.createUser(t, "alice", "alice-pw-123")
	instance := newTestInstance(t, true)
	if _, err := instance.service.LinkSet(context.Background(), linkPatch(fixture.URL, "alice", "alice-pw-123")); err != nil {
		t.Fatal(err)
	}
	_, err := instance.service.Remote().CreateTranscriptLink(context.Background(), "t-1", "", 60_000, []byte("NXRS\x01"))
	if !errors.Is(err, errTranscriptShareUnsupported) && ipc.NormalizeError(err).Code != ipc.CodeUnsupported {
		t.Fatalf("err = %v", err)
	}
}

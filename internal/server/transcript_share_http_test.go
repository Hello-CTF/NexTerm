package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transcriptshare"
)

type transcriptShareFixture struct {
	*accountFixture
	now *atomic.Int64
}

func newTranscriptShareFixture(t *testing.T) *transcriptShareFixture {
	t.Helper()
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	accounts := account.New(database.GORM())
	now := &atomic.Int64{}
	now.Store(time.Now().UnixMilli())
	previews, err := sharing.New(sharing.Config{DB: database.GORM(), Accounts: accounts},
		sharing.WithNow(now.Load), sharing.WithTranscriptStore(filepath.Join(t.TempDir(), "transcript-shares")))
	if err != nil {
		t.Fatal(err)
	}
	config := testConfig(t, false)
	config.Options.Auth = AuthOn
	config.Accounts = accounts
	config.Previews = previews
	config.Static = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html>app " + r.URL.Path + "</html>"))
	})
	server, httpServer := newTestHTTP(t, config)
	fixture := &transcriptShareFixture{
		accountFixture: &accountFixture{server: server, http: httpServer, accounts: accounts, db: database.DB(), client: &http.Client{}},
		now:            now,
	}
	for _, name := range []string{"alice", "bob"} {
		if _, err := accounts.CreateUser(context.Background(), name, "", "password-"+name); err != nil {
			t.Fatal(err)
		}
	}
	return fixture
}

type rawResponse struct {
	status int
	header http.Header
	body   []byte
}

func (f *transcriptShareFixture) raw(t *testing.T, method, path string, body []byte, session *accountTestSession, csrf string) rawResponse {
	t.Helper()
	request, err := http.NewRequest(method, f.http.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/octet-stream")
	}
	if session != nil {
		request.AddCookie(session.cookie)
	}
	if csrf != "" {
		request.Header.Set(csrfHeaderName, csrf)
	}
	response, err := f.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return rawResponse{status: response.StatusCode, header: response.Header, body: data}
}

func createPath(transcriptID string, ttlMS int64) string {
	values := url.Values{"transcript_id": {transcriptID}, "ttl_ms": {strconv.FormatInt(ttlMS, 10)}}
	return "/share/transcripts?" + values.Encode()
}

func sealedReplay(t *testing.T) []byte {
	t.Helper()
	key, err := transcriptshare.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := transcriptshare.Encrypt(key, []byte("compressed replay"))
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

type createdTranscriptLink struct {
	ID           string `json:"id"`
	TranscriptID string `json:"transcript_id"`
	Token        string `json:"token"`
	ExpiresAt    int64  `json:"expires_at"`
	Size         int64  `json:"size"`
}

func TestTranscriptShareManagementRequiresSessionAndCSRF(t *testing.T) {
	f := newTranscriptShareFixture(t)
	alice := f.login(t, "alice", "password-alice")
	transcriptID := ids.New()
	envelope := sealedReplay(t)

	if response := f.raw(t, http.MethodPost, createPath(transcriptID, 60_000), envelope, nil, ""); response.status != http.StatusUnauthorized {
		t.Fatalf("anonymous create = %d", response.status)
	}
	if response := f.raw(t, http.MethodPost, createPath(transcriptID, 60_000), envelope, alice, ""); response.status != http.StatusForbidden {
		t.Fatalf("create without csrf = %d", response.status)
	}
	if response := f.raw(t, http.MethodGet, "/share/transcripts", nil, nil, ""); response.status != http.StatusUnauthorized {
		t.Fatalf("anonymous list = %d", response.status)
	}
	response := f.raw(t, http.MethodPost, createPath(transcriptID, 60*60_000), envelope, alice, alice.csrf)
	if response.status != http.StatusOK {
		t.Fatalf("create = %d %s", response.status, response.body)
	}
	var created createdTranscriptLink
	if err := json.Unmarshal(response.body, &created); err != nil {
		t.Fatal(err)
	}
	if created.Token == "" || created.TranscriptID != transcriptID || created.Size != int64(len(envelope)) {
		t.Fatalf("created = %+v", created)
	}
	if response := f.raw(t, http.MethodPost, "/share/transcripts/"+created.ID+"/revoke", nil, alice, ""); response.status != http.StatusForbidden {
		t.Fatalf("revoke without csrf = %d", response.status)
	}
}

func TestTranscriptShareListScopesAndRevokeIsOwnerOnly(t *testing.T) {
	f := newTranscriptShareFixture(t)
	alice := f.login(t, "alice", "password-alice")
	bob := f.login(t, "bob", "password-bob")
	first, second := ids.New(), ids.New()
	var ids []string
	for _, transcriptID := range []string{first, second} {
		response := f.raw(t, http.MethodPost, createPath(transcriptID, 0), sealedReplay(t), alice, alice.csrf)
		if response.status != http.StatusOK {
			t.Fatalf("create = %d %s", response.status, response.body)
		}
		var created createdTranscriptLink
		_ = json.Unmarshal(response.body, &created)
		ids = append(ids, created.ID)
	}
	listed := f.call(t, http.MethodGet, "/share/transcripts?transcript_id="+first, nil, alice, "", nil)
	links, _ := listed.body["links"].([]any)
	if listed.status != http.StatusOK || len(links) != 1 {
		t.Fatalf("scoped list = %d %v", listed.status, listed.body)
	}
	if _, hasToken := links[0].(map[string]any)["token"]; hasToken {
		t.Fatal("list leaks the token")
	}
	if listed := f.call(t, http.MethodGet, "/share/transcripts", nil, bob, "", nil); len(listed.body["links"].([]any)) != 0 {
		t.Fatalf("bob sees alice's links: %v", listed.body)
	}
	if call := f.call(t, http.MethodPost, "/share/transcripts/"+ids[0]+"/revoke", nil, bob, bob.csrf, nil); call.status != http.StatusNotFound {
		t.Fatalf("bob revoke = %d", call.status)
	}
	if call := f.call(t, http.MethodPost, "/share/transcripts/"+ids[0]+"/revoke", nil, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("alice revoke = %d %v", call.status, call.body)
	}
}

func TestTranscriptReplayPublicDataAndPage(t *testing.T) {
	f := newTranscriptShareFixture(t)
	alice := f.login(t, "alice", "password-alice")
	envelope := sealedReplay(t)
	response := f.raw(t, http.MethodPost, createPath(ids.New(), 60*60_000), envelope, alice, alice.csrf)
	var created createdTranscriptLink
	if err := json.Unmarshal(response.body, &created); err != nil {
		t.Fatal(err)
	}

	page := f.raw(t, http.MethodGet, "/share/replay/"+created.Token, nil, nil, "")
	if page.status != http.StatusOK || !strings.Contains(string(page.body), "<html>app /</html>") || page.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("page = %d %q cache=%q", page.status, page.body, page.header.Get("Cache-Control"))
	}
	data := f.raw(t, http.MethodGet, "/share/replay/"+created.Token+"/data", nil, nil, "")
	if data.status != http.StatusOK || !bytes.Equal(data.body, envelope) {
		t.Fatalf("data = %d (%d bytes)", data.status, len(data.body))
	}
	if data.header.Get("Cache-Control") != "no-store" || data.header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("data headers = %v", data.header)
	}

	if call := f.call(t, http.MethodPost, "/share/transcripts/"+created.ID+"/revoke", nil, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("revoke = %d", call.status)
	}
	if gone := f.raw(t, http.MethodGet, "/share/replay/"+created.Token+"/data", nil, nil, ""); gone.status != http.StatusGone || bytes.Contains(gone.body, envelope) {
		t.Fatalf("revoked data = %d", gone.status)
	}

	response = f.raw(t, http.MethodPost, createPath(ids.New(), 60_000), envelope, alice, alice.csrf)
	var expiring createdTranscriptLink
	_ = json.Unmarshal(response.body, &expiring)
	f.now.Add(time.Minute.Milliseconds())
	if gone := f.raw(t, http.MethodGet, "/share/replay/"+expiring.Token+"/data", nil, nil, ""); gone.status != http.StatusGone {
		t.Fatalf("expired data = %d", gone.status)
	}
	if missing := f.raw(t, http.MethodGet, "/share/replay/unknown-token/data", nil, nil, ""); missing.status != http.StatusNotFound {
		t.Fatalf("unknown token = %d", missing.status)
	}
}

func TestTranscriptReplayDataThrottlesUnknownTokens(t *testing.T) {
	f := newTranscriptShareFixture(t)
	for i := 0; i < 100; i++ {
		response := f.raw(t, http.MethodGet, "/share/replay/guess-"+strconv.Itoa(i)+"/data", nil, nil, "")
		if response.status == http.StatusTooManyRequests {
			return
		}
		if response.status != http.StatusNotFound {
			t.Fatalf("guess status = %d", response.status)
		}
	}
	t.Fatal("unknown token guesses were never throttled")
}

func TestTranscriptShareCreateRejectsOversizeBody(t *testing.T) {
	f := newTranscriptShareFixture(t)
	alice := f.login(t, "alice", "password-alice")
	body := make([]byte, transcriptshare.MaxEnvelopeBytes+1)
	copy(body, "NXRS\x01")
	response := f.raw(t, http.MethodPost, createPath(ids.New(), 0), body, alice, alice.csrf)
	if response.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize = %d", response.status)
	}
	var failure struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.body, &failure); err != nil || !strings.Contains(failure.Error.Message, "MiB") {
		t.Fatalf("oversize body = %s", response.body)
	}
}

func TestTranscriptShareRoutesAbsentWithoutStore(t *testing.T) {
	f := newPreviewFixture(t)
	f.createUser(t, "carol")
	carol := f.login(t, "carol", "password-carol")
	if call := f.call(t, http.MethodGet, "/share/transcripts", nil, carol, "", nil); call.status != http.StatusNotFound && call.status != http.StatusMethodNotAllowed {
		t.Fatalf("list without a store = %d", call.status)
	}
}

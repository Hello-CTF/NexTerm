package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// Everything the account shared before the switch and that keeps working can be ended while it is encrypted.
func TestEncryptedAccountEndsItsShares(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app := w.app(t, "alice")
	app.sync(t)
	alice, bob := w.loginAs(t, "alice", "browser"), w.loginAs(t, "bob", "browser")
	tokens := []string{}
	for range 2 {
		request := need(http.NewRequest(http.MethodPost, w.http.URL+createPath(ids.New(), 60*60_000), strings.NewReader(string(sealedReplay(t)))))
		request.Header.Set("Content-Type", "application/octet-stream")
		request.Header.Set("X-NexTerm-CSRF", alice.csrf)
		request.AddCookie(alice.cookie)
		response := need(http.DefaultClient.Do(request))
		var created createdTranscriptLink
		if err := json.NewDecoder(response.Body).Decode(&created); err != nil || created.Token == "" {
			t.Fatalf("create = %d, %v", response.StatusCode, err)
		}
		_ = response.Body.Close()
		tokens = append(tokens, created.Token)
	}
	db, now := w.database.GORM(), time.Now().UnixMilli()
	device, share := ids.New(), ids.New()
	var bobID string
	if err := w.db.QueryRow("SELECT id FROM app_user WHERE username = 'bob'").Scan(&bobID); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&store.UserDevice{ID: device, UserID: w.userID, Name: "box", Kind: "agent", CreatedAt: now},
		&store.HostShare{ID: share, OwnerID: w.userID, DeviceID: device, RecipientID: bobID, Permission: "read", CreatedAt: now, ExpiresAt: now + 3_600_000},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	w.prepareEnable(t, app)
	if result := need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword})); !result.Done {
		t.Fatalf("start = %+v", result.Problem)
	}
	open := func(token string) int {
		return w.call(t, http.MethodGet, "/share/replay/"+token+"/data", nil, nil, "", nil).status
	}

	links := need(app.Remote().ListTranscriptLinks(ctx, "")).Links
	if len(links) != 2 || open(tokens[0]) != http.StatusOK {
		t.Fatalf("links = %+v", links)
	}
	need(app.Remote().RevokeTranscriptLink(ctx, links[0].ID))
	if _, err := app.Remote().CreateTranscriptLink(ctx, ids.New(), "", 60_000, sealedReplay(t)); err == nil {
		t.Error("an encrypted account made a new link")
	}

	// The page of the account can end the other one, and nobody else can.
	path := "/share/transcripts/" + links[1].ID + "/revoke"
	if call := w.call(t, http.MethodPost, path, map[string]any{}, bob, bob.csrf, nil); call.status != http.StatusNotFound {
		t.Errorf("bob = %d", call.status)
	}
	alice = w.loginAs(t, "alice", "browser")
	if call := w.call(t, http.MethodPost, path, map[string]any{}, alice, "", nil); call.status != http.StatusForbidden {
		t.Errorf("without the CSRF token = %d", call.status)
	}
	if call := w.call(t, http.MethodGet, "/share/transcripts", nil, alice, "", nil); call.status != http.StatusOK || strings.Contains(need(jsonText(call.body)), "token") {
		t.Errorf("list = %d %v", call.status, call.body)
	}
	if call := w.call(t, http.MethodPost, path, map[string]any{}, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Errorf("revoke = %d %v", call.status, call.body)
	}
	for _, token := range tokens {
		if status := open(token); status != http.StatusGone {
			t.Errorf("replay after the revocation = %d", status)
		}
	}

	shares := need(app.Remote().ListHostShares(ctx))
	if len(shares.Shares) != 1 || shares.Shares[0].ID != share {
		t.Fatalf("host shares = %+v", shares)
	}
	need(app.Remote().RevokeHostShare(ctx, share))
	if left := need(app.Remote().ListHostShares(ctx)); left.Shares[0].RevokedAt == 0 {
		t.Error("the host share is still valid")
	}
}

func jsonText(value any) (string, error) {
	raw, err := json.Marshal(value)
	return string(raw), err
}

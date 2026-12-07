package sharing

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/ids"
)

// TestTranscriptLinkLifecycleOnDatabase runs the transcript share link rows through every supported backend:
// create with its audit in one transaction, owner-scoped listing, token resolution, revoke and the sweep.
func TestTranscriptLinkLifecycleOnDatabase(t *testing.T) {
	database := dbtest.NewFixture(t).OpenStore(t)
	accounts := account.New(database.GORM())
	now := time.Now().UnixMilli()
	dir := filepath.Join(t.TempDir(), "transcript-shares")
	service, err := New(Config{DB: database.GORM(), Accounts: accounts}, WithNow(func() int64 { return now }), WithTranscriptStore(dir))
	if err != nil {
		t.Fatal(err)
	}
	fixture := &serviceFixture{service: service, accounts: accounts, db: database.GORM(), now: now}
	ctx := context.Background()
	alice := fixture.identity(fixture.createUser(t, "alice"))
	bob := fixture.identity(fixture.createUser(t, "bob"))
	transcriptID := ids.New()
	envelope := testEnvelope(t, "replay")

	link, token, err := service.CreateTranscriptLink(ctx, alice, transcriptID, "标签", time.Hour, bytes.NewReader(envelope))
	if err != nil {
		t.Fatal(err)
	}
	if links, err := service.ListTranscriptLinks(ctx, alice, transcriptID); err != nil || len(links) != 1 || links[0].Label != "标签" {
		t.Fatalf("alice links = %+v %v", links, err)
	}
	if links, err := service.ListTranscriptLinks(ctx, bob, ""); err != nil || len(links) != 0 {
		t.Fatalf("bob links = %+v %v", links, err)
	}
	replay, err := service.OpenTranscriptReplay(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	served, err := io.ReadAll(replay.File)
	_ = replay.File.Close()
	if err != nil || !bytes.Equal(served, envelope) {
		t.Fatalf("served ciphertext mismatch: %v", err)
	}
	if err := service.RevokeTranscriptLink(ctx, alice, link.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.OpenTranscriptReplay(ctx, token); !errors.Is(err, ErrTranscriptLinkRevoked) {
		t.Fatalf("revoked err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, link.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("revoke kept the ciphertext")
	}
	service.now = func() int64 { return now + transcriptRowRetention.Milliseconds() + 2*time.Hour.Milliseconds() }
	if err := service.SweepTranscriptShares(ctx); err != nil {
		t.Fatal(err)
	}
	if links, err := service.ListTranscriptLinks(ctx, alice, ""); err != nil || len(links) != 0 {
		t.Fatalf("rows past retention kept: %+v %v", links, err)
	}
}

package sharing

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"github.com/Hello-CTF/NexTerm/internal/transcriptshare"
)

func newTranscriptFixture(t *testing.T) (*serviceFixture, string) {
	t.Helper()
	fixture := newServiceFixture(t)
	dir := filepath.Join(t.TempDir(), "transcript-shares")
	WithTranscriptStore(dir)(fixture.service)
	return fixture, dir
}

func testEnvelope(t *testing.T, plaintext string) []byte {
	t.Helper()
	key, err := transcriptshare.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := transcriptshare.Encrypt(key, []byte(plaintext))
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func readReplay(t *testing.T, replay *TranscriptReplay) []byte {
	t.Helper()
	defer replay.File.Close()
	data, err := io.ReadAll(replay.File)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTranscriptLinkCreateResolveAndAudit(t *testing.T) {
	fixture, dir := newTranscriptFixture(t)
	owner := fixture.createUser(t, "alice")
	transcriptID := ids.New()
	envelope := testEnvelope(t, "replay")

	link, token, err := fixture.service.CreateTranscriptLink(context.Background(), fixture.identity(owner), transcriptID, " build ", 0, bytes.NewReader(envelope))
	if err != nil {
		t.Fatal(err)
	}
	if link.OwnerID != owner.ID || link.TranscriptID != transcriptID || link.Label != "build" || link.Size != int64(len(envelope)) {
		t.Fatalf("link = %+v", link)
	}
	if link.ExpiresAt != fixture.now+defaultTranscriptLinkTTL.Milliseconds() {
		t.Fatalf("expiresAt = %d, want the 24h default", link.ExpiresAt)
	}
	links := query.Use(fixture.db).ShareTranscriptLink
	row, err := links.WithContext(context.Background()).Where(links.ID.Eq(link.ID)).First()
	if err != nil {
		t.Fatal(err)
	}
	if row.TokenHash == token || row.TokenHash == "" {
		t.Fatal("raw token must not be stored")
	}
	stored, err := os.ReadFile(filepath.Join(dir, link.ID))
	if err != nil || !bytes.Equal(stored, envelope) {
		t.Fatalf("stored ciphertext mismatch: %v", err)
	}

	replay, err := fixture.service.OpenTranscriptReplay(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	if replay.Size != int64(len(envelope)) || !bytes.Equal(readReplay(t, replay), envelope) {
		t.Fatal("served ciphertext mismatch")
	}
	row, err = links.WithContext(context.Background()).Where(links.ID.Eq(link.ID)).First()
	if err != nil {
		t.Fatal(err)
	}
	if row.LastAccessedAt == nil {
		t.Fatal("last_accessed_at not updated")
	}
	if _, err := fixture.service.OpenTranscriptReplay(context.Background(), "no-such-token"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("unknown token err = %v", err)
	}
	if rows := fixture.auditRows(t, auditKindTranscriptCreate); len(rows) != 1 || rows[0]["transcript_id"] != transcriptID {
		t.Fatalf("create audits = %+v", rows)
	}
	access := fixture.auditRows(t, auditKindTranscriptAccess)
	if len(access) != 2 || access[0]["outcome"] != "allow" || access[1]["reason"] != "not_found" {
		t.Fatalf("access audits = %+v", access)
	}
}

func TestTranscriptLinkCreateRejectsBadInput(t *testing.T) {
	fixture, dir := newTranscriptFixture(t)
	owner := fixture.createUser(t, "alice")
	identity := fixture.identity(owner)
	ctx := context.Background()

	if _, _, err := fixture.service.CreateTranscriptLink(ctx, identity, "", "", 0, bytes.NewReader(testEnvelope(t, "x"))); err == nil {
		t.Fatal("empty transcript id accepted")
	}
	if _, _, err := fixture.service.CreateTranscriptLink(ctx, identity, ids.New(), "", time.Second, bytes.NewReader(testEnvelope(t, "x"))); err == nil {
		t.Fatal("ttl below minimum accepted")
	}
	if _, _, err := fixture.service.CreateTranscriptLink(ctx, identity, ids.New(), strings.Repeat("x", maxTranscriptLabelRunes+1), 0, bytes.NewReader(testEnvelope(t, "x"))); err == nil {
		t.Fatal("long label accepted")
	}
	_, _, err := fixture.service.CreateTranscriptLink(ctx, identity, ids.New(), "", 0, strings.NewReader("plaintext replay"))
	requireIPCCode(t, err, ipc.CodeBadParam)
	_, _, err = fixture.service.CreateTranscriptLink(ctx, identity, ids.New(), "", 0, strings.NewReader(""))
	requireIPCCode(t, err, ipc.CodeBadParam)

	oversize := io.MultiReader(bytes.NewReader([]byte("NXRS\x01")), io.LimitReader(zeroReader{}, transcriptshare.MaxEnvelopeBytes))
	if _, _, err := fixture.service.CreateTranscriptLink(ctx, identity, ids.New(), "", 0, oversize); !errors.Is(err, ErrTranscriptTooLarge) {
		t.Fatalf("oversize err = %v, want ErrTranscriptTooLarge", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("rejected uploads left files behind: %v", entries)
	}
	count, err := query.Use(fixture.db).ShareTranscriptLink.WithContext(ctx).Count()
	if err != nil || count != 0 {
		t.Fatalf("rejected uploads left rows: %d %v", count, err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestTranscriptLinkCreateAuditFailureRemovesFile(t *testing.T) {
	fixture, dir := newTranscriptFixture(t)
	owner := fixture.createUser(t, "alice")
	if err := fixture.db.Exec("DROP TABLE audit_log").Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixture.service.CreateTranscriptLink(context.Background(), fixture.identity(owner), ids.New(), "", 0, bytes.NewReader(testEnvelope(t, "x"))); err == nil {
		t.Fatal("create must fail when the audit write fails")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("file survived the rolled back create: %v", entries)
	}
}

func TestTranscriptLinkRevokeAndExpiry(t *testing.T) {
	fixture, dir := newTranscriptFixture(t)
	owner := fixture.createUser(t, "alice")
	other := fixture.createUser(t, "bob")
	ctx := context.Background()

	link, token, err := fixture.service.CreateTranscriptLink(ctx, fixture.identity(owner), ids.New(), "", time.Hour, bytes.NewReader(testEnvelope(t, "x")))
	if err != nil {
		t.Fatal(err)
	}
	requireIPCCode(t, fixture.service.RevokeTranscriptLink(ctx, fixture.identity(other), link.ID), ipc.CodeNotFound)
	if _, err := os.Stat(filepath.Join(dir, link.ID)); err != nil {
		t.Fatal("another account's revoke removed the ciphertext")
	}
	if err := fixture.service.RevokeTranscriptLink(ctx, fixture.identity(owner), link.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.RevokeTranscriptLink(ctx, fixture.identity(owner), link.ID); err != nil {
		t.Fatalf("repeated revoke: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, link.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("revoke kept the ciphertext")
	}
	if _, err := fixture.service.OpenTranscriptReplay(ctx, token); !errors.Is(err, ErrTranscriptLinkRevoked) {
		t.Fatalf("revoked err = %v", err)
	}

	_, expiringToken, err := fixture.service.CreateTranscriptLink(ctx, fixture.identity(owner), ids.New(), "", time.Hour, bytes.NewReader(testEnvelope(t, "x")))
	if err != nil {
		t.Fatal(err)
	}
	fixture.now += time.Hour.Milliseconds()
	if _, err := fixture.service.OpenTranscriptReplay(ctx, expiringToken); !errors.Is(err, ErrTranscriptLinkExpired) {
		t.Fatalf("expired err = %v", err)
	}
	revokes := fixture.auditRows(t, auditKindTranscriptRevoke)
	if len(revokes) != 3 || revokes[0]["outcome"] != "deny" || revokes[1]["outcome"] != "allow" {
		t.Fatalf("revoke audits = %+v", revokes)
	}
}

func TestTranscriptLinkListIsOwnerScoped(t *testing.T) {
	fixture, _ := newTranscriptFixture(t)
	alice := fixture.createUser(t, "alice")
	bob := fixture.createUser(t, "bob")
	ctx := context.Background()
	first, second := ids.New(), ids.New()
	for _, transcriptID := range []string{first, first, second} {
		if _, _, err := fixture.service.CreateTranscriptLink(ctx, fixture.identity(alice), transcriptID, "", 0, bytes.NewReader(testEnvelope(t, "x"))); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := fixture.service.CreateTranscriptLink(ctx, fixture.identity(bob), first, "", 0, bytes.NewReader(testEnvelope(t, "x"))); err != nil {
		t.Fatal(err)
	}
	all, err := fixture.service.ListTranscriptLinks(ctx, fixture.identity(alice), "")
	if err != nil || len(all) != 3 {
		t.Fatalf("alice all = %d %v", len(all), err)
	}
	scoped, err := fixture.service.ListTranscriptLinks(ctx, fixture.identity(alice), first)
	if err != nil || len(scoped) != 2 {
		t.Fatalf("alice scoped = %d %v", len(scoped), err)
	}
	for _, link := range scoped {
		if link.OwnerID != alice.ID || link.TranscriptID != first {
			t.Fatalf("foreign link listed: %+v", link)
		}
	}
	bobs, err := fixture.service.ListTranscriptLinks(ctx, fixture.identity(bob), "")
	if err != nil || len(bobs) != 1 {
		t.Fatalf("bob = %d %v", len(bobs), err)
	}
}

func TestTranscriptSweepRemovesEndedAndOrphanedContent(t *testing.T) {
	fixture, dir := newTranscriptFixture(t)
	owner := fixture.createUser(t, "alice")
	ctx := context.Background()
	identity := fixture.identity(owner)

	live, _, err := fixture.service.CreateTranscriptLink(ctx, identity, ids.New(), "", 2*time.Hour, bytes.NewReader(testEnvelope(t, "x")))
	if err != nil {
		t.Fatal(err)
	}
	expiring, _, err := fixture.service.CreateTranscriptLink(ctx, identity, ids.New(), "", time.Hour, bytes.NewReader(testEnvelope(t, "x")))
	if err != nil {
		t.Fatal(err)
	}
	orphan := ids.New()
	if err := os.WriteFile(filepath.Join(dir, orphan), []byte("NXRS\x01"), 0o600); err != nil {
		t.Fatal(err)
	}
	upload := filepath.Join(dir, transcriptUploadPrefix+"stale")
	if err := os.WriteFile(upload, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Inside the grace period a file without a row may be a create in flight: it stays.
	if err := fixture.service.SweepTranscriptShares(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{live.ID, expiring.ID, orphan, transcriptUploadPrefix + "stale"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s swept too early", name)
		}
	}

	fixture.now += time.Hour.Milliseconds() + transcriptOrphanGrace.Milliseconds()/2
	stale := time.UnixMilli(fixture.now).Add(-transcriptOrphanGrace)
	for _, path := range []string{filepath.Join(dir, orphan), upload} {
		if err := os.Chtimes(path, stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.service.SweepTranscriptShares(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, live.ID)); err != nil {
		t.Fatal("live link content swept")
	}
	for _, name := range []string{expiring.ID, orphan, transcriptUploadPrefix + "stale"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s not swept", name)
		}
	}
	links := query.Use(fixture.db).ShareTranscriptLink
	if count, _ := links.WithContext(ctx).Count(); count != 2 {
		t.Fatalf("rows within retention dropped: %d", count)
	}

	fixture.now += transcriptRowRetention.Milliseconds() + time.Hour.Milliseconds()
	if err := fixture.service.SweepTranscriptShares(ctx); err != nil {
		t.Fatal(err)
	}
	if count, _ := links.WithContext(ctx).Count(); count != 0 {
		t.Fatalf("rows past retention kept: %d", count)
	}
}

func TestTranscriptLinksDisabledWithoutStore(t *testing.T) {
	fixture := newServiceFixture(t)
	owner := fixture.createUser(t, "alice")
	if fixture.service.TranscriptSharesEnabled() {
		t.Fatal("enabled without a store directory")
	}
	_, _, err := fixture.service.CreateTranscriptLink(context.Background(), fixture.identity(owner), ids.New(), "", 0, bytes.NewReader(testEnvelope(t, "x")))
	if !errors.Is(err, ErrTranscriptSharesDisabled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := fixture.service.OpenTranscriptReplay(context.Background(), "token"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("open err = %v", err)
	}
}

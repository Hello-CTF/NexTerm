package store

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func insertAuditAt(t *testing.T, db *Store, ts int64, kind string) {
	t.Helper()
	_, err := db.DB().Exec(`INSERT INTO audit_log(ts, source, kind, payload_json)
VALUES(?, 'user', ?, '{"test":true}')`, ts, kind)
	if err != nil {
		t.Fatal(err)
	}
}

func insertCommandAt(t *testing.T, db *Store, ts int64, cmd string) {
	t.Helper()
	_, err := db.DB().Exec(`INSERT INTO command_log(session_id, tab_id, asset_id, command, source, started_at, finished_at)
VALUES('session', 'tab', 'asset', ?, 'test', ?, ?)`, cmd, ts, ts)
	if err != nil {
		t.Fatal(err)
	}
}

func requireTableCount(t *testing.T, db *Store, table string, want int) {
	t.Helper()
	var count int
	if err := db.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("%s count=%d, want %d", table, count, want)
	}
}

func TestRetentionAgeAndCount(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	now := time.Now()
	for _, row := range []struct {
		kind string
		ts   int64
	}{
		{"old-1", now.Add(-3 * time.Hour).UnixMilli()},
		{"old-2", now.Add(-2 * time.Hour).UnixMilli()},
		{"recent-1", now.Add(-30 * time.Minute).UnixMilli()},
		{"recent-2", now.Add(-20 * time.Minute).UnixMilli()},
		{"recent-3", now.Add(-10 * time.Minute).UnixMilli()},
	} {
		insertAuditAt(t, db, row.ts, row.kind)
		insertCommandAt(t, db, row.ts, row.kind)
	}

	policy := RetentionPolicy{
		AuditMaxAge:     time.Hour,
		AuditMaxCount:   2,
		CommandMaxAge:   time.Hour,
		CommandMaxCount: 2,
	}
	result, err := db.EnforceRetention(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if result.AuditDeleted != 3 || result.CommandsDeleted != 3 {
		t.Fatalf("retention result=%+v, want three deletions per table", result)
	}
	audits, err := db.AuditQuery(ctx, AuditQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 2 || audits[0].Kind != "recent-3" || audits[1].Kind != "recent-2" {
		t.Fatalf("remaining audits=%+v", audits)
	}
	requireTableCount(t, db, "command_log", 2)

	repeated, err := db.EnforceRetention(ctx, policy)
	if err != nil || repeated != (RetentionResult{}) {
		t.Fatalf("repeat result=%+v err=%v", repeated, err)
	}
	status := db.RetentionStatus()
	if status.LastError != "" || status.LastAttemptAt.IsZero() || status.LastSuccessAt.IsZero() {
		t.Fatalf("retention status=%+v", status)
	}
}

func TestRetentionFailureLogsAndRecovers(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	db, err := OpenInMemoryWithOptions(ctx, OpenOptions{Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	insertAuditAt(t, db, old, "expired")
	insertCommandAt(t, db, old, "expired")
	_, err = db.DB().Exec(`CREATE TRIGGER fail_command_retention BEFORE DELETE ON command_log
BEGIN SELECT RAISE(ABORT, 'injected retention failure'); END`)
	if err != nil {
		t.Fatal(err)
	}

	policy := RetentionPolicy{AuditMaxAge: time.Hour, CommandMaxAge: time.Hour}
	if _, err := db.EnforceRetention(ctx, policy); err == nil {
		t.Fatal("expected injected cleanup failure")
	}
	requireTableCount(t, db, "audit_log", 0)
	requireTableCount(t, db, "command_log", 1)
	status := db.RetentionStatus()
	if !strings.Contains(status.LastError, "injected retention failure") || status.LastAttemptAt.IsZero() || !status.LastSuccessAt.IsZero() {
		t.Fatalf("failure status=%+v", status)
	}
	if output := logs.String(); !strings.Contains(output, "store retention cleanup failed") || !strings.Contains(output, "injected retention failure") {
		t.Fatalf("cleanup logs=%q", output)
	}

	if _, err := db.DB().Exec("DROP TRIGGER fail_command_retention"); err != nil {
		t.Fatal(err)
	}
	result, err := db.EnforceRetention(ctx, policy)
	if err != nil || result.AuditDeleted != 0 || result.CommandsDeleted != 1 {
		t.Fatalf("recovery result=%+v err=%v", result, err)
	}
	requireTableCount(t, db, "audit_log", 0)
	requireTableCount(t, db, "command_log", 0)
	status = db.RetentionStatus()
	if status.LastError != "" || status.LastSuccessAt.IsZero() {
		t.Fatalf("recovery status=%+v", status)
	}
}

func TestRetentionOrphanHitlCleanupWithoutRuns(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	if err := db.HitlRunSave(ctx, "orphan-run", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnforceRetention(ctx, RetentionPolicy{AIRunMaxAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.HitlRunList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("orphan HITL rows survived retention: %+v", rows)
	}
}

func TestRetentionDisabledAndRejectsNegativeLimits(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := OpenInMemoryWithOptions(ctx, OpenOptions{Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	insertAuditAt(t, db, old, "old")
	insertCommandAt(t, db, old, "old")
	if result, err := db.EnforceRetention(ctx, RetentionPolicy{}); err != nil || result != (RetentionResult{}) {
		t.Fatalf("disabled result=%+v err=%v", result, err)
	}
	requireTableCount(t, db, "audit_log", 1)
	requireTableCount(t, db, "command_log", 1)

	for name, policy := range map[string]RetentionPolicy{
		"audit age":     {AuditMaxAge: -time.Second},
		"audit count":   {AuditMaxCount: -1},
		"command age":   {CommandMaxAge: -time.Second},
		"command count": {CommandMaxCount: -1},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.EnforceRetention(ctx, policy)
			requireCode(t, err, ipc.CodeBadParam)
			if db.RetentionStatus().LastError == "" {
				t.Fatal("validation failure was not health-visible")
			}
		})
	}
}

func TestRetentionSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	insertAuditAt(t, db, old, "old")
	insertCommandAt(t, db, old, "old")
	policy := RetentionPolicy{AuditMaxAge: time.Hour, CommandMaxAge: time.Hour}
	if result, err := db.EnforceRetention(ctx, policy); err != nil || result.AuditDeleted != 1 || result.CommandsDeleted != 1 {
		t.Fatalf("first result=%+v err=%v", result, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	requireTableCount(t, reopened, "audit_log", 0)
	requireTableCount(t, reopened, "command_log", 0)
	if result, err := reopened.EnforceRetention(ctx, policy); err != nil || result != (RetentionResult{}) {
		t.Fatalf("post-restart result=%+v err=%v", result, err)
	}
}

func TestRetentionReopenPreservesStoreAndVaultRows(t *testing.T) {
	ctx := context.Background()
	db, path := fileStore(t)
	credentialID := "credential-retention-migration"
	if _, err := db.CredentialPut(ctx, CredentialInput{
		ID: credentialID, Name: "kept", Kind: "password", Nonce: []byte{1, 2, 3}, Blob: []byte{4, 5, 6}, KEKHint: "master:test",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	insertAuditAt(t, db, now, "kept")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	credential, err := reopened.CredentialGetRow(ctx, credentialID)
	if err != nil || !bytes.Equal(credential.Nonce, []byte{1, 2, 3}) || !bytes.Equal(credential.Blob, []byte{4, 5, 6}) || credential.KEKHint != "master:test" {
		t.Fatalf("credential=%+v err=%v", credential, err)
	}
	requireTableCount(t, reopened, "audit_log", 1)
	var count int
	if err := reopened.DB().QueryRow("SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?", "idx_audit_retention").Scan(&count); err != nil || count != 1 {
		t.Fatalf("index idx_audit_retention count=%d err=%v", count, err)
	}
}

func TestRetentionBatchLogsAreObservableWithoutContent(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	db, err := OpenInMemoryWithOptions(ctx, OpenOptions{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	insertAuditAt(t, db, old, "sensitive-audit-kind")
	insertCommandAt(t, db, old, "sensitive-command")
	if _, err := db.EnforceRetention(ctx, RetentionPolicy{AuditMaxAge: time.Hour, CommandMaxAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	output := logs.String()
	for _, want := range []string{"retention batch committed", "batch=1", "selected=1", "deleted=1", "duration_ms=", "lock_wait_ms="} {
		if !strings.Contains(output, want) {
			t.Fatalf("retention logs do not contain %q: %s", want, output)
		}
	}
	for _, sensitive := range []string{"sensitive-audit-kind", "sensitive-command"} {
		if strings.Contains(output, sensitive) {
			t.Fatalf("retention logs expose %q: %s", sensitive, output)
		}
	}
}

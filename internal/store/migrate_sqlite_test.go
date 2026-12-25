package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

// oldDatabase is a database whose table of conversations, to which other tables refer, needs a changed column.
func oldDatabase(t *testing.T, statements ...string) string {
	t.Helper()
	db, path := fileStore(t)
	conversation, err := db.ConvCreate(t.Context(), "kept", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RunInsert(t.Context(), RunRow{ID: "kept", ConversationID: conversation.ID, Status: RunStatusRunning}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw := openRaw(t, path)
	for _, statement := range append(statements, "PRAGMA writable_schema = ON",
		"UPDATE sqlite_master SET sql = replace(sql, '`title` text', '`title` varchar(10)') WHERE name = 'ai_conversation'") {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// openRaw opens one connection without foreign keys.
func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteURL(path).String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// content is the schema and the rows of the tables the tests write to.
func content(t *testing.T, path string) (lines []string) {
	t.Helper()
	rows, err := openRaw(t, path).Query(`SELECT name || COALESCE(sql, '') FROM sqlite_master
		UNION ALL SELECT 'run ' || id || conversation_id FROM ai_run
		UNION ALL SELECT 'conversation ' || id || title FROM ai_conversation ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func hasOldColumn(lines []string) bool {
	return slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "`title` varchar(10)") })
}

// requireForeignKeys looks at every connection the pool can have.
func requireForeignKeys(t *testing.T, db *Store) {
	t.Helper()
	for range db.DB().Stats().MaxOpenConnections {
		conn, err := db.DB().Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var on int
		if err := conn.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
			t.Fatalf("foreign_keys = %d, %v", on, err)
		}
	}
}

func TestMigrationOfAParentTableKeepsItsChildren(t *testing.T) {
	path := oldDatabase(t)
	if !hasOldColumn(content(t, path)) {
		t.Fatal("the database is not an old one")
	}
	for range 2 {
		db, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.RunGet(t.Context(), "kept"); err != nil {
			t.Fatalf("the row that refers to the changed table: %v", err)
		}
		requireForeignKeys(t, db)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if hasOldColumn(content(t, path)) {
			t.Fatal("the column was not changed")
		}
	}
}

func TestMigrationOpensADatabaseWithBrokenReferences(t *testing.T) {
	path := oldDatabase(t, "UPDATE ai_run SET conversation_id = 'gone'")
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if run, err := db.RunGet(t.Context(), "kept"); err != nil || run.ConversationID != "gone" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	if hasOldColumn(content(t, path)) {
		t.Fatal("the column was not changed")
	}
}

func TestFailedMigrationLeavesTheDatabaseAsItWas(t *testing.T) {
	// The last step, a unique index over user names, fails after the table was changed.
	user := "INSERT INTO app_user (id, username, role, password_hash, state, created_at, updated_at) VALUES "
	path := oldDatabase(t, "DROP INDEX idx_app_user_username",
		user+"('1', 'ann', 'user', '', 'active', 0, 0)", user+"('2', 'ANN', 'user', '', 'active', 0, 0)")
	before := content(t, path)
	if db, err := Open(t.Context(), path); err == nil {
		_ = db.Close()
		t.Fatal("the migration did not fail")
	}
	if after := content(t, path); !slices.Equal(before, after) {
		t.Fatalf("the database changed\nfrom %q\nto   %q", before, after)
	}
}

func TestMigrateSQLiteIsolation(t *testing.T) {
	_, path := fileStore(t)
	db, err := OpenWithOptions(t.Context(), path, OpenOptions{BusyTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conversation, err := db.ConvCreate(t.Context(), "kept", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RunInsert(t.Context(), RunRow{ID: "kept", ConversationID: conversation.ID, Status: RunStatusRunning}); err != nil {
		t.Fatal(err)
	}
	before := content(t, path)
	change := func(tx *gorm.DB) error { return tx.Exec("CREATE TABLE changed (id text)").Error }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	failure := errors.New("failure")
	for name, test := range map[string]struct {
		ctx  context.Context
		step func(tx *gorm.DB) error
		want error
	}{
		"a new broken reference": {t.Context(), func(tx *gorm.DB) error {
			return errors.Join(change(tx), tx.Exec("DELETE FROM ai_conversation").Error)
		}, errForeignKeysBroken},
		"an error": {t.Context(), func(tx *gorm.DB) error { return errors.Join(change(tx), failure) }, failure},
		"a write of another connection": {t.Context(), func(tx *gorm.DB) error {
			if _, err := db.ConvCreate(t.Context(), "between", map[string]any{}); !IsBusy(err) {
				t.Errorf("a write during the migration = %v, want busy", err)
			}
			return failure
		}, failure},
		"a canceled start": {ctx, func(tx *gorm.DB) error { cancel(); return errors.Join(change(tx), ctx.Err()) }, context.Canceled},
	} {
		if err := db.migrateSQLite(test.ctx, test.step); !errors.Is(err, test.want) {
			t.Errorf("%s: %v, want %v", name, err, test.want)
		}
		requireForeignKeys(t, db)
		if after := content(t, path); !slices.Equal(before, after) {
			t.Errorf("%s changed the database", name)
		}
	}
}

// Every process has a pool and a lock of its own, so the lock within one process is left out here.
func TestProcessesMigrateAtTheSameTime(t *testing.T) {
	path := oldDatabase(t)
	var group sync.WaitGroup
	failures := make(chan error, 4)
	for range cap(failures) {
		db, err := openDB(sqliteDSN(path, defaultBusyTimeoutMS), 8)
		if err != nil {
			t.Fatal(err)
		}
		s := newStore(db, nil)
		t.Cleanup(func() { _ = s.Close() })
		group.Go(func() { failures <- s.migrateSQLite(t.Context(), s.migrateSchema) })
	}
	group.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Error(err)
		}
	}
	if lines := content(t, path); hasOldColumn(lines) || !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, "run kept") }) {
		t.Fatal("the column is old or the row is gone")
	}
}

func TestMemoryDatabaseSurvivesItsMigration(t *testing.T) {
	db, err := OpenInMemory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ConvCreate(t.Context(), "x", map[string]any{}); err != nil {
		t.Fatal(err)
	}
}

package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/db/sqlitedriver"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type Store struct {
	backend Backend
	db      *gorm.DB
	// q is this Store's immutable GORM Gen template: building all table DAOs on
	// every call dominated store allocations. Each Store owns its own template,
	// so handles for different databases or dialects never share one.
	q *query.Query

	sqlDB           *sql.DB
	keepAlive       *sql.Conn
	logger          *slog.Logger
	retention       retentionState
	aiHistoryShared atomic.Bool
	writes          writeWatchers
	settingUpdateMu sync.Mutex

	// hops is set on a store bound to a transaction, see onTx.
	hops map[string]connectionHopRead

	protectorMu sync.RWMutex
	protector   SecretProtector

	linkedUser atomic.Pointer[func(context.Context) (string, bool)]
}

type OpenOptions struct {
	Logger *slog.Logger
	// BusyTimeout overrides the SQLite busy_timeout pragma applied to every
	// pooled connection; zero keeps the 30s production default. The modernc
	// busy handler cannot be interrupted once it starts waiting — neither
	// cancelling the statement context nor closing the pool stops it — so
	// tests that close or shut down while a write may be contended set a
	// short value to bound the wait instead of weakening the default.
	BusyTimeout time.Duration
}

const defaultBusyTimeoutMS = 30000

func (o OpenOptions) busyTimeoutMS() (int64, error) {
	if o.BusyTimeout < 0 {
		return 0, badParam(msg.Errorf("busy timeout cannot be negative"))
	}
	if o.BusyTimeout == 0 {
		return defaultBusyTimeoutMS, nil
	}
	if ms := o.BusyTimeout.Milliseconds(); ms > 0 {
		return ms, nil
	}
	return 1, nil
}

func Open(ctx context.Context, path string) (*Store, error) {
	return OpenWithOptions(ctx, path, OpenOptions{})
}

func OpenWithOptions(ctx context.Context, path string, options OpenOptions) (*Store, error) {
	if path == "" {
		return nil, badParam(msg.Errorf("The database path cannot be empty"))
	}
	busyTimeoutMS, err := options.busyTimeoutMS()
	if err != nil {
		return nil, err
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, ipc.WrapError(ipc.CodeIO, msg.Sprintf("Failed to create the database directory: %s", err.Error()), err)
		}
	}
	if err := prepareDatabaseFile(path); err != nil {
		return nil, ipc.WrapError(ipc.CodeIO, msg.Sprintf("Failed to prepare the database file: %s", err.Error()), err)
	}
	var s *Store
	for attempt := 0; ; attempt++ {
		db, err := openDB(sqliteDSN(path, busyTimeoutMS), 8)
		if err == nil {
			s = newStore(db, options.Logger)
			err = s.rejectPreGormSchema(ctx)
			if err == nil {
				err = s.migrate(ctx)
			}
			if err != nil {
				_ = s.Close()
				s = nil
			}
		}
		if err == nil {
			break
		}
		if !IsBusy(err) || attempt >= 9 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(100*(attempt+1)) * time.Millisecond):
		}
	}
	if err := hardenDatabaseFiles(path); err != nil {
		_ = s.Close()
		return nil, ipc.WrapError(ipc.CodeIO, msg.Sprintf("Failed to protect the database file: %s", err.Error()), err)
	}
	return s, nil
}

func OpenInMemory(ctx context.Context) (*Store, error) {
	return OpenInMemoryWithOptions(ctx, OpenOptions{})
}

func OpenInMemoryWithOptions(ctx context.Context, options OpenOptions) (*Store, error) {
	busyTimeoutMS, err := options.busyTimeoutMS()
	if err != nil {
		return nil, err
	}
	dsn := "file:nexterm-" + ids.New() + "?mode=memory&cache=shared" + pragmaQuery(true, busyTimeoutMS)
	db, err := openDB(dsn, 2)
	if err != nil {
		return nil, err
	}
	s := newStore(db, options.Logger)
	if err := s.migrate(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	keepAlive, err := s.sqlDB.Conn(context.Background())
	if err != nil {
		_ = s.Close()
		return nil, dbError(err)
	}
	s.keepAlive = keepAlive
	return s, nil
}

func newStore(db *gorm.DB, logger *slog.Logger) *Store {
	if logger == nil {
		logger = slog.Default()
	}
	_ = db.Callback().Create().Before("gorm:create").Register("nexterm:conflict_conditions", preserveConflictConditions)
	registerSlowQueryCallbacks(db, logger)
	sqlDB, _ := db.DB()
	s := &Store{db: db, q: NewQuery(db), sqlDB: sqlDB, logger: logger, backend: BackendSQLite}
	s.aiHistoryShared.Store(true)
	return s
}

func openDB(dsn string, maxConnections int) (*gorm.DB, error) {
	config := &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
	db, err := gorm.Open(&sqlite.Dialector{DriverName: sqlitedriver.Name, DSN: dsn}, config)
	if err != nil {
		return nil, dbError(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, dbError(err)
	}
	sqlDB.SetMaxOpenConns(maxConnections)
	sqlDB.SetMaxIdleConns(maxConnections)
	return db, nil
}

func sqliteDSN(path string, busyTimeoutMS int64) string {
	u := sqliteURL(path)
	u.RawQuery = strings.TrimPrefix(pragmaQuery(false, busyTimeoutMS), "&")
	return u.String()
}

func sqliteURL(path string) *url.URL {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" && len(path) >= 2 && path[1] == ':' {
		path = "/" + path
	}
	return &url.URL{Scheme: "file", Path: path}
}

func pragmaQuery(memory bool, busyTimeoutMS int64) string {
	query := fmt.Sprintf("&_pragma=foreign_keys(1)&_pragma=busy_timeout(%d)&_pragma=synchronous(NORMAL)&_txlock=immediate", busyTimeoutMS)
	if !memory {
		query += "&_pragma=journal_mode(WAL)"
	}
	return query
}

// rejectPreGormSchema refuses a database carrying a schema_migrations table. It runs on the normal connection before any
// AutoMigrate so the old tables are never altered; it never opens the file
// with immutable=1, which is unsafe for a database another process may write.
func (s *Store) rejectPreGormSchema(ctx context.Context) error {
	var name string
	err := s.sqlDB.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return dbError(err)
	}
	return ipc.NewError(ipc.CodeUnsupported, msg.T("This database is not supported (it contains a schema_migrations table), and its tables were not modified; move the database file away and restart to create a new database"))
}

func (s *Store) DB() *sql.DB {
	return s.sqlDB
}

func (s *Store) GORM() *gorm.DB {
	return s.db
}

// Query returns this Store's cached GORM Gen query template, bound to GORM().
// Bind its DAOs to a transaction with QueryOn(s.GORM(), tx, dao).
func (s *Store) Query() *query.Query { return s.q }

func (s *Store) Backend() Backend { return s.backend }

func (s *Store) Close() error {
	if s.keepAlive != nil {
		_ = s.keepAlive.Close()
		s.keepAlive = nil
	}
	return s.sqlDB.Close()
}

func EnsureID(id string) error {
	if !ids.Valid(id) {
		return badParam(msg.Errorf("ID has an invalid format"))
	}
	return nil
}

func ParseJSONOr(raw string) json.RawMessage {
	if !json.Valid([]byte(raw)) {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(raw)
}

func dbError(err error) error {
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return err
	}
	return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
}

func migrateError(err error) error {
	return ipc.WrapError(ipc.CodeDBMigrate, msg.Sprintf("Database migration error: %s", err.Error()), err)
}

func badParam(err error) error {
	return ipc.BadParam(err)
}

func notFound(what string) error {
	return ipc.NewError(ipc.CodeNotFound, msg.Sprintf("%s does not exist", what))
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, gorm.ErrRecordNotFound)
}

var migrateMu sync.Mutex

func (s *Store) migrate(ctx context.Context) error {
	migrateMu.Lock()
	defer migrateMu.Unlock()
	var err error
	switch s.backend {
	case BackendSQLite:
		err = s.migrateSQLite(ctx, s.migrateSchema)
	case BackendMySQL, BackendMariaDB:
		err = s.migrateSchema(s.db.WithContext(ctx).Set("gorm:table_options", "CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"))
	default:
		err = s.db.WithContext(ctx).Transaction(s.migrateSchema)
	}
	if err != nil {
		return migrateError(err)
	}
	return nil
}

// migrateSchema brings the tables and indexes to the state of the models.
func (s *Store) migrateSchema(tx *gorm.DB) error {
	if err := tx.AutoMigrate(model.AllModels...); err != nil {
		return err
	}
	switch s.backend {
	case BackendSQLite:
		return tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_app_user_username ON app_user(username COLLATE NOCASE)`).Error
	case BackendPostgres:
		return tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_app_user_username ON app_user(lower(username))`).Error
	default:
		if tx.Migrator().HasIndex(&model.AppUser{}, "idx_app_user_username") {
			return nil
		}
		if !tx.Migrator().HasColumn(&model.AppUser{}, "username_folded") {
			if err := tx.Exec("ALTER TABLE app_user ADD COLUMN username_folded varchar(191) GENERATED ALWAYS AS (lower(username)) STORED").Error; err != nil {
				return err
			}
		}
		return tx.Exec("CREATE UNIQUE INDEX idx_app_user_username ON app_user(username_folded)").Error
	}
}

var errForeignKeysBroken = errors.New("the migration leaves rows without the row they refer to")

// migrateSQLite runs migrate in one transaction with foreign keys off. SQLite cannot change a column, so GORM copies the
// table and drops the old one, which with foreign keys on deletes every row that refers to it. SQLite ignores the pragma
// inside a transaction, so it is set before, on the one connection that migrates. BEGIN IMMEDIATE (_txlock) keeps other
// connections and processes from writing until the end. The connection is closed afterwards in every case, so that
// nothing else runs without foreign keys.
func (s *Store) migrateSQLite(ctx context.Context, migrate func(*gorm.DB) error) error {
	// With its last connection a memory database ends, and the write-ahead log of a file is removed.
	other, err := s.sqlDB.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = other.Close() }()
	return s.db.WithContext(ctx).Connection(func(db *gorm.DB) error {
		conn, ok := db.Statement.ConnPool.(*sql.Conn)
		if !ok {
			return fmt.Errorf("migrate on %T", db.Statement.ConnPool)
		}
		defer func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }()
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return err
		}
		run := func(before map[string]int64) error {
			return db.Transaction(func(tx *gorm.DB) error {
				if before != nil {
					if err := brokenForeignKeys(tx, before); err != nil {
						return err
					}
				}
				var old, current int64
				if err := tx.Raw("PRAGMA schema_version").Scan(&old).Error; err != nil {
					return err
				}
				if err := migrate(tx); err != nil {
					return err
				}
				if err := tx.Raw("PRAGMA schema_version").Scan(&current).Error; err != nil || current == old {
					return err // the usual start changes nothing, and the check reads every row
				}
				after := map[string]int64{}
				if err := brokenForeignKeys(tx, after); err != nil {
					return err
				}
				for reference, rows := range after {
					if rows > before[reference] {
						return fmt.Errorf("%w: %d in %s", errForeignKeysBroken, rows-before[reference], reference)
					}
				}
				return nil
			})
		}
		err := run(nil)
		if errors.Is(err, errForeignKeysBroken) {
			// The database may have had such rows before. They must not keep the app from starting.
			before := map[string]int64{}
			if err = run(before); err == nil {
				s.logger.Warn("the database has rows without the row they refer to", "rows", before)
			}
		}
		return err
	})
}

// brokenForeignKeys counts the rows whose foreign key leads nowhere, by table and the table they refer to.
func brokenForeignKeys(tx *gorm.DB, counts map[string]int64) error {
	var rows []struct {
		Reference string
		Rows      int64
	}
	err := tx.Raw(`SELECT "table" || ' -> ' || parent AS reference, COUNT(*) AS "rows" FROM pragma_foreign_key_check GROUP BY 1`).Scan(&rows).Error
	for _, row := range rows {
		counts[row.Reference] = row.Rows
	}
	return err
}

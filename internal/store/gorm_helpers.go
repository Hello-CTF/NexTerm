package store

import (
	"context"
	"fmt"
	"reflect"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"gorm.io/gen"
	"gorm.io/gen/field"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func ownerConditions(ctx context.Context, table string) []gen.Condition {
	if ownerID := ipc.OwnerID(ctx); ownerID != "" {
		return []gen.Condition{field.NewString(table, "owner_id").Eq(ownerID)}
	}
	return nil
}

// QueryConnPoolBinder is the subset of a GORM Gen DAO that QueryOn needs.
type QueryConnPoolBinder interface {
	ReplaceConnPool(gorm.ConnPool)
}

// QueryOn binds a DAO obtained from a cached *query.Query built on root to db's
// connection pool. It is a no-op on root's own pool; for a transaction it swaps
// only the ConnPool of the single DAO being executed, preserving the cached
// Statement.Model and Table. (Query.ReplaceDB cannot be used here: it rebuilds
// every table DAO, and resets each one to a bare session, dropping Model/Table
// and breaking UpdateColumns(map) and Count.) db must be root or a
// transaction/session derived from it. Building a fresh query.Use(db) per call
// allocates every table DAO, so long-lived services keep one *query.Query.
func QueryOn[T QueryConnPoolBinder](root, db *gorm.DB, do T) T {
	if db != nil && db.Statement != nil && root != nil && db.Statement.ConnPool != root.Statement.ConnPool {
		do.ReplaceConnPool(db.Statement.ConnPool)
	}
	return do
}

// queryOn is QueryOn rooted at this Store's handle.
func (s *Store) queryOn[T QueryConnPoolBinder](db *gorm.DB, do T) T {
	return QueryOn(s.db, db, do)
}

func (s *Store) upsert(ctx context.Context, values any, columns []string) error {
	return s.upsertWithDB(ctx, s.db, values, columns)
}

func (s *Store) upsertWithDB(ctx context.Context, db *gorm.DB, values any, columns []string) error {
	return UpsertOwnerGuardedLWW(ctx, db, values, columns, "updated_at")
}

// UpsertOwnerGuarded writes values by primary key with an owner guard and a
// revision-ordering guard that behave identically on every supported backend.
// clause.OnConflict's DO UPDATE ... WHERE guard is silently dropped by the MySQL/MariaDB
// dialect (rendered as ON DUPLICATE KEY UPDATE without WHERE), so the portable shape
// probes existence first, updates an owner-matching row in place, and inserts with
// ON CONFLICT DO NOTHING only when absent — never aborting the surrounding transaction on
// PostgreSQL. The UPDATE is guarded by revisionColumn < the value's own revision: a
// concurrent or later write with a newer revision is never overwritten (it wins), and an
// equal-revision row with different content surfaces ErrWriteConflict — the caller
// decides equal-revision winners (the sync planner's LWW) and lands them through the
// snapshot-bound CAS variants. A cross-owner ID collision surfaces as ErrWriteConflict on
// every backend, and re-applying an identical row stays a successful no-op via a content
// comparison fallback.
func UpsertOwnerGuarded(ctx context.Context, db *gorm.DB, values any, columns []string, revisionColumn string) error {
	return upsertOwnerGuarded(ctx, db, values, columns, revisionColumn, true)
}

// UpsertOwnerGuardedLWW writes values by primary key with an owner guard for local
// last-write-wins upserts: an existing owner-matching row takes this call's content
// regardless of revision (the caller decides ordering; local writes carry monotonic
// revisions). The follow-up UPDATE after the insert attempt keeps the revision-ordering
// guard, so a concurrent write with a newer or equal revision that won the insert race is
// never overwritten. A cross-owner ID collision surfaces as ErrWriteConflict on every
// backend, and re-applying an identical row stays a successful no-op via a content
// comparison fallback.
func UpsertOwnerGuardedLWW(ctx context.Context, db *gorm.DB, values any, columns []string, revisionColumn string) error {
	return upsertOwnerGuarded(ctx, db, values, columns, revisionColumn, false)
}

func upsertOwnerGuarded(ctx context.Context, db *gorm.DB, values any, columns []string, revisionColumn string, guardExistingRow bool) error {
	statement := &gorm.Statement{DB: db}
	if err := statement.Parse(values); err != nil {
		return dbError(err)
	}
	if statement.Schema == nil || len(statement.Schema.PrimaryFields) != 1 {
		return dbError(fmt.Errorf("owner-guarded upsert requires exactly one primary key field"))
	}
	primary := statement.Schema.PrimaryFields[0]
	elem := reflect.ValueOf(values)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	id, zero := primary.ValueOf(ctx, elem)
	if zero {
		return dbError(fmt.Errorf("owner-guarded upsert requires a non-zero primary key"))
	}
	assignments := make(map[string]any, len(columns))
	for _, column := range columns {
		field := statement.Schema.LookUpField(column)
		if field == nil {
			return dbError(fmt.Errorf("owner-guarded upsert column %s not found in schema", column))
		}
		value, _ := field.ValueOf(ctx, elem)
		assignments[column] = value
	}
	revisionField := statement.Schema.LookUpField(revisionColumn)
	if revisionField == nil {
		return dbError(fmt.Errorf("owner-guarded upsert revision column %s not found in schema", revisionColumn))
	}
	myRevision, _ := revisionField.ValueOf(ctx, elem)
	tx := db.WithContext(ctx)
	guard := map[string]any{primary.DBName: id, "owner_id": ipc.OwnerID(ctx)}
	countOwnerRow := func() (int64, error) {
		var count int64
		if err := tx.Model(values).Where(guard).Count(&count).Error; err != nil {
			return 0, dbError(err)
		}
		return count, nil
	}
	guardedUpdate := func() (bool, error) {
		statement := tx.Model(values).Where(guard).Where(revisionColumn+" < ?", myRevision)
		updated := statement.Updates(assignments)
		if updated.Error != nil {
			return false, dbError(updated.Error)
		}
		if updated.RowsAffected == 1 {
			return true, nil
		}
		// The guarded UPDATE landed nothing: the row is either identical (MySQL/MariaDB
		// with clientFoundRows=false report 0 for a no-op) or carries content this call
		// must not overwrite (a concurrent or later write wins).
		matches, err := ownerRowMatchesAssignments(ctx, tx, values, guard, assignments)
		if err != nil {
			return false, err
		}
		return matches, nil
	}
	existing, err := countOwnerRow()
	if err != nil {
		return err
	}
	if existing > 0 {
		if guardExistingRow {
			landed, err := guardedUpdate()
			if err != nil {
				return err
			}
			if landed {
				return nil
			}
			// An existing row whose revision is newer than this call's takes precedence: the
			// later write wins and this upsert reports the conflict instead of overwriting it.
			return ErrWriteConflict
		}
		// Local last-write-wins: the existing owner-matching row takes this call's content.
		updated := tx.Model(values).Where(guard).Updates(assignments)
		if updated.Error != nil {
			return dbError(updated.Error)
		}
		if updated.RowsAffected == 1 {
			return nil
		}
		// MySQL/MariaDB with clientFoundRows=false report 0 for a no-op UPDATE: accept the
		// write only when the stored row already equals the desired assignments.
		matches, err := ownerRowMatchesAssignments(ctx, tx, values, guard, assignments)
		if err != nil {
			return err
		}
		if matches {
			return nil
		}
		return ErrWriteConflict
	}
	if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: primary.DBName}}, DoNothing: true}).Create(values).Error; err != nil {
		return dbError(err)
	}
	// The guarded UPDATE lands this call's content only when the row still carries what
	// this call inserted; a concurrent or later write with a different or newer revision
	// is never overwritten (the later write wins).
	landed, err := guardedUpdate()
	if err != nil {
		return err
	}
	if landed {
		return nil
	}
	return ErrWriteConflict
}

// ownerRowMatchesAssignments reports whether the stored row carries exactly the given
// assignment values; a missing row reports false.
func ownerRowMatchesAssignments(ctx context.Context, tx *gorm.DB, values any, guard map[string]any, assignments map[string]any) (bool, error) {
	statement := &gorm.Statement{DB: tx}
	if err := statement.Parse(values); err != nil {
		return false, dbError(err)
	}
	elem := reflect.ValueOf(values)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	row := reflect.New(elem.Type()).Interface()
	if err := tx.Where(guard).First(row).Error; err != nil {
		if isNoRows(err) {
			return false, nil
		}
		return false, dbError(err)
	}
	rowElem := reflect.ValueOf(row).Elem()
	for column, want := range assignments {
		field := statement.Schema.LookUpField(column)
		if field == nil {
			continue
		}
		got, _ := field.ValueOf(ctx, rowElem)
		if !reflect.DeepEqual(got, want) {
			return false, nil
		}
	}
	return true, nil
}

// ownerRowMatchesAtRevision reports whether the stored row carries exactly the given
// assignment values and its revision still equals expectedRevision; a missing row reports
// false. Binding the revision makes an identical row at any other revision a conflict
// instead of a no-op success: content equality alone cannot prove ownership.
func ownerRowMatchesAtRevision(ctx context.Context, tx *gorm.DB, values any, guard map[string]any, assignments map[string]any, revisionColumn string, expectedRevision int64) (bool, error) {
	statement := &gorm.Statement{DB: tx}
	if err := statement.Parse(values); err != nil {
		return false, dbError(err)
	}
	elem := reflect.ValueOf(values)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	row := reflect.New(elem.Type()).Interface()
	if err := tx.Where(guard).First(row).Error; err != nil {
		if isNoRows(err) {
			return false, nil
		}
		return false, dbError(err)
	}
	rowElem := reflect.ValueOf(row).Elem()
	for column, want := range assignments {
		field := statement.Schema.LookUpField(column)
		if field == nil {
			continue
		}
		got, _ := field.ValueOf(ctx, rowElem)
		if !reflect.DeepEqual(got, want) {
			return false, nil
		}
	}
	revisionField := statement.Schema.LookUpField(revisionColumn)
	if revisionField == nil {
		return false, dbError(fmt.Errorf("owner-guarded upsert revision column %s not found in schema", revisionColumn))
	}
	revision, _ := revisionField.ValueOf(ctx, rowElem)
	revisionValue, ok := revision.(int64)
	if !ok || revisionValue != expectedRevision {
		return false, nil
	}
	return true, nil
}

// insertOwnerRowMustNotExist inserts values as a new row, proving ownership from the
// INSERT result itself: a plain INSERT that lands is this call's write, while a unique
// violation means a concurrent writer created the row first and surfaces
// ErrWriteConflict — never a readback content-equality success, which cannot prove
// ownership. The savepoint (when inside a transaction) keeps the surrounding transaction
// usable on PostgreSQL, where a unique violation aborts it.
func insertOwnerRowMustNotExist(ctx context.Context, tx *gorm.DB, values any) error {
	const savepoint = "owner_guarded_must_not_exist"
	_, inTx := tx.Statement.ConnPool.(gorm.TxCommitter)
	if inTx {
		if err := tx.SavePoint(savepoint).Error; err != nil {
			return dbError(err)
		}
	}
	if err := tx.Create(values).Error; err != nil {
		if inTx {
			if rollbackErr := tx.RollbackTo(savepoint).Error; rollbackErr != nil {
				return dbError(rollbackErr)
			}
		}
		if IsUniqueErr(err) {
			return ErrWriteConflict
		}
		return dbError(err)
	}
	return nil
}

// UpsertOwnerGuardedExpected writes values by primary key with an owner guard and an
// expected-revision CAS bound to the caller's snapshot: an existing row is updated only
// when its revision still equals expectedRevision, and a new row is inserted only when it
// is still absent. A row that changed since the snapshot (a later local write) is never
// overwritten — the write surfaces ErrWriteConflict instead. An expectedRevision of 0 is
// the must-not-exist shape: the write goes straight to the ownership-proving INSERT and
// any existing row surfaces ErrWriteConflict.
func UpsertOwnerGuardedExpected(ctx context.Context, db *gorm.DB, values any, columns []string, expectedRevision int64) error {
	statement := &gorm.Statement{DB: db}
	if err := statement.Parse(values); err != nil {
		return dbError(err)
	}
	if statement.Schema == nil || len(statement.Schema.PrimaryFields) != 1 {
		return dbError(fmt.Errorf("owner-guarded upsert requires exactly one primary key field"))
	}
	primary := statement.Schema.PrimaryFields[0]
	elem := reflect.ValueOf(values)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	id, zero := primary.ValueOf(ctx, elem)
	if zero {
		return dbError(fmt.Errorf("owner-guarded upsert requires a non-zero primary key"))
	}
	assignments := make(map[string]any, len(columns))
	for _, column := range columns {
		field := statement.Schema.LookUpField(column)
		if field == nil {
			return dbError(fmt.Errorf("owner-guarded upsert column %s not found in schema", column))
		}
		value, _ := field.ValueOf(ctx, elem)
		assignments[column] = value
	}
	tx := db.WithContext(ctx)
	guard := map[string]any{primary.DBName: id, "owner_id": ipc.OwnerID(ctx)}
	if expectedRevision == 0 {
		// Must-not-exist: the row must be absent, so prove ownership from the INSERT
		// result itself. Never run a guarded UPDATE or accept a readback no-op here —
		// a concurrent zero-revision row would match `updated_at = 0` and be overwritten
		// or mistaken for this call's own write. Any existing row (different content,
		// only created_at different, fully identical, or cross-owner) surfaces
		// ErrWriteConflict; only this call's own INSERT records ownership.
		return insertOwnerRowMustNotExist(ctx, tx, values)
	}
	updated := tx.Model(values).Where(guard).Where("updated_at = ?", expectedRevision).Updates(assignments)
	if updated.Error != nil {
		return dbError(updated.Error)
	}
	if updated.RowsAffected == 1 {
		return nil
	}
	// The guarded UPDATE landed nothing: accept only a genuine no-op — the stored row
	// carries this call's assignments at the expected revision (this call's own prior
	// write). Content equality at any other revision cannot prove ownership and surfaces
	// ErrWriteConflict.
	matches, err := ownerRowMatchesAtRevision(ctx, tx, values, guard, assignments, "updated_at", expectedRevision)
	if err != nil {
		return err
	}
	if matches {
		return nil
	}
	// The row is absent. The caller's snapshot saw it at the expected revision, so its
	// disappearance is itself evidence the snapshot is stale: the delete wins and the
	// object must not be resurrected by an INSERT. Only the must-not-exist shape
	// (expectedRevision 0) may insert.
	return ErrWriteConflict
}

// UpsertOwnerGuardedExpectedContent writes values by primary key with an owner guard and
// a content CAS bound to the caller's snapshot: an existing row is updated only when its
// full content still equals the snapshot's. A row whose content changed since the
// snapshot (a later local write) is never overwritten, and a row that disappeared after
// the snapshot was taken is never resurrected by an INSERT — both surface
// ErrWriteConflict instead. The snapshot must be the same row type as values and must be
// non-nil (the must-not-exist shape belongs to UpsertOwnerGuardedExpected).
//
// The boolean result reports whether this call's write actually landed. Only a landed
// write is this call's own and may be recorded or compensated as such: a genuine
// idempotent replay (the snapshot already carried the target content) succeeds with
// false, and a row that merely reads back equal to the target while the snapshot differs
// was written by someone else — content equality cannot prove ownership, so it surfaces
// ErrWriteConflict instead of a false success.
func UpsertOwnerGuardedExpectedContent(ctx context.Context, db *gorm.DB, values any, columns []string, snapshot any) (bool, error) {
	statement := &gorm.Statement{DB: db}
	if err := statement.Parse(values); err != nil {
		return false, dbError(err)
	}
	if statement.Schema == nil || len(statement.Schema.PrimaryFields) != 1 {
		return false, dbError(fmt.Errorf("owner-guarded upsert requires exactly one primary key field"))
	}
	if reflect.TypeOf(snapshot) != reflect.TypeOf(values) {
		return false, dbError(fmt.Errorf("owner-guarded content upsert requires the snapshot to match the written row type"))
	}
	primary := statement.Schema.PrimaryFields[0]
	elem := reflect.ValueOf(values)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	id, zero := primary.ValueOf(ctx, elem)
	if zero {
		return false, dbError(fmt.Errorf("owner-guarded upsert requires a non-zero primary key"))
	}
	assignments := make(map[string]any, len(columns))
	for _, column := range columns {
		field := statement.Schema.LookUpField(column)
		if field == nil {
			return false, dbError(fmt.Errorf("owner-guarded upsert column %s not found in schema", column))
		}
		value, _ := field.ValueOf(ctx, elem)
		assignments[column] = value
	}
	tx := db.WithContext(ctx)
	guard := map[string]any{primary.DBName: id, "owner_id": ipc.OwnerID(ctx)}
	if snapshotMatchesAssignments(ctx, statement, snapshot, assignments) {
		// The planner's snapshot already carries this call's target content: a genuine
		// idempotent replay. It succeeds only while the stored row still equals that
		// content; a row that moved since the snapshot is a conflict and survives.
		matches, err := ownerRowMatchesAssignments(ctx, tx, values, guard, assignments)
		if err != nil {
			return false, err
		}
		if matches {
			return false, nil
		}
		return false, ErrWriteConflict
	}
	contentConds, err := snapshotContentConditions(ctx, statement, snapshot)
	if err != nil {
		return false, err
	}
	// The content CAS binds through dialect-quoted column references built from the
	// schema: a hand-written WHERE string breaks on MySQL/MariaDB, where `blob` is a
	// reserved word (Error 1064).
	updated := tx.Model(values).Where(guard).Where(contentConds).Updates(assignments)
	if updated.Error != nil {
		return false, dbError(updated.Error)
	}
	if updated.RowsAffected == 1 {
		return true, nil
	}
	// The guarded UPDATE landed nothing: either the row changed since the snapshot (a
	// later local write wins and is never overwritten) or it was deleted after the
	// snapshot was taken (its disappearance is itself evidence the snapshot is stale, so
	// the delete wins and the object must not be resurrected by an INSERT). A row that
	// now reads back equal to the target was moved there by someone else — content
	// equality cannot prove ownership. Only a nil snapshot (the must-not-exist shape,
	// handled by UpsertOwnerGuardedExpected) may insert.
	return false, ErrWriteConflict
}

// snapshotContentConditions builds dialect-quoted equality conditions binding every
// column except the primary key and owner_id to the snapshot's values; nil pointer
// columns bind as IS NULL. The snapshot must be the same row type as the written values.
func snapshotContentConditions(ctx context.Context, statement *gorm.Statement, snapshot any) ([]clause.Expression, error) {
	elem := reflect.ValueOf(snapshot)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	conds := make([]clause.Expression, 0, len(statement.Schema.Fields))
	for _, f := range statement.Schema.Fields {
		if f.PrimaryKey || f.DBName == "" || f.DBName == "owner_id" {
			continue
		}
		value, _ := f.ValueOf(ctx, elem)
		if rv := reflect.ValueOf(value); rv.IsValid() && rv.Kind() == reflect.Ptr {
			if rv.IsNil() {
				value = nil
			} else {
				value = rv.Elem().Interface()
			}
		}
		conds = append(conds, clause.Eq{Column: clause.Column{Name: f.DBName}, Value: value})
	}
	return conds, nil
}

// snapshotMatchesAssignments reports whether the snapshot row carries exactly the
// assignment values for the assignment columns.
func snapshotMatchesAssignments(ctx context.Context, statement *gorm.Statement, snapshot any, assignments map[string]any) bool {
	elem := reflect.ValueOf(snapshot)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	for column, want := range assignments {
		field := statement.Schema.LookUpField(column)
		if field == nil {
			continue
		}
		got, _ := field.ValueOf(ctx, elem)
		if !reflect.DeepEqual(got, want) {
			return false
		}
	}
	return true
}

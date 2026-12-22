package store

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	"gorm.io/gorm"
)

// Write is one successful insert, update or delete on the application database. It may still be rolled back by the
// transaction around it, so it says that a table may have changed, never that it did.
type Write struct {
	Context context.Context
	Table   string
	sql     string
	vars    []any
}

type bookkeepingKey struct{}

// Bookkeeping marks the writes made with the context as this device's own records, such as a lease or the time of the
// last run, although they go to a table whose content syncs.
func Bookkeeping(ctx context.Context) context.Context {
	return context.WithValue(ctx, bookkeepingKey{}, true)
}

// Bookkeeping reports whether the write was marked with Bookkeeping.
func (w Write) Bookkeeping() bool { return w.Context.Value(bookkeepingKey{}) != nil }

// Names reports whether the statement names the column.
func (w Write) Names(column string) bool { return strings.Contains(w.sql, column) }

// HasPrefix reports whether a bound text starts with prefix: the key of a setting row is one.
func (w Write) HasPrefix(prefix string) bool {
	for _, value := range w.vars {
		if text, ok := value.(string); ok && strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

type writeWatchers struct {
	once     sync.Once
	mu       sync.Mutex
	nextID   int
	byID     map[int]func(Write)
	snapshot atomic.Pointer[[]func(Write)]
}

func (w *writeWatchers) publishLocked() {
	list := make([]func(Write), 0, len(w.byID))
	for _, watch := range w.byID {
		list = append(list, watch)
	}
	w.snapshot.Store(&list)
}

// WatchWrites calls watch after every write until the returned function is called. watch runs inside the writing
// statement: it must return at once and must not use the database.
func (s *Store) WatchWrites(watch func(Write)) (stop func()) {
	w := &s.writes
	w.once.Do(func() {
		notify := func(tx *gorm.DB) {
			if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.RowsAffected == 0 {
				return
			}
			list := w.snapshot.Load()
			if list == nil || len(*list) == 0 {
				return
			}
			write := Write{Context: tx.Statement.Context, Table: tx.Statement.Table, sql: tx.Statement.SQL.String(), vars: tx.Statement.Vars}
			for _, watch := range *list {
				watch(write)
			}
		}
		callbacks := s.db.Callback()
		_ = callbacks.Create().After("gorm:create").Register("nexterm:watch_create", notify)
		_ = callbacks.Update().After("gorm:update").Register("nexterm:watch_update", notify)
		_ = callbacks.Delete().After("gorm:delete").Register("nexterm:watch_delete", notify)
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	w.nextID++
	id := w.nextID
	if w.byID == nil {
		w.byID = map[int]func(Write){}
	}
	w.byID[id] = watch
	w.publishLocked()
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.byID, id)
		w.publishLocked()
	}
}

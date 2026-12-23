package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
)

const (
	// E2EEWorkspaceDeleting in user_e2ee_workspace.state: a user confirmed the deletion, and it goes on after a restart.
	E2EEWorkspaceDeleting = "deleting"
	E2EEWorkspaceDone     = "done"
	// E2EEWorkspaceItemLost in user_e2ee_workspace_item.status marks an item that was confirmed without a decision of
	// its own.
	E2EEWorkspaceItemLost = "lost"
)

// HaltE2EEWorkspaceDeletion takes a running deletion back in the transaction tx, whose caller holds the account's
// user_e2ee row. The decisions about the items stay; a device has to confirm the rest again.
func HaltE2EEWorkspaceDeletion(ctx context.Context, db, tx *gorm.DB, q *query.Query, userID string) error {
	workspace, item := q.UserE2EEWorkspace, q.UserE2EEWorkspaceItem
	halted, err := QueryOn(db, tx, workspace.WithContext(ctx)).Where(workspace.UserID.Eq(userID), workspace.State.Eq(E2EEWorkspaceDeleting)).
		UpdateColumns(map[string]any{"state": "", "digest": "", "member_id": ""})
	if err != nil || halted.RowsAffected == 0 {
		return err
	}
	_, err = QueryOn(db, tx, item.WithContext(ctx)).Where(item.UserID.Eq(userID), item.Status.Eq(E2EEWorkspaceItemLost)).Delete()
	return err
}

// ForgetE2EEWorkspace drops the decisions of an earlier encryption in the transaction tx.
func ForgetE2EEWorkspace(ctx context.Context, db, tx *gorm.DB, q *query.Query, userID string) error {
	workspace, item := q.UserE2EEWorkspace, q.UserE2EEWorkspaceItem
	if _, err := QueryOn(db, tx, item.WithContext(ctx)).Where(item.UserID.Eq(userID)).Delete(); err != nil {
		return err
	}
	_, err := QueryOn(db, tx, workspace.WithContext(ctx)).Where(workspace.UserID.Eq(userID)).Delete()
	return err
}

var errDiscard = errors.New("discard")

// Discarded runs fn with a view of the store whose writes are all undone afterwards, also when fn succeeds. It serves
// code that repairs or migrates data while it reads. Everything fn reads through the view agrees with each other.
func (s *Store) Discarded(ctx context.Context, fn func(view *Store) error) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		s.protectorMu.RLock()
		protector := s.protector
		s.protectorMu.RUnlock()
		// Not NewQuery: that one registers its models for the life of the process.
		view := &Store{backend: s.backend, db: tx, q: query.Use(tx), sqlDB: s.sqlDB, logger: s.logger, protector: protector}
		view.aiHistoryShared.Store(s.aiHistoryShared.Load())
		if err := fn(view); err != nil {
			return err
		}
		return errDiscard
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if errors.Is(err, errDiscard) {
		return nil
	}
	return err
}

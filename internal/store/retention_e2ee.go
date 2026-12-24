package store

import (
	"context"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// E2EERequestGrace keeps an expired device approval request this long, so that both sides can still finish one that
	// was answered in time and learn how it ended.
	E2EERequestGrace = 2 * time.Minute
	// E2EEStagingMaxAge is how long an unfinished attempt to turn encryption on keeps its sealed copy after the last
	// change of its user_e2ee row.
	E2EEStagingMaxAge = 7 * 24 * time.Hour
	// E2EEDisabledMaxAge is how long the sealed objects stay after encryption was turned off. Together with the key log
	// they can be opened with the account key and by devices that still have their keys.
	E2EEDisabledMaxAge = 7 * 24 * time.Hour
	// E2EECleanupOrdinaryObjects in user_e2ee.cleanup_state: the rows of user_sync_object up to cleanup_seq are no longer
	// the account's data and wait to be deleted.
	E2EECleanupOrdinaryObjects = "ordinary_objects"
)

// DropReplacedObjects deletes one batch of the ordinary objects that a sealed copy has replaced, in the transaction tx of
// db, and reports whether nothing is left. It checks under the lock that they are still replaced ones, so an interrupted
// cleanup that goes on later never meets the objects of an account that became ordinary again. The oldest go first: a
// server of an older version numbers a new object after the newest one it finds, so that it stays above cleanup_seq.
func DropReplacedObjects(ctx context.Context, db, tx *gorm.DB, q *query.Query, userID string, batch int) (done bool, err error) {
	state, object := q.UserE2EE, q.UserSyncObject
	row, err := QueryOn(db, tx, state.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(state.UserID.Eq(userID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true, nil
	}
	if err != nil || row.Mode != "active" || row.CleanupState != E2EECleanupOrdinaryObjects {
		return true, err
	}
	var ids []string
	if err := QueryOn(db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Seq.Lte(row.CleanupSeq)).Order(object.Seq).Limit(batch+1).Pluck(object.ID, &ids); err != nil {
		return false, err
	}
	more := len(ids) > batch
	ids = ids[:min(len(ids), batch)]
	if len(ids) > 0 {
		if _, err := QueryOn(db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.ID.In(ids...), object.Seq.Lte(row.CleanupSeq)).Delete(); err != nil {
			return false, err
		}
	}
	if more {
		return false, nil
	}
	// Together with the last batch: in an empty table the numbers start again at 1, and a later batch would take a new
	// object for a replaced one.
	_, err = QueryOn(db, tx, state.WithContext(ctx)).Where(state.UserID.Eq(userID)).UpdateColumns(map[string]any{"cleanup_state": ""})
	return true, err
}

// enforceE2EERetention deletes approval requests that are over and sealed objects no generation of their account
// refers to. A writer has to name a new generation in user_e2ee before it stores the first object of it, and has to
// set updated_at with every batch it stages.
func (s *Store) enforceE2EERetention(ctx context.Context, now time.Time, result *RetentionResult) error {
	expired := now.Add(-E2EERequestGrace).UnixMilli()
	deleted, requestErr := retentionDeleteBatches(ctx, s, "user_e2ee_request", "expired",
		func(tx *gorm.DB) ([]string, error) {
			request := s.q.UserE2EERequest
			ids := make([]string, 0, retentionBatchSize)
			err := s.queryOn(tx, request.WithContext(ctx)).Where(request.ExpiresAt.Lte(expired)).Order(request.ID).Limit(retentionBatchSize).Pluck(request.ID, &ids)
			return ids, err
		},
		func(tx *gorm.DB, ids []string) (int64, error) {
			request := s.q.UserE2EERequest
			info, err := s.queryOn(tx, request.WithContext(ctx)).Where(request.ID.In(ids...), request.ExpiresAt.Lte(expired)).Delete()
			return info.RowsAffected, err
		},
	)
	result.E2EERequestsDeleted += deleted

	state := s.q.UserE2EE
	_, stagingErr := state.WithContext(ctx).Where(state.Mode.Eq("enabling"), state.StagingGeneration.Neq(0),
		state.UpdatedAt.Lt(now.Add(-E2EEStagingMaxAge).UnixMilli())).UpdateColumns(map[string]any{"staging_generation": 0})
	if stagingErr == nil {
		// Also while a later attempt to turn it on again lies there unfinished.
		_, stagingErr = state.WithContext(ctx).Where(state.Mode.In("off", "enabling"), state.Generation.Neq(0),
			state.UpdatedAt.Lt(now.Add(-E2EEDisabledMaxAge).UnixMilli())).UpdateColumns(map[string]any{"generation": 0})
	}
	if stagingErr != nil {
		return errors.Join(requestErr, stagingErr)
	}
	replacedErr := s.dropReplacedObjects(ctx)
	object := s.q.UserE2EEObject
	var unused []struct {
		UserID     string
		Generation int64
	}
	if err := object.WithContext(ctx).Distinct(object.UserID, object.Generation).Join(state, state.UserID.EqCol(object.UserID)).
		Where(object.Generation.NeqCol(state.Generation), object.Generation.NeqCol(state.StagingGeneration)).Scan(&unused); err != nil {
		return errors.Join(requestErr, replacedErr, err)
	}
	var objectErr error
	for _, generation := range unused {
		deleted, err := s.deleteUnusedE2EEGeneration(ctx, generation.UserID, generation.Generation)
		result.E2EEObjectsDeleted += deleted
		objectErr = errors.Join(objectErr, err)
	}
	return errors.Join(requestErr, replacedErr, objectErr)
}

// dropReplacedObjects goes on with cleanups that failed after a switch.
func (s *Store) dropReplacedObjects(ctx context.Context) error {
	state := s.q.UserE2EE
	var userIDs []string
	if err := state.WithContext(ctx).Where(state.CleanupState.Eq(E2EECleanupOrdinaryObjects)).Pluck(state.UserID, &userIDs); err != nil {
		return err
	}
	var errs []error
	for _, userID := range userIDs {
		for done := false; !done; {
			err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) (err error) {
				done, err = DropReplacedObjects(ctx, s.db, tx, s.q, userID, retentionBatchSize)
				return err
			})
			if err != nil {
				errs, done = append(errs, err), true
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Store) deleteUnusedE2EEGeneration(ctx context.Context, userID string, generation int64) (int64, error) {
	return retentionDeleteBatches(ctx, s, "user_e2ee_object", "unused",
		func(tx *gorm.DB) ([]string, error) {
			// The lock comes first, as in every writer of the account's objects.
			state := s.q.UserE2EE
			row, err := s.queryOn(tx, state.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(state.UserID.Eq(userID)).First()
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, nil // the account is gone, and its objects with it
			}
			if err != nil || row.Generation == generation || row.StagingGeneration == generation {
				return nil, err
			}
			object := s.q.UserE2EEObject
			ids := make([]string, 0, retentionBatchSize)
			err = s.queryOn(tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Generation.Eq(generation)).
				Order(object.WireID).Limit(retentionBatchSize).Pluck(object.WireID, &ids)
			return ids, err
		},
		func(tx *gorm.DB, ids []string) (int64, error) {
			object := s.q.UserE2EEObject
			info, err := s.queryOn(tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Generation.Eq(generation), object.WireID.In(ids...)).Delete()
			return info.RowsAffected, err
		},
	)
}

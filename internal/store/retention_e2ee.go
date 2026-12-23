package store

import (
	"context"
	"errors"
	"time"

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
)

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
	if stagingErr != nil {
		return errors.Join(requestErr, stagingErr)
	}
	object := s.q.UserE2EEObject
	var unused []struct {
		UserID     string
		Generation int64
	}
	if err := object.WithContext(ctx).Distinct(object.UserID, object.Generation).Join(state, state.UserID.EqCol(object.UserID)).
		Where(object.Generation.NeqCol(state.Generation), object.Generation.NeqCol(state.StagingGeneration)).Scan(&unused); err != nil {
		return errors.Join(requestErr, err)
	}
	var objectErr error
	for _, generation := range unused {
		deleted, err := s.deleteUnusedE2EEGeneration(ctx, generation.UserID, generation.Generation)
		result.E2EEObjectsDeleted += deleted
		objectErr = errors.Join(objectErr, err)
	}
	return errors.Join(requestErr, objectErr)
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

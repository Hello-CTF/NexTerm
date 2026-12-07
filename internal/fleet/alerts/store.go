package alerts

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
)

// alertDB is the package's root handle with its cached GORM Gen query
// template; transactional helpers bind DAOs to tx with store.QueryOn.
type alertDB struct {
	root *gorm.DB
	q    *query.Query
}

func newAlertDB(db *gorm.DB) alertDB { return alertDB{root: db, q: store.NewQuery(db)} }

type stateKey struct {
	device string
	rule   Rule
}

func (d alertDB) loadSettings(ctx context.Context) (map[string]*Settings, error) {
	rows, err := d.q.DeviceAlertSettings.WithContext(ctx).Find()
	if err != nil {
		return nil, fmt.Errorf("load alert settings: %w", err)
	}
	out := make(map[string]*Settings, len(rows))
	for _, r := range rows {
		out[r.DeviceID] = r
	}
	return out, nil
}

// putSettings replaces a device's overrides row.
func (d alertDB) putSettings(ctx context.Context, s *Settings) error {
	err := d.q.DeviceAlertSettings.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "device_id"}},
		UpdateAll: true,
	}).Create(s)
	if err != nil {
		return fmt.Errorf("save alert settings: %w", err)
	}
	return nil
}

func (d alertDB) loadStates(ctx context.Context) (map[stateKey]*model.DeviceAlertState, error) {
	rows, err := d.q.DeviceAlertState.WithContext(ctx).Find()
	if err != nil {
		return nil, fmt.Errorf("load alert states: %w", err)
	}
	out := make(map[stateKey]*model.DeviceAlertState, len(rows))
	for _, r := range rows {
		out[stateKey{r.DeviceID, Rule(r.RuleKey)}] = r
	}
	return out, nil
}

func (d alertDB) upsertState(ctx context.Context, tx *gorm.DB, s *model.DeviceAlertState) error {
	return store.QueryOn(d.root, tx, d.q.DeviceAlertState.WithContext(ctx)).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "device_id"}, {Name: "rule_key"}},
		UpdateAll: true,
	}).Create(s)
}

func (d alertDB) insertEvent(ctx context.Context, tx *gorm.DB, e *model.DeviceAlertEvent) error {
	return store.QueryOn(d.root, tx, d.q.DeviceAlertEvent.WithContext(ctx)).Create(e)
}

// deleteRevokedStates silently drops states of revoked devices.
func (d alertDB) deleteRevokedStates(ctx context.Context) error {
	q := d.q
	revoked := q.UserDevice.WithContext(ctx).Select(q.UserDevice.ID).Where(q.UserDevice.RevokedAt.IsNotNull())
	if _, err := q.DeviceAlertState.WithContext(ctx).
		Where(q.DeviceAlertState.Columns(q.DeviceAlertState.DeviceID).In(revoked)).
		Delete(); err != nil {
		return fmt.Errorf("delete revoked alert states: %w", err)
	}
	return nil
}

func (d alertDB) deleteEventsBefore(ctx context.Context, cutoff int64) error {
	q := d.q
	if _, err := q.DeviceAlertEvent.WithContext(ctx).Where(q.DeviceAlertEvent.TS.Lt(cutoff)).Delete(); err != nil {
		return fmt.Errorf("delete old alert events: %w", err)
	}
	return nil
}

// ackFired acknowledges the device's unacknowledged fired events of one rule; a resolve supersedes them.
func (d alertDB) ackFired(ctx context.Context, tx *gorm.DB, deviceID, rule string, now int64) error {
	q := d.q
	_, err := store.QueryOn(d.root, tx, q.DeviceAlertEvent.WithContext(ctx)).
		Where(q.DeviceAlertEvent.DeviceID.Eq(deviceID), q.DeviceAlertEvent.RuleKey.Eq(rule),
			q.DeviceAlertEvent.Kind.Eq(KindFired), q.DeviceAlertEvent.AckedAt.IsNull()).
		Update(q.DeviceAlertEvent.AckedAt, now)
	if err != nil {
		return fmt.Errorf("ack fired alert events: %w", err)
	}
	return nil
}

const evaluatorStateID = "default"

// loadLastTick returns the previous run's last evaluation time, or 0 when none was recorded.
func (d alertDB) loadLastTick(ctx context.Context) (int64, error) {
	q := d.q
	row, err := q.AlertEvaluatorState.WithContext(ctx).Where(q.AlertEvaluatorState.ID.Eq(evaluatorStateID)).Take()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("load alert evaluator state: %w", err)
	}
	return row.LastTickAt, nil
}

// saveLastTick records the evaluation time.
func (d alertDB) saveLastTick(ctx context.Context, at int64) error {
	row := &model.AlertEvaluatorState{ID: evaluatorStateID, LastTickAt: at, UpdatedAt: at}
	err := d.q.AlertEvaluatorState.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}}, UpdateAll: true,
	}).Create(row)
	if err != nil {
		return fmt.Errorf("save alert evaluator state: %w", err)
	}
	return nil
}

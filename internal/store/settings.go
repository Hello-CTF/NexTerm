package store

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"gorm.io/gen/field"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const AIProfilesSettingKey = "ai.models"

func AIProfilesSettingKeyForUser(userID string) string {
	if userID == "" {
		return AIProfilesSettingKey
	}
	return "user.ai.models." + userID
}

func LayoutSettingKeyForUser(userID string) string {
	if userID == "" {
		return LayoutKey
	}
	return "user.layout." + userID
}

func settingUpsert(ctx context.Context, db *gorm.DB, key, value string, updatedAt int64) error {
	return db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&Setting{Key: key, Value: value, UpdatedAt: updatedAt}).Error
}

// settingWrite stores a change made here. Its time follows the one of the row it replaces: another device with a clock that
// is ahead may have dated that, and the older time of the two loses in a sync.
func (s *Store) settingWrite(ctx context.Context, db *gorm.DB, key, value string) error {
	return db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "key"}},
		DoUpdates: append(clause.AssignmentColumns([]string{"value"}),
			clause.Assignments(map[string]any{"updated_at": laterExpression(db, "setting", "updated_at")})...),
	}).Create(&Setting{Key: key, Value: value, UpdatedAt: ids.NowMS()}).Error
}

func (s *Store) SettingGet(ctx context.Context, key string) (string, bool, error) {
	setting := s.q.Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).First()
	if isNoRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, dbError(err)
	}
	return row.Value, true, nil
}

// SettingUpdatedAt returns the row's updated_at in unix milliseconds; found is false when the key does not exist.
func (s *Store) SettingUpdatedAt(ctx context.Context, key string) (int64, bool, error) {
	setting := s.q.Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).First()
	if isNoRows(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, dbError(err)
	}
	return row.UpdatedAt, true, nil
}

func (s *Store) SettingSet(ctx context.Context, key, value string) error {
	if err := s.settingWrite(ctx, s.db, key, value); err != nil {
		return dbError(err)
	}
	return nil
}

func (s *Store) SettingSetMany(ctx context.Context, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for key, value := range values {
			if err := s.settingWrite(ctx, tx, key, value); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (s *Store) SettingSetManyDelete(ctx context.Context, values map[string]string, deleteKeys ...string) error {
	if len(values) == 0 && len(deleteKeys) == 0 {
		return nil
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for key, value := range values {
			if err := s.settingWrite(ctx, tx, key, value); err != nil {
				return err
			}
		}
		setting := s.q.Setting
		for _, key := range deleteKeys {
			if _, err := s.queryOn(tx, setting.WithContext(ctx)).Where(setting.Key.Eq(key)).Delete(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

// SettingUpdateMarked changes the row of key together with a second row that marks it, in one step. change gets both values
// as they are then, where marked tells whether there is a mark, and returns the new ones. An empty mark removes the row,
// another one replaces its value without its time, and none is ever created.
func (s *Store) SettingUpdateMarked(ctx context.Context, key, markKey string, change func(value, mark string, marked bool) (next, nextMark string, err error)) error {
	s.settingUpdateMu.Lock()
	defer s.settingUpdateMu.Unlock()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		setting := s.q.Setting
		read := func(key string) (string, bool, error) {
			row, err := s.queryOn(tx, setting.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(setting.Key.Eq(key)).First()
			if isNoRows(err) {
				return "", false, nil
			}
			if err != nil {
				return "", false, dbError(err)
			}
			return row.Value, true, nil
		}
		value, _, err := read(key)
		if err != nil {
			return err
		}
		mark, marked, err := read(markKey)
		if err != nil {
			return err
		}
		next, nextMark, err := change(value, mark, marked)
		if err != nil {
			return err
		}
		if err := s.settingWrite(ctx, tx, key, next); err != nil {
			return dbError(err)
		}
		if !marked || nextMark == mark {
			return nil
		}
		row := s.queryOn(tx, setting.WithContext(ctx)).Where(setting.Key.Eq(markKey))
		if nextMark == "" {
			_, err = row.Delete()
		} else {
			_, err = row.UpdateColumn(setting.Value, nextMark)
		}
		if err != nil {
			return dbError(err)
		}
		return nil
	})
}

// SettingSetManyIf stores all values in one transaction, but only while the row of guard still holds expected, where ""
// stands for no row. It reports whether it wrote them.
func (s *Store) SettingSetManyIf(ctx context.Context, guard, expected string, values map[string]string) (bool, error) {
	s.settingUpdateMu.Lock()
	defer s.settingUpdateMu.Unlock()
	written := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		setting := s.q.Setting
		row, err := s.queryOn(tx, setting.WithContext(ctx)).Where(setting.Key.Eq(guard)).First()
		current := ""
		if err == nil {
			current = row.Value
		} else if !isNoRows(err) {
			return err
		}
		if current != expected {
			return nil
		}
		for key, value := range values {
			if err := s.settingWrite(ctx, tx, key, value); err != nil {
				return err
			}
		}
		written = true
		return nil
	})
	if err != nil {
		return false, dbError(err)
	}
	return written, nil
}

// SettingInsertAt stores the value dated updatedAt only where the key has no row yet; an existing row is left as it is.
// It reports whether the row was inserted.
func (s *Store) SettingInsertAt(ctx context.Context, key, value string, updatedAt int64) (bool, error) {
	result := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoNothing: true,
	}).Create(&Setting{Key: key, Value: value, UpdatedAt: updatedAt})
	if result.Error != nil {
		return false, dbError(result.Error)
	}
	return result.RowsAffected > 0, nil
}

// SettingUpdate changes one row in one step: change gets the stored value and its time and returns the new ones, or
// write=false to leave the row as it is. Updates of the same store run one after another.
func (s *Store) SettingUpdate(ctx context.Context, key string, change func(value string, updatedAt int64, found bool) (next string, nextUpdatedAt int64, write bool, err error)) error {
	s.settingUpdateMu.Lock()
	defer s.settingUpdateMu.Unlock()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		setting := s.q.Setting
		row, err := s.queryOn(tx, setting.WithContext(ctx)).Where(setting.Key.Eq(key)).First()
		found := !isNoRows(err)
		if err != nil && found {
			return dbError(err)
		}
		var value string
		var updatedAt int64
		if found {
			value, updatedAt = row.Value, row.UpdatedAt
		}
		next, nextUpdatedAt, write, err := change(value, updatedAt, found)
		if err != nil || !write {
			return err
		}
		if err := settingUpsert(ctx, tx, key, next, nextUpdatedAt); err != nil {
			return dbError(err)
		}
		return nil
	})
}

func (s *Store) SettingDelete(ctx context.Context, key string) error {
	setting := s.q.Setting
	_, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).Delete()
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (s *Store) SettingListPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := s.SettingRowsWithPrefix(ctx, prefix)
	if err != nil {
		return nil, dbError(err)
	}
	values := map[string]string{}
	for _, row := range rows {
		values[row.Key] = row.Value
	}
	return values, nil
}

func (s *Store) SettingRowsWithPrefix(ctx context.Context, prefix string) ([]Setting, error) {
	setting := s.q.Setting
	rows := []Setting{}
	if err := setting.WithContext(ctx).
		Where(settingLike("key", EscapeLikePrefix(prefix)+"%")).
		Scan(&rows); err != nil {
		return nil, err
	}
	exact := rows[:0]
	for _, row := range rows {
		if strings.HasPrefix(row.Key, prefix) {
			exact = append(exact, row)
		}
	}
	return exact, nil
}

func EscapeLikePrefix(prefix string) string {
	var out strings.Builder
	out.Grow(len(prefix))
	for _, r := range prefix {
		switch r {
		case '!', '%', '_':
			out.WriteByte('!')
		}
		out.WriteRune(r)
	}
	return out.String()
}

func settingLike(column, pattern string) field.Expr {
	return field.NewUnsafeFieldRaw("? LIKE ? ESCAPE '!'", clause.Column{Name: column}, pattern)
}

func (s *Store) SettingContainsValue(ctx context.Context, substring string) (bool, error) {
	values, err := s.SettingValuesContaining(ctx, substring)
	if err != nil {
		return false, err
	}
	return len(values) > 0, nil
}

// SettingValuesContaining returns every setting value that contains substring literally.
func (s *Store) SettingValuesContaining(ctx context.Context, substring string) ([]string, error) {
	setting := s.q.Setting
	rows := []Setting{}
	err := setting.WithContext(ctx).
		Where(settingLike("value", "%"+EscapeLikePrefix(substring)+"%")).
		Scan(&rows)
	if err != nil {
		return nil, dbError(err)
	}
	values := []string{}
	for _, row := range rows {
		if strings.Contains(row.Value, substring) {
			values = append(values, row.Value)
		}
	}
	return values, nil
}

type SettingTx interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
	SettingDelete(ctx context.Context, key string) error
}

func (s *Store) SettingTx(ctx context.Context, fn func(SettingTx) error) error {
	var callbackErr error
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		callbackErr = fn(&txSetting{store: s, tx: tx})
		return callbackErr
	})
	if callbackErr != nil {
		return callbackErr
	}
	if err != nil {
		return dbError(err)
	}
	return nil
}

type txSetting struct {
	store *Store
	tx    *gorm.DB
}

func (t *txSetting) SettingGet(ctx context.Context, key string) (string, bool, error) {
	setting := t.store.q.Setting
	row, err := t.store.queryOn(t.tx, setting.WithContext(ctx)).Where(setting.Key.Eq(key)).First()
	if isNoRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, dbError(err)
	}
	return row.Value, true, nil
}

func (t *txSetting) SettingDelete(ctx context.Context, key string) error {
	setting := t.store.q.Setting
	_, err := t.store.queryOn(t.tx, setting.WithContext(ctx)).Where(setting.Key.Eq(key)).Delete()
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (s *Store) LayoutLoad(ctx context.Context) (int64, int64, json.RawMessage, error) {
	setting := s.q.Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(LayoutSettingKeyForUser(ipc.OwnerID(ctx)))).First()
	if isNoRows(err) {
		return 0, 0, nil, nil
	}
	if err != nil {
		return 0, 0, nil, dbError(err)
	}
	revision, data := decodeLayout(row.Value)
	return revision, row.UpdatedAt, data, nil
}

func (s *Store) LayoutSave(ctx context.Context, expected int64, dataJSON string) (bool, int64, error) {
	var data any
	if err := json.Unmarshal([]byte(dataJSON), &data); err != nil {
		return false, 0, badParam(msg.Errorf("The layout is not valid JSON: %w", err))
	}
	key := LayoutSettingKeyForUser(ipc.OwnerID(ctx))
	setting := s.q.Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).First()
	if err != nil && !isNoRows(err) {
		return false, 0, dbError(err)
	}
	var currentRevision int64
	if row != nil {
		currentRevision, _ = decodeLayout(row.Value)
	}
	if currentRevision != expected {
		return false, currentRevision, nil
	}
	if row != nil {
		if err := checkLayoutFormat(row.Value, data); err != nil {
			return false, currentRevision, err
		}
	}
	next := currentRevision + 1
	now := ids.NowMS()
	value, err := json.Marshal(struct {
		Revision  int64 `json:"revision"`
		UpdatedAt int64 `json:"updatedAt"`
		Data      any   `json:"data"`
	}{Revision: next, UpdatedAt: now, Data: data})
	if err != nil {
		return false, currentRevision, dbError(err)
	}
	conflict := func() (bool, int64, error) {
		revision, _, _, err := s.LayoutLoad(ctx)
		return false, revision, err
	}
	if row == nil {
		err = s.db.WithContext(ctx).Create(&Setting{Key: key, Value: string(value), UpdatedAt: now}).Error
		if err == nil {
			return true, next, nil
		}
		if IsUniqueErr(err) {
			return conflict()
		}
		return false, currentRevision, dbError(err)
	}
	result := s.db.WithContext(ctx).Model(&Setting{}).
		Where(clause.Eq{Column: clause.Column{Name: "key"}, Value: key}).
		Where(clause.Eq{Column: clause.Column{Name: "value"}, Value: row.Value}).
		UpdateColumns(map[string]any{"value": string(value), "updated_at": now})
	if result.Error != nil {
		return false, currentRevision, dbError(result.Error)
	}
	if result.RowsAffected != 1 {
		return conflict()
	}
	return true, next, nil
}

// layoutFormatVersion returns the document format version "v" of layout data, when it has a numeric one.
func layoutFormatVersion(data any) (float64, bool) {
	object, ok := data.(map[string]any)
	if !ok {
		return 0, false
	}
	version, ok := object["v"].(float64)
	return version, ok
}

// checkLayoutFormat refuses to replace a stored layout that has a format version with one in an older
// or unversioned format. A client that predates the stored format cannot read it and would otherwise
// overwrite it with its own layout; it gets an error it can show instead.
func checkLayoutFormat(storedValue string, incoming any) error {
	_, stored := decodeLayout(storedValue)
	if stored == nil {
		return nil
	}
	var storedData any
	if err := json.Unmarshal(stored, &storedData); err != nil {
		return nil
	}
	storedVersion, ok := layoutFormatVersion(storedData)
	if !ok {
		return nil
	}
	incomingVersion, ok := layoutFormatVersion(incoming)
	if !ok {
		return badParam(msg.Errorf("The layout is missing a format version, and the account has v%g saved; refresh the page or upgrade NexTerm before saving the layout", storedVersion))
	}
	if incomingVersion >= storedVersion {
		return nil
	}
	return badParam(msg.Errorf("Layout format v%g is older than the v%g saved for the account; refresh the page or upgrade NexTerm before saving the layout", incomingVersion, storedVersion))
}

func decodeLayout(value string) (int64, json.RawMessage) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(value), &envelope); err != nil {
		return 0, nil
	}
	var revision int64
	if raw := envelope["revision"]; raw != nil {
		_ = json.Unmarshal(raw, &revision)
	}
	data := envelope["data"]
	if len(data) == 0 || string(data) == "null" || !json.Valid(data) {
		return revision, nil
	}
	return revision, data
}

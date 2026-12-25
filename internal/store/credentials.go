package store

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const CipherAES256GCM = "aes256gcm-v1"

func (s *Store) CredentialPut(ctx context.Context, input CredentialInput) (string, error) {
	return s.credentialPut(ctx, s.db, input)
}

func (s *Store) CredentialPutTx(ctx context.Context, tx *gorm.DB, input CredentialInput) (string, error) {
	return s.credentialPut(ctx, tx, input)
}

// credentialPut upserts atomically: the update path advances the revision only when the
// row still matches the revision it was computed from, so two concurrent local writes
// cannot land on the same revision with different content (same-version ABA). A conflict
// re-reads the fresh row and retries; exhausting the bounded retries reports ErrWriteConflict.
func (s *Store) credentialPut(ctx context.Context, db *gorm.DB, input CredentialInput) (string, error) {
	id := input.ID
	if id == "" {
		id = ids.New()
	}
	for attempt := 0; attempt < maxWriteRetries; attempt++ {
		existing, err := s.credentialGetRow(ctx, db, id)
		var appErr *ipc.Error
		missing := errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound
		if err != nil && !missing {
			return "", err
		}
		if missing {
			now := ids.NowMS()
			row := CredentialRow{
				ID: id, Name: input.Name, Kind: input.Kind, Cipher: CipherAES256GCM, Nonce: input.Nonce, Blob: input.Blob,
				KEKHint: input.KEKHint, CreatedAt: now, UpdatedAt: now, OwnerID: ipc.OwnerID(ctx),
			}
			if err := s.queryOn(db, s.q.CredentialRow.WithContext(ctx)).Create(&row); err != nil {
				if IsUniqueErr(err) {
					continue
				}
				return "", dbError(err)
			}
			return id, nil
		}
		values := map[string]any{
			"name": input.Name, "kind": input.Kind, "cipher": CipherAES256GCM,
			"nonce": input.Nonce, "blob": input.Blob, "kek_hint": input.KEKHint,
			"updated_at": nextWriteVersion(existing.UpdatedAt),
		}
		credential := s.q.CredentialRow
		info, err := s.queryOn(db, credential.WithContext(ctx)).
			Where(credential.ID.Eq(id), credential.UpdatedAt.Eq(existing.UpdatedAt)).
			Where(ownerConditions(ctx, credential.TableName())...).
			UpdateColumns(values)
		if err != nil {
			return "", dbError(err)
		}
		if info.RowsAffected == 1 {
			return id, nil
		}
	}
	return "", ErrWriteConflict
}

func (s *Store) CredentialCreateTx(ctx context.Context, tx *gorm.DB, input CredentialInput) (string, error) {
	id := input.ID
	if id == "" {
		id = ids.New()
	}
	now := ids.NowMS()
	row := CredentialRow{
		ID: id, Name: input.Name, Kind: input.Kind, Cipher: CipherAES256GCM, Nonce: input.Nonce, Blob: input.Blob,
		KEKHint: input.KEKHint, CreatedAt: now, UpdatedAt: now, OwnerID: ipc.OwnerID(ctx),
	}
	if err := s.queryOn(tx, s.q.CredentialRow.WithContext(ctx)).Create(&row); err != nil {
		return "", dbError(err)
	}
	return id, nil
}

func (s *Store) CredentialUpdateCAS(ctx context.Context, db *gorm.DB, id string, expectedUpdatedAt int64, input CredentialInput) error {
	values := map[string]any{
		"name": input.Name, "kind": input.Kind, "cipher": CipherAES256GCM,
		"nonce": input.Nonce, "blob": input.Blob, "kek_hint": input.KEKHint,
		"updated_at": nextWriteVersion(expectedUpdatedAt),
	}
	credential := s.q.CredentialRow
	info, err := s.queryOn(db, credential.WithContext(ctx)).
		Where(credential.ID.Eq(id), credential.UpdatedAt.Eq(expectedUpdatedAt)).
		Where(ownerConditions(ctx, credential.TableName())...).
		UpdateColumns(values)
	if err != nil {
		return dbError(err)
	}
	if info.RowsAffected != 1 {
		return ErrWriteConflict
	}
	return nil
}

func (s *Store) CredentialGetRow(ctx context.Context, id string) (CredentialRow, error) {
	return s.credentialGetRow(ctx, s.db, id)
}

func (s *Store) CredentialGetRowTx(ctx context.Context, tx *gorm.DB, id string) (CredentialRow, error) {
	return s.credentialGetRow(ctx, tx, id)
}

func (s *Store) credentialGetRow(ctx context.Context, db *gorm.DB, id string) (CredentialRow, error) {
	credential := s.q.CredentialRow
	row, err := s.queryOn(db, credential.WithContext(ctx)).
		Where(credential.ID.Eq(id)).
		Where(ownerConditions(ctx, credential.TableName())...).
		First()
	if isNoRows(err) {
		return CredentialRow{}, notFound(msg.T("Credential"))
	}
	if err != nil {
		return CredentialRow{}, dbError(err)
	}
	return *row, nil
}

func (s *Store) CredentialList(ctx context.Context) ([]CredentialRow, error) {
	credential := s.q.CredentialRow
	result := []CredentialRow{}
	err := credential.WithContext(ctx).
		Where(ownerConditions(ctx, credential.TableName())...).
		Order(credential.Name).
		Scan(&result)
	if err != nil {
		return nil, dbError(err)
	}
	return result, nil
}

func (s *Store) CredentialDelete(ctx context.Context, id string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		queries := s.q
		credential := queries.CredentialRow
		row, err := s.queryOn(tx, credential.WithContext(ctx)).
			Where(credential.ID.Eq(id)).
			Where(ownerConditions(ctx, credential.TableName())...).
			First()
		deletedAt := ids.NowMS()
		if err == nil {
			deletedAt = nextWriteVersion(row.UpdatedAt)
		} else if !isNoRows(err) {
			return err
		}
		if err := s.ClearCredentialReferencesTx(ctx, tx, id, deletedAt); err != nil {
			return err
		}
		if _, err := s.queryOn(tx, credential.WithContext(ctx)).
			Where(credential.ID.Eq(id)).
			Where(ownerConditions(ctx, credential.TableName())...).
			Delete(); err != nil {
			return err
		}
		tombstone := queries.CredentialTombstone
		return s.queryOn(tx, tombstone.WithContext(ctx)).
			Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "owner_id"}, {Name: "id"}}, DoUpdates: clause.AssignmentColumns([]string{"deleted_at"}),
				Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: ipc.OwnerID(ctx)}}},
			}).
			Create(&CredentialTombstone{ID: id, DeletedAt: deletedAt, OwnerID: ipc.OwnerID(ctx)})
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

// ClearCredentialReferencesTx removes the references to a credential that is about to be deleted. Assets and groups
// move to the time of the deletion, the same on every device that applies it, so sync can tell a cleared reference
// from one that got lost. An authentication unit that cannot work without the credential (password, keyboard-interactive, or a key
// without a key path) is cleared whole; a key path with a passphrase credential keeps the path.
func (s *Store) ClearCredentialReferencesTx(ctx context.Context, tx *gorm.DB, id string, deletedAt int64) error {
	revision := MaxExpression(tx, "", "updated_at", deletedAt)
	asset := s.q.AssetRow
	if _, err := s.queryOn(tx, asset.WithContext(ctx)).
		Where(asset.CredID.Eq(id)).
		Where(ownerConditions(ctx, asset.TableName())...).
		UpdateColumns(map[string]any{"cred_id": nil, "updated_at": revision}); err != nil {
		return err
	}
	group := s.q.AssetGroupRow
	if _, err := s.queryOn(tx, group.WithContext(ctx)).
		Where(group.DefaultCredID.Eq(id)).
		Where(ownerConditions(ctx, group.TableName())...).
		Where(group.WithContext(ctx).Where(group.DefaultAuthKind.Neq("key")).Or(group.DefaultAuthKind.IsNull()).Or(group.DefaultKeyPath.IsNull()).Or(group.DefaultKeyPath.Eq(""))).
		UpdateColumns(map[string]any{
			"default_cred_id": nil, "default_auth_kind": nil, "default_key_path": nil, "updated_at": revision,
		}); err != nil {
		return err
	}
	_, err := s.queryOn(tx, group.WithContext(ctx)).
		Where(group.DefaultCredID.Eq(id)).
		Where(ownerConditions(ctx, group.TableName())...).
		UpdateColumns(map[string]any{"default_cred_id": nil, "updated_at": revision})
	return err
}

// CredentialDeleteRow removes a credential that another device deleted at deletedAt.
func (s *Store) CredentialDeleteRow(ctx context.Context, id string, deletedAt int64) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.ClearCredentialReferencesTx(ctx, tx, id, deletedAt); err != nil {
			return err
		}
		credential := s.q.CredentialRow
		_, err := s.queryOn(tx, credential.WithContext(ctx)).
			Where(credential.ID.Eq(id)).
			Where(ownerConditions(ctx, credential.TableName())...).
			Delete()
		return err
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

// CredentialDeleteIfUnreferenced removes a credential only when no asset references it.
// Soft-deleted assets still hold their binding for a potential restore, so they count as
// references too. The check runs inside the DELETE statement itself, so a concurrent asset
// binding the credential cannot be silently cleared by OnDelete:SET NULL.
func (s *Store) CredentialDeleteIfUnreferenced(ctx context.Context, id string) (bool, error) {
	result := s.db.WithContext(ctx).Exec(
		"DELETE FROM credential WHERE id = ? AND owner_id = ? AND NOT EXISTS (SELECT 1 FROM asset WHERE asset.cred_id = credential.id) AND NOT EXISTS (SELECT 1 FROM asset_group WHERE asset_group.default_cred_id = credential.id)",
		id, ipc.OwnerID(ctx))
	if result.Error != nil {
		return false, dbError(result.Error)
	}
	return result.RowsAffected == 1, nil
}

func (s *Store) CredentialUsage(ctx context.Context, credID string) ([]AssetRef, error) {
	asset := s.q.AssetRow
	result := []AssetRef{}
	err := asset.WithContext(ctx).
		Select(asset.ID, asset.Name, asset.Kind).
		Where(asset.CredID.Eq(credID), asset.DeletedAt.IsNull()).
		Where(ownerConditions(ctx, asset.TableName())...).
		Order(asset.Sort, asset.Name).
		Scan(&result)
	if err != nil {
		return nil, dbError(err)
	}
	// Groups using the credential as their connection default are listed too, with kind "group".
	group := s.q.AssetGroupRow
	groups := []AssetRef{}
	err = group.WithContext(ctx).
		Select(group.ID, group.Name).
		Where(group.DefaultCredID.Eq(credID)).
		Where(ownerConditions(ctx, group.TableName())...).
		Order(group.Sort, group.Name).
		Scan(&groups)
	if err != nil {
		return nil, dbError(err)
	}
	for index := range groups {
		groups[index].Kind = "group"
	}
	return append(result, groups...), nil
}

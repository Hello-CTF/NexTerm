package store

import (
	"context"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"gorm.io/gorm"
)

type rowScanner interface {
	Scan(dest ...any) error
}

func (s *Store) GroupList(ctx context.Context) ([]AssetGroupRow, error) {
	group := s.q.AssetGroupRow
	result := []AssetGroupRow{}
	err := group.WithContext(ctx).
		Where(ownerConditions(ctx, group.TableName())...).
		Order(group.Sort, group.Name).
		Scan(&result)
	if err != nil {
		return nil, dbError(err)
	}
	return result, nil
}

func (s *Store) GroupGet(ctx context.Context, id string) (AssetGroupRow, error) {
	group := s.q.AssetGroupRow
	row, err := group.WithContext(ctx).
		Where(group.ID.Eq(id)).
		Where(ownerConditions(ctx, group.TableName())...).
		First()
	if isNoRows(err) {
		return AssetGroupRow{}, notFound(msg.T("Group"))
	}
	if err != nil {
		return AssetGroupRow{}, dbError(err)
	}
	return *row, nil
}

func (s *Store) GroupCreate(ctx context.Context, input GroupInput) (AssetGroupRow, error) {
	if input.ParentID != nil {
		if _, err := s.groupReference(ctx, s.db, *input.ParentID); err != nil {
			return AssetGroupRow{}, err
		}
	}
	id := ids.New()
	now := ids.NowMS()
	row := AssetGroupRow{ID: id, ParentID: input.ParentID, Name: input.Name, Sort: input.Sort, CreatedAt: now, UpdatedAt: now, OwnerID: ipc.OwnerID(ctx)}
	if input.Defaults != nil {
		if err := checkServerSSHGroupDefaults(ctx, *input.Defaults); err != nil {
			return AssetGroupRow{}, err
		}
		if err := s.validateGroupDefaults(ctx, row.OwnerID, *input.Defaults); err != nil {
			return AssetGroupRow{}, err
		}
		applyGroupDefaults(&row, *input.Defaults)
	}
	if err := s.q.AssetGroupRow.WithContext(ctx).Create(&row); err != nil {
		return AssetGroupRow{}, dbError(err)
	}
	return s.GroupGet(ctx, id)
}

// GroupCreateTx creates a group without connection defaults inside tx, so an import that files assets into new groups
// rolls the groups back with the assets.
func (s *Store) GroupCreateTx(ctx context.Context, tx *gorm.DB, parentID *string, name string) (AssetGroupRow, error) {
	if parentID != nil {
		if _, err := s.groupReference(ctx, tx, *parentID); err != nil {
			return AssetGroupRow{}, err
		}
	}
	now := ids.NowMS()
	row := AssetGroupRow{ID: ids.New(), ParentID: parentID, Name: name, CreatedAt: now, UpdatedAt: now, OwnerID: ipc.OwnerID(ctx)}
	if err := s.queryOn(tx, s.q.AssetGroupRow.WithContext(ctx)).Create(&row); err != nil {
		return AssetGroupRow{}, dbError(err)
	}
	return row, nil
}

func (s *Store) GroupUpdate(ctx context.Context, id string, patch GroupPatch) (AssetGroupRow, error) {
	row, err := s.GroupGet(ctx, id)
	if err != nil {
		return AssetGroupRow{}, err
	}
	original := row
	if patch.Name != nil {
		row.Name = *patch.Name
	}
	if patch.ParentID.Set {
		row.ParentID = patch.ParentID.Value
	}
	if patch.Sort != nil {
		row.Sort = *patch.Sort
	}
	if patch.Defaults != nil {
		if err := checkServerSSHGroupDefaults(ctx, *patch.Defaults); err != nil {
			return AssetGroupRow{}, err
		}
		if err := s.validateGroupDefaults(ctx, row.OwnerID, *patch.Defaults); err != nil {
			return AssetGroupRow{}, err
		}
		applyGroupDefaults(&row, *patch.Defaults)
	}
	if row.ParentID != nil && *row.ParentID == id {
		return AssetGroupRow{}, badParam(errString(msg.T("A group cannot be its own parent")))
	}
	if row.ParentID != nil {
		cursor := *row.ParentID
		for depth := 0; depth <= 32; depth++ {
			parent, err := s.groupReference(ctx, s.db, cursor)
			if err != nil {
				return AssetGroupRow{}, err
			}
			if parent.ParentID == nil {
				break
			}
			if *parent.ParentID == id {
				return AssetGroupRow{}, badParam(errString(msg.T("A group cannot be moved under one of its descendant groups")))
			}
			cursor = *parent.ParentID
		}
	}
	values := map[string]any{"name": row.Name, "parent_id": row.ParentID, "sort": row.Sort, "updated_at": nextWriteVersion(original.UpdatedAt)}
	if row.ParentID != nil {
		values["pending_parent_id"] = nil
	}
	// Only the defaults that actually change are written, so an unrelated edit (or a stale read) cannot put back a
	// reference that a credential delete cleared in the meantime.
	if patch.Defaults != nil {
		for column, change := range map[string][2]*string{
			"default_username":      {original.DefaultUsername, row.DefaultUsername},
			"default_auth_kind":     {original.DefaultAuthKind, row.DefaultAuthKind},
			"default_key_path":      {original.DefaultKeyPath, row.DefaultKeyPath},
			"default_cred_id":       {original.DefaultCredID, row.DefaultCredID},
			"default_jump_asset_id": {original.DefaultJumpAssetID, row.DefaultJumpAssetID},
		} {
			if trimmed(change[0]) != trimmed(change[1]) {
				values[column] = change[1]
			}
		}
		// Another credential, or another way to authenticate, replaces a credential that is still to arrive.
		if _, changed := values["default_auth_kind"]; changed || row.DefaultCredID != nil {
			values["pending_default_cred_id"] = nil
		}
		if row.DefaultJumpAssetID != nil {
			values["pending_default_jump_asset_id"] = nil
		}
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		group := s.q.AssetGroupRow
		if _, err := s.queryOn(tx, group.WithContext(ctx)).
			Where(group.ID.Eq(id)).
			Where(ownerConditions(ctx, group.TableName())...).
			UpdateColumns(values); err != nil {
			return err
		}
		if newCred, changed := values["default_cred_id"]; changed && newCred.(*string) != nil {
			// The credential was validated before the write; confirm it still exists inside the transaction.
			credential := s.q.CredentialRow
			if _, err := s.queryOn(tx, credential.WithContext(ctx)).Where(credential.ID.Eq(*newCred.(*string))).First(); err != nil {
				if isNoRows(err) {
					return badParam(errString(msg.T("The group's default credential does not exist")))
				}
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AssetGroupRow{}, dbError(err)
	}
	return s.GroupGet(ctx, id)
}

func (s *Store) GroupDelete(ctx context.Context, id string) error {
	return s.GroupDeleteAt(ctx, id, ids.NowMS())
}

// GroupDeleteAt removes a group and records deletion revisions for every group
// removed by the parent cascade, so their sync objects cannot reappear later.
func (s *Store) GroupDeleteAt(ctx context.Context, id string, deletedAt int64) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		queries := s.q
		group := queries.AssetGroupRow
		rows := []AssetGroupRow{}
		if err := s.queryOn(tx, group.WithContext(ctx)).
			Where(ownerConditions(ctx, group.TableName())...).
			Scan(&rows); err != nil {
			return err
		}
		children := make(map[string][]string, len(rows))
		revisions := make(map[string]int64, len(rows))
		for _, row := range rows {
			revisions[row.ID] = row.UpdatedAt
			if row.ParentID != nil {
				children[*row.ParentID] = append(children[*row.ParentID], row.ID)
			}
		}
		if _, owned := revisions[id]; !owned {
			return notFound(msg.T("Group"))
		}
		stack := []string{id}
		seen := make(map[string]bool)
		removed := make([]string, 0)
		for len(stack) > 0 {
			last := len(stack) - 1
			groupID := stack[last]
			stack = stack[:last]
			if seen[groupID] {
				continue
			}
			seen[groupID] = true
			removed = append(removed, groupID)
			stack = append(stack, children[groupID]...)
		}
		if _, err := s.queryOn(tx, group.WithContext(ctx)).
			Where(group.ParentID.In(removed...)).
			Where(group.OwnerID.Neq(ipc.OwnerID(ctx))).
			UpdateColumns(map[string]any{"parent_id": nil, "updated_at": MaxExpression(tx, "", "updated_at", deletedAt)}); err != nil {
			return err
		}
		asset := queries.AssetRow
		if _, err := s.queryOn(tx, asset.WithContext(ctx)).
			Where(asset.GroupID.In(removed...)).
			UpdateColumns(map[string]any{"group_id": nil, "updated_at": MaxExpression(tx, "", "updated_at", deletedAt)}); err != nil {
			return err
		}
		snippet := queries.SnippetRow
		if _, err := s.queryOn(tx, snippet.WithContext(ctx)).
			Where(snippet.GroupID.In(removed...)).
			UpdateColumns(map[string]any{"group_id": nil, "updated_at": MaxExpression(tx, "", "updated_at", deletedAt)}); err != nil {
			return err
		}
		if _, err := s.queryOn(tx, group.WithContext(ctx)).
			Where(group.ID.Eq(id)).
			Where(ownerConditions(ctx, group.TableName())...).
			Delete(); err != nil {
			return err
		}
		for _, groupID := range removed {
			revision := deletedAt
			if revisions[groupID] > revision {
				revision = revisions[groupID]
			}
			if err := s.syncTombstonePut(ctx, tx, groupID, "group", revision); err != nil {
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

func (s *Store) GroupUpsert(ctx context.Context, id string, parentID *string, name string, sort, createdAt, updatedAt int64) (bool, error) {
	if err := EnsureID(id); err != nil {
		return false, err
	}
	if strings.TrimSpace(name) == "" {
		return false, badParam(errString(msg.T("The group name cannot be empty")))
	}
	if parentID != nil {
		if _, err := s.groupReference(ctx, s.db, *parentID); err != nil {
			return false, err
		}
	}
	group := s.q.AssetGroupRow
	_, err := group.WithContext(ctx).
		Where(group.ID.Eq(id)).
		Where(ownerConditions(ctx, group.TableName())...).
		First()
	exists := err == nil
	if err != nil && !isNoRows(err) {
		return false, dbError(err)
	}
	row := AssetGroupRow{ID: id, ParentID: parentID, Name: strings.TrimSpace(name), Sort: sort, CreatedAt: createdAt, UpdatedAt: updatedAt, OwnerID: ipc.OwnerID(ctx)}
	if err := s.upsert(ctx, &row, []string{"parent_id", "name", "sort", "updated_at"}); err != nil {
		return false, err
	}
	return !exists, nil
}

func (s *Store) groupReference(ctx context.Context, db *gorm.DB, id string) (AssetGroupRow, error) {
	if id == "" {
		return AssetGroupRow{}, badParam(errString(msg.T("The group ID cannot be empty")))
	}
	group := s.q.AssetGroupRow
	row, err := s.queryOn(db, group.WithContext(ctx)).Where(group.ID.Eq(id)).First()
	if isNoRows(err) {
		return AssetGroupRow{}, badParam(errString(msg.T("The group does not exist")))
	}
	if err != nil {
		return AssetGroupRow{}, dbError(err)
	}
	if row.OwnerID != ipc.OwnerID(ctx) {
		return AssetGroupRow{}, ipc.NewError(ipc.CodeForbidden, msg.T("The group does not belong to the current user"))
	}
	return *row, nil
}

type errString string

func (e errString) Error() string { return string(e) }

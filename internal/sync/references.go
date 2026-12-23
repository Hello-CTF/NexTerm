package sync

import (
	"context"
	"maps"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gen/field"
)

// reference is what a reference of an object leads to on this device: its target (id), a target that has not arrived
// yet (pending), or neither when there is none or it was deleted (deletedAt) since the object changed last.
type reference struct {
	id, pending *string
	deletedAt   int64
	set         bool // the column of the reference itself is not empty
}

// arrivedGroup resolves a reference to a group. A deletion gives everything in the group its own time, so an older
// deletion says nothing about this reference.
func (e *Engine) arrivedGroup(ctx context.Context, groupID *string, revision int64) (reference, error) {
	if groupID == nil || *groupID == "" {
		return reference{}, nil
	}
	if _, err := e.store.GroupGet(ctx, *groupID); err == nil {
		return reference{id: groupID}, nil
	} else if !isNotFound(err) {
		return reference{}, err
	}
	deleted, found, err := e.syncTombstoneGet(ctx, *groupID)
	if err != nil {
		return reference{}, err
	}
	if found && deleted.Kind == KindGroup && deleted.DeletedAt >= revision {
		return reference{deletedAt: deleted.DeletedAt}, nil
	}
	return reference{pending: groupID}, nil
}

// arrivedCredential resolves a reference to a credential like arrivedGroup.
func (e *Engine) arrivedCredential(ctx context.Context, credentialID *string, revision int64) (reference, error) {
	if credentialID == nil || *credentialID == "" {
		return reference{}, nil
	}
	if _, err := e.store.CredentialGetRow(ctx, *credentialID); err == nil {
		return reference{id: credentialID}, nil
	} else if !isNotFound(err) {
		return reference{}, err
	}
	deleted, err := e.store.CredentialTombstoneGet(ctx, *credentialID)
	if err == nil && deleted.DeletedAt >= revision {
		return reference{deletedAt: deleted.DeletedAt}, nil
	}
	if err != nil && !isNotFound(err) {
		return reference{}, err
	}
	return reference{pending: credentialID}, nil
}

// arrivedJumpAsset resolves a group's default jump host, which is kept as text and only waits after an import.
func (e *Engine) arrivedJumpAsset(ctx context.Context, assetID *string) (reference, error) {
	if assetID == nil {
		return reference{}, nil
	}
	if _, err := e.store.AssetGet(ctx, *assetID); err == nil {
		return reference{id: assetID}, nil
	} else if !isNotFound(err) {
		return reference{}, err
	}
	return reference{pending: assetID}, nil
}

// settle returns the columns that take a pending reference to its target, or that clear it when the target was
// deleted. Filling a reference in does not change the time of the object: its payload named the target all along.
// A reference that is set already stays: an older release, which does not know the pending column, let the user choose it.
func (r reference) settle(column string, values map[string]any, revision *int64) {
	if r.pending != nil {
		return
	}
	values["pending_"+column] = nil
	if r.set {
		return
	}
	if r.id != nil {
		values[column] = r.id
	}
	*revision = max(*revision, r.deletedAt)
}

// settlePendingReferences fills in the references whose target has arrived. The write is bound to the row it was
// decided on; a row that changed meanwhile is left to the next round.
func (e *Engine) settlePendingReferences(ctx context.Context, report *SyncReport) error {
	return e.eachPendingReference(ctx, func(id, kind string, references map[string]reference, row pendingRow) error {
		values, revision := map[string]any{}, row.revision
		for column, target := range references {
			target.settle(column, values, &revision)
		}
		if len(values) == 0 {
			return nil
		}
		if group := row.group; group != nil {
			if parent, ok := values["parent_id"].(*string); ok {
				parents, err := e.groupParents(ctx)
				if err != nil {
					return err
				}
				if mergedGroupTopology(id, parent, parents) != groupTopologyOK {
					delete(values, "parent_id")
				}
			}
			// The same unit that deleting the credential here would have cleared.
			if credential := references["default_cred_id"]; credential.deletedAt > 0 && !credential.set && (group.DefaultAuthKind == nil || *group.DefaultAuthKind != "key" || group.DefaultKeyPath == nil) {
				values["default_auth_kind"], values["default_key_path"] = nil, nil
			}
		}
		if revision != row.revision {
			values["updated_at"] = revision
		}
		changed, err := row.update(values)
		if err != nil || !changed {
			return err
		}
		report.markChanged(kind)
		filled := slices.ContainsFunc(slices.Collect(maps.Values(references)), func(target reference) bool { return target.id != nil && !target.set })
		if !filled || report.compared[id] {
			return nil
		}
		// The account may hold a form without the reference that this device let pass while it waited, see
		// keepReferences. The next round compares the object again.
		state := e.store.Query().SyncState
		forgotten, err := state.WithContext(ctx).Where(state.ObjectID.Eq(id)).Delete()
		if err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		if forgotten.RowsAffected > 0 {
			report.markUnresolvedRef(id)
		}
		return nil
	})
}

// dropUnknownReferences clears the references of objects that the account does not have yet to targets that it does not
// have either. They come from an imported file, and no device could ever follow them.
func (e *Engine) dropUnknownReferences(ctx context.Context, server map[string]IDEntry) error {
	known := func(id string) bool { _, found := server[id]; return found }
	return e.eachPendingReference(ctx, func(id, _ string, references map[string]reference, row pendingRow) error {
		if known(id) {
			return nil
		}
		values := map[string]any{}
		for column, target := range references {
			if target.pending != nil && !known(*target.pending) {
				values["pending_"+column] = nil
			}
		}
		if len(values) == 0 {
			return nil
		}
		_, err := row.update(values)
		return err
	})
}

type pendingRow struct {
	revision int64
	group    *store.AssetGroupRow
	// update writes the columns while the row still has the same revision, and reports whether it did.
	update func(values map[string]any) (bool, error)
}

// eachPendingReference visits the groups, assets and snippets with a pending reference, groups first.
func (e *Engine) eachPendingReference(ctx context.Context, visit func(id, kind string, references map[string]reference, row pendingRow) error) error {
	db := e.store.GORM().WithContext(ctx)
	each := func(id, kind, table string, revision int64, group *store.AssetGroupRow, resolve map[string]func() (reference, error)) error {
		references := map[string]reference{}
		for column, find := range resolve {
			if find == nil {
				continue
			}
			target, err := find()
			if err != nil {
				return err
			}
			references[column] = target
		}
		return visit(id, kind, references, pendingRow{revision: revision, group: group, update: func(values map[string]any) (bool, error) {
			result := db.Table(table).Where("id = ? AND owner_id = ? AND updated_at = ?", id, ipc.OwnerID(ctx), revision).UpdateColumns(values)
			if result.Error != nil {
				return false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", result.Error.Error()), result.Error)
			}
			return result.RowsAffected == 1, nil
		}})
	}
	wrap := func(err error) error {
		if err == nil {
			return nil
		}
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	find := func(resolve func(context.Context, *string, int64) (reference, error), current, id *string, revision int64) func() (reference, error) {
		if id == nil {
			return nil
		}
		return func() (reference, error) {
			target, err := resolve(ctx, id, revision)
			target.set = current != nil
			return target, err
		}
	}
	groupTable := e.store.Query().AssetGroupRow
	groups, err := groupTable.WithContext(ctx).Where(ownerConditions(ctx, groupTable.TableName())...).
		Where(field.Or(groupTable.PendingParentID.IsNotNull(), groupTable.PendingDefaultCredID.IsNotNull(), groupTable.PendingDefaultJumpAssetID.IsNotNull())).Find()
	if err != nil {
		return wrap(err)
	}
	for _, row := range groups {
		jump := func(ctx context.Context, id *string, _ int64) (reference, error) { return e.arrivedJumpAsset(ctx, id) }
		if err := each(row.ID, KindGroup, row.TableName(), row.UpdatedAt, row, map[string]func() (reference, error){
			"parent_id":             find(e.arrivedGroup, row.ParentID, row.PendingParentID, row.UpdatedAt),
			"default_cred_id":       find(e.arrivedCredential, row.DefaultCredID, row.PendingDefaultCredID, row.UpdatedAt),
			"default_jump_asset_id": find(jump, row.DefaultJumpAssetID, row.PendingDefaultJumpAssetID, row.UpdatedAt),
		}); err != nil {
			return err
		}
	}
	assetTable := e.store.Query().AssetRow
	assets, err := assetTable.WithContext(ctx).Where(ownerConditions(ctx, assetTable.TableName())...).
		Where(field.Or(assetTable.PendingGroupID.IsNotNull(), assetTable.PendingCredID.IsNotNull())).Find()
	if err != nil {
		return wrap(err)
	}
	for _, row := range assets {
		if err := each(row.ID, KindAsset, row.TableName(), row.UpdatedAt, nil, map[string]func() (reference, error){
			"group_id": find(e.arrivedGroup, row.GroupID, row.PendingGroupID, row.UpdatedAt),
			"cred_id":  find(e.arrivedCredential, row.CredID, row.PendingCredID, row.UpdatedAt),
		}); err != nil {
			return err
		}
	}
	snippetTable := e.store.Query().SnippetRow
	snippets, err := snippetTable.WithContext(ctx).Where(ownerConditions(ctx, snippetTable.TableName())...).
		Where(snippetTable.PendingGroupID.IsNotNull()).Find()
	if err != nil {
		return wrap(err)
	}
	for _, row := range snippets {
		if err := each(row.ID, KindSnippet, row.TableName(), row.UpdatedAt, nil, map[string]func() (reference, error){
			"group_id": find(e.arrivedGroup, row.GroupID, row.PendingGroupID, row.UpdatedAt),
		}); err != nil {
			return err
		}
	}
	return nil
}

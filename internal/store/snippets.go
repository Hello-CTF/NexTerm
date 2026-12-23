package store

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Store) SnippetList(ctx context.Context) ([]SnippetRow, error) {
	snippet := s.q.SnippetRow
	result := []SnippetRow{}
	err := snippet.WithContext(ctx).
		Where(ownerConditions(ctx, snippet.TableName())...).
		Order(snippet.GroupID, snippet.Sort, snippet.Name, snippet.ID).
		Scan(&result)
	if err != nil {
		return nil, dbError(err)
	}
	return result, nil
}

// SnippetCreate creates a plain single-step snippet.
func (s *Store) SnippetCreate(ctx context.Context, name, body string, groupID *string, sort int64) (SnippetRow, error) {
	return s.SnippetCreateContent(ctx, name, SnippetContent{Body: body}, groupID, sort)
}

// SnippetCreateContent creates a snippet that may carry a description and steps.
func (s *Store) SnippetCreateContent(ctx context.Context, name string, content SnippetContent, groupID *string, sort int64) (SnippetRow, error) {
	description, body, steps, err := NormalizeSnippetContent(content)
	if err != nil {
		return SnippetRow{}, err
	}
	if groupID != nil {
		if _, err := s.groupReference(ctx, s.db, *groupID); err != nil {
			return SnippetRow{}, err
		}
	}
	id := ids.New()
	now := ids.NowMS()
	row := SnippetRow{ID: id, GroupID: groupID, Name: name, Body: body, Description: description, Steps: steps, Sort: sort, CreatedAt: now, UpdatedAt: now, OwnerID: ipc.OwnerID(ctx)}
	if err := s.q.SnippetRow.WithContext(ctx).Create(&row); err != nil {
		return SnippetRow{}, dbError(err)
	}
	return s.SnippetGet(ctx, id)
}

func (s *Store) SnippetGet(ctx context.Context, id string) (SnippetRow, error) {
	snippet := s.q.SnippetRow
	row, err := snippet.WithContext(ctx).
		Where(snippet.ID.Eq(id)).
		Where(ownerConditions(ctx, snippet.TableName())...).
		First()
	if isNoRows(err) {
		return SnippetRow{}, notFound(msg.T("Snippets"))
	}
	if err != nil {
		return SnippetRow{}, dbError(err)
	}
	return *row, nil
}

func (s *Store) SnippetUpdate(ctx context.Context, id, name, body string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := ids.NowMS()
		if err := s.recordSnippetStepsRemoved(ctx, tx, id, false, now); err != nil {
			return err
		}
		snippet := s.q.SnippetRow
		_, err := s.queryOn(tx, snippet.WithContext(ctx)).
			Where(snippet.ID.Eq(id)).
			Where(ownerConditions(ctx, snippet.TableName())...).
			UpdateColumns(map[string]any{"name": name, "body": body, "steps": "", "updated_at": now})
		return err
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

// recordSnippetStepsRemoved writes the deletion marker of a snippet's steps companion
// when the snippet currently has steps and keepsSteps is false. Sync pushes the
// marker so other devices drop steps that would otherwise survive a same-body edit.
func (s *Store) recordSnippetStepsRemoved(ctx context.Context, tx *gorm.DB, snippetID string, keepsSteps bool, at int64) error {
	if keepsSteps {
		return nil
	}
	snippet := s.q.SnippetRow
	row, err := s.queryOn(tx, snippet.WithContext(ctx)).
		Where(snippet.ID.Eq(snippetID)).
		Where(ownerConditions(ctx, snippet.TableName())...).
		First()
	if isNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.Steps == "" {
		return nil
	}
	return s.syncTombstonePut(ctx, tx, SnippetStepsObjectID(snippetID), SyncTombstoneKindSnippetSteps, at)
}

// SnippetPatch is a full replacement of the snippet content plus optional
// placement changes. Steps replaces the stored steps on every update; empty
// means a single-step snippet. With steps, Body is ignored and derived.
type SnippetPatch struct {
	Name        string
	Body        string
	Description string
	Steps       []SnippetStep
	GroupID     Optional[string]
	Sort        *int64
}

func (s *Store) SnippetUpdateFields(ctx context.Context, id string, patch SnippetPatch) error {
	row, err := s.SnippetGet(ctx, id)
	if err != nil {
		return err
	}
	description, body, steps, err := NormalizeSnippetContent(SnippetContent{Description: patch.Description, Body: patch.Body, Steps: patch.Steps})
	if err != nil {
		return err
	}
	if patch.GroupID.Set && patch.GroupID.Value != nil {
		if _, err := s.groupReference(ctx, s.db, *patch.GroupID.Value); err != nil {
			return err
		}
	}
	row.Name = patch.Name
	row.Body = body
	row.Description = description
	row.Steps = steps
	applyOptional(&row.GroupID, patch.GroupID)
	if patch.Sort != nil {
		row.Sort = *patch.Sort
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := ids.NowMS()
		if err := s.recordSnippetStepsRemoved(ctx, tx, id, steps != "", now); err != nil {
			return err
		}
		values := map[string]any{"name": row.Name, "body": row.Body, "description": row.Description, "steps": row.Steps, "group_id": row.GroupID, "sort": row.Sort, "updated_at": now}
		if row.GroupID != nil {
			values["pending_group_id"] = nil
		}
		snippet := s.q.SnippetRow
		_, err := s.queryOn(tx, snippet.WithContext(ctx)).
			Where(snippet.ID.Eq(id)).
			Where(ownerConditions(ctx, snippet.TableName())...).
			UpdateColumns(values)
		return err
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

// SnippetDelete deletes a snippet on the user's behalf and leaves deletion markers for it and its steps companion.
func (s *Store) SnippetDelete(ctx context.Context, id string) error {
	return s.snippetDelete(ctx, id, true)
}

// SnippetDeleteSynced applies a deletion that arrived from another device; the steps
// companion marker is that device's to push, so none is created here.
func (s *Store) SnippetDeleteSynced(ctx context.Context, id string) error {
	return s.snippetDelete(ctx, id, false)
}

func (s *Store) snippetDelete(ctx context.Context, id string, markSteps bool) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		queries := s.q
		snippet := queries.SnippetRow
		now := ids.NowMS()
		if err := s.recordSnippetStepsRemoved(ctx, tx, id, !markSteps, now); err != nil {
			return err
		}
		if _, err := s.queryOn(tx, snippet.WithContext(ctx)).
			Where(snippet.ID.Eq(id)).
			Where(ownerConditions(ctx, snippet.TableName())...).
			Delete(); err != nil {
			return err
		}
		tombstone := queries.SyncTombstone
		return s.queryOn(tx, tombstone.WithContext(ctx)).
			Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "owner_id"}, {Name: "id"}}, DoNothing: true}).
			Create(&SyncTombstone{ID: id, Kind: "snippet", DeletedAt: now, OwnerID: ipc.OwnerID(ctx)})
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

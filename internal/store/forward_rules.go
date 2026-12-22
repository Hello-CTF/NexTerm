package store

import (
	"context"
	"net"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ForwardRuleRow = model.ForwardRuleRow

type ForwardRuleInput struct {
	ID         string `json:"id,omitempty"`
	AssetID    string `json:"assetId"`
	Name       string `json:"name"`
	ListenPort int32  `json:"listenPort"`
	TargetHost string `json:"targetHost"`
	TargetPort int32  `json:"targetPort"`
	// AutoStart stays out of the IPC JSON surface until the forward contract
	// regeneration lands; startup recovery already persists and honors it.
	AutoStart bool `json:"-"`
}

func normalizeForwardRuleInput(input ForwardRuleInput) (ForwardRuleInput, error) {
	input.ID = strings.TrimSpace(input.ID)
	input.AssetID = strings.TrimSpace(input.AssetID)
	input.Name = strings.TrimSpace(input.Name)
	input.TargetHost = strings.TrimSpace(input.TargetHost)
	input.TargetHost = strings.TrimPrefix(strings.TrimSuffix(input.TargetHost, "]"), "[")
	if input.AssetID == "" {
		return ForwardRuleInput{}, badParam(errString(msg.T("The forwarding asset cannot be empty")))
	}
	if input.TargetHost == "" {
		return ForwardRuleInput{}, badParam(errString(msg.T("The target host cannot be empty")))
	}
	if input.ListenPort < 1 || input.ListenPort > 65535 {
		return ForwardRuleInput{}, badParam(errString(msg.T("The listening port must be between 1 and 65535")))
	}
	if input.TargetPort < 1 || input.TargetPort > 65535 {
		return ForwardRuleInput{}, badParam(errString(msg.T("The target port must be between 1 and 65535")))
	}
	if input.Name == "" {
		input.Name = net.JoinHostPort(input.TargetHost, strconv.Itoa(int(input.TargetPort)))
	}
	return input, nil
}

func (s *Store) forwardRuleAssetAvailable(ctx context.Context, db *gorm.DB, assetID string) error {
	asset := s.q.AssetRow
	row, err := s.queryOn(db, asset.WithContext(ctx)).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where(asset.ID.Eq(assetID)).
		First()
	if isNoRows(err) {
		return badParam(errString(msg.T("The forwarding asset does not exist")))
	}
	if err != nil {
		return dbError(err)
	}
	if row.OwnerID != ipc.OwnerID(ctx) {
		return ipc.NewError(ipc.CodeForbidden, msg.T("The forwarding asset does not belong to the current user"))
	}
	if row.DeletedAt != nil {
		return badParam(errString(msg.T("The forwarding asset has been deleted, so the rule cannot be saved or started")))
	}
	return nil
}

func (s *Store) ForwardRuleAssetAvailable(ctx context.Context, assetID string) error {
	assetID = strings.TrimSpace(assetID)
	if assetID == "" {
		return badParam(errString(msg.T("The forwarding asset cannot be empty")))
	}
	return s.forwardRuleAssetAvailable(ctx, s.db, assetID)
}

// ForwardRuleAssetEnvironment reports the canonical environment of the asset a
// rule points at; startup recovery uses it to skip production assets.
func (s *Store) ForwardRuleAssetEnvironment(ctx context.Context, assetID string) (string, error) {
	assetID = strings.TrimSpace(assetID)
	if assetID == "" {
		return "", badParam(errString(msg.T("The forwarding asset cannot be empty")))
	}
	asset := s.q.AssetRow
	row, err := asset.WithContext(ctx).
		Where(asset.ID.Eq(assetID)).
		First()
	if isNoRows(err) {
		return "", badParam(errString(msg.T("The forwarding asset does not exist")))
	}
	if err != nil {
		return "", dbError(err)
	}
	if row.OwnerID != ipc.OwnerID(ctx) {
		return "", ipc.NewError(ipc.CodeForbidden, msg.T("The forwarding asset does not belong to the current user"))
	}
	if row.DeletedAt != nil {
		return "", badParam(errString(msg.T("The forwarding asset has been deleted, so the rule cannot be saved or started")))
	}
	return AssetEnvironment(*row), nil
}

func (s *Store) ForwardRuleList(ctx context.Context) ([]ForwardRuleRow, error) {
	rule := s.q.ForwardRuleRow
	rows := []ForwardRuleRow{}
	err := rule.WithContext(ctx).
		Where(rule.OwnerID.Eq(ipc.OwnerID(ctx))).
		Order(rule.CreatedAt, rule.ID).
		Scan(&rows)
	if err != nil {
		return nil, dbError(err)
	}
	return rows, nil
}

func (s *Store) ForwardRuleGet(ctx context.Context, id string) (ForwardRuleRow, error) {
	rule := s.q.ForwardRuleRow
	row, err := rule.WithContext(ctx).
		Where(rule.ID.Eq(strings.TrimSpace(id)), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
		First()
	if isNoRows(err) {
		return ForwardRuleRow{}, notFound(msg.T("Forwarding rule"))
	}
	if err != nil {
		return ForwardRuleRow{}, dbError(err)
	}
	return *row, nil
}

func (s *Store) ForwardRuleSave(ctx context.Context, input ForwardRuleInput) (ForwardRuleRow, error) {
	normalized, err := normalizeForwardRuleInput(input)
	if err != nil {
		return ForwardRuleRow{}, err
	}
	if normalized.ID != "" {
		if err := EnsureID(normalized.ID); err != nil {
			return ForwardRuleRow{}, err
		}
		return s.forwardRuleUpdate(ctx, normalized)
	}
	return s.forwardRuleCreate(ctx, normalized)
}

func (s *Store) forwardRuleCreate(ctx context.Context, input ForwardRuleInput) (ForwardRuleRow, error) {
	now := ids.NowMS()
	row := ForwardRuleRow{
		ID: ids.New(), OwnerID: ipc.OwnerID(ctx), AssetID: input.AssetID, Name: input.Name,
		ListenPort: input.ListenPort, TargetHost: input.TargetHost, TargetPort: input.TargetPort,
		AutoStart: input.AutoStart,
		CreatedAt: now, UpdatedAt: now,
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.forwardRuleAssetAvailable(ctx, tx, input.AssetID); err != nil {
			return err
		}
		return s.queryOn(tx, s.q.ForwardRuleRow.WithContext(ctx)).Create(&row)
	})
	if err != nil {
		return ForwardRuleRow{}, dbError(err)
	}
	return row, nil
}

func (s *Store) forwardRuleUpdate(ctx context.Context, input ForwardRuleInput) (ForwardRuleRow, error) {
	var row ForwardRuleRow
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rule := s.q.ForwardRuleRow
		existing, err := s.queryOn(tx, rule.WithContext(ctx)).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where(rule.ID.Eq(input.ID), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
			First()
		if isNoRows(err) {
			return notFound(msg.T("Forwarding rule"))
		}
		if err != nil {
			return err
		}
		if err := s.forwardRuleAssetAvailable(ctx, tx, input.AssetID); err != nil {
			return err
		}
		// AutoStart stays out of the IPC JSON surface until the forward contract
		// regeneration lands, so updates must keep the persisted flag; explicit
		// toggles go through ForwardRuleSetAutoStart.
		if _, err := s.queryOn(tx, rule.WithContext(ctx)).
			Where(rule.ID.Eq(input.ID), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
			UpdateColumns(map[string]any{
				"asset_id":    input.AssetID,
				"name":        input.Name,
				"listen_port": input.ListenPort,
				"target_host": input.TargetHost,
				"target_port": input.TargetPort,
				"auto_start":  existing.AutoStart,
				"updated_at":  ids.NowMS(),
			}); err != nil {
			return err
		}
		updated, err := s.queryOn(tx, rule.WithContext(ctx)).
			Where(rule.ID.Eq(input.ID), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
			First()
		if err != nil {
			return err
		}
		row = *updated
		return nil
	})
	if err != nil {
		return ForwardRuleRow{}, dbError(err)
	}
	return row, nil
}

// ForwardRuleSetAutoStart explicitly toggles a rule's persisted autoStart flag
// until the IPC surface can express field presence.
func (s *Store) ForwardRuleSetAutoStart(ctx context.Context, id string, autoStart bool) (ForwardRuleRow, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ForwardRuleRow{}, badParam(errString(msg.T("The forwarding rule ID cannot be empty")))
	}
	if err := EnsureID(id); err != nil {
		return ForwardRuleRow{}, err
	}
	var row ForwardRuleRow
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rule := s.q.ForwardRuleRow
		if _, err := s.queryOn(tx, rule.WithContext(ctx)).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where(rule.ID.Eq(id), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
			First(); isNoRows(err) {
			return notFound(msg.T("Forwarding rule"))
		} else if err != nil {
			return err
		}
		if _, err := s.queryOn(tx, rule.WithContext(ctx)).
			Where(rule.ID.Eq(id), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
			UpdateColumns(map[string]any{
				"auto_start": autoStart,
				"updated_at": ids.NowMS(),
			}); err != nil {
			return err
		}
		updated, err := s.queryOn(tx, rule.WithContext(ctx)).
			Where(rule.ID.Eq(id), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
			First()
		if err != nil {
			return err
		}
		row = *updated
		return nil
	})
	if err != nil {
		return ForwardRuleRow{}, dbError(err)
	}
	return row, nil
}

// ForwardRulePutSynced stores a rule that another device of the account saved. A new rule does not start by itself
// here; an existing one keeps this device's choice while it leads to the same target. It fails while the asset is not on this device.
func (s *Store) ForwardRulePutSynced(ctx context.Context, row ForwardRuleRow) error {
	normalized, err := normalizeForwardRuleInput(ForwardRuleInput{
		ID: row.ID, AssetID: row.AssetID, Name: row.Name, ListenPort: row.ListenPort, TargetHost: row.TargetHost, TargetPort: row.TargetPort,
	})
	if err != nil {
		return err
	}
	if err := EnsureID(normalized.ID); err != nil {
		return err
	}
	owner := ipc.OwnerID(ctx)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.forwardRuleAssetAvailable(ctx, tx, normalized.AssetID); err != nil {
			return err
		}
		rule := s.q.ForwardRuleRow
		existing, err := s.queryOn(tx, rule.WithContext(ctx)).Where(rule.ID.Eq(normalized.ID)).First()
		if isNoRows(err) {
			return s.queryOn(tx, rule.WithContext(ctx)).Create(&ForwardRuleRow{
				ID: normalized.ID, OwnerID: owner, AssetID: normalized.AssetID, Name: normalized.Name,
				ListenPort: normalized.ListenPort, TargetHost: normalized.TargetHost, TargetPort: normalized.TargetPort,
				CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
			})
		}
		if err != nil {
			return err
		}
		if existing.OwnerID != owner {
			return notFound(msg.T("Forwarding rule"))
		}
		values := map[string]any{
			"asset_id": normalized.AssetID, "name": normalized.Name, "listen_port": normalized.ListenPort,
			"target_host": normalized.TargetHost, "target_port": normalized.TargetPort, "updated_at": row.UpdatedAt,
		}
		if existing.AssetID != normalized.AssetID || existing.TargetHost != normalized.TargetHost || existing.TargetPort != normalized.TargetPort {
			values["auto_start"] = false
		}
		_, err = s.queryOn(tx, rule.WithContext(ctx)).Where(rule.ID.Eq(normalized.ID)).UpdateColumns(values)
		return err
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (s *Store) ForwardRuleDelete(ctx context.Context, id string) error {
	rule := s.q.ForwardRuleRow
	info, err := rule.WithContext(ctx).
		Where(rule.ID.Eq(strings.TrimSpace(id)), rule.OwnerID.Eq(ipc.OwnerID(ctx))).
		Delete()
	if err != nil {
		return dbError(err)
	}
	if info.RowsAffected == 0 {
		return notFound(msg.T("Forwarding rule"))
	}
	return nil
}

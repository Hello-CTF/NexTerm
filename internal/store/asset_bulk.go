package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strings"

	"gorm.io/gorm"
)

const AssetBulkEditMaxTargets = 64

type AssetBulkEditTarget struct {
	AssetID           string `json:"assetId"`
	ExpectedUpdatedAt int64  `json:"expectedUpdatedAt"`
}

type AssetBulkEditPatch struct {
	GroupID      Optional[string]
	Tags         *string
	JumpAssetID  Optional[string]
	CredentialID Optional[string]
	Port         Optional[int32]
}

type AssetBulkEditResult struct {
	AssetID  string
	Asset    *AssetRow
	Conflict bool
	Err      error
}

func (p AssetBulkEditPatch) empty() bool {
	return !p.GroupID.Set && p.Tags == nil && !p.JumpAssetID.Set && !p.CredentialID.Set && !p.Port.Set
}

func (s *Store) AssetBulkEdit(ctx context.Context, targets []AssetBulkEditTarget, patch AssetBulkEditPatch) ([]AssetBulkEditResult, error) {
	if len(targets) == 0 || len(targets) > AssetBulkEditMaxTargets {
		return nil, badParam(errString(msg.T("The number of batch edit targets must be between 1 and 64")))
	}
	if patch.empty() {
		return nil, badParam(errString(msg.T("A batch edit needs at least one field to change")))
	}
	if patch.Port.Set && patch.Port.Value != nil && (*patch.Port.Value < 1 || *patch.Port.Value > 65535) {
		return nil, badParam(errString(msg.T("The port must be between 1 and 65535")))
	}
	seen := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		if strings.TrimSpace(target.AssetID) == "" {
			return nil, badParam(errString(msg.T("A batch edit target is missing an asset ID")))
		}
		if _, exists := seen[target.AssetID]; exists {
			return nil, badParam(errString(msg.T("Batch edit targets cannot repeat")))
		}
		seen[target.AssetID] = struct{}{}
	}
	if patch.CredentialID.Set && patch.CredentialID.Value != nil {
		if strings.TrimSpace(*patch.CredentialID.Value) == "" {
			return nil, badParam(errString(msg.T("The credential ID cannot be empty")))
		}
		if _, err := s.CredentialGetRow(ctx, *patch.CredentialID.Value); err != nil {
			return nil, err
		}
	}
	if patch.JumpAssetID.Set && patch.JumpAssetID.Value != nil {
		if strings.TrimSpace(*patch.JumpAssetID.Value) == "" {
			return nil, badParam(errString(msg.T("The jump host asset ID cannot be empty")))
		}
		jump, err := s.AssetGetLive(ctx, *patch.JumpAssetID.Value)
		if err != nil {
			return nil, err
		}
		if jump.Kind != "ssh" && jump.Kind != "docker" {
			return nil, badParam(errString(msg.T("The jump host must be an SSH or Docker asset")))
		}
	}

	results := make([]AssetBulkEditResult, len(targets))
	for index, target := range targets {
		// A failing target must not end a transaction around the batch.
		if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			results[index] = s.onTx(tx).assetBulkEditTarget(ctx, target, patch)
			return results[index].Err
		}); err != nil && results[index].Err == nil {
			results[index] = AssetBulkEditResult{AssetID: target.AssetID, Err: dbError(err)}
		}
	}
	return results, nil
}

func (s *Store) assetBulkEditTarget(ctx context.Context, target AssetBulkEditTarget, patch AssetBulkEditPatch) AssetBulkEditResult {
	result := AssetBulkEditResult{AssetID: target.AssetID}
	current, err := s.AssetGetLive(ctx, target.AssetID)
	if err != nil {
		result.Err = err
		return result
	}
	if current.UpdatedAt != target.ExpectedUpdatedAt {
		result.Conflict = true
		result.Err = ErrWriteConflict
		return result
	}
	if patch.JumpAssetID.Set && patch.JumpAssetID.Value != nil && *patch.JumpAssetID.Value == current.ID {
		result.Err = badParam(errString(msg.T("An asset cannot be set as its own jump host")))
		return result
	}
	var optionsJSON *string
	if patch.JumpAssetID.Set {
		options := map[string]any{}
		if strings.TrimSpace(current.OptionsJSON) != "" {
			if err := json.Unmarshal([]byte(current.OptionsJSON), &options); err != nil {
				result.Err = badParam(errString(msg.T("The existing advanced options of the asset are not valid JSON")))
				return result
			}
		}
		if options == nil {
			options = map[string]any{}
		}
		if patch.JumpAssetID.Value == nil {
			delete(options, "jumpAssetId")
		} else {
			options["jumpAssetId"] = *patch.JumpAssetID.Value
		}
		encoded, err := json.Marshal(options)
		if err != nil {
			result.Err = err
			return result
		}
		value := string(encoded)
		optionsJSON = &value
	}
	updated, err := s.AssetUpdateCAS(ctx, s.db, current.ID, target.ExpectedUpdatedAt, AssetPatch{
		GroupID: patch.GroupID, Tags: patch.Tags, CredID: patch.CredentialID, Port: patch.Port, OptionsJSON: optionsJSON,
	})
	if err != nil {
		result.Conflict = errors.Is(err, ErrWriteConflict)
		result.Err = err
		return result
	}
	result.Asset = &updated
	return result
}

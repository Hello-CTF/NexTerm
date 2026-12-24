package db

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type CredentialDecryptor interface {
	DecryptCredentialString(context.Context, store.CredentialRow) (string, error)
}

type StoreAssetResolver struct {
	store     *store.Store
	decryptor CredentialDecryptor
}

func NewStoreAssetResolver(database *store.Store, decryptor CredentialDecryptor) *StoreAssetResolver {
	return &StoreAssetResolver{store: database, decryptor: decryptor}
}

func (r *StoreAssetResolver) ResolveDBAsset(ctx context.Context, id string) (Asset, error) {
	if r == nil || r.store == nil {
		return Asset{}, internalError(msg.T("Read database assets"), msg.New("Asset storage is not configured"))
	}
	row, err := r.store.AssetGet(ctx, id)
	if err != nil {
		return Asset{}, err
	}
	resolved, err := r.store.ResolveAsset(ctx, row)
	if err != nil {
		return Asset{}, err
	}
	target, err := r.store.ConnectionTargetOf(ctx, resolved)
	if err != nil {
		return Asset{}, err
	}
	asset := Asset{
		Connected: func(ctx context.Context) {
			store.NewConnectionGate(r.store).Confirm(ctx, row.OwnerID, row.ID, target.Fingerprint)
		},
		Kind:        row.Kind,
		Host:        row.Host,
		Username:    row.Username,
		OptionsJSON: row.OptionsJSON,
	}
	if row.Port != nil {
		port := int(*row.Port)
		asset.Port = &port
	}
	if row.CredID != nil && *row.CredID != "" {
		if r.decryptor == nil {
			return Asset{}, internalError(msg.T("Read database credentials"), msg.New("The credential decryptor is not configured"))
		}
		credential, err := r.store.CredentialGetRow(ctx, *row.CredID)
		if err != nil {
			return Asset{}, err
		}
		asset.Password, err = r.decryptor.DecryptCredentialString(ctx, credential)
		if err != nil {
			return Asset{}, err
		}
	}
	return asset, nil
}

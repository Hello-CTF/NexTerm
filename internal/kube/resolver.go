package kube

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type CredentialDecryptor interface {
	DecryptCredentialString(context.Context, store.CredentialRow) (string, error)
}

// StoreResolver reads cluster assets from the store with the caller's ownership and decrypts their credential.
type StoreResolver struct {
	store     *store.Store
	decryptor CredentialDecryptor
	gate      *store.ConnectionGate
}

// CredentialKind is the vault credential kind that holds the secret of an authentication method.
func CredentialKind(authKind string) string {
	return "kube_" + authKind
}

func NewStoreResolver(database *store.Store, decryptor CredentialDecryptor) *StoreResolver {
	return &StoreResolver{store: database, decryptor: decryptor, gate: store.NewConnectionGate(database)}
}

func (r *StoreResolver) ConnectionGate() ConnectionGate { return r.gate }

func (r *StoreResolver) ResolveKubeAsset(ctx context.Context, id string) (Asset, error) {
	if r == nil || r.store == nil {
		return Asset{}, errors.New("kubernetes asset store is not configured")
	}
	row, err := r.store.AssetGetLive(ctx, id)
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
	asset := Asset{ID: row.ID, Name: row.Name, Kind: row.Kind, Tags: row.Tags, OwnerID: row.OwnerID, Target: target.Fingerprint}
	if row.Host != nil {
		asset.Host = strings.TrimSpace(*row.Host)
	}
	if row.Port != nil {
		asset.Port = int(*row.Port)
	}
	if row.AuthKind != nil {
		asset.AuthKind = *row.AuthKind
	}
	if strings.TrimSpace(row.OptionsJSON) != "" {
		if err := json.Unmarshal([]byte(row.OptionsJSON), &asset.Options); err != nil {
			return Asset{}, ipc.BadParam(msg.Errorf("The Kubernetes cluster configuration is invalid: %w", err))
		}
	}
	version := []string{strconv.FormatInt(row.UpdatedAt, 10)}
	if row.CredID != nil && *row.CredID != "" {
		if r.decryptor == nil {
			return Asset{}, errors.New("kubernetes credential decryptor is not configured")
		}
		credential, err := r.store.CredentialGetRow(ctx, *row.CredID)
		if err != nil {
			return Asset{}, err
		}
		// The kubeconfig names the server: it has to be the one the fingerprint covers.
		if target.CredentialDigest != "" && store.CredentialDigest(credential) != target.CredentialDigest {
			return Asset{}, ipc.NewError(ipc.CodeDisconnected, msg.T("The configuration of this cluster is changing. Try again."))
		}
		// A credential saved for another purpose (an SSH password or key) must never reach the cluster as a token.
		if credential.Kind != CredentialKind(asset.AuthKind) {
			return Asset{}, ipc.BadParam(msg.New("The credential of this Kubernetes cluster is not a Kubernetes credential of the selected authentication method; edit the asset and enter the credential again"))
		}
		asset.Secret, err = r.decryptor.DecryptCredentialString(ctx, credential)
		if err != nil {
			return Asset{}, err
		}
		version = append(version, credential.ID, store.CredentialDigest(credential))
	}
	asset.Version = strings.Join(version, "/")
	return asset, nil
}

// ListKubeAssets lists the caller's live cluster assets.
func (r *StoreResolver) ListKubeAssets(ctx context.Context) ([]KubeAssetSummary, error) {
	if r == nil || r.store == nil {
		return nil, errors.New("kubernetes asset store is not configured")
	}
	rows, err := r.store.AssetListKind(ctx, AssetKind)
	if err != nil {
		return nil, err
	}
	assets := make([]KubeAssetSummary, 0, len(rows))
	for _, row := range rows {
		assets = append(assets, KubeAssetSummary{ID: row.ID, Name: row.Name})
	}
	return assets, nil
}

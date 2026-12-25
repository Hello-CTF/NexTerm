package sync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gen"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Asset bundle protocol v1: file-oriented import/export, independent of the v2 sync object protocol.
// Bundles travel as files, not through the sync link; digest/export/import share one implementation
// across desktop and server, operating on the asset tables of the current backend (desktop local or server shared library); the /rpc transport layer enforces the identity boundary.
const BundleProtocolVersion = 1

type DigestEntry struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Host      *string `json:"host"`
	Username  *string `json:"username"`
	UpdatedAt int64   `json:"updatedAt"`
	DeletedAt *int64  `json:"deletedAt"`
	HasCred   bool    `json:"hasCred"`
	GroupID   *string `json:"groupId"`
}

type SyncDigest struct {
	Origin     string        `json:"origin"`
	Protocol   int           `json:"protocol"`
	AppVersion string        `json:"appVersion"`
	Desktop    bool          `json:"desktop"`
	Assets     []DigestEntry `json:"assets"`
}

type SyncBundleGroup struct {
	ID        string  `json:"id"`
	ParentID  *string `json:"parentId"`
	Name      string  `json:"name"`
	Sort      int64   `json:"sort"`
	CreatedAt int64   `json:"createdAt"`
	UpdatedAt int64   `json:"updatedAt"`
	// Connection defaults; absent in bundles written by older versions, which import leaves local defaults alone.
	DefaultUsername    *string `json:"defaultUsername,omitempty"`
	DefaultAuthKind    *string `json:"defaultAuthKind,omitempty"`
	DefaultKeyPath     *string `json:"defaultKeyPath,omitempty"`
	DefaultCredID      *string `json:"defaultCredId,omitempty"`
	DefaultJumpAssetID *string `json:"defaultJumpAssetId,omitempty"`
	// The group has a default credential or jump host that the export left out.
	DefaultCredOmitted      bool `json:"defaultCredOmitted,omitempty"`
	DefaultJumpAssetOmitted bool `json:"defaultJumpAssetOmitted,omitempty"`
}

type SyncBundleAsset struct {
	ID          string  `json:"id"`
	GroupID     *string `json:"groupId"`
	Kind        string  `json:"kind"`
	Name        string  `json:"name"`
	Host        *string `json:"host"`
	Port        *int32  `json:"port"`
	Username    *string `json:"username"`
	AuthKind    *string `json:"authKind"`
	KeyPath     *string `json:"keyPath"`
	CredID      *string `json:"credId"`
	OptionsJSON string  `json:"optionsJson"`
	Tags        string  `json:"tags"`
	Note        string  `json:"note"`
	Sort        int64   `json:"sort"`
	CreatedAt   int64   `json:"createdAt"`
	UpdatedAt   int64   `json:"updatedAt"`
	DeletedAt   *int64  `json:"deletedAt"`
}

type SyncBundleCredential struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Secret    string `json:"secret"`
	UpdatedAt int64  `json:"updatedAt,omitempty"`
}

type SyncCredentialTombstone struct {
	ID        string `json:"id"`
	DeletedAt int64  `json:"deletedAt"`
}

type SyncBundleSnippet struct {
	ID        string  `json:"id"`
	GroupID   *string `json:"groupId"`
	Name      string  `json:"name"`
	Body      string  `json:"body"`
	Sort      int64   `json:"sort"`
	CreatedAt int64   `json:"createdAt"`
	UpdatedAt int64   `json:"updatedAt"`
	// Description and Steps are omitted for plain single-step snippets.
	Description string              `json:"description,omitempty"`
	Steps       []snippetStepObject `json:"steps,omitempty"`
}

type SyncBundle struct {
	Protocol       int                       `json:"protocol"`
	Origin         string                    `json:"origin"`
	ExportedAt     int64                     `json:"exportedAt"`
	Groups         []SyncBundleGroup         `json:"groups"`
	Assets         []SyncBundleAsset         `json:"assets"`
	Creds          []SyncBundleCredential    `json:"creds"`
	CredTombstones []SyncCredentialTombstone `json:"credTombstones,omitempty"`
	Snippets       []SyncBundleSnippet       `json:"snippets,omitempty"`
	Warnings       []string                  `json:"warnings,omitempty"`
}

type SkippedNewerEntry struct {
	Kind           string `json:"kind"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	LocalRevision  int64  `json:"localRevision"`
	RemoteRevision int64  `json:"remoteRevision"`
	EqualRevision  bool   `json:"equalRevision"`
}

type ImportReport struct {
	GroupsCreated       int                 `json:"groupsCreated"`
	GroupsUpdated       int                 `json:"groupsUpdated"`
	AssetsCreated       int                 `json:"assetsCreated"`
	AssetsUpdated       int                 `json:"assetsUpdated"`
	CredsCreated        int                 `json:"credsCreated"`
	CredsUpdated        int                 `json:"credsUpdated"`
	CredsDeleted        int                 `json:"credsDeleted"`
	CredsOrphaned       int                 `json:"credsOrphaned"`
	SnippetsCreated     int                 `json:"snippetsCreated"`
	SnippetsUpdated     int                 `json:"snippetsUpdated"`
	SkippedNewer        int                 `json:"skippedNewer"`
	SkippedNewerDetails []SkippedNewerEntry `json:"skippedNewerDetails,omitempty"`
	Conflicts           int                 `json:"conflicts"`
	ConflictDetails     []SkippedNewerEntry `json:"conflictDetails,omitempty"`
	Refused             int                 `json:"refused"`
	Warnings            []string            `json:"warnings"`
}

type ExportBundleRequest struct {
	AssetIDs  []string `json:"assetIds"`
	WithCreds bool     `json:"withCreds"`
}

type ImportBundleRequest struct {
	Bundle SyncBundle `json:"bundle"`
	Force  bool       `json:"force"`
}

// origin identifies which side produced the bundle; the server shared library and the desktop local backend each report truthfully.
func (s *Service) origin() string {
	if s.desktop {
		return "desktop"
	}
	return "server"
}

// Digest lists all non-built-in assets of the current backend (including soft-deleted), for export selection and import preview "already exists locally" checks.
func (s *Service) Digest(ctx context.Context) (SyncDigest, error) {
	rows, err := s.store.AssetList(ctx, true)
	if err != nil {
		return SyncDigest{}, err
	}
	entries := make([]DigestEntry, 0, len(rows))
	for _, row := range rows {
		if row.Builtin || row.ID == store.BuiltinLocalAssetID {
			continue
		}
		entries = append(entries, DigestEntry{
			ID: row.ID, Name: row.Name, Kind: row.Kind, Host: row.Host,
			Username: row.Username, UpdatedAt: row.UpdatedAt, DeletedAt: row.DeletedAt,
			HasCred: row.CredID != nil && *row.CredID != "", GroupID: row.GroupID,
		})
	}
	return SyncDigest{
		Origin: s.origin(), Protocol: BundleProtocolVersion, AppVersion: s.appVersion,
		Desktop: s.desktop, Assets: entries,
	}, nil
}

// ExportBundle packs the selected assets: it automatically includes group ancestor chains and all snippets; with withCreds the plaintext of referenced credentials is inlined,
// which requires the vault to be unlocked; unselected credentials leave assets with credential references only.
func (s *Service) ExportBundle(ctx context.Context, request ExportBundleRequest) (SyncBundle, error) {
	bundle := SyncBundle{
		Protocol: BundleProtocolVersion, Origin: s.origin(), ExportedAt: ids.NowMS(),
		Groups: []SyncBundleGroup{}, Assets: []SyncBundleAsset{}, Creds: []SyncBundleCredential{},
	}
	rows, err := s.store.AssetList(ctx, true)
	if err != nil {
		return SyncBundle{}, err
	}
	assets := make(map[string]store.AssetRow, len(rows))
	for _, row := range rows {
		assets[row.ID] = row
	}
	groups, err := s.store.GroupList(ctx)
	if err != nil {
		return SyncBundle{}, err
	}
	groupByID := make(map[string]store.AssetGroupRow, len(groups))
	for _, group := range groups {
		groupByID[group.ID] = group
	}
	includedGroups := map[string]bool{}
	var collectGroupAncestors func(groupID *string)
	collectGroupAncestors = func(groupID *string) {
		if groupID == nil || *groupID == "" || includedGroups[*groupID] {
			return
		}
		var chain []store.AssetGroupRow
		visiting := map[string]bool{}
		cursor := *groupID
		for cursor != "" && !includedGroups[cursor] {
			if visiting[cursor] {
				bundle.Warnings = append(bundle.Warnings, msg.T("The group ancestor chain contains a cycle; collection upward stopped"))
				break
			}
			visiting[cursor] = true
			group, found := groupByID[cursor]
			if !found {
				bundle.Warnings = append(bundle.Warnings, msg.Sprintf("Group %s does not exist; the ancestor chain stops here", cursor))
				break
			}
			chain = append(chain, group)
			if group.ParentID == nil {
				cursor = ""
			} else {
				cursor = *group.ParentID
			}
		}
		for index := len(chain) - 1; index >= 0; index-- {
			group := chain[index]
			bundle.Groups = append(bundle.Groups, SyncBundleGroup{
				ID: group.ID, ParentID: cmp.Or(group.ParentID, group.PendingParentID), Name: group.Name, Sort: group.Sort,
				CreatedAt: group.CreatedAt, UpdatedAt: group.UpdatedAt,
				DefaultUsername: group.DefaultUsername, DefaultAuthKind: group.DefaultAuthKind, DefaultKeyPath: group.DefaultKeyPath,
				DefaultCredID: group.DefaultCredID, DefaultJumpAssetID: group.DefaultJumpAssetID,
			})
			includedGroups[group.ID] = true
		}
	}
	credIDs := []string{}
	credAssetRefs := map[string]string{}
	for _, id := range request.AssetIDs {
		row, found := assets[id]
		if !found || row.Builtin || row.ID == store.BuiltinLocalAssetID {
			continue
		}
		collectGroupAncestors(row.GroupID)
		bundle.Assets = append(bundle.Assets, SyncBundleAsset{
			ID: row.ID, GroupID: cmp.Or(row.GroupID, row.PendingGroupID), Kind: row.Kind, Name: row.Name,
			Host: row.Host, Port: row.Port, Username: row.Username, AuthKind: row.AuthKind,
			KeyPath: row.KeyPath, CredID: cmp.Or(row.CredID, row.PendingCredID), OptionsJSON: row.OptionsJSON,
			Tags: row.Tags, Note: row.Note, Sort: row.Sort, CreatedAt: row.CreatedAt,
			UpdatedAt: row.UpdatedAt, DeletedAt: row.DeletedAt,
		})
		if request.WithCreds && row.CredID != nil && *row.CredID != "" {
			if _, seen := credAssetRefs[*row.CredID]; !seen {
				credAssetRefs[*row.CredID] = row.ID
				credIDs = append(credIDs, *row.CredID)
			}
		}
	}
	snippets, err := s.store.SnippetList(ctx)
	if err != nil {
		return SyncBundle{}, err
	}
	for _, snippet := range snippets {
		collectGroupAncestors(snippet.GroupID)
		companion, _, err := snippetStepsObjectFromRow(snippet)
		if err != nil {
			return SyncBundle{}, err
		}
		bundle.Snippets = append(bundle.Snippets, SyncBundleSnippet{
			ID: snippet.ID, GroupID: cmp.Or(snippet.GroupID, snippet.PendingGroupID), Name: snippet.Name, Body: snippet.Body,
			Sort: snippet.Sort, CreatedAt: snippet.CreatedAt, UpdatedAt: snippet.UpdatedAt,
			Description: snippet.Description, Steps: companion.Steps,
		})
	}
	// Group defaults travel with their group: the credential only when credentials are exported, the jump asset
	// only when it is part of the bundle. Anything else is dropped visibly instead of leaving a dangling reference.
	bundledAssets := map[string]bool{}
	for _, asset := range bundle.Assets {
		bundledAssets[asset.ID] = true
	}
	for index := range bundle.Groups {
		group := &bundle.Groups[index]
		if group.DefaultJumpAssetID != nil && !bundledAssets[*group.DefaultJumpAssetID] {
			bundle.Warnings = append(bundle.Warnings, msg.Sprintf("The default jump host of group \"%s\" is not in the export scope; the default was omitted", group.Name))
			group.DefaultJumpAssetID, group.DefaultJumpAssetOmitted = nil, true
		}
		if group.DefaultCredID == nil {
			continue
		}
		if !request.WithCreds {
			bundle.Warnings = append(bundle.Warnings, msg.Sprintf("The default credential of group \"%s\" was not included in the export; the default was omitted", group.Name))
			group.DefaultCredID, group.DefaultCredOmitted = nil, true
			continue
		}
		if _, seen := credAssetRefs[*group.DefaultCredID]; !seen {
			credAssetRefs[*group.DefaultCredID] = group.ID
			credIDs = append(credIDs, *group.DefaultCredID)
		}
	}
	if len(credIDs) > 0 {
		if err := s.engine.requireVault(ctx); err != nil {
			return SyncBundle{}, err
		}
		for _, credID := range credIDs {
			credRow, err := s.store.CredentialGetRow(ctx, credID)
			if isNotFound(err) {
				bundle.Warnings = append(bundle.Warnings, msg.Sprintf("Asset %s references credential %s, which does not exist", credAssetRefs[credID], credID))
				continue
			}
			if err != nil {
				return SyncBundle{}, err
			}
			secret, err := s.vault.DecryptCredentialString(ctx, credRow)
			if err != nil {
				bundle.Warnings = append(bundle.Warnings, msg.Sprintf("Failed to decrypt credential %s; skipped during export: %v", credID, err))
				continue
			}
			bundle.Creds = append(bundle.Creds, SyncBundleCredential{
				ID: credRow.ID, Name: credRow.Name, Kind: credRow.Kind, Secret: secret, UpdatedAt: credRow.UpdatedAt,
			})
		}
	}
	return bundle, nil
}

const (
	bundleAssetAccepted = "accepted"
	bundleAssetSkipped  = "skipped"
	bundleAssetRefused  = "refused"
)

type bundleAssetDecision struct {
	acceptance     string
	warning        string
	localRevision  int64
	remoteRevision int64
	equalRevision  bool
}

// preparedCred is one credential payload validated and encrypted for an import.
type preparedCred struct {
	id        string
	name      string
	kind      string
	updatedAt int64
	nonce     []byte
	blob      []byte
	exists    bool
}

// ImportBundle writes the bundle into the current backend per asset bundle protocol v1: entries whose local version is newer are skipped by default (force overrides),
// invalid entries are rejected with a warning; credential deletion tombstones are decided by revision, and deletions write sync tombstones to prevent revival on the peer.
// Groups keep their own committed transaction; credentials and assets share one transaction, so an asset-save failure rolls back the credential
// creates/updates instead of leaving them orphaned. Asset writes bind to the pre-import snapshot with an expected-revision guard: an asset modified
// between the decision and the write is reported as a conflict and skipped (per-statement savepoints keep the rest of the import intact), never blindly
// overwritten. After a successful replacement, credentials that the import unbound and that no asset references anymore are cleaned up.
func (s *Service) ImportBundle(ctx context.Context, request ImportBundleRequest) (ImportReport, error) {
	// Serialize against sync rounds: pull-merge and the import must not interleave
	// their snapshot decisions and writes on the same replica.
	s.engine.opMu.Lock()
	defer s.engine.opMu.Unlock()
	bundle := request.Bundle
	if bundle.Protocol != BundleProtocolVersion {
		return ImportReport{}, ipc.NewError(ipc.CodeUnsupported,
			msg.Sprintf("Unsupported sync protocol version %d (currently supported: %d)", bundle.Protocol, BundleProtocolVersion))
	}
	report := ImportReport{Warnings: append([]string{}, bundle.Warnings...)}
	warnf := func(format string, args ...any) {
		if len(report.Warnings) >= maxSyncWarnings {
			return
		}
		report.Warnings = append(report.Warnings, fmt.Sprintf(format, args...))
	}
	if len(bundle.Creds) > 0 {
		if err := s.engine.requireVault(ctx); err != nil {
			return ImportReport{}, err
		}
	}
	existingAssets := map[string]store.AssetRow{}
	rows, err := s.store.AssetList(ctx, true)
	if err != nil {
		return ImportReport{}, err
	}
	for _, row := range rows {
		existingAssets[row.ID] = row
	}
	// Last-index dedup mirrors planGroupImports: for duplicate in-bundle IDs only the
	// final entry is decided and written; dropped duplicates stay visible as warnings.
	lastAssetIndex := make(map[string]int, len(bundle.Assets))
	for index, payload := range bundle.Assets {
		if id := strings.TrimSpace(payload.ID); id != "" {
			lastAssetIndex[id] = index
		}
	}
	groupPlans, err := s.planGroupImports(ctx, bundle.Groups, request.Force, &report, warnf)
	if err != nil {
		return ImportReport{}, err
	}
	groupPlanIDs := make(map[string]bool, len(groupPlans))
	for _, plan := range groupPlans {
		groupPlanIDs[plan.id] = true
	}
	// Asset decisions run before credential preparation: a credential whose only
	// referencing asset is skipped or refused must stay untouched locally.
	decisions := make(map[int]bundleAssetDecision, len(bundle.Assets))
	blockedCredIDs := map[string]bool{}
	for index, payload := range bundle.Assets {
		if id := strings.TrimSpace(payload.ID); id != "" && lastAssetIndex[id] != index {
			continue
		}
		decision := bundleAssetDecision{acceptance: bundleAssetAccepted}
		existing, found := existingAssets[payload.ID]
		switch {
		case payload.ID == store.BuiltinLocalAssetID || found && existing.Builtin:
			decision.acceptance = bundleAssetRefused
			decision.warning = msg.T("The built-in \"This device\" does not accept sync overwrites")
		case strings.TrimSpace(payload.ID) == "" || !ids.Valid(payload.ID) || strings.TrimSpace(payload.Name) == "":
			decision.acceptance = bundleAssetRefused
			id := strings.TrimSpace(payload.ID)
			if id == "" {
				id = msg.T(" (empty)")
			}
			decision.warning = msg.Sprintf("The ID or name of asset %s is invalid, so the import was rejected", id)
		case found:
			decision.localRevision = objectRevision(existing.UpdatedAt, existing.DeletedAt)
			decision.remoteRevision = objectRevision(payload.UpdatedAt, payload.DeletedAt)
			decision.equalRevision = decision.localRevision == decision.remoteRevision
			if !request.Force && decision.localRevision > decision.remoteRevision {
				decision.acceptance = bundleAssetSkipped
				decision.warning = msg.Sprintf("The local version of asset %s is newer, so it was skipped. Use force sync to overwrite it.", payload.ID)
			}
		default:
			decision.remoteRevision = objectRevision(payload.UpdatedAt, payload.DeletedAt)
		}
		decisions[index] = decision
		if payload.CredID != nil && *payload.CredID != "" && decision.acceptance != bundleAssetAccepted {
			blockedCredIDs[*payload.CredID] = true
		}
	}
	// Two-pass group write: first store everything as top-level groups (any order, no FK dependencies), then link parents.
	// Groups keep their own committed transaction: a later class failure never rolls them back.
	// The second pass binds each group's first-pass written content, so the two-phase
	// topology write never mistakes its own intermediate state for a conflict.
	if err := s.inImportTx(ctx, func(tx *gorm.DB) error {
		written := map[string]*store.AssetGroupRow{}
		for _, plan := range groupPlans {
			first := plan.defaults
			first.ID, first.Name, first.Sort, first.CreatedAt, first.UpdatedAt = plan.id, plan.name, plan.sort, plan.createdAt, plan.updatedAt
			first.ParentID = nil
			if err := s.engine.groupUpsertTxBound(ctx, tx, first, nil, plan.snapshot); err != nil {
				return err
			}
			createdAt := plan.createdAt
			if plan.snapshot != nil {
				createdAt = plan.snapshot.CreatedAt
			}
			first.CreatedAt = createdAt
			written[plan.id] = groupRowFromObject(ctx, first, nil)
		}
		for _, plan := range groupPlans {
			if plan.parentID == nil {
				continue
			}
			second := plan.defaults
			second.ID, second.ParentID, second.Name, second.Sort = plan.id, plan.parentID, plan.name, plan.sort
			second.CreatedAt, second.UpdatedAt = plan.createdAt, plan.updatedAt
			if err := s.engine.groupUpsertTxBound(ctx, tx, second, plan.parentID, written[plan.id]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return ImportReport{}, err
	}
	for _, plan := range groupPlans {
		if plan.exists {
			report.GroupsUpdated++
		} else {
			report.GroupsCreated++
		}
	}
	preparedCreds := make([]preparedCred, 0, len(bundle.Creds))
	// priorCredRows/priorCredTombstones snapshot the pre-import state of every upserted
	// credential: an asset that conflicts at write time must not leave the credential
	// created, overwritten, or its tombstone cleared, so the import compensates back to
	// exactly this state before commit.
	priorCredRows := map[string]*store.CredentialRow{}
	priorCredTombstones := map[string]*store.CredentialTombstone{}
	seenCredIDs := map[string]bool{}
	for _, payload := range bundle.Creds {
		id := strings.TrimSpace(payload.ID)
		if id == "" {
			report.Refused++
			warnf("%s", msg.T("Rejected a credential with an empty ID"))
			continue
		}
		if !ids.Valid(id) {
			report.Refused++
			warnf(msg.T("The ID format of credential %s is invalid; import refused"), id)
			continue
		}
		if blockedCredIDs[id] {
			warnf(msg.T("The asset linked to credential %s has a newer version or the import was rejected; the local credential is unchanged"), id)
			continue
		}
		if seenCredIDs[id] {
			continue
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" {
			name = msg.T("Credential")
		}
		kind := strings.TrimSpace(payload.Kind)
		if kind == "" {
			kind = "password"
		}
		updatedAt := payload.UpdatedAt
		if updatedAt <= 0 {
			updatedAt = ids.NowMS()
		}
		if tombstone, err := s.store.CredentialTombstoneGet(ctx, id); err == nil && !request.Force && tombstone.DeletedAt >= updatedAt {
			report.SkippedNewer++
			report.SkippedNewerDetails = append(report.SkippedNewerDetails, SkippedNewerEntry{
				Kind: "credential", ID: id, Name: name,
				LocalRevision: tombstone.DeletedAt, RemoteRevision: updatedAt,
				EqualRevision: tombstone.DeletedAt == updatedAt,
			})
			warnf(msg.T("The local deletion marker for credential %s is newer; the import was skipped. Use force sync to restore it"), id)
			continue
		} else if err != nil && !isNotFound(err) {
			return ImportReport{}, err
		} else if err == nil {
			priorCredTombstones[id] = &tombstone
		}
		existing, err := s.store.CredentialGetRow(ctx, id)
		exists := err == nil
		if err != nil && !isNotFound(err) {
			return ImportReport{}, err
		}
		if exists {
			row := existing
			priorCredRows[id] = &row
		}
		nonce, blob, err := s.vault.EncryptCredential(ctx, payload.Secret)
		if err != nil {
			return ImportReport{}, err
		}
		if request.Force {
			held := existing.UpdatedAt
			if tombstone := priorCredTombstones[id]; tombstone != nil {
				held = max(held, tombstone.DeletedAt)
			}
			updatedAt = forcedTime(held)
			if exists && existing.Name == name && existing.Kind == kind {
				if secret, err := s.vault.DecryptCredentialString(ctx, existing); err == nil && secret == payload.Secret {
					nonce, blob, updatedAt = existing.Nonce, existing.Blob, existing.UpdatedAt
				}
			}
		}
		preparedCreds = append(preparedCreds, preparedCred{
			id: id, name: name, kind: kind, updatedAt: updatedAt,
			nonce: nonce, blob: blob, exists: exists || seenCredIDs[id],
		})
		seenCredIDs[id] = true
	}
	type preparedAsset struct {
		row      store.AssetRow
		base     *store.AssetRow
		accepted bool
		skipped  bool
		refused  bool
	}
	preparedAssets := make([]preparedAsset, 0, len(bundle.Assets))
	for index, payload := range bundle.Assets {
		if id := strings.TrimSpace(payload.ID); id != "" && lastAssetIndex[id] != index {
			warnf(msg.T("Asset %s is duplicated in the bundle; only the last one was imported"), id)
			continue
		}
		decision := decisions[index]
		existing, found := existingAssets[payload.ID]
		entry := preparedAsset{accepted: decision.acceptance == bundleAssetAccepted, skipped: decision.acceptance == bundleAssetSkipped, refused: decision.acceptance == bundleAssetRefused}
		if found {
			row := existing
			entry.base = &row
		}
		if !entry.accepted {
			if entry.skipped {
				report.SkippedNewer++
				report.SkippedNewerDetails = append(report.SkippedNewerDetails, SkippedNewerEntry{
					Kind: "asset", ID: payload.ID, Name: payload.Name,
					LocalRevision: decision.localRevision, RemoteRevision: decision.remoteRevision,
					EqualRevision: decision.equalRevision,
				})
			} else {
				report.Refused++
			}
			warnf("%s", decision.warning)
			preparedAssets = append(preparedAssets, entry)
			continue
		}
		optionsJSON := payload.OptionsJSON
		if !validJSONObject(optionsJSON) {
			if strings.TrimSpace(optionsJSON) != "" {
				warnf(msg.T("The optionsJson of asset %s is not valid JSON and was treated as empty"), payload.ID)
			}
			optionsJSON = "{}"
		}
		row := store.AssetRow{
			ID: payload.ID, GroupID: payload.GroupID, Kind: payload.Kind, Name: payload.Name,
			Host: payload.Host, Port: payload.Port, Username: payload.Username, AuthKind: payload.AuthKind,
			KeyPath: payload.KeyPath, CredID: payload.CredID, OptionsJSON: optionsJSON,
			Tags: payload.Tags, Note: payload.Note, Sort: payload.Sort,
			CreatedAt: payload.CreatedAt, DeletedAt: payload.DeletedAt,
		}
		if row.Kind == "" {
			row.Kind = "ssh"
		}
		// An empty authKind on a grouped asset of a kind that inherits group authentication means "inherit"; it must
		// survive the import. Everything else keeps the password default.
		inheritsAuth := store.KindInheritsAuth(row.Kind) && row.GroupID != nil && strings.TrimSpace(*row.GroupID) != ""
		if (row.AuthKind == nil || *row.AuthKind == "") && !inheritsAuth {
			// A Telnet device asks for its login inside the terminal, so the asset stores no authentication.
			authKind := "password"
			if row.Kind == "telnet" {
				authKind = "none"
			}
			row.AuthKind = &authKind
		}
		if row.KeyPath != nil && strings.TrimSpace(*row.KeyPath) == "" {
			row.KeyPath = nil
		}
		if row.CreatedAt <= 0 {
			row.CreatedAt = ids.NowMS()
		}
		row.UpdatedAt = payload.UpdatedAt
		if row.UpdatedAt <= 0 {
			row.UpdatedAt = ids.NowMS()
		}
		if row.CredID != nil {
			if *row.CredID == "" {
				row.CredID = nil
			} else if seenCredIDs[*row.CredID] {
				// The credential is written by this import in the same transaction.
			} else if _, err := s.store.CredentialGetRow(ctx, *row.CredID); isNotFound(err) {
				warnf(msg.T("Asset %s references credential %s, which does not exist, so the reference was cleared"), payload.ID, *row.CredID)
				if row.PendingCredID, err = s.expectedReference(ctx, KindCredential, *row.CredID, row.UpdatedAt); err != nil {
					return ImportReport{}, err
				}
				row.CredID = nil
			} else if err != nil {
				return ImportReport{}, err
			}
		}
		if row.GroupID != nil {
			if *row.GroupID == "" {
				row.GroupID = nil
			} else if groupPlanIDs[*row.GroupID] {
				// The group is written by this import's group transaction.
			} else if _, err := s.store.GroupGet(ctx, *row.GroupID); isNotFound(err) {
				warnf(msg.T("Asset %s references group %s, which does not exist, so the reference was cleared"), payload.ID, *row.GroupID)
				if row.PendingGroupID, err = s.expectedReference(ctx, KindGroup, *row.GroupID, row.UpdatedAt); err != nil {
					return ImportReport{}, err
				}
				row.GroupID = nil
			} else if err != nil {
				return ImportReport{}, err
			}
		}
		if request.Force {
			// The references above were judged by the time of the file.
			row.UpdatedAt = forcedTime(objectRevision(existing.UpdatedAt, existing.DeletedAt))
			if row.DeletedAt != nil {
				row.DeletedAt = &row.UpdatedAt
			}
			if found && (row.DeletedAt == nil) == (existing.DeletedAt == nil) {
				same := row
				same.CreatedAt, same.UpdatedAt, same.DeletedAt = existing.CreatedAt, existing.UpdatedAt, existing.DeletedAt
				if sameObject(assetObjectFromRow(same), assetObjectFromRow(existing)) {
					row = same
				}
			}
		}
		entry.row = row
		preparedAssets = append(preparedAssets, entry)
	}
	// Credential tombstones must not delete credentials the imported assets bind:
	// the delete would silently clear the fresh binding via OnDelete:SET NULL.
	boundCredIDs := map[string]bool{}
	for _, entry := range preparedAssets {
		if entry.accepted && entry.row.CredID != nil && *entry.row.CredID != "" {
			boundCredIDs[*entry.row.CredID] = true
		}
	}
	type preparedCredTombstone struct {
		id        string
		deletedAt int64
	}
	preparedTombstones := make([]preparedCredTombstone, 0, len(bundle.CredTombstones))
	tombstonedCredIDs := map[string]bool{}
	for _, tombstone := range bundle.CredTombstones {
		id := strings.TrimSpace(tombstone.ID)
		if id == "" {
			report.Refused++
			warnf("%s", msg.T("Rejected a credential deletion marker with an empty ID"))
			continue
		}
		if !ids.Valid(id) {
			report.Refused++
			warnf(msg.T("The ID format of credential deletion marker %s is invalid; import refused"), id)
			continue
		}
		if boundCredIDs[id] {
			warnf(msg.T("Credential %s is still referenced by an asset in this import; its deletion marker was ignored"), id)
			continue
		}
		local, err := s.store.CredentialGetRow(ctx, id)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return ImportReport{}, err
		}
		if !request.Force && local.UpdatedAt > tombstone.DeletedAt {
			report.SkippedNewer++
			report.SkippedNewerDetails = append(report.SkippedNewerDetails, SkippedNewerEntry{
				Kind: "credential", ID: id, Name: local.Name,
				LocalRevision: local.UpdatedAt, RemoteRevision: tombstone.DeletedAt,
			})
			warnf(msg.T("The local version of credential %s is newer; the remote deletion marker was ignored. Use force sync to overwrite it"), id)
			continue
		}
		deletedAt := tombstone.DeletedAt
		if request.Force {
			deletedAt = forcedTime(local.UpdatedAt)
		}
		preparedTombstones = append(preparedTombstones, preparedCredTombstone{id: id, deletedAt: deletedAt})
		tombstonedCredIDs[id] = true
	}
	type preparedSnippet struct {
		row      store.SnippetRow
		snapshot *store.SnippetRow
		exists   bool
	}
	preparedSnippets := make([]preparedSnippet, 0, len(bundle.Snippets))
	seenSnippetIDs := map[string]int{}
	for _, payload := range bundle.Snippets {
		id := strings.TrimSpace(payload.ID)
		if id == "" || !ids.Valid(id) || strings.TrimSpace(payload.Name) == "" {
			report.Refused++
			name := id
			if name == "" {
				name = msg.T(" (empty)")
			}
			warnf(msg.T("The ID or name of snippet %s is invalid, so the import was rejected"), name)
			continue
		}
		updatedAt := payload.UpdatedAt
		if updatedAt <= 0 {
			updatedAt = ids.NowMS()
		}
		tombstone, found, err := s.engine.syncTombstoneGet(ctx, id)
		if err != nil {
			return ImportReport{}, err
		} else if found && !request.Force && tombstone.DeletedAt >= updatedAt {
			report.SkippedNewer++
			report.SkippedNewerDetails = append(report.SkippedNewerDetails, SkippedNewerEntry{
				Kind: "snippet", ID: id, Name: strings.TrimSpace(payload.Name),
				LocalRevision: tombstone.DeletedAt, RemoteRevision: updatedAt,
				EqualRevision: tombstone.DeletedAt == updatedAt,
			})
			warnf(msg.T("The local deletion marker of snippet %s is newer, so the import was skipped. Use force sync to restore it."), id)
			continue
		}
		existing, err := s.store.SnippetGet(ctx, id)
		exists := err == nil
		if err != nil && !isNotFound(err) {
			return ImportReport{}, err
		}
		if exists && !request.Force && existing.UpdatedAt > updatedAt {
			report.SkippedNewer++
			report.SkippedNewerDetails = append(report.SkippedNewerDetails, SkippedNewerEntry{
				Kind: "snippet", ID: id, Name: existing.Name,
				LocalRevision: existing.UpdatedAt, RemoteRevision: updatedAt,
			})
			warnf(msg.T("The local version of snippet %s is newer, so it was skipped. Use force sync to overwrite it."), id)
			continue
		}
		name := strings.TrimSpace(payload.Name)
		bundleSteps := make([]store.SnippetStep, len(payload.Steps))
		for i, step := range payload.Steps {
			bundleSteps[i] = store.SnippetStep(step)
		}
		description, body, encodedSteps, contentErr := store.NormalizeSnippetContent(store.SnippetContent{Description: payload.Description, Body: payload.Body, Steps: bundleSteps})
		if contentErr != nil {
			report.Refused++
			warnf(msg.T("The steps or description of snippet %s are invalid, so the import was rejected: %v"), id, contentErr)
			continue
		}
		sort := payload.Sort
		createdAt := payload.CreatedAt
		if createdAt <= 0 {
			createdAt = ids.NowMS()
		}
		var pendingGroupID *string
		groupID := payload.GroupID
		if groupID != nil && *groupID == "" {
			groupID = nil
		}
		if groupID != nil {
			if groupPlanIDs[*groupID] {
				// The group is written by this import's group transaction.
			} else if _, err := s.store.GroupGet(ctx, *groupID); isNotFound(err) {
				warnf(msg.T("Group %s referenced by snippet %s does not exist, so the reference was cleared"), *groupID, id)
				if pendingGroupID, err = s.expectedReference(ctx, KindGroup, *groupID, updatedAt); err != nil {
					return ImportReport{}, err
				}
				groupID = nil
			} else if err != nil {
				return ImportReport{}, err
			}
		}
		if request.Force {
			updatedAt = forcedTime(max(existing.UpdatedAt, tombstone.DeletedAt))
		}
		prepared := preparedSnippet{
			row: store.SnippetRow{
				ID: id, GroupID: groupID, Name: name, Body: body, Description: description, Steps: encodedSteps,
				Sort: sort, CreatedAt: createdAt, UpdatedAt: updatedAt, PendingGroupID: pendingGroupID,
			},
			exists: exists,
		}
		if earlier, ok := seenSnippetIDs[id]; ok {
			// An earlier in-bundle entry writes this snippet first in the same
			// transaction: bind this write to that entry's content, never to the
			// pre-import row.
			prepared.snapshot = &preparedSnippets[earlier].row
			prepared.exists = true
		} else if exists {
			prepared.snapshot = &existing
			same := prepared.row
			same.UpdatedAt, same.CreatedAt = existing.UpdatedAt, existing.CreatedAt
			if request.Force && same.Description == existing.Description && same.Steps == existing.Steps &&
				sameObject(snippetObjectFromRow(same), snippetObjectFromRow(existing)) {
				prepared.row = same
			}
		}
		seenSnippetIDs[id] = len(preparedSnippets)
		preparedSnippets = append(preparedSnippets, prepared)
	}
	createdFlags := make([]bool, len(preparedAssets))
	conflicted := make([]bool, len(preparedAssets))
	compensatedCredIDs := map[string]bool{}
	// credWriteResults records the exact row content this import actually wrote per
	// credential: a conflict-skipped credential keeps a later local write and must be
	// neither compensated nor counted as imported, and compensation binds this content so
	// a row replaced by a later write survives untouched. replayedCredIDs records genuine
	// idempotent replays (the snapshot already carried the target content): they count as
	// imported but wrote nothing, so they stay out of compensation.
	credWriteResults := map[string]*store.CredentialRow{}
	replayedCredIDs := map[string]bool{}
	// Credentials and assets share one transaction: an asset-save failure rolls the
	// credential creates/updates back instead of leaving them orphaned.
	if err := s.inImportTx(ctx, func(tx *gorm.DB) error {
		for _, cred := range preparedCreds {
			// The write binds to the snapshot's revision AND content for an existing
			// credential (a later local write is never overwritten) and to must-not-exist
			// for a new one. A conflict is recorded per-credential and skipped, never
			// overwriting the later local write.
			written, replayed, err := s.importCredentialTx(ctx, tx, cred, priorCredRows[cred.id], &report, warnf)
			if err != nil {
				return err
			}
			if written != nil {
				credWriteResults[cred.id] = written
			}
			if replayed {
				replayedCredIDs[cred.id] = true
			}
		}
		for index, entry := range preparedAssets {
			if !entry.accepted {
				continue
			}
			created, err := s.importAssetTx(ctx, tx, index, entry.row, entry.base)
			if err != nil {
				if errors.Is(err, store.ErrWriteConflict) {
					conflicted[index] = true
					report.Conflicts++
					localRevision := int64(0)
					if entry.base != nil {
						localRevision = objectRevision(entry.base.UpdatedAt, entry.base.DeletedAt)
					}
					report.ConflictDetails = append(report.ConflictDetails, SkippedNewerEntry{
						Kind: "asset", ID: entry.row.ID, Name: entry.row.Name,
						LocalRevision:  localRevision,
						RemoteRevision: objectRevision(entry.row.UpdatedAt, entry.row.DeletedAt),
					})
					warnf(msg.T("Asset %s was updated on this device after the import decision, so it was skipped (import again to overwrite)"), entry.row.ID)
					continue
				}
				return err
			}
			createdFlags[index] = created
			if warning := store.ServerSSHAssetWarning(ctx, entry.row); warning != "" {
				warnf("%s", warning)
			}
		}
		// An asset that conflicted at write time must not take its credentials down with
		// it: a credential referenced only by conflicted assets is compensated back to its
		// pre-import state (created ones removed, overwritten ones restored, cleared
		// tombstones re-recorded) before the transaction commits. Credentials shared with
		// successfully written assets stay.
		writtenCredRefs := map[string]bool{}
		for index, entry := range preparedAssets {
			if entry.accepted && !conflicted[index] && entry.row.CredID != nil && *entry.row.CredID != "" {
				writtenCredRefs[*entry.row.CredID] = true
			}
		}
		for index, entry := range preparedAssets {
			if !conflicted[index] || entry.row.CredID == nil || *entry.row.CredID == "" {
				continue
			}
			credID := *entry.row.CredID
			// Only a credential this import actually upserted can be compensated: one that
			// is absent from bundle.Creds was never written here, and a conflict-skipped
			// one holds a later local write — both must survive untouched.
			written := credWriteResults[credID]
			if written == nil || writtenCredRefs[credID] || compensatedCredIDs[credID] {
				continue
			}
			compensatedCredIDs[credID] = true
			if err := s.compensateCredentialTx(ctx, tx, credID, priorCredRows[credID], priorCredTombstones[credID], written); err != nil {
				return err
			}
			warnf(msg.T("The asset referenced by credential %s conflicted on write; the import writes for this credential were rolled back"), credID)
		}
		return nil
	}); err != nil {
		return ImportReport{}, err
	}
	for _, cred := range preparedCreds {
		if compensatedCredIDs[cred.id] || (credWriteResults[cred.id] == nil && !replayedCredIDs[cred.id]) {
			continue
		}
		if cred.exists {
			report.CredsUpdated++
		} else {
			report.CredsCreated++
		}
	}
	for index, entry := range preparedAssets {
		if !entry.accepted || conflicted[index] {
			continue
		}
		if createdFlags[index] {
			report.AssetsCreated++
		} else {
			report.AssetsUpdated++
		}
	}
	if err := s.inImportTx(ctx, func(tx *gorm.DB) error {
		credential := s.store.Query().CredentialRow
		for _, tombstone := range preparedTombstones {
			if err := s.store.ClearCredentialReferencesTx(ctx, tx, tombstone.id, tombstone.deletedAt); err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
			if _, err := store.QueryOn(s.store.GORM(), tx, credential.WithContext(ctx)).
				Where(credential.ID.Eq(tombstone.id)).
				Where(ownerConditions(ctx, credential.TableName())...).
				Delete(); err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "owner_id"}, {Name: "id"}},
				DoUpdates: clause.Assignments(map[string]any{
					"deleted_at": store.MaxExpression(tx, "credential_tombstone", "deleted_at", nil),
				}),
				Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: ipc.OwnerID(ctx)}}},
			}).Create(&store.CredentialTombstone{ID: tombstone.id, DeletedAt: tombstone.deletedAt, OwnerID: ipc.OwnerID(ctx)}).Error; err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
		}
		return nil
	}); err != nil {
		return ImportReport{}, err
	}
	report.CredsDeleted += len(preparedTombstones)
	if err := s.inImportTx(ctx, func(tx *gorm.DB) error {
		for _, snippet := range preparedSnippets {
			if err := s.engine.snippetUpsertTxBound(ctx, tx, snippet.row, snippet.snapshot); err != nil {
				return err
			}
			if request.Force && snippet.row.Steps == "" && snippet.snapshot != nil && snippet.snapshot.Steps != "" {
				// A device keeps the steps of a snippet whose commands stay the same until a marker takes them away.
				if err := store.RecordSyncTombstoneTx(ctx, tx, store.SnippetStepsObjectID(snippet.row.ID), store.SyncTombstoneKindSnippetSteps, snippet.row.UpdatedAt); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return ImportReport{}, err
	}
	for _, snippet := range preparedSnippets {
		if snippet.exists {
			report.SnippetsUpdated++
		} else {
			report.SnippetsCreated++
		}
	}
	// Orphan cleanup after successful replacement: a credential the import unbound and that
	// no asset references anymore is removed (soft-deleted assets keep their binding for a
	// potential restore and count as references). Credentials written or tombstoned by this
	// bundle are left alone.
	orphanCandidates := map[string]bool{}
	for index, entry := range preparedAssets {
		if !entry.accepted || conflicted[index] || entry.base == nil || entry.base.CredID == nil || *entry.base.CredID == "" {
			continue
		}
		old := *entry.base.CredID
		replacement := ""
		if entry.row.CredID != nil {
			replacement = *entry.row.CredID
		}
		if old == replacement || seenCredIDs[old] || tombstonedCredIDs[old] {
			continue
		}
		orphanCandidates[old] = true
	}
	for id := range orphanCandidates {
		deleted, err := s.store.CredentialDeleteIfUnreferenced(ctx, id)
		if err != nil {
			warnf(msg.T("Failed to clean up old credential %s: %v"), id, err)
			continue
		}
		if deleted {
			report.CredsOrphaned++
			warnf(msg.T("Credential %s is no longer referenced by any asset and was cleaned up"), id)
		}
	}
	// Group default references are checked last, once the bundle's credentials and assets exist: a reference that
	// still does not resolve is cleared with a warning instead of leaving a default that fails at connect time.
	for _, plan := range groupPlans {
		if !plan.importedDefaults {
			continue
		}
		messages, err := s.store.GroupSanitizeDefaults(ctx, plan.id, func(kind, id string) (bool, error) {
			expected, err := s.expectedReference(ctx, kind, id, plan.updatedAt)
			return expected != nil, err
		})
		if err != nil {
			warnf(msg.T("Failed to check the default connection settings of group %s: %v"), plan.id, err)
			continue
		}
		for _, message := range messages {
			warnf("%s", message)
		}
	}
	return report, nil
}

// expectedReference returns the target of an imported reference that is not on this device when it may still arrive
// through sync: the import keeps the revision of the object, and at that revision sync would take the cleared form for
// its content. In the workspace of a server account the account's own objects tell whether the target exists; a device
// finds out in its next sync round, see dropUnknownReferences.
func (s *Service) expectedReference(ctx context.Context, kind, id string, revision int64) (*string, error) {
	var target reference
	var err error
	switch kind {
	case KindGroup:
		target, err = s.engine.arrivedGroup(ctx, &id, revision)
	case KindCredential:
		target, err = s.engine.arrivedCredential(ctx, &id, revision)
	default:
		target, err = s.engine.arrivedJumpAsset(ctx, &id)
	}
	if err != nil || target.pending == nil {
		return nil, err
	}
	if owner := ipc.OwnerID(ctx); owner != "" {
		object := s.store.Query().UserSyncObject
		count, err := object.WithContext(ctx).Where(object.UserID.Eq(owner), object.ID.Eq(id)).Count()
		if err != nil {
			return nil, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		if count == 0 {
			return nil, nil
		}
	}
	return target.pending, nil
}

// importAssetTx writes one prepared asset inside the import transaction, demarcated by a
// savepoint so a conflict or failure rolls back only this asset's statements.
func (s *Service) importAssetTx(ctx context.Context, tx *gorm.DB, index int, row store.AssetRow, base *store.AssetRow) (bool, error) {
	savepoint := fmt.Sprintf("import_asset_%d", index)
	if err := tx.SavePoint(savepoint).Error; err != nil {
		return false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	created, err := s.store.AssetUpsertGuardedTx(ctx, tx, row, base)
	if err == nil {
		return created, nil
	}
	if rollbackErr := tx.RollbackTo(savepoint).Error; rollbackErr != nil {
		return false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", rollbackErr.Error()), rollbackErr)
	}
	return false, err
}

// importCredentialTx writes one prepared credential inside the import transaction with a
// savepoint: a conflict (the credential changed after the snapshot) is recorded and the
// credential is skipped, never overwriting the later local write. On a landed write it
// returns the exact row content this import wrote (including the stored created_at), so
// the caller can bind compensation to it; a genuine idempotent replay (the snapshot
// already carried the target content) reports replayed with no written row — it counts
// as imported but must not be compensated, since this import wrote nothing.
func (s *Service) importCredentialTx(ctx context.Context, tx *gorm.DB, cred preparedCred, snapshot *store.CredentialRow, report *ImportReport, warnf func(string, ...any)) (*store.CredentialRow, bool, error) {
	savepoint := fmt.Sprintf("import_credential_%s", cred.id)
	if err := tx.SavePoint(savepoint).Error; err != nil {
		return nil, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	landed, err := s.engine.credentialUpsertTxBound(ctx, tx, credentialObject{
		ID: cred.id, Name: cred.name, Kind: cred.kind, UpdatedAt: cred.updatedAt,
	}, cred.nonce, cred.blob, snapshot)
	if err == nil {
		if !landed {
			return nil, true, nil
		}
		createdAt := cred.updatedAt
		if snapshot != nil {
			createdAt = snapshot.CreatedAt
		}
		return &store.CredentialRow{
			ID: cred.id, Name: cred.name, Kind: cred.kind, Cipher: store.CipherAES256GCM,
			Nonce: cred.nonce, Blob: cred.blob, KEKHint: s.engine.vault.KEKHint(),
			CreatedAt: createdAt, UpdatedAt: cred.updatedAt, OwnerID: ipc.OwnerID(ctx),
		}, false, nil
	}
	if rollbackErr := tx.RollbackTo(savepoint).Error; rollbackErr != nil {
		return nil, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", rollbackErr.Error()), rollbackErr)
	}
	if errors.Is(err, store.ErrWriteConflict) {
		report.Conflicts++
		report.ConflictDetails = append(report.ConflictDetails, SkippedNewerEntry{
			Kind: "credential", ID: cred.id, Name: cred.name,
		})
		warnf(msg.T("Credential %s was updated locally after the import decision and was skipped (import again to overwrite)"), cred.id)
		return nil, false, nil
	}
	return nil, false, err
}

// compensateCredentialTx rolls one credential back to its pre-import state after the only
// asset referencing it conflicted at write time: a credential created by this import is
// removed, an overwritten one is restored field-by-field (including the original
// revision), and a tombstone cleared by the upsert is re-recorded. Every statement binds
// the row content this import actually wrote: a row that no longer carries it was
// replaced by a later write and survives untouched (and its tombstone stays cleared).
// A nil prior row means the credential did not exist before the import.
func (s *Service) compensateCredentialTx(ctx context.Context, tx *gorm.DB, credID string, prior *store.CredentialRow, priorTombstone *store.CredentialTombstone, written *store.CredentialRow) error {
	credential := s.store.Query().CredentialRow
	writtenConds := []gen.Condition{
		credential.Name.Eq(written.Name), credential.Kind.Eq(written.Kind), credential.Cipher.Eq(written.Cipher),
		credential.Nonce.Eq(written.Nonce), credential.Blob.Eq(written.Blob), credential.KEKHint.Eq(written.KEKHint),
		credential.CreatedAt.Eq(written.CreatedAt), credential.UpdatedAt.Eq(written.UpdatedAt),
	}
	compensated := false
	if prior == nil {
		info, err := store.QueryOn(s.store.GORM(), tx, credential.WithContext(ctx)).
			Where(credential.ID.Eq(credID)).
			Where(ownerConditions(ctx, credential.TableName())...).
			Where(writtenConds...).
			Delete()
		if err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		compensated = info.RowsAffected == 1
	} else {
		info, err := store.QueryOn(s.store.GORM(), tx, credential.WithContext(ctx)).
			Where(credential.ID.Eq(credID)).
			Where(ownerConditions(ctx, credential.TableName())...).
			Where(writtenConds...).
			UpdateColumns(map[string]any{
				"name": prior.Name, "kind": prior.Kind, "cipher": prior.Cipher,
				"nonce": prior.Nonce, "blob": prior.Blob, "kek_hint": prior.KEKHint,
				"created_at": prior.CreatedAt, "updated_at": prior.UpdatedAt,
			})
		if err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		compensated = info.RowsAffected == 1
		if !compensated {
			// MySQL/MariaDB report 0 for a no-op UPDATE: the restore is already in
			// place only when the stored row already equals the prior content.
			matches, err := s.credentialRowMatches(ctx, tx, credID, prior)
			if err != nil {
				return err
			}
			compensated = matches
		}
	}
	if !compensated {
		return nil
	}
	if priorTombstone != nil {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "owner_id"}, {Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"deleted_at"}),
			Where:     clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: ipc.OwnerID(ctx)}}},
		}).Create(priorTombstone).Error; err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
	}
	return nil
}

// credentialRowMatches reports whether the stored credential row carries exactly the
// given row's content (every column except the primary key and owner_id).
func (s *Service) credentialRowMatches(ctx context.Context, tx *gorm.DB, credID string, target *store.CredentialRow) (bool, error) {
	credential := s.store.Query().CredentialRow
	row, err := store.QueryOn(s.store.GORM(), tx, credential.WithContext(ctx)).
		Where(credential.ID.Eq(credID)).
		Where(ownerConditions(ctx, credential.TableName())...).
		First()
	if isNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return row.Name == target.Name && row.Kind == target.Kind && row.Cipher == target.Cipher &&
		bytes.Equal(row.Nonce, target.Nonce) && bytes.Equal(row.Blob, target.Blob) && row.KEKHint == target.KEKHint &&
		row.CreatedAt == target.CreatedAt && row.UpdatedAt == target.UpdatedAt, nil
}

// inImportTx commits all writes of one object class in a single transaction; any statement failure rolls back the whole class.
func (s *Service) inImportTx(ctx context.Context, apply func(*gorm.DB) error) error {
	var applyErr error
	err := s.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		applyErr = apply(tx)
		return applyErr
	})
	if applyErr != nil {
		return applyErr
	}
	if err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return nil
}

func validJSONObject(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	var decoded map[string]json.RawMessage
	return json.Unmarshal([]byte(trimmed), &decoded) == nil && decoded != nil
}

// forcedTime dates an object that is imported by force: now, and after the version it replaces. With the time of the file
// every other device would take the import back.
func forcedTime(held int64) int64 {
	return max(ids.NowMS(), held+1)
}

// sameObject reports whether an import by force changes nothing. Then the local time stays: a new one would undo an edit
// of another device that did not arrive here yet, and send the whole file.
func sameObject(imported, held any) bool {
	return reflect.DeepEqual(imported, held)
}

type bundleGroupPlan struct {
	// forcedAt replaces updatedAt in an import by force.
	forcedAt  int64
	id        string
	name      string
	parentID  *string
	sort      int64
	createdAt int64
	updatedAt int64
	exists    bool
	snapshot  *store.AssetGroupRow
	// defaults carries the connection defaults to write: the bundle's when it has any, otherwise the local group's.
	defaults groupObject
	// importedDefaults marks plans whose defaults came from the bundle and need their references checked after the import.
	importedDefaults bool
}

// planGroupImports validates group payloads and resolves parents: each non-empty ID after trim only processes the last in-bundle entry (last-index dedup);
// tombstone checks, skipped counts, plan building, and parent references all use the final decision; a newer local deletion tombstone skips the entry unless force (tombstone kept);
// parents may only point to in-bundle groups or groups passing local existence checks, dangling parents become nil; cycles and excessive depth fall back to mergedGroupTopology.
func (s *Service) planGroupImports(ctx context.Context, payloads []SyncBundleGroup, force bool, report *ImportReport, warnf func(string, ...any)) ([]bundleGroupPlan, error) {
	lastIndex := make(map[string]int, len(payloads))
	for index, payload := range payloads {
		if id := strings.TrimSpace(payload.ID); id != "" {
			lastIndex[id] = index
		}
	}
	plans := make([]bundleGroupPlan, 0, len(payloads))
	planIndex := map[string]int{}
	for index, payload := range payloads {
		id := strings.TrimSpace(payload.ID)
		if id != "" && lastIndex[id] != index {
			continue
		}
		if id == "" {
			report.Refused++
			warnf(msg.T("Rejected a group with an empty ID"))
			continue
		}
		if !ids.Valid(id) {
			report.Refused++
			warnf(msg.T("The ID format of group %s is invalid; import refused"), id)
			continue
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" {
			name = msg.T("Group")
		}
		createdAt, updatedAt := payload.CreatedAt, payload.UpdatedAt
		if createdAt <= 0 {
			createdAt = ids.NowMS()
		}
		if updatedAt <= 0 {
			updatedAt = ids.NowMS()
		}
		tombstone, found, err := s.engine.syncTombstoneGet(ctx, id)
		if err != nil {
			return nil, err
		} else if found && !force && tombstone.DeletedAt >= updatedAt {
			report.SkippedNewer++
			report.SkippedNewerDetails = append(report.SkippedNewerDetails, SkippedNewerEntry{
				Kind: "group", ID: id, Name: name,
				LocalRevision: tombstone.DeletedAt, RemoteRevision: updatedAt,
				EqualRevision: tombstone.DeletedAt == updatedAt,
			})
			warnf(msg.T("The local deletion marker for group %s is newer; the import was skipped. Use force sync to restore it"), id)
			continue
		}
		parentID := payload.ParentID
		if parentID != nil && *parentID == "" {
			parentID = nil
		}
		existing, err := s.store.GroupGet(ctx, id)
		exists := err == nil
		if err != nil && !isNotFound(err) {
			return nil, err
		}
		planIndex[id] = len(plans)
		plan := bundleGroupPlan{
			id: id, name: name, parentID: parentID, sort: payload.Sort,
			createdAt: createdAt, updatedAt: updatedAt, exists: exists,
		}
		incoming := normalizeGroupDefaults(groupObject{
			DefaultUsername: payload.DefaultUsername, DefaultAuthKind: payload.DefaultAuthKind, DefaultKeyPath: payload.DefaultKeyPath,
			DefaultCredID: payload.DefaultCredID, DefaultJumpAssetID: payload.DefaultJumpAssetID,
		})
		if incoming.hasDefaults() {
			plan.defaults, plan.importedDefaults = incoming, true
		} else if exists {
			plan.defaults = groupObject{
				DefaultUsername: existing.DefaultUsername, DefaultAuthKind: existing.DefaultAuthKind, DefaultKeyPath: existing.DefaultKeyPath,
				DefaultCredID: existing.DefaultCredID, DefaultJumpAssetID: existing.DefaultJumpAssetID,
				pendingCredID: existing.PendingDefaultCredID, pendingJumpAssetID: existing.PendingDefaultJumpAssetID,
			}
		}
		if exists {
			// What the file lacks was left out of the export when it says so or holds the same version of the group. Files
			// of earlier versions do not say it, so an import by force never takes a credential or a jump host away.
			omitted := force || existing.UpdatedAt == updatedAt
			if plan.defaults.DefaultCredID == nil && (omitted || payload.DefaultCredOmitted) {
				plan.defaults.DefaultCredID, plan.defaults.pendingCredID = existing.DefaultCredID, existing.PendingDefaultCredID
			}
			if plan.defaults.DefaultJumpAssetID == nil && (omitted || payload.DefaultJumpAssetOmitted) {
				plan.defaults.DefaultJumpAssetID, plan.defaults.pendingJumpAssetID = existing.DefaultJumpAssetID, existing.PendingDefaultJumpAssetID
			}
		}
		if exists {
			plan.snapshot = &existing
		}
		if force {
			plan.forcedAt = forcedTime(max(existing.UpdatedAt, tombstone.DeletedAt))
		}
		plans = append(plans, plan)
	}
	parents, err := s.engine.groupParents(ctx)
	if err != nil {
		return nil, err
	}
	for index := range plans {
		plan := &plans[index]
		if plan.parentID == nil {
			continue
		}
		if _, inBundle := planIndex[*plan.parentID]; inBundle {
			continue
		}
		if _, err := s.store.GroupGet(ctx, *plan.parentID); isNotFound(err) {
			warnf(msg.T("The parent %s of group %s does not exist; imported as a top-level group"), *plan.parentID, plan.id)
			if plan.defaults.pendingParentID, err = s.expectedReference(ctx, KindGroup, *plan.parentID, plan.updatedAt); err != nil {
				return nil, err
			}
			plan.parentID = nil
		} else if err != nil {
			return nil, err
		}
	}
	for index := range plans {
		parents[plans[index].id] = plans[index].parentID
	}
	for index := range plans {
		plan := &plans[index]
		if plan.parentID == nil {
			continue
		}
		switch mergedGroupTopology(plan.id, plan.parentID, parents) {
		case groupTopologyCycle:
			warnf(msg.T("The parent of group %s would form a cycle after merging; imported as a top-level group"), plan.id)
			plan.parentID = nil
			parents[plan.id] = nil
		case groupTopologyTooDeep:
			warnf(msg.T("The merged ancestor chain of group %s exceeds 64 levels; imported as a top-level group"), plan.id)
			plan.parentID = nil
			parents[plan.id] = nil
		}
	}
	for index := range plans {
		// The references above were judged by the time of the file.
		plan := &plans[index]
		if plan.forcedAt == 0 {
			continue
		}
		plan.updatedAt = plan.forcedAt
		if plan.snapshot != nil {
			row := plan.defaults
			row.ID, row.Name, row.Sort, row.ParentID = plan.id, plan.name, plan.sort, cmp.Or(plan.parentID, plan.defaults.pendingParentID)
			row.DefaultCredID = cmp.Or(row.DefaultCredID, row.pendingCredID)
			row.DefaultJumpAssetID = cmp.Or(row.DefaultJumpAssetID, row.pendingJumpAssetID)
			held := groupObjectFromRow(*plan.snapshot)
			row.CreatedAt, row.UpdatedAt = held.CreatedAt, held.UpdatedAt
			row.pendingParentID, row.pendingCredID, row.pendingJumpAssetID = nil, nil, nil
			if sameObject(row, held) {
				plan.updatedAt = held.UpdatedAt
			}
		}
	}
	return plans, nil
}

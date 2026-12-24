package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ConnectionTrustCredential records the content of a kubeconfig a person entered here: it names a server itself.
const ConnectionTrustCredential = "credential"

const credentialKindKubeconfig = "kube_kubeconfig"

// confirmedConnection is a connection whose record matched right before a save.
type confirmedConnection struct {
	recorded ConnectionTrust
	// nodes holds the host and its jump hosts by asset id, route the ids of the jump hosts, a missing one included.
	nodes            map[string]ResolvedAsset
	route            []string
	credentialDigest string
}

// SavedByPerson runs a save that a person makes here through the interface. The records of the connections it changes
// are renewed with it, so the person need not connect again to what they just entered. changed names the assets, groups
// and credentials that are saved.
//
// Only a connection whose record matched right before the save is renewed: a change that arrived by sync goes on waiting,
// also under a form that was opened earlier. Nor does the save confirm what it newly pulls in from other stored rows, see
// pullsInUnconfirmed. Sync, imports, AI tools and MCP must not call this. save uses the given store only, and may run
// again after a conflict.
//
// opened reports whether the stored row still is the one the saved values were read from, see AssetOpenedAt. Without
// that the save is done and renews nothing: it may write back a change that sync has undone since. It is nil for a save
// that writes only what the person chose.
func (s *Store) SavedByPerson(ctx context.Context, changed []string, opened func(*Store) (bool, error), save func(*Store) error) error {
	var err error
	for attempt := 0; attempt < maxWriteRetries; attempt++ {
		// One snapshot for the check, the save and the renewal: a write that lands in between is either refused as a
		// conflict or stays out of the new record.
		err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := s.lockSaved(ctx, tx, changed); err != nil {
				return err
			}
			current := true
			if opened != nil {
				var err error
				if current, err = opened(s.onTx(tx)); err != nil {
					return err
				}
			}
			var before map[string]confirmedConnection
			if current {
				var err error
				if before, err = s.onTx(tx).confirmedConnections(ctx, changed); err != nil {
					return err
				}
			}
			if err := save(s.onTx(tx)); err != nil {
				return err
			}
			return s.onTx(tx).renewConfirmed(ctx, before, changed)
		}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		if !isBusyErr(err) && !errors.Is(err, ErrWriteConflict) {
			break
		}
	}
	return err
}

// AssetRevision and GroupRevision digest the settings of a row that decide its connections. A form sends back the
// revision it was opened with. The write time would not do: sync keeps the time the sender gave.
func AssetRevision(row AssetRow) string {
	return revisionOf(row.Kind, row.GroupID, row.Host, row.Port, row.Username, row.AuthKind, row.KeyPath, row.CredID, row.OptionsJSON)
}

func GroupRevision(row AssetGroupRow) string {
	return revisionOf(row.ParentID, row.DefaultUsername, row.DefaultAuthKind, row.DefaultKeyPath, row.DefaultCredID, row.DefaultJumpAssetID)
}

func revisionOf(values ...any) string {
	raw, _ := json.Marshal(values)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// AssetOpenedAt and GroupOpenedAt tell SavedByPerson whether a form still shows the stored row. A form that does not
// name its revision counts as outdated.
func AssetOpenedAt(ctx context.Context, id, revision string) func(*Store) (bool, error) {
	return func(tx *Store) (bool, error) {
		row, err := tx.AssetGetLive(ctx, id)
		return err == nil && AssetRevision(row) == revision, err
	}
}

func GroupOpenedAt(ctx context.Context, id, revision string) func(*Store) (bool, error) {
	return func(tx *Store) (bool, error) {
		row, err := tx.GroupGet(ctx, id)
		return err == nil && GroupRevision(row) == revision, err
	}
}

// CredentialPutByPerson is CredentialPut for a credential a person saves here. kept is the row whose secret is written
// back when they left it as it was, for example to rename it: the content may then still be what sync brought. It is nil
// when they entered the secret.
func (s *Store) CredentialPutByPerson(ctx context.Context, input CredentialInput, kept *CredentialRow) (string, error) {
	var changed []string
	if input.ID != "" {
		changed = []string{input.ID}
	}
	var opened func(*Store) (bool, error)
	known := kept == nil
	if kept != nil {
		opened = func(tx *Store) (bool, error) {
			stored, err := tx.CredentialGetRow(ctx, input.ID)
			if err != nil {
				return false, err
			}
			current := CredentialDigest(stored) == CredentialDigest(*kept)
			known = false
			if current {
				known, err = tx.ConnectionTrusted(ctx, stored.OwnerID, ConnectionTrustCredential, stored.ID, CredentialDigest(stored))
			}
			return current, err
		}
	}
	var id string
	err := s.SavedByPerson(ctx, changed, opened, func(tx *Store) error {
		var err error
		if id, err = tx.CredentialPut(ctx, input); err != nil || !known || input.Kind != credentialKindKubeconfig {
			return err
		}
		digest := CredentialDigest(CredentialRow{Nonce: input.Nonce, Blob: input.Blob})
		return tx.ConnectionTrustRecord(ctx, ipc.OwnerID(ctx), ConnectionTrustCredential, id, digest)
	})
	return id, err
}

// onTx is this store inside a transaction. It remembers the jump hosts it reads, so it serves one state of the
// database only.
func (s *Store) onTx(tx *gorm.DB) *Store {
	bound := &Store{backend: s.backend, db: tx, q: NewQuery(tx), sqlDB: s.sqlDB, logger: s.logger, hops: map[string]connectionHopRead{}}
	bound.aiHistoryShared.Store(s.aiHistoryShared.Load())
	bound.protector = s.SecretProtector()
	return bound
}

// lockSaved keeps the saved rows from changing between the check and the save. SQLite writes one transaction at a time.
func (s *Store) lockSaved(ctx context.Context, tx *gorm.DB, changed []string) error {
	if s.backend == BackendSQLite || len(changed) == 0 {
		return nil
	}
	for _, row := range []any{&AssetRow{}, &AssetGroupRow{}, &CredentialRow{}} {
		var locked []string
		query := tx.WithContext(ctx).Model(row).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id IN ?", changed)
		if owner := ipc.OwnerID(ctx); owner != "" {
			query = query.Where("owner_id = ?", owner)
		}
		if err := query.Order("id").Pluck("id", &locked).Error; err != nil {
			return dbError(err)
		}
	}
	return nil
}

// connectionDependents lists the live assets whose connection can use one of the changed rows, directly, through their
// groups or through a jump host.
func (s *Store) connectionDependents(ctx context.Context, changed []string) ([]AssetRow, error) {
	if len(changed) == 0 {
		return nil, nil
	}
	assets, err := s.AssetList(ctx, false)
	if err != nil {
		return nil, err
	}
	groups := map[string]map[string]AssetGroupRow{}
	uses := make([][]string, len(assets))
	for index, asset := range assets {
		used := []string{asset.ID, trimmed(asset.CredID), connectionJumpID(asset.Kind, asset.OptionsJSON)}
		if asset.GroupID != nil && KindInheritsAny(asset.Kind) {
			owned, loaded := groups[asset.OwnerID]
			if !loaded {
				if owned, err = s.loadOwnerGroups(ctx, asset.OwnerID); err != nil {
					return nil, err
				}
				groups[asset.OwnerID] = owned
			}
			// A chain that cannot be resolved cannot connect, so it has no matching record either.
			chain, _ := groupChain(owned, *asset.GroupID)
			for _, group := range chain {
				used = append(used, group.ID, trimmed(group.DefaultCredID), trimmed(group.DefaultJumpAssetID))
			}
		}
		uses[index] = used
	}
	reached := map[string]bool{}
	for _, id := range changed {
		reached[id] = id != ""
	}
	for grew := true; grew; {
		grew = false
		for index, asset := range assets {
			if !reached[asset.ID] && slices.ContainsFunc(uses[index], func(id string) bool { return reached[id] }) {
				reached[asset.ID], grew = true, true
			}
		}
	}
	return slices.DeleteFunc(assets, func(asset AssetRow) bool { return !reached[asset.ID] }), nil
}

// confirmedConnections returns the connections the changed rows are part of and whose record matches now.
func (s *Store) confirmedConnections(ctx context.Context, changed []string) (map[string]confirmedConnection, error) {
	assets, err := s.connectionDependents(ctx, changed)
	if err != nil || len(assets) == 0 {
		return nil, err
	}
	var owners []string
	for _, asset := range assets {
		if !slices.Contains(owners, asset.OwnerID) {
			owners = append(owners, asset.OwnerID)
		}
	}
	table := s.q.ConnectionTrust
	rows, err := table.WithContext(ctx).Where(table.Kind.Eq(ConnectionTrustAsset), table.OwnerID.In(owners...)).Find()
	if err != nil {
		return nil, dbError(err)
	}
	recorded := make(map[[2]string]ConnectionTrust, len(rows))
	for _, row := range rows {
		recorded[[2]string{row.OwnerID, row.SubjectID}] = *row
	}
	confirmed := map[string]confirmedConnection{}
	for _, asset := range assets {
		record, found := recorded[[2]string{asset.OwnerID, asset.ID}]
		if !found {
			continue
		}
		row, target, err := s.connectionOf(ctx, asset)
		if databaseFailed(err) {
			return nil, err
		}
		if err != nil || target.Fingerprint != record.Fingerprint {
			continue
		}
		nodes := map[string]ResolvedAsset{asset.ID: row}
		for id, hop := range target.Hops {
			nodes[id] = hop
		}
		confirmed[asset.ID] = confirmedConnection{recorded: record, nodes: nodes, route: connectionRouteIDs(row, target.Hops), credentialDigest: target.CredentialDigest}
	}
	return confirmed, nil
}

func (s *Store) connectionOf(ctx context.Context, asset AssetRow) (ResolvedAsset, ConnectionTarget, error) {
	if asset.OwnerID != "" {
		ctx = ipc.WithUserID(ctx, asset.OwnerID)
	}
	row, err := s.ResolveAsset(ctx, asset)
	if err != nil {
		return ResolvedAsset{}, ConnectionTarget{}, err
	}
	target, err := s.ConnectionTargetOf(ctx, row)
	return row, target, err
}

func connectionRouteIDs(row ResolvedAsset, hops map[string]ResolvedAsset) []string {
	var route []string
	for id := connectionJumpID(row.Kind, row.OptionsJSON); id != "" && !slices.Contains(route, id); {
		route = append(route, id)
		hop, usable := hops[id]
		if !usable {
			break
		}
		id = connectionJumpID(hop.Kind, hop.OptionsJSON)
	}
	return route
}

func (s *Store) renewConfirmed(ctx context.Context, before map[string]confirmedConnection, changed []string) error {
	for id, connection := range before {
		asset, err := s.AssetGetLive(ctx, id)
		if err == nil {
			var row ResolvedAsset
			var target ConnectionTarget
			if row, target, err = s.connectionOf(ctx, asset); err == nil && target.Fingerprint != connection.recorded.Fingerprint {
				var foreign bool
				if foreign, err = s.pullsInUnconfirmed(ctx, before, connection, row, target, changed); err == nil && !foreign {
					renewed := connection.recorded
					renewed.Fingerprint, renewed.UpdatedAt = target.Fingerprint, ids.NowMS()
					if err := s.connectionTrustUpsert(ctx, s.db, &renewed); err != nil {
						return dbError(err)
					}
				}
			}
		}
		if databaseFailed(err) {
			return err
		}
	}
	return nil
}

// pullsInUnconfirmed reports whether a connection now uses something the person neither entered in this save nor had
// confirmed: a jump host, or a user name or authentication from a group, or a kubeconfig, that sync may have planted.
func (s *Store) pullsInUnconfirmed(ctx context.Context, before map[string]confirmedConnection, connection confirmedConnection, row ResolvedAsset, target ConnectionTarget, changed []string) (bool, error) {
	nodes := append(connectionRouteIDs(row, target.Hops), row.ID)
	for _, id := range nodes {
		node, usable := target.Hops[id]
		if id == row.ID {
			node, usable = row, true
		}
		if !usable {
			if !slices.Contains(connection.route, id) {
				return true, nil
			}
			continue
		}
		former, known := connection.nodes[id]
		if !known {
			former, known = before[id].nodes[id]
		}
		if !known {
			_, own, err := s.connectionOf(ctx, node.AssetRow)
			if err != nil {
				return true, err
			}
			trusted, err := s.ConnectionTrusted(ctx, node.OwnerID, ConnectionTrustAsset, id, own.Fingerprint)
			if err != nil || !trusted {
				return true, err
			}
			continue
		}
		if inheritsAnew(former, node, changed) {
			return true, nil
		}
	}
	credID := trimmed(row.CredID)
	// Saving the credential a confirmed connection already uses either enters its content or keeps it.
	saved := slices.Contains(changed, credID) && trimmed(connection.nodes[row.ID].CredID) == credID
	if target.CredentialDigest != "" && target.CredentialDigest != connection.credentialDigest && !saved {
		entered, err := s.ConnectionTrusted(ctx, row.OwnerID, ConnectionTrustCredential, credID, target.CredentialDigest)
		return !entered, err
	}
	return false, nil
}

// inheritsAnew reports whether a row takes a value from a group that it did not have before and that is not part of the
// save. Jump hosts are checked as part of the route.
func inheritsAnew(former, now ResolvedAsset, changed []string) bool {
	for _, item := range now.Inherited {
		if !item.Applied || slices.Contains(changed, item.GroupID) {
			continue
		}
		switch item.Field {
		case InheritJump:
		case InheritUsername:
			if trimmed(former.Username) != trimmed(now.Username) {
				return true
			}
		default:
			if trimmed(former.AuthKind) != trimmed(now.AuthKind) || trimmed(former.KeyPath) != trimmed(now.KeyPath) || trimmed(former.CredID) != trimmed(now.CredID) {
				return true
			}
		}
	}
	return false
}

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ConnectionTrust = model.ConnectionTrust

// Kinds of ConnectionTrust subjects.
const (
	ConnectionTrustAsset     = "asset"
	ConnectionTrustAIProfile = "ai_profile"
)

// connectionTrustVersion names the fingerprint's canonical form. Raise it when that form changes: the next start then
// renews the records this installation already has, see ConnectionTrustTakeOver.
const connectionTrustVersion = "v1"

const connectionTrustSettingPrefix = "connection_trust.version."

// ConnectionUnconfirmedDetail names the target of an ipc.CodeConnectionUnconfirmed error, so the interface can offer to
// connect it.
type ConnectionUnconfirmedDetail struct {
	AssetID   string `json:"assetId,omitempty"`
	ProfileID string `json:"profileId,omitempty"`
	Name      string `json:"name"`
}

// displayOptions are the asset options that change neither where a connection leads nor what it does there. Every
// other option, a new one included, counts: a change of it needs a person to connect once.
var displayOptions = map[string]bool{
	"icon": true, "encoding": true, "localEcho": true, "commandAsCtrl": true, "h264": true, "width": true, "height": true,
	"wakeMac": true, "wakeBroadcast": true, "wakePort": true, "connectTimeout": true, "requestTimeoutMs": true,
}

// secretOptions hold a secret as their whole value; only their presence counts, so a rotation changes nothing.
var secretOptions = map[string]bool{"password": true}

// maxConnectionHops bounds the jump hosts a fingerprint follows; the connector refuses longer chains.
const maxConnectionHops = 8

// ConnectionTarget is where a connection leads at the moment it was read.
type ConnectionTarget struct {
	// Fingerprint covers the target and every jump host on the way.
	Fingerprint string
	// Route covers the jump hosts alone; it is empty for a direct connection.
	Route string
	// Hops holds the jump hosts Route was made from, by asset id.
	Hops map[string]ResolvedAsset
	// CredentialVersion is the revision of a credential that is part of the target, 0 when none is.
	CredentialVersion int64
}

type connectionHop struct {
	ID         string         `json:"id"`
	State      string         `json:"state,omitempty"`
	Kind       string         `json:"kind,omitempty"`
	Host       string         `json:"host,omitempty"`
	Port       string         `json:"port,omitempty"`
	Username   string         `json:"username,omitempty"`
	AuthKind   string         `json:"authKind,omitempty"`
	KeyPath    string         `json:"keyPath,omitempty"`
	CredID     string         `json:"credId,omitempty"`
	Credential int64          `json:"credential,omitempty"`
	Options    map[string]any `json:"options,omitempty"`
}

func connectionDigest(value any) (string, error) {
	// encoding/json writes object keys in order, so equal settings always give equal text.
	raw, err := json.Marshal(value)
	if err != nil {
		return "", badParam(err)
	}
	sum := sha256.Sum256(raw)
	return connectionTrustVersion + ":" + hex.EncodeToString(sum[:]), nil
}

func connectionOptions(raw string) map[string]any {
	options := map[string]any{}
	if err := json.Unmarshal(ParseJSONOr(raw), &options); err != nil || options == nil {
		return map[string]any{}
	}
	for key, value := range options {
		switch {
		case value == nil || displayOptions[key]:
			delete(options, key)
		case secretOptions[key]:
			options[key] = value != ""
		case key == "proxy":
			options[key] = proxyWithoutPassword(value)
		}
	}
	return options
}

func proxyWithoutPassword(value any) any {
	text, ok := value.(string)
	if !ok {
		return value
	}
	parsed, err := url.Parse(text)
	if err != nil || parsed.User == nil {
		return value
	}
	parsed.User = url.User(parsed.User.Username())
	return parsed.String()
}

// connectionHopOf describes one resolved asset. The kubeconfig of a cluster names the server itself, so a rewritten one
// counts as another target; every other credential counts by its id alone.
func (s *Store) connectionHopOf(ctx context.Context, row ResolvedAsset) connectionHop {
	hop := connectionHop{
		ID: row.ID, Kind: row.Kind, Host: trimmed(row.Host), Username: trimmed(row.Username), AuthKind: trimmed(row.AuthKind),
		KeyPath: trimmed(row.KeyPath), CredID: trimmed(row.CredID), Options: connectionOptions(row.OptionsJSON),
	}
	if row.Port != nil {
		hop.Port = strconv.Itoa(int(*row.Port))
	}
	if hop.AuthKind == "kubeconfig" && hop.CredID != "" {
		if credential, err := s.CredentialGetRow(ctx, hop.CredID); err == nil {
			hop.Credential = credential.UpdatedAt
		}
	}
	return hop
}

func connectionJumpID(kind, optionsJSON string) string {
	key := "viaAssetId"
	if kind == assetKindSSH || kind == assetKindDocker {
		key = "jumpAssetId"
	}
	options := map[string]any{}
	_ = json.Unmarshal(ParseJSONOr(optionsJSON), &options)
	id, _ := options[key].(string)
	return strings.TrimSpace(id)
}

// ConnectionRoute reads the jump hosts of a connection that starts with jumpID. A jump host that is missing or closes a
// loop stays in the result as such: connecting reports it, and the fingerprint differs once it is there.
func (s *Store) ConnectionRoute(ctx context.Context, selfID, jumpID string) (string, map[string]ResolvedAsset, error) {
	if jumpID == "" {
		return "", nil, nil
	}
	rows := map[string]ResolvedAsset{}
	var hops []connectionHop
	for jumpID != "" {
		if _, seen := rows[jumpID]; seen || jumpID == selfID || len(hops) >= maxConnectionHops {
			hops = append(hops, connectionHop{ID: jumpID, State: "loop"})
			break
		}
		if strings.HasPrefix(jumpID, "device/") {
			hops = append(hops, connectionHop{ID: jumpID, State: "device"})
			break
		}
		row, err := s.AssetGetResolved(ctx, jumpID)
		if err != nil {
			var appErr *ipc.Error
			if !errors.As(err, &appErr) || appErr.Code != ipc.CodeNotFound {
				return "", nil, err
			}
			hops = append(hops, connectionHop{ID: jumpID, State: "missing"})
			break
		}
		if row.DeletedAt != nil {
			hops = append(hops, connectionHop{ID: jumpID, State: "missing"})
			break
		}
		rows[jumpID] = row
		hops = append(hops, s.connectionHopOf(ctx, row))
		jumpID = connectionJumpID(row.Kind, row.OptionsJSON)
	}
	route, err := connectionDigest(hops)
	return route, rows, err
}

// ConnectionTargetOf describes where a resolved asset leads, its jump hosts read now.
func (s *Store) ConnectionTargetOf(ctx context.Context, row ResolvedAsset) (ConnectionTarget, error) {
	if row.OwnerID != "" {
		ctx = ipc.WithUserID(ctx, row.OwnerID)
	}
	route, hops, err := s.ConnectionRoute(ctx, row.ID, connectionJumpID(row.Kind, row.OptionsJSON))
	if err != nil {
		return ConnectionTarget{}, err
	}
	hop := s.connectionHopOf(ctx, row)
	fingerprint, err := connectionDigest(struct {
		Target connectionHop `json:"target"`
		Route  string        `json:"route"`
	}{hop, route})
	return ConnectionTarget{Fingerprint: fingerprint, Route: route, Hops: hops, CredentialVersion: hop.Credential}, err
}

// ConnectionFingerprint is the present fingerprint of a stored asset.
func (s *Store) ConnectionFingerprint(ctx context.Context, assetID string) (string, error) {
	row, err := s.AssetGetLiveResolved(ctx, assetID)
	if err != nil {
		return "", err
	}
	target, err := s.ConnectionTargetOf(ctx, row)
	return target.Fingerprint, err
}

// AIProfileFingerprint covers where a model profile sends text: the provider kind, its address and its proxy.
func AIProfileFingerprint(kind, baseURL, proxy string) string {
	// Strings always marshal.
	digest, _ := connectionDigest([]any{kind, strings.TrimRight(strings.TrimSpace(baseURL), "/"), proxyWithoutPassword(strings.TrimSpace(proxy))})
	return digest
}

// ConnectionTrusted reports whether a person used the subject here with this fingerprint.
func (s *Store) ConnectionTrusted(ctx context.Context, ownerID, kind, subjectID, fingerprint string) (bool, error) {
	if fingerprint == "" {
		return false, nil
	}
	table := s.q.ConnectionTrust
	row, err := table.WithContext(ctx).Where(table.OwnerID.Eq(ownerID), table.Kind.Eq(kind), table.SubjectID.Eq(subjectID)).First()
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, dbError(err)
	}
	return row.Fingerprint == fingerprint, nil
}

// ConnectionTrustRecord notes that a person used the subject with this fingerprint.
func (s *Store) ConnectionTrustRecord(ctx context.Context, ownerID, kind, subjectID, fingerprint string) error {
	if subjectID == "" || fingerprint == "" {
		return nil
	}
	known, err := s.ConnectionTrusted(ctx, ownerID, kind, subjectID, fingerprint)
	if err != nil || known {
		return err
	}
	row := ConnectionTrust{OwnerID: ownerID, Kind: kind, SubjectID: subjectID, Fingerprint: fingerprint, UpdatedAt: ids.NowMS()}
	if err := s.connectionTrustUpsert(ctx, s.db, &row); err != nil {
		return dbError(err)
	}
	return nil
}

func (s *Store) connectionTrustUpsert(ctx context.Context, db *gorm.DB, row *ConnectionTrust) error {
	return s.queryOn(db, s.q.ConnectionTrust.WithContext(Bookkeeping(ctx))).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "owner_id"}, {Name: "kind"}, {Name: "subject_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"fingerprint", "updated_at"}),
	}).Create(row)
}

// ConnectionUnconfirmed is the refusal unattended work gets for an asset without a matching record.
func ConnectionUnconfirmed(assetID, name string) error {
	return ipc.NewError(ipc.CodeConnectionUnconfirmed, msg.Sprintf("Nobody has connected to \"%s\" here with its present settings. Connect to it once by hand; after that NexTerm may connect to it on its own", name)).
		WithDetail(ConnectionUnconfirmedDetail{AssetID: assetID, Name: name})
}

// AIProfileUnconfirmed is the refusal a run with nobody present gets for a model profile without a matching record.
func AIProfileUnconfirmed(profileID, name string) error {
	return ipc.NewError(ipc.CodeConnectionUnconfirmed, msg.Sprintf("Nobody has used the AI model profile \"%s\" here with its present address. Send a message with it or select it as the active profile; after that scheduled jobs may use it", name)).
		WithDetail(ConnectionUnconfirmedDetail{ProfileID: profileID, Name: name})
}

// ConnectionUnconfirmedOf returns the target of that refusal, or false for any other error.
func ConnectionUnconfirmedOf(err error) (ConnectionUnconfirmedDetail, bool) {
	var appErr *ipc.Error
	if !errors.As(err, &appErr) {
		return ConnectionUnconfirmedDetail{}, false
	}
	detail, unconfirmed := appErr.Detail.(ConnectionUnconfirmedDetail)
	return detail, unconfirmed
}

// ConnectionRequireTrust refuses a target nobody has connected to here with its present settings.
func (s *Store) ConnectionRequireTrust(ctx context.Context, row ResolvedAsset, target ConnectionTarget) error {
	known, err := s.ConnectionTrusted(ctx, row.OwnerID, ConnectionTrustAsset, row.ID, target.Fingerprint)
	if err != nil {
		return err
	}
	if !known {
		return ConnectionUnconfirmed(row.ID, row.Name)
	}
	return nil
}

// ConnectionRequireTrustByID is ConnectionRequireTrust for the asset as it is stored now.
func (s *Store) ConnectionRequireTrustByID(ctx context.Context, assetID string) error {
	row, err := s.AssetGetLiveResolved(ctx, assetID)
	if err != nil {
		return err
	}
	target, err := s.ConnectionTargetOf(ctx, row)
	if err != nil {
		return err
	}
	return s.ConnectionRequireTrust(ctx, row, target)
}

// ConnectionConfirm notes that a person connected to the asset while it had this fingerprint.
func (s *Store) ConnectionConfirm(ctx context.Context, assetID, fingerprint string) error {
	ownerID, err := s.AssetOwnerID(ctx, assetID)
	if err != nil {
		return err
	}
	return s.ConnectionTrustRecord(ctx, ownerID, ConnectionTrustAsset, assetID, fingerprint)
}

// ConnectionTrustTakeOver runs once per kind and fingerprint version. An installation from before the records existed
// takes over every subject it has, so nothing changes for its user; a new installation has none and starts empty. When
// only the version changed, the subjects that have a record keep one and the others stay unknown. It has to run before
// sync or an import can add a subject.
func (s *Store) ConnectionTrustTakeOver(ctx context.Context, kind string, subjects func(context.Context) ([]ConnectionTrust, error)) error {
	key := connectionTrustSettingPrefix + kind
	version, found, err := s.SettingGet(ctx, key)
	if err != nil || version == connectionTrustVersion {
		return err
	}
	rows, err := subjects(ctx)
	if err != nil {
		return err
	}
	table := s.q.ConnectionTrust
	known := map[[2]string]bool{}
	if found {
		existing, err := table.WithContext(ctx).Where(table.Kind.Eq(kind)).Find()
		if err != nil {
			return dbError(err)
		}
		for _, row := range existing {
			known[[2]string{row.OwnerID, row.SubjectID}] = true
		}
	}
	now := ids.NowMS()
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, row := range rows {
			if found && !known[[2]string{row.OwnerID, row.SubjectID}] {
				continue
			}
			row.Kind, row.UpdatedAt = kind, now
			if err := s.connectionTrustUpsert(ctx, tx, &row); err != nil {
				return err
			}
		}
		return settingUpsert(ctx, tx, key, connectionTrustVersion, now)
	}); err != nil {
		return dbError(err)
	}
	return nil
}

// ConnectionTrustAssets lists every live asset of every owner with its present fingerprint, for the take-over.
func (s *Store) ConnectionTrustAssets(ctx context.Context) ([]ConnectionTrust, error) {
	assets, err := s.AssetList(ctx, false)
	if err != nil {
		return nil, err
	}
	rows := make([]ConnectionTrust, 0, len(assets))
	for _, asset := range assets {
		resolved, err := s.ResolveAsset(ctx, asset)
		if err != nil {
			// Its groups cannot be resolved, so it cannot connect either; a person has to repair it first.
			continue
		}
		target, err := s.ConnectionTargetOf(ctx, resolved)
		if err != nil {
			return nil, err
		}
		rows = append(rows, ConnectionTrust{OwnerID: asset.OwnerID, SubjectID: asset.ID, Fingerprint: target.Fingerprint})
	}
	return rows, nil
}

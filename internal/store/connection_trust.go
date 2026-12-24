package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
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
// renews the records whose old form still matches, so ConnectionTrustSubject.Former has to carry that form.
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
	// It only places files on the same host. The terminal mode and the file channel are not here: they decide whether
	// the persistent terminal component is installed and started on the host. Nor is the backup before an overwrite:
	// without it files are lost.
	AssetOptionPasteUploadDir: true,
}

// hopDisplayOptions are the further options that a host does not use while it only serves as a jump host: they belong
// to its own terminals and files. Every other option counts there too, a new one included.
var hopDisplayOptions = map[string]bool{
	"terminalMode": true, AssetOptionFileChannel: true, AssetOptionPasteTerminalDir: true, AssetOptionPasteNoRandomDir: true,
	AssetOptionBackupBeforeOverwrite: true,
	"startupCommand":                 true, "initialCommand": true, "shell": true, "shellArgs": true, "cwd": true,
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
	// CredentialDigest is the CredentialDigest of a credential that is part of the target, empty when none is.
	CredentialDigest string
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
	Credential string         `json:"credential,omitempty"`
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

func connectionOptions(raw string, jumpHost bool) map[string]any {
	options := map[string]any{}
	if err := json.Unmarshal(ParseJSONOr(raw), &options); err != nil || options == nil {
		return map[string]any{}
	}
	for key, value := range options {
		switch {
		case value == nil || displayOptions[key] || jumpHost && hopDisplayOptions[key]:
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

// CredentialDigest identifies the stored content of a credential without opening it. Encrypting the same secret again
// gives another digest. The write time is no substitute: sync can replace a credential and keep its time.
func CredentialDigest(row CredentialRow) string {
	sum := sha256.New()
	sum.Write(row.Nonce)
	sum.Write([]byte{0})
	sum.Write(row.Blob)
	return hex.EncodeToString(sum.Sum(nil))
}

// databaseFailed tells a failing database from a stored target that cannot be used as it is.
func databaseFailed(err error) bool {
	var appErr *ipc.Error
	return err != nil && (!errors.As(err, &appErr) || appErr.Code == ipc.CodeDB)
}

// connectionHopOf describes one resolved asset. The kubeconfig of a cluster names the server itself, so a rewritten one
// counts as another target; every other credential counts by its id alone.
func (s *Store) connectionHopOf(ctx context.Context, row ResolvedAsset, jumpHost bool) (connectionHop, error) {
	hop := connectionHop{
		ID: row.ID, Kind: row.Kind, Host: trimmed(row.Host), Username: trimmed(row.Username), AuthKind: trimmed(row.AuthKind),
		KeyPath: trimmed(row.KeyPath), CredID: trimmed(row.CredID), Options: connectionOptions(row.OptionsJSON, jumpHost),
	}
	if row.Port != nil {
		hop.Port = strconv.Itoa(int(*row.Port))
	}
	if hop.AuthKind == "kubeconfig" && hop.CredID != "" {
		credential, err := s.CredentialGetRow(ctx, hop.CredID)
		if databaseFailed(err) {
			return connectionHop{}, err
		}
		if err == nil {
			hop.Credential = CredentialDigest(credential)
		}
	}
	return hop, nil
}

// connectionJumpID reads the first jump host exactly as the code that connects does. Go matches JSON names without
// regard to case, so a lookup of the exact name would miss a jump host that is used.
func connectionJumpID(kind, optionsJSON string) string {
	raw := ParseJSONOr(optionsJSON)
	var options struct {
		Jump string `json:"jumpAssetId"`
		Via  string `json:"viaAssetId"`
	}
	if kind != assetKindSSH && kind != assetKindDocker {
		_ = json.Unmarshal(raw, &options)
		return strings.TrimSpace(options.Via)
	}
	// The SSH connector decodes a map it wrote again, which decides between two spellings of one name.
	merged := map[string]any{}
	_ = json.Unmarshal(raw, &merged)
	raw, _ = json.Marshal(merged)
	_ = json.Unmarshal(raw, &options)
	return options.Jump
}

type connectionHopRead struct {
	row ResolvedAsset
	hop connectionHop
}

// connectionJumpHost reads one jump host. One that cannot be used has a state and no row.
func (s *Store) connectionJumpHost(ctx context.Context, id string) (connectionHopRead, error) {
	key := ipc.OwnerID(ctx) + "\x00" + id
	if read, found := s.hops[key]; found {
		return read, nil
	}
	var read connectionHopRead
	row, err := s.AssetGetResolved(ctx, id)
	var appErr *ipc.Error
	switch {
	case databaseFailed(err):
		return connectionHopRead{}, err
	case err == nil && row.DeletedAt != nil, errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound:
		read.hop = connectionHop{ID: id, State: "missing"}
	case err != nil:
		read.hop = connectionHop{ID: id, State: "unresolved"}
	default:
		read.row = row
		if read.hop, err = s.connectionHopOf(ctx, row, true); err != nil {
			return connectionHopRead{}, err
		}
	}
	if s.hops != nil {
		s.hops[key] = read
	}
	return read, nil
}

// ConnectionRoute reads the jump hosts of a connection that starts with jumpID. A jump host that is missing,
// closes a loop or has groups that cannot be resolved stays in the result as such: connecting reports it, and the
// fingerprint differs once it is usable.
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
		read, err := s.connectionJumpHost(ctx, jumpID)
		if err != nil {
			return "", nil, err
		}
		hops = append(hops, read.hop)
		if read.hop.State != "" {
			break
		}
		rows[jumpID] = read.row
		jumpID = connectionJumpID(read.row.Kind, read.row.OptionsJSON)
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
	hop, err := s.connectionHopOf(ctx, row, false)
	if err != nil {
		return ConnectionTarget{}, err
	}
	fingerprint, err := connectionDigest(struct {
		Target connectionHop `json:"target"`
		Route  string        `json:"route"`
	}{hop, route})
	return ConnectionTarget{Fingerprint: fingerprint, Route: route, Hops: hops, CredentialDigest: hop.Credential}, err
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

// ConnectionTrustSubject is an asset or a model profile as it is stored now.
type ConnectionTrustSubject struct {
	OwnerID     string
	SubjectID   string
	Fingerprint string
	// Former holds the same target in the forms of earlier fingerprint versions; there are none yet.
	Former []string
}

// ConnectionTrustTakeOver runs once per kind and fingerprint version. An installation from before the records existed
// takes over every subject it has, so nothing changes for its user; a new installation has none and starts empty. When
// only the version changed, a record is renewed if its old form still matches the subject; a subject that changed in the
// meantime, or has no record, goes on waiting for a person. It has to run before sync or an import can add a subject.
// After an error nothing is written, and the next start tries again.
func (s *Store) ConnectionTrustTakeOver(ctx context.Context, kind string, subjects func(context.Context) ([]ConnectionTrustSubject, error)) error {
	key := connectionTrustSettingPrefix + kind
	version, found, err := s.SettingGet(ctx, key)
	if err != nil || version == connectionTrustVersion {
		return err
	}
	present, err := subjects(ctx)
	if err != nil {
		return err
	}
	table := s.q.ConnectionTrust
	recorded := map[[2]string]string{}
	if found {
		existing, err := table.WithContext(ctx).Where(table.Kind.Eq(kind)).Find()
		if err != nil {
			return dbError(err)
		}
		for _, row := range existing {
			recorded[[2]string{row.OwnerID, row.SubjectID}] = row.Fingerprint
		}
	}
	now := ids.NowMS()
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, subject := range present {
			if found && !slices.Contains(subject.Former, recorded[[2]string{subject.OwnerID, subject.SubjectID}]) {
				continue
			}
			row := ConnectionTrust{OwnerID: subject.OwnerID, Kind: kind, SubjectID: subject.SubjectID, Fingerprint: subject.Fingerprint, UpdatedAt: now}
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

// ConnectionTrustAssets lists every live asset of every owner with its present fingerprint, for the take-over. One that
// cannot be described cannot connect either; it is left out, and a person has to repair and connect it.
func (s *Store) ConnectionTrustAssets(ctx context.Context) ([]ConnectionTrustSubject, error) {
	assets, err := s.AssetList(ctx, false)
	if err != nil {
		return nil, err
	}
	subjects := make([]ConnectionTrustSubject, 0, len(assets))
	for _, asset := range assets {
		var target ConnectionTarget
		resolved, err := s.ResolveAsset(ctx, asset)
		if err == nil {
			target, err = s.ConnectionTargetOf(ctx, resolved)
		}
		if databaseFailed(err) {
			return nil, err
		}
		if err != nil {
			slog.Warn("an asset was not taken over; connect to it once by hand before unattended work needs it", "asset", asset.ID, "error", err)
			continue
		}
		subjects = append(subjects, ConnectionTrustSubject{OwnerID: asset.OwnerID, SubjectID: asset.ID, Fingerprint: target.Fingerprint})
	}
	return subjects, nil
}

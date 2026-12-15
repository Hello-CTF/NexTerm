package tools

import (
	"context"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrAssetConflict marks an asset write whose expected version no longer matches
// the stored asset: it changed after the model last read it.
var ErrAssetConflict = msg.New("The asset was modified (version mismatch); read it again with asset_get and retry")

// Asset kinds the console may create. Local and device rows are never created
// by the assistant.
var assetCreateKinds = []string{"ssh", "telnet", "winrm", "rdp", "vnc"}

// Terminal modes an asset can carry.
var assetTerminalModes = []string{"auto", "durable", "regular"}

// AssetDetail is the model-visible view of one asset. It never carries secret
// material: credentials are reported only as set or not set.
type AssetDetail struct {
	ID           string
	Kind         string
	Name         string
	Host         string
	Port         int
	Username     string
	Tags         []string
	TerminalMode string
	Encoding     string
	AuthKind     string
	// CredentialSet reports a vault credential reference, an inline password or
	// a key path: whether the asset has credentials, never their values.
	CredentialSet bool
	Builtin       bool
	// Version is the compare-and-swap token (the stored update time).
	Version int64
}

// AssetFields are the asset fields the assistant may write. A nil field is left
// untouched on update and unset on create.
type AssetFields struct {
	Kind         *string
	Name         *string
	Host         *string
	Port         *int
	Username     *string
	Tags         *[]string
	TerminalMode *string
	Encoding     *string
	// CredentialRef names an existing vault credential by id. Secret values never
	// pass through the model.
	CredentialRef   *string
	ClearCredential bool
}

// AssetAdmin is the owner-scoped asset store behind asset_get, asset_create and
// asset_update.
type AssetAdmin interface {
	Get(ctx context.Context, assetID string) (AssetDetail, error)
	Create(ctx context.Context, fields AssetFields) (AssetDetail, error)
	// Update applies the fields only when the stored version still equals
	// expectedVersion, otherwise it returns ErrAssetConflict.
	Update(ctx context.Context, assetID string, expectedVersion int64, fields AssetFields) (AssetDetail, error)
	// CredentialExists reports whether the owner has a vault credential with the id.
	CredentialExists(ctx context.Context, credentialID string) (bool, error)
}

func (r *Registry) assetAdmin(scope Scope) (AssetAdmin, error) {
	if !scope.Console() {
		return nil, msg.New("Asset management tools are available only in the AI console")
	}
	if r.deps.Assets == nil {
		return nil, msg.New("The asset service is not configured")
	}
	return r.deps.Assets, nil
}

func assetToolName(name string) bool {
	return name == "asset_get" || name == "asset_create" || name == "asset_update"
}

func (r *Registry) assetGet(ctx context.Context, scope Scope, raw []byte) Output {
	var args AssetGetArgs
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	admin, err := r.assetAdmin(scope)
	if err != nil {
		return Fail(err)
	}
	if strings.TrimSpace(args.AssetID) == "" {
		return Fail(invalid("%s", msg.T("asset_id is required")))
	}
	detail, err := admin.Get(ctx, args.AssetID)
	if err != nil {
		return Fail(err)
	}
	return OK(strings.Join(assetLines(detail), "\n"))
}

func (r *Registry) assetCreate(ctx context.Context, scope Scope, raw []byte) Output {
	var args AssetCreateArgs
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	admin, err := r.assetAdmin(scope)
	if err != nil {
		return Fail(err)
	}
	fields := args.fields()
	if err := validateAssetFields(ctx, admin, fields, true); err != nil {
		return Fail(err)
	}
	detail, err := admin.Create(ctx, fields)
	if err != nil {
		return Fail(err)
	}
	return Output{OK: true, Text: msg.Sprintf("Asset created\n%s", strings.Join(assetLines(detail), "\n"))}
}

func (r *Registry) assetUpdate(ctx context.Context, scope Scope, raw []byte) Output {
	var args AssetUpdateArgs
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	admin, err := r.assetAdmin(scope)
	if err != nil {
		return Fail(err)
	}
	if strings.TrimSpace(args.AssetID) == "" {
		return Fail(invalid("%s", msg.T("asset_id is required")))
	}
	fields := args.fields()
	if err := validateAssetFields(ctx, admin, fields, false); err != nil {
		return Fail(err)
	}
	detail, err := admin.Update(ctx, args.AssetID, args.ExpectedVersion, fields)
	if err != nil {
		return Fail(err)
	}
	return OK(msg.Sprintf("Asset updated\n%s", strings.Join(assetLines(detail), "\n")))
}

// prepareAssetWrite builds the confirmation preview of an asset write: a
// before/after rendering of the asset's fields, so the card shows exactly what
// changes. An update whose expected version is already stale fails here, before
// the user is asked.
func (r *Registry) prepareAssetWrite(ctx context.Context, scope Scope, call Call) (*Preview, error) {
	admin, err := r.assetAdmin(scope)
	if err != nil {
		return nil, err
	}
	switch call.Name {
	case "asset_create":
		var args AssetCreateArgs
		if err := decode(call.Args, &args); err != nil {
			return nil, err
		}
		fields := args.fields()
		if err := validateAssetFields(ctx, admin, fields, true); err != nil {
			return nil, err
		}
		after := applyAssetFields(AssetDetail{}, fields)
		return &Preview{Path: msg.Sprintf("New asset %s", *fields.Name), Before: "", After: strings.Join(assetDiffLines(after, fields), "\n"), Kind: "asset"}, nil
	default:
		var args AssetUpdateArgs
		if err := decode(call.Args, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.AssetID) == "" {
			return nil, invalid("%s", msg.T("asset_id is required"))
		}
		fields := args.fields()
		if fields.isEmpty() {
			return nil, invalid("%s", msg.T("No fields to modify"))
		}
		if err := validateAssetFields(ctx, admin, fields, false); err != nil {
			return nil, err
		}
		before, err := admin.Get(ctx, args.AssetID)
		if err != nil {
			return nil, err
		}
		if before.Builtin {
			return nil, msg.New("Built-in assets cannot be modified through the assistant")
		}
		if before.Version != args.ExpectedVersion {
			return nil, ErrAssetConflict
		}
		after := applyAssetFields(before, fields)
		return &Preview{
			Path:   msg.Sprintf("Asset %s (asset_id=%s)", before.Name, before.ID),
			Before: strings.Join(assetDiffLines(before, AssetFields{}), "\n"),
			After:  strings.Join(assetDiffLines(after, fields), "\n"),
			Kind:   "asset",
		}, nil
	}
}

func (f AssetFields) isEmpty() bool {
	return f.Kind == nil && f.Name == nil && f.Host == nil && f.Port == nil && f.Username == nil && f.Tags == nil &&
		f.TerminalMode == nil && f.Encoding == nil && f.CredentialRef == nil && !f.ClearCredential
}

func applyAssetFields(base AssetDetail, fields AssetFields) AssetDetail {
	if fields.Kind != nil {
		base.Kind = *fields.Kind
	}
	if fields.Name != nil {
		base.Name = strings.TrimSpace(*fields.Name)
	}
	if fields.Host != nil {
		base.Host = strings.TrimSpace(*fields.Host)
	}
	if fields.Port != nil {
		base.Port = *fields.Port
	}
	if fields.Username != nil {
		base.Username = strings.TrimSpace(*fields.Username)
	}
	if fields.Tags != nil {
		base.Tags = normalizeTags(*fields.Tags)
	}
	if fields.TerminalMode != nil {
		base.TerminalMode = *fields.TerminalMode
	}
	if fields.Encoding != nil {
		base.Encoding = *fields.Encoding
	}
	if fields.ClearCredential {
		base.CredentialSet = false
	}
	if fields.CredentialRef != nil {
		base.CredentialSet = true
	}
	return base
}

// assetLines renders the model-visible fields of an asset. Credentials appear
// only as set or not set.
func assetLines(detail AssetDetail) []string {
	host := detail.Host
	if detail.Port > 0 {
		host = fmt.Sprintf("%s:%d", detail.Host, detail.Port)
	}
	lines := []string{
		"asset_id: " + detail.ID,
		"name: " + detail.Name,
		"kind: " + detail.Kind,
		"host: " + host,
		"username: " + detail.Username,
		"tags: " + strings.Join(detail.Tags, ", "),
		"terminal_mode: " + nonEmpty(detail.TerminalMode, "auto"),
		"encoding: " + detail.Encoding,
		"auth_kind: " + detail.AuthKind,
		"credential: " + setOrNot(detail.CredentialSet),
	}
	if detail.Builtin {
		lines = append(lines, "builtin: true")
	}
	if detail.Version != 0 {
		lines = append(lines, fmt.Sprintf("version: %d", detail.Version))
	}
	return lines
}

// assetDiffLines renders the fields compared on a confirmation card. A changed
// credential reference shows its id in the after column only; the stored
// credential is never read.
func assetDiffLines(after AssetDetail, fields AssetFields) []string {
	host := func(detail AssetDetail) string {
		if detail.Port > 0 {
			return fmt.Sprintf("%s:%d", detail.Host, detail.Port)
		}
		return detail.Host
	}
	credential := setOrNot(after.CredentialSet)
	if fields.CredentialRef != nil {
		credential = "set (vault credential " + *fields.CredentialRef + ")"
	}
	return []string{
		"name: " + after.Name,
		"kind: " + after.Kind,
		"host: " + host(after),
		"username: " + after.Username,
		"tags: " + strings.Join(after.Tags, ", "),
		"terminal_mode: " + nonEmpty(after.TerminalMode, "auto"),
		"encoding: " + after.Encoding,
		"credential: " + credential,
	}
}

func setOrNot(set bool) string {
	if set {
		return "set"
	}
	return "not set"
}

func normalizeTags(tags []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		key := strings.ToLower(tag)
		if tag == "" || seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, tag)
	}
	return result
}

func hasControl(value string) bool {
	return strings.IndexFunc(value, unicode.IsControl) >= 0
}

// validateAssetFields checks the writable fields before any confirmation or
// write. The credential reference must name an existing vault credential owned
// by the caller: the model never supplies secret values.
func validateAssetFields(ctx context.Context, admin AssetAdmin, fields AssetFields, create bool) error {
	text := func(label string, value *string, max int, required bool) error {
		if value == nil {
			if required {
				return invalid(msg.T("Missing %s"), label)
			}
			return nil
		}
		trimmed := strings.TrimSpace(*value)
		if trimmed == "" && required {
			return invalid(msg.T("%s is required"), label)
		}
		if utf8.RuneCountInString(trimmed) > max || hasControl(trimmed) {
			return invalid(msg.T("%s is too long or contains control characters"), label)
		}
		return nil
	}
	if create {
		if fields.Kind == nil || !slices.Contains(assetCreateKinds, *fields.Kind) {
			return invalid(msg.T("kind must be one of %s"), strings.Join(assetCreateKinds, ", "))
		}
	} else if fields.Kind != nil {
		return invalid("%s", msg.T("The asset type cannot be changed through asset_update"))
	}
	if err := text("name", fields.Name, 128, create); err != nil {
		return err
	}
	if err := text("host", fields.Host, 253, false); err != nil {
		return err
	}
	if fields.Host != nil && strings.ContainsAny(*fields.Host, " \t") {
		return invalid("%s", msg.T("host cannot contain whitespace"))
	}
	if err := text("username", fields.Username, 128, false); err != nil {
		return err
	}
	if fields.Port != nil && (*fields.Port < 1 || *fields.Port > 65535) {
		return invalid("%s", msg.T("port must be between 1 and 65535"))
	}
	if fields.Tags != nil {
		if len(*fields.Tags) > 32 {
			return invalid("%s", msg.T("At most 32 tags"))
		}
		for _, tag := range *fields.Tags {
			trimmed := strings.TrimSpace(tag)
			if trimmed == "" || utf8.RuneCountInString(trimmed) > 64 || hasControl(trimmed) || strings.Contains(trimmed, ",") {
				return invalid(msg.T("tag %q is invalid: it cannot be empty, contain a comma or control characters, or exceed 64 characters"), tag)
			}
		}
	}
	if fields.TerminalMode != nil && !slices.Contains(assetTerminalModes, *fields.TerminalMode) {
		return invalid(msg.T("terminal_mode must be one of %s"), strings.Join(assetTerminalModes, ", "))
	}
	if err := text("encoding", fields.Encoding, 32, false); err != nil {
		return err
	}
	if fields.CredentialRef != nil && fields.ClearCredential {
		return invalid("%s", msg.T("credential_ref and clear_credential cannot be used together"))
	}
	if fields.CredentialRef != nil {
		ref := *fields.CredentialRef
		if strings.TrimSpace(ref) == "" || strings.TrimSpace(ref) != ref || utf8.RuneCountInString(ref) > 191 || hasControl(ref) {
			return invalid("%s", msg.T("credential_ref must be the id of an existing vault credential"))
		}
		exists, err := admin.CredentialExists(ctx, ref)
		if err != nil {
			return err
		}
		if !exists {
			return invalid("%s", msg.T("credential_ref is not a credential in your vault; keys and passwords cannot be passed through the conversation, so create the credential in the vault first"))
		}
	}
	return nil
}

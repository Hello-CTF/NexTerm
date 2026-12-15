package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// Option keys the assistant may read and write. Every other asset option
// (inline passwords, proxy and startup commands, environment) is neither shown
// nor changed by the assistant, but is preserved on update.
const (
	assetOptionTerminalMode = "terminalMode"
	assetOptionEncoding     = "encoding"
)

type storeAssetAdmin struct {
	storage *store.Store
	changed func(context.Context)
}

// NewStoreAssetAdmin backs the asset tools with the owner-scoped asset store.
// changed, when set, runs after every successful write so clients refresh
// their inventory.
func NewStoreAssetAdmin(storage *store.Store, changed func(context.Context)) AssetAdmin {
	return &storeAssetAdmin{storage: storage, changed: changed}
}

func (a *storeAssetAdmin) Get(ctx context.Context, assetID string) (AssetDetail, error) {
	row, err := a.storage.AssetGetLive(ctx, assetID)
	if err != nil {
		return AssetDetail{}, err
	}
	if row.Kind == store.AssetKindDevice {
		return AssetDetail{}, msg.New("The device record is not an editable asset")
	}
	return assetDetailFromRow(row), nil
}

func assetDetailFromRow(row store.AssetRow) AssetDetail {
	options := assetOptions(row.OptionsJSON)
	text := func(key string) string {
		value, _ := options[key].(string)
		return value
	}
	detail := AssetDetail{
		ID: row.ID, Kind: row.Kind, Name: row.Name, Tags: normalizeTags(store.AssetTagValues(row.Tags)),
		TerminalMode: text(assetOptionTerminalMode), Encoding: text(assetOptionEncoding),
		Builtin: row.Builtin, Version: row.UpdatedAt,
	}
	if row.Host != nil {
		detail.Host = *row.Host
	}
	if row.Port != nil {
		detail.Port = int(*row.Port)
	}
	if row.Username != nil {
		detail.Username = *row.Username
	}
	if row.AuthKind != nil {
		detail.AuthKind = *row.AuthKind
	}
	detail.CredentialSet = row.CredID != nil && *row.CredID != "" ||
		row.KeyPath != nil && strings.TrimSpace(*row.KeyPath) != "" || text("password") != ""
	return detail
}

func assetOptions(raw string) map[string]any {
	options := map[string]any{}
	if err := json.Unmarshal(store.ParseJSONOr(raw), &options); err != nil || options == nil {
		return map[string]any{}
	}
	return options
}

func (a *storeAssetAdmin) CredentialExists(ctx context.Context, credentialID string) (bool, error) {
	_, err := a.storage.CredentialGetRow(ctx, credentialID)
	if err == nil {
		return true, nil
	}
	var appErr *ipc.Error
	if errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound {
		return false, nil
	}
	return false, err
}

func (a *storeAssetAdmin) Create(ctx context.Context, fields AssetFields) (AssetDetail, error) {
	if fields.Kind == nil || fields.Name == nil {
		return AssetDetail{}, invalid("%s", msg.T("kind or name is missing"))
	}
	options := map[string]any{}
	setAssetOptions(options, fields)
	encoded, err := json.Marshal(options)
	if err != nil {
		return AssetDetail{}, err
	}
	sort, err := a.storage.AssetTopSort(ctx, nil)
	if err != nil {
		return AssetDetail{}, err
	}
	input := store.AssetInput{Kind: *fields.Kind, Name: strings.TrimSpace(*fields.Name), OptionsJSON: string(encoded), Sort: sort}
	if fields.Host != nil {
		host := strings.TrimSpace(*fields.Host)
		input.Host = &host
	}
	if fields.Port != nil {
		port := int32(*fields.Port)
		input.Port = &port
	}
	if fields.Username != nil {
		username := strings.TrimSpace(*fields.Username)
		input.Username = &username
	}
	if fields.Tags != nil {
		input.Tags = strings.Join(normalizeTags(*fields.Tags), ", ")
	}
	if fields.CredentialRef != nil {
		ref := *fields.CredentialRef
		input.CredID = &ref
	}
	row, err := a.storage.AssetCreate(ctx, input)
	if err != nil {
		return AssetDetail{}, err
	}
	a.notify(ctx)
	return assetDetailFromRow(row), nil
}

func (a *storeAssetAdmin) Update(ctx context.Context, assetID string, expectedVersion int64, fields AssetFields) (AssetDetail, error) {
	current, err := a.storage.AssetGetLive(ctx, assetID)
	if err != nil {
		return AssetDetail{}, err
	}
	if current.Kind == store.AssetKindDevice || current.Builtin {
		return AssetDetail{}, msg.New("Device records and built-in assets cannot be modified through the assistant")
	}
	if current.UpdatedAt != expectedVersion {
		return AssetDetail{}, ErrAssetConflict
	}
	patch := store.AssetPatch{}
	if fields.Name != nil {
		name := strings.TrimSpace(*fields.Name)
		patch.Name = &name
	}
	if fields.Host != nil {
		patch.Host = store.Value(strings.TrimSpace(*fields.Host))
	}
	if fields.Port != nil {
		patch.Port = store.Value(int32(*fields.Port))
	}
	if fields.Username != nil {
		patch.Username = store.Value(strings.TrimSpace(*fields.Username))
	}
	if fields.Tags != nil {
		tags := strings.Join(normalizeTags(*fields.Tags), ", ")
		patch.Tags = &tags
	}
	switch {
	case fields.CredentialRef != nil:
		patch.CredID = store.Value(*fields.CredentialRef)
	case fields.ClearCredential:
		patch.CredID = store.Null[string]()
	}
	if fields.TerminalMode != nil || fields.Encoding != nil {
		// The options blob is replaced as a whole, so merge into the stored one
		// to keep every option the assistant does not manage.
		options := assetOptions(current.OptionsJSON)
		setAssetOptions(options, fields)
		encoded, err := json.Marshal(options)
		if err != nil {
			return AssetDetail{}, err
		}
		text := string(encoded)
		patch.OptionsJSON = &text
	}
	row, err := a.storage.AssetUpdateCAS(ctx, a.storage.GORM(), assetID, expectedVersion, patch)
	if err != nil {
		if errors.Is(err, store.ErrWriteConflict) {
			return AssetDetail{}, ErrAssetConflict
		}
		return AssetDetail{}, msg.Errorf("Failed to update asset: %w", err)
	}
	a.notify(ctx)
	return assetDetailFromRow(row), nil
}

func setAssetOptions(options map[string]any, fields AssetFields) {
	if fields.TerminalMode != nil {
		options[assetOptionTerminalMode] = *fields.TerminalMode
	}
	if fields.Encoding != nil {
		if strings.TrimSpace(*fields.Encoding) == "" {
			delete(options, assetOptionEncoding)
		} else {
			options[assetOptionEncoding] = strings.TrimSpace(*fields.Encoding)
		}
	}
}

func (a *storeAssetAdmin) notify(ctx context.Context) {
	if a.changed != nil {
		a.changed(ctx)
	}
}

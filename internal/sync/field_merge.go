package sync

import (
	"bytes"
	"cmp"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

// mergeUnits holds the units of an object by name, each in a form that compares equal for equal content. An empty unit
// is left out. Every member of an object belongs to a unit, apart from its id, its kind and its times.
type mergeUnits map[string]string

const (
	unitConnection = "connection"
	unitStart      = "start"
	unitName       = "name"
	unitNote       = "note"
	unitGroup      = "group"
	unitSort       = "sort"
	unitDefaults   = "defaults"
	unitOption     = "option:"
	unitTag        = "tag:"
)

// optionUnits are the asset options outside the connection. The connection is one unit, and every option that is not
// listed here belongs to it, a new one included: no merge may send a credential to an address, or carry a switch that
// lowers the checks to a host, that no user put together.
var optionUnits = map[string]string{
	"startupCommand": unitStart, "initialCommand": unitStart, "shell": unitStart, "shellArgs": unitStart,
	"cwd": unitStart, "env": unitStart, "envText": unitStart,

	"icon": unitOption + "icon", "encoding": unitOption + "encoding", "localEcho": unitOption + "localEcho",
	"sendCrlf": unitOption + "sendCrlf", "commandAsCtrl": unitOption + "commandAsCtrl", "h264": unitOption + "h264",
	"clipboard": unitOption + "clipboard", "clipboardAutoSync": unitOption + "clipboardAutoSync",
	"viewOnly": unitOption + "viewOnly", "terminalMode": unitOption + "terminalMode", "namespace": unitOption + "namespace",
	"width": unitOption + "resolution", "height": unitOption + "resolution",
	"wakeMac": unitOption + "wake", "wakeBroadcast": unitOption + "wake", "wakePort": unitOption + "wake",
	store.AssetOptionFileChannel:           unitOption + "files",
	store.AssetOptionPasteUploadDir:        unitOption + "files",
	store.AssetOptionPasteTerminalDir:      unitOption + "files",
	store.AssetOptionPasteNoRandomDir:      unitOption + "files",
	store.AssetOptionBackupBeforeOverwrite: unitOption + "files",
}

func optionUnit(key string) string { return cmp.Or(optionUnits[key], unitConnection) }

func mergedKind(kind string) bool {
	return kind == KindGroup || kind == KindAsset
}

func farFuture(revision int64) bool {
	return revision > time.Now().Add(remoteClockTolerance).UnixMilli()
}

// mergedObject is a decoded object of a merged kind.
type mergedObject struct {
	units   mergeUnits
	group   groupObject
	asset   assetObject
	options map[string]json.RawMessage
}

// decodeMerged reads an object of a merged kind. It refuses one with content that this build does not know: a merge
// would drop that content and send the rest as the newest version.
func decodeMerged(kind string, plaintext []byte) (object mergedObject, ok bool) {
	var target any
	switch kind {
	case KindGroup:
		target = &object.group
	case KindAsset:
		target = &object.asset
	default:
		return object, false
	}
	if json.Unmarshal(plaintext, target) != nil || !sameJSON(plaintext, target) {
		return object, false
	}
	switch kind {
	case KindGroup:
		object.units = groupUnits(object.group)
	case KindAsset:
		if object.asset.DeletedAt != nil || !decodeOptions(object.asset.OptionsJSON, &object.options) {
			return object, false
		}
		if _, managed := object.options["inventory"]; managed {
			return object, false // its source owns the fields
		}
		object.units = assetUnits(object.asset, object.options)
	}
	return object, true
}

func decodeOptions(raw string, options *map[string]json.RawMessage) bool {
	return strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), options) == nil
}

func sameJSON(plaintext []byte, decoded any) bool {
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return false
	}
	if bytes.Equal(encoded, plaintext) {
		return true
	}
	var left, right any
	return json.Unmarshal(plaintext, &left) == nil && json.Unmarshal(encoded, &right) == nil && reflect.DeepEqual(left, right)
}

func canonicalJSON(values ...any) string {
	encoded, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func makeUnits(pairs ...string) mergeUnits {
	units := mergeUnits{}
	for index := 0; index < len(pairs); index += 2 {
		if pairs[index+1] != "" {
			units[pairs[index]] = pairs[index+1]
		}
	}
	return units
}

func groupUnits(group groupObject) mergeUnits {
	group = normalizeGroupDefaults(group)
	defaults := ""
	if group.hasDefaults() {
		defaults = canonicalJSON(group.DefaultUsername, group.DefaultAuthKind, group.DefaultKeyPath, group.DefaultCredID, group.DefaultJumpAssetID)
	}
	return makeUnits(unitName, strings.TrimSpace(group.Name), unitGroup, text(group.ParentID),
		unitSort, strconv.FormatInt(group.Sort, 10), unitDefaults, defaults)
}

func assetUnits(asset assetObject, options map[string]json.RawMessage) mergeUnits {
	members := map[string]map[string]any{unitConnection: {}}
	for key, raw := range options {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&value) != nil || value == nil {
			continue
		}
		unit := optionUnit(key)
		if members[unit] == nil {
			members[unit] = map[string]any{}
		}
		members[unit][key] = value
	}
	port := ""
	if asset.Port != nil {
		port = strconv.Itoa(int(*asset.Port))
	}
	units := makeUnits(unitName, strings.TrimSpace(asset.Name), unitNote, asset.Note, unitGroup, text(asset.GroupID),
		unitSort, strconv.FormatInt(asset.Sort, 10))
	for unit, values := range members {
		if unit == unitConnection {
			units[unit] = canonicalJSON(text(asset.Host), port, text(asset.Username), text(asset.AuthKind), text(asset.KeyPath), text(asset.CredID), values)
		} else {
			units[unit] = canonicalJSON(values)
		}
	}
	for _, tag := range store.AssetTagValues(store.NormalizeAssetTags(asset.Tags)) {
		units[unitTag+strings.ToLower(tag)] = tag
	}
	return units
}

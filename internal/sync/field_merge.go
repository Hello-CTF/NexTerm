package sync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// An object that was edited here and on another device is merged instead of replaced as a whole: a unit that only one
// side changed since the base keeps that change, and a unit that both changed keeps the newer one. The device that syncs
// second holds both versions and sends the result as an ordinary object, so the server and older devices need nothing.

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

// sides tells for each unit that differs which version the merge takes.
type sides struct {
	remote map[string]bool
	// lost names the units in which a change was given up for a newer one.
	lost []string
	// newer tells that the remote version is the newer one.
	newer bool
}

func (k *mergeKey) compare(base mergeBase, objectID string, local, remote mergeUnits, remoteNewer bool) sides {
	result := sides{remote: map[string]bool{}, newer: remoteNewer}
	for _, units := range []mergeUnits{local, remote} {
		for name := range units {
			if _, done := result.remote[name]; done || local[name] == remote[name] {
				continue
			}
			here, there := k.changed(base, objectID, name, local[name]), k.changed(base, objectID, name, remote[name])
			result.remote[name] = there && (!here || remoteNewer)
			if here && there {
				result.lost = append(result.lost, name)
			}
		}
	}
	slices.Sort(result.lost)
	return result
}

// takesRemote reports the side of a unit; one that is equal on both sides comes from the newer version.
func (s sides) takesRemote(name string) bool {
	if remote, differs := s.remote[name]; differs {
		return remote
	}
	return s.newer
}

// all reports whether every unit that differs comes from one side.
func (s sides) all(remote bool) bool {
	for _, side := range s.remote {
		if side != remote {
			return false
		}
	}
	return true
}

func pick[T any](remote bool, theirs, ours T) T {
	if remote {
		return theirs
	}
	return ours
}

func mergeGroups(local, remote groupObject, s sides) groupObject {
	merged := pick(s.newer, remote, local)
	merged.Name = pick(s.takesRemote(unitName), remote, local).Name
	merged.ParentID = pick(s.takesRemote(unitGroup), remote, local).ParentID
	merged.Sort = pick(s.takesRemote(unitSort), remote, local).Sort
	defaults := pick(s.takesRemote(unitDefaults), remote, local)
	merged.DefaultUsername, merged.DefaultAuthKind, merged.DefaultKeyPath = defaults.DefaultUsername, defaults.DefaultAuthKind, defaults.DefaultKeyPath
	merged.DefaultCredID, merged.DefaultJumpAssetID = defaults.DefaultCredID, defaults.DefaultJumpAssetID
	return merged
}

// keepInheritedTogether ties the group to the connection of a host that signs in with the defaults of its group: a new
// address from one side in a new group from the other would send the credential of that group to an address that nobody
// put into it.
func keepInheritedTogether(local, remote assetObject, s sides) sides {
	connection, moved := s.remote[unitConnection]
	group, movedGroup := s.remote[unitGroup]
	taken := pick(connection, remote, local)
	if !moved || !movedGroup || connection == group || !store.KindInheritsAuth(taken.Kind) || strings.TrimSpace(text(taken.AuthKind)) != "" {
		return s
	}
	dropped := pick(connection == s.newer, unitGroup, unitConnection)
	s.remote[unitConnection], s.remote[unitGroup] = s.newer, s.newer
	if !slices.Contains(s.lost, dropped) {
		s.lost = append(s.lost, dropped)
	}
	return s
}

func mergeAssets(local, remote mergedObject, s sides) (assetObject, error) {
	merged := pick(s.newer, remote.asset, local.asset)
	merged.Name = pick(s.takesRemote(unitName), remote, local).asset.Name
	merged.Note = pick(s.takesRemote(unitNote), remote, local).asset.Note
	merged.GroupID = pick(s.takesRemote(unitGroup), remote, local).asset.GroupID
	merged.Sort = pick(s.takesRemote(unitSort), remote, local).asset.Sort
	connection := pick(s.takesRemote(unitConnection), remote, local).asset
	merged.Host, merged.Port, merged.Username = connection.Host, connection.Port, connection.Username
	merged.AuthKind, merged.KeyPath, merged.CredID = connection.AuthKind, connection.KeyPath, connection.CredID

	options := map[string]json.RawMessage{}
	for _, side := range []bool{true, false} {
		for key, value := range pick(side, remote, local).options {
			if s.takesRemote(optionUnit(key)) == side {
				options[key] = value
			}
		}
	}
	// The text is only written anew when it is neither the one nor the other.
	switch {
	case reflect.DeepEqual(options, orEmpty(remote.options)):
		merged.OptionsJSON = remote.asset.OptionsJSON
	case reflect.DeepEqual(options, orEmpty(local.options)):
		merged.OptionsJSON = local.asset.OptionsJSON
	default:
		encoded, err := marshalObject(options)
		if err != nil {
			return merged, err
		}
		merged.OptionsJSON = string(encoded)
	}

	// The order of the newer version, then what only the other one has.
	tags := []string{}
	for _, side := range []bool{s.newer, !s.newer} {
		for _, tag := range store.AssetTagValues(pick(side, remote, local).asset.Tags) {
			name := unitTag + strings.ToLower(tag)
			if units := pick(s.takesRemote(name), remote, local).units; units[name] != "" {
				tags = append(tags, units[name])
			}
		}
	}
	merged.Tags = store.NormalizeAssetTags(strings.Join(tags, ","))
	return merged, nil
}

func orEmpty(options map[string]json.RawMessage) map[string]json.RawMessage {
	if options == nil {
		return map[string]json.RawMessage{}
	}
	return options
}

// remoteMerge is the outcome for a pulled object that also changed here.
type remoteMerge struct {
	// plaintext is the merged version, and from the local one it was made of; without it the ordinary rules decide.
	plaintext, from []byte
	// kept tells that the local version stays and is sent.
	kept bool
	// revision is the time that the local version had before the merge.
	revision int64
	name     string
	lost     []string
	newer    bool
}

type mergedFromKey struct{}

// remoteTakes decides whether a pulled version replaces the local one. A merged version holds the changes of both, so it
// lands on exactly the local version it was made of.
func remoteTakes(ctx context.Context, remoteRevision, localRevision int64, remote, local []byte) bool {
	if from, merged := ctx.Value(mergedFromKey{}).([]byte); merged {
		return bytes.Equal(from, local)
	}
	return remoteWins(remoteRevision, localRevision, remote, local)
}

// mergeRemote merges a pulled object with the local one. nil means that the ordinary rules decide: the object did not
// change here, there is no valid base, or the pulled version is not newer than the base, like an old copy sent again.
func (e *Engine) mergeRemote(ctx context.Context, userID, objectID, kind string, plaintext []byte, report *SyncReport) (*remoteMerge, error) {
	if !mergedKind(kind) || farFuture(localRevision(kind, plaintext)) {
		return nil, nil
	}
	key := e.loadMergeKey(ctx)
	if key == nil {
		return nil, nil
	}
	remote, ok := decodeMerged(kind, plaintext)
	if !ok {
		return nil, nil
	}
	localPlaintext, err := e.localMerged(ctx, kind, objectID)
	if err != nil || localPlaintext == nil {
		return nil, err
	}
	local, ok := decodeMerged(kind, localPlaintext)
	if !ok || farFuture(localRevision(kind, localPlaintext)) || local.asset.Kind != remote.asset.Kind || maps.Equal(local.units, remote.units) {
		return nil, nil
	}
	base, ok, err := e.mergeBaseRow(ctx, key, userID, objectID)
	if err != nil || !ok || localRevision(kind, plaintext) <= base.revision {
		return nil, err
	}
	here, there := localRevision(kind, localPlaintext), localRevision(kind, plaintext)
	chosen := key.compare(base, objectID, local.units, remote.units, remoteWins(there, here, plaintext, localPlaintext))
	if kind == KindAsset {
		chosen = keepInheritedTogether(local.asset, remote.asset, chosen)
	}
	result := &remoteMerge{revision: here, lost: chosen.lost, newer: chosen.newer}
	var merged any
	switch kind {
	case KindGroup:
		group := mergeGroups(local.group, remote.group, chosen)
		result.name, group.UpdatedAt = group.Name, max(here, there)+1
		merged = group
	case KindAsset:
		asset, err := mergeAssets(local, remote, chosen)
		if err != nil {
			return nil, err
		}
		result.name, asset.UpdatedAt = asset.Name, max(here, there)+1
		merged = asset
	}
	if chosen.all(chosen.newer) {
		return result, nil // the newer version has everything
	}
	if result.plaintext, err = marshalObject(merged); err != nil {
		return nil, err
	}
	result.from = localPlaintext
	return result, nil
}

// localMerged returns the local form of a group or host, or nil when it is not here.
func (e *Engine) localMerged(ctx context.Context, kind, objectID string) ([]byte, error) {
	var object any
	var err error
	switch kind {
	case KindGroup:
		var row store.AssetGroupRow
		row, err = e.store.GroupGet(ctx, objectID)
		object = groupObjectFromRow(row)
	case KindAsset:
		var row store.AssetRow
		row, err = e.store.AssetGet(ctx, objectID)
		if err == nil && row.Builtin {
			return nil, nil
		}
		object = assetObjectFromRow(row)
	}
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return marshalObject(object)
}

// reportMerge names what was given up in a merge: the host, the part and the side whose change stays, never a value.
func (report *SyncReport) reportMerge(merge *remoteMerge) {
	seen := map[string]bool{}
	for _, unit := range merge.lost {
		part := unitLabel(unit)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		if merge.newer {
			report.notef(msg.T("%s was changed on two devices in the same part (%s). The newer change was kept. It was made on another device."), merge.name, part)
		} else {
			report.notef(msg.T("%s was changed on two devices in the same part (%s). The newer change was kept. It was made on this device."), merge.name, part)
		}
	}
}

// unitLabel is empty for a place in the list, which every move of a neighbor changes, and for the spelling of a tag.
func unitLabel(unit string) string {
	switch {
	case unit == unitConnection:
		return msg.T("the connection settings")
	case unit == unitStart:
		return msg.T("the start commands")
	case unit == unitName:
		return msg.T("the name")
	case unit == unitNote:
		return msg.T("the note")
	case unit == unitGroup:
		return msg.T("the group")
	case unit == unitDefaults:
		return msg.T("the connection defaults")
	case strings.HasPrefix(unit, unitOption):
		return msg.T("the display and file options")
	}
	return ""
}

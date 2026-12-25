package sync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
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
	unitCommands   = "commands"
	unitOption     = "option:"
	unitTag        = "tag:"
	unitEntry      = "entry:"
	unitPreset     = "preset:"

	keywordHighlightsKey     = "terminal.keywordHighlights"
	terminalCustomSchemesKey = "appearance.terminalCustomSchemes"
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

func isMergedListKey(key string) bool {
	return key == quickCommandsKey || key == layoutTemplatesKey || key == keywordHighlightsKey || key == terminalCustomSchemesKey
}

func mergedTarget(kind, objectID string) bool {
	if kind == KindPreference {
		key, ok := strings.CutPrefix(objectID, preferenceObjectPrefix)
		return ok && isMergedListKey(key)
	}
	return mergedKind(kind)
}

func mergedKind(kind string) bool {
	return kind == KindGroup || kind == KindAsset || kind == KindSnippet || kind == KindSnippetSteps
}

func farFuture(revision int64) bool {
	return revision > time.Now().Add(remoteClockTolerance).UnixMilli()
}

type mergedListEntry struct {
	id  string
	raw json.RawMessage
}

type mergedList struct {
	presets []string
	entries []mergedListEntry
}

func (l mergedList) units() mergeUnits {
	units := mergeUnits{}
	for _, preset := range l.presets {
		units[unitPreset+preset] = preset
	}
	for _, entry := range l.entries {
		units[unitEntry+entry.id] = string(entry.raw)
	}
	return units
}

// mergedObject is a decoded object of a merged kind.
type mergedObject struct {
	units      mergeUnits
	group      groupObject
	asset      assetObject
	options    map[string]json.RawMessage
	snippet    snippetObject
	steps      snippetStepsObject
	preference preferenceObject
	list       mergedList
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
	case KindSnippet:
		target = &object.snippet
	case KindSnippetSteps:
		target = &object.steps
	case KindPreference:
		target = &object.preference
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
	case KindSnippet:
		object.units = makeUnits(unitName, strings.TrimSpace(object.snippet.Name), unitGroup, text(object.snippet.GroupID),
			unitSort, strconv.FormatInt(object.snippet.Sort, 10), unitCommands, object.snippet.Body)
	case KindSnippetSteps:
		object.units = makeUnits(unitCommands, canonicalJSON(object.steps.Description, object.steps.Steps))
	case KindPreference:
		key := object.preference.Key
		if !isMergedListKey(key) || object.preference.ID != preferenceObjectPrefix+key {
			return object, false
		}
		normalized, err := account.NormalizePreferenceValue(key, object.preference.Value)
		if err != nil || !sameJSON(object.preference.Value, json.RawMessage(normalized)) {
			return object, false
		}
		list, ok := decodeMergedList(key, []byte(normalized))
		if !ok {
			return object, false
		}
		object.list = list
		object.units = list.units()
	}
	return object, true
}

func decodeMergedList(key string, raw []byte) (mergedList, bool) {
	var list mergedList
	var items []json.RawMessage
	if key == keywordHighlightsKey {
		var settings struct {
			Presets []string          `json:"presets"`
			Rules   []json.RawMessage `json:"rules"`
		}
		if json.Unmarshal(raw, &settings) != nil {
			return list, false
		}
		list.presets = settings.Presets
		items = settings.Rules
	} else if json.Unmarshal(raw, &items) != nil {
		return list, false
	}
	seen := map[string]bool{}
	for _, item := range items {
		var compact bytes.Buffer
		if json.Compact(&compact, item) != nil {
			return list, false
		}
		var id string
		if key == quickCommandsKey {
			var cmd struct {
				Label string `json:"label"`
			}
			if json.Unmarshal(item, &cmd) != nil || cmd.Label == "" {
				return list, false
			}
			id = cmd.Label
			for number := 2; seen[id]; number++ {
				id = fmt.Sprintf("%s#%d", cmd.Label, number)
			}
		} else {
			var named struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(item, &named) != nil || named.ID == "" {
				return list, false
			}
			id = named.ID
		}
		if seen[id] {
			return list, false
		}
		seen[id] = true
		list.entries = append(list.entries, mergedListEntry{id: id, raw: compact.Bytes()})
	}
	return list, true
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

func mergeSnippets(local, remote snippetObject, s sides) snippetObject {
	merged := pick(s.newer, remote, local)
	merged.Name = pick(s.takesRemote(unitName), remote, local).Name
	merged.GroupID = pick(s.takesRemote(unitGroup), remote, local).GroupID
	merged.Sort = pick(s.takesRemote(unitSort), remote, local).Sort
	merged.Body = pick(s.takesRemote(unitCommands), remote, local).Body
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

// keepEditedOverRemoved ensures a list entry edited on one device stays when the other device removed it.
func keepEditedOverRemoved(local, remote mergeUnits, s sides) sides {
	kept := s.lost[:0]
	for _, name := range s.lost {
		if strings.HasPrefix(name, unitEntry) {
			if local[name] == "" && remote[name] != "" {
				s.remote[name] = true
				continue
			}
			if remote[name] == "" && local[name] != "" {
				s.remote[name] = false
				continue
			}
		}
		kept = append(kept, name)
	}
	s.lost = kept
	return s
}

func mergeListPreference(key string, local, remote mergedObject, s sides) (value json.RawMessage, fits bool, err error) {
	localByID := make(map[string]json.RawMessage, len(local.list.entries))
	for _, entry := range local.list.entries {
		localByID[entry.id] = entry.raw
	}
	remoteByID := make(map[string]json.RawMessage, len(remote.list.entries))
	for _, entry := range remote.list.entries {
		remoteByID[entry.id] = entry.raw
	}
	emitted := map[string]bool{}
	entries := make([]json.RawMessage, 0, len(local.list.entries)+len(remote.list.entries))
	for _, side := range []bool{s.newer, !s.newer} {
		for _, entry := range pick(side, remote.list.entries, local.list.entries) {
			if emitted[entry.id] {
				continue
			}
			emitted[entry.id] = true
			if chosen, ok := pick(s.takesRemote(unitEntry+entry.id), remoteByID, localByID)[entry.id]; ok {
				entries = append(entries, chosen)
			}
		}
	}
	var encoded []byte
	if key == keywordHighlightsKey {
		emittedPresets := map[string]bool{}
		presets := []string{}
		for _, side := range []bool{s.newer, !s.newer} {
			for _, preset := range pick(side, remote.list.presets, local.list.presets) {
				if emittedPresets[preset] {
					continue
				}
				emittedPresets[preset] = true
				unit := unitPreset + preset
				if pick(s.takesRemote(unit), remote.units, local.units)[unit] != "" {
					presets = append(presets, preset)
				}
			}
		}
		encoded, err = marshalObject(struct {
			Presets []string          `json:"presets"`
			Rules   []json.RawMessage `json:"rules"`
		}{Presets: presets, Rules: entries})
	} else {
		encoded, err = marshalObject(entries)
	}
	if err != nil {
		return nil, false, err
	}
	normalized, err := account.NormalizePreferenceValue(key, encoded)
	if err != nil {
		return nil, false, nil
	}
	return json.RawMessage(normalized), true, nil
}

func listPreferenceLabel(key string) string {
	switch key {
	case quickCommandsKey:
		return msg.T("quick commands")
	case layoutTemplatesKey:
		return msg.T("layout templates")
	case keywordHighlightsKey:
		return msg.T("keyword highlights")
	case terminalCustomSchemesKey:
		return msg.T("custom color schemes")
	}
	return key
}

// remoteMerge is the outcome for a pulled object that also changed here.
type remoteMerge struct {
	// plaintext is the merged version, and from the local one it was made of; without it the ordinary rules decide.
	plaintext, from []byte
	// kept tells that the local version stays and is sent.
	kept bool
	// listFull tells that merging a list preference exceeded its limit, so the newer version was kept.
	listFull bool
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
	if kind == KindTombstone {
		return e.mergeStepsMarker(ctx, userID, objectID, plaintext)
	}
	if !mergedTarget(kind, objectID) || farFuture(localRevision(kind, plaintext)) {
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
	if kind == KindSnippetSteps {
		return e.mergeSteps(ctx, key, userID, remote, plaintext, report)
	}
	localPlaintext, err := e.localMerged(ctx, userID, kind, objectID)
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
	if kind == KindPreference {
		chosen = keepEditedOverRemoved(local.units, remote.units, chosen)
	}
	result := &remoteMerge{revision: here, lost: chosen.lost, newer: chosen.newer}
	var merged any
	switch kind {
	case KindGroup:
		group := mergeGroups(local.group, remote.group, chosen)
		result.name, group.UpdatedAt = group.Name, max(here, there)+1
		merged = group
	case KindSnippet:
		snippet := mergeSnippets(local.snippet, remote.snippet, chosen)
		result.name, snippet.UpdatedAt = snippet.Name, max(here, there)+1
		merged = snippet
	case KindAsset:
		asset, err := mergeAssets(local, remote, chosen)
		if err != nil {
			return nil, err
		}
		result.name, asset.UpdatedAt = asset.Name, max(here, there)+1
		merged = asset
	case KindPreference:
		result.name = listPreferenceLabel(remote.preference.Key)
		if chosen.all(chosen.newer) {
			return result, nil
		}
		value, fits, err := mergeListPreference(remote.preference.Key, local, remote, chosen)
		if err != nil {
			return nil, err
		}
		if !fits {
			return &remoteMerge{revision: here, name: result.name, newer: chosen.newer, listFull: true}, nil
		}
		pref := pick(chosen.newer, remote.preference, local.preference)
		pref.Value, pref.UpdatedAt = value, max(here, there)+1
		merged = pref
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

// localMerged returns the local form of a group, host, snippet or list preference, or nil when it is not here.
func (e *Engine) localMerged(ctx context.Context, userID, kind, objectID string) ([]byte, error) {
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
	case KindSnippet:
		var row store.SnippetRow
		row, err = e.store.SnippetGet(ctx, objectID)
		object = snippetObjectFromRow(row)
	case KindPreference:
		if userID == "" {
			return nil, nil
		}
		prefKey, ok := strings.CutPrefix(objectID, preferenceObjectPrefix)
		if !ok || !isMergedListKey(prefKey) {
			return nil, nil
		}
		settingKey := account.PreferenceUserKeyPrefix(userID) + prefKey
		updatedAt, found, revErr := e.settingRevision(ctx, settingKey)
		if revErr != nil || !found {
			return nil, revErr
		}
		localValue, found, getErr := e.store.SettingGet(ctx, settingKey)
		if getErr != nil || !found {
			return nil, getErr
		}
		normalized, normErr := account.NormalizePreferenceValue(prefKey, json.RawMessage(localValue))
		if normErr != nil {
			return nil, nil
		}
		object = preferenceObject{ID: objectID, Key: prefKey, Value: json.RawMessage(normalized), UpdatedAt: updatedAt}
	}
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return marshalObject(object)
}

// mergeSteps decides about the steps of a snippet, which travel beside it with the time of the snippet: a rename alone
// gives them a new time, and the merge of the snippet has just done so here. They are compared after the snippet.
func (e *Engine) mergeSteps(ctx context.Context, key *mergeKey, userID string, remote mergedObject, plaintext []byte, report *SyncReport) (*remoteMerge, error) {
	steps := remote.steps
	if _, err := steps.validated(); err != nil {
		return nil, nil
	}
	row, err := e.store.SnippetGet(ctx, steps.SnippetID)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	object, multi, err := snippetStepsObjectFromRow(row)
	if err != nil {
		return nil, nil
	}
	if !multi {
		marker, found, err := e.syncTombstoneGet(ctx, steps.ID)
		if err != nil || !found || marker.Kind != KindSnippetSteps {
			return nil, err
		}
		base, ok, err := e.mergeBaseRow(ctx, key, userID, steps.ID)
		if err != nil || !ok || steps.UpdatedAt <= base.revision || key.changed(base, steps.ID, unitCommands, remote.units[unitCommands]) {
			return nil, err
		}
		// The steps were taken away here and did not change elsewhere.
		return &remoteMerge{kept: true}, e.syncTombstonePut(ctx, steps.ID, KindSnippetSteps, max(steps.UpdatedAt+1, row.UpdatedAt))
	}
	localPlaintext, err := marshalObject(object)
	if err != nil {
		return nil, err
	}
	local, ok := decodeMerged(KindSnippetSteps, localPlaintext)
	if !ok || local.units[unitCommands] == remote.units[unitCommands] {
		return nil, nil
	}
	base, ok, err := e.mergeBaseRow(ctx, key, userID, steps.ID)
	if err != nil || !ok || steps.UpdatedAt <= base.revision {
		return nil, err
	}
	here := key.changed(base, steps.ID, unitCommands, local.units[unitCommands])
	there := key.changed(base, steps.ID, unitCommands, remote.units[unitCommands])
	revision, known := report.mergedRevisions[row.ID]
	if !known {
		revision = row.UpdatedAt
	}
	result := &remoteMerge{name: row.Name, revision: revision, newer: remoteWins(steps.UpdatedAt, revision, plaintext, localPlaintext)}
	if object.BodyHash != steps.BodyHash {
		// Made for other commands: they wait for their snippet or are passed over.
		if here && there && row.UpdatedAt >= steps.UpdatedAt {
			result.lost, result.newer = []string{unitCommands}, false
			return result, nil
		}
		return nil, nil
	}
	if here && there {
		result.lost = []string{unitCommands}
	}
	if there && (!here || result.newer) {
		result.plaintext, result.from = plaintext, localPlaintext
		return result, nil
	}
	result.kept = true
	if row.UpdatedAt <= steps.UpdatedAt {
		next := row
		next.UpdatedAt = steps.UpdatedAt + 1
		if err := e.snippetUpsert(ctx, next, &row); errors.Is(err, store.ErrWriteConflict) {
			report.markUnresolvedRef(steps.ID)
		} else if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// mergeStepsMarker lets the steps of a snippet go that were taken away elsewhere and did not change here, although the
// snippet itself got a newer time here.
func (e *Engine) mergeStepsMarker(ctx context.Context, userID, objectID string, plaintext []byte) (*remoteMerge, error) {
	var marker tombstoneObject
	if json.Unmarshal(plaintext, &marker) != nil || marker.TargetKind != KindSnippetSteps || farFuture(marker.DeletedAt) {
		return nil, nil
	}
	key := e.loadMergeKey(ctx)
	if key == nil {
		return nil, nil
	}
	base, ok, err := e.mergeBaseRow(ctx, key, userID, objectID)
	if err != nil || !ok || marker.DeletedAt <= base.revision {
		return nil, err
	}
	snippets, err := e.store.SnippetList(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range snippets {
		if row.Steps == "" || store.SnippetStepsObjectID(row.ID) != objectID {
			continue
		}
		object, multi, err := snippetStepsObjectFromRow(row)
		if err != nil || !multi {
			return nil, nil
		}
		if key.changed(base, objectID, unitCommands, canonicalJSON(object.Description, object.Steps)) {
			return nil, nil
		}
		if row.UpdatedAt <= marker.DeletedAt {
			return nil, nil
		}
		marker.DeletedAt = row.UpdatedAt
		moved, err := marshalObject(marker)
		return &remoteMerge{plaintext: moved, from: []byte{}, revision: row.UpdatedAt}, err
	}
	return nil, nil
}

// reportMerge names what was given up in a merge: the host, the part and the side whose change stays, never a value.
func (report *SyncReport) reportMerge(merge *remoteMerge) {
	if merge.listFull {
		report.notef(msg.T("The merged %s exceeded the limit, so the newer list was kept."), merge.name)
		return
	}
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
	case unit == unitCommands:
		return msg.T("the commands")
	case strings.HasPrefix(unit, unitOption):
		return msg.T("the display and file options")
	case strings.HasPrefix(unit, unitEntry):
		return msg.T("an entry")
	}
	return ""
}

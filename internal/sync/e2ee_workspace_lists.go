package sync

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
)

// Some data is stored as one value that holds a list. The user decides about every entry of it: an entry that only the
// server has must not go because another one differs. The value itself is deleted as a whole, once every entry has a
// decision and only while it still has the content that was confirmed.

// workspaceListEntry is one entry as it is stored.
type workspaceListEntry struct {
	id, name string
	raw      []byte
	updated  int64
	secret   bool
}

// units are what the user decides about: the entries of a list, or the item itself.
func (i *workspaceItem) units() []*workspaceItem {
	if i.entries == nil {
		return []*workspaceItem{i}
	}
	return i.entries
}

// splitWorkspaceList gives an item its entries. rows are those that come from table rows, settings the values of the
// kind. A list that cannot be read completely stays one item, which can only be given up.
func splitWorkspaceList(item *workspaceItem, userID string, rows []*workspaceItem, settings map[string]string) {
	entries, list := rows, len(rows) > 0
	seen := map[string]bool{}
	for _, entry := range rows {
		seen[entry.id] = true
	}
	for _, key := range item.settings {
		found, isList, ok := workspaceListEntries(key, userID, settings, seen)
		if !isList {
			if !item.kind.whole {
				return
			}
			// A single value next to a list, such as the voice settings of an old version.
			found, ok = []workspaceListEntry{{id: key, raw: []byte(settings[key])}}, true
		}
		list = true
		for _, entry := range found {
			if ok = ok && entry.id != "" && len(entry.id) <= 191 && !seen[entry.id]; !ok { // the size of the column
				break
			}
			seen[entry.id] = true
			hash := sha256.New()
			for _, part := range [][]byte{[]byte(key), []byte(entry.id), entry.raw} {
				hashWorkspaceField(hash, "entry", part)
			}
			unit := &workspaceItem{kind: item.kind, id: entry.id, hash: hash.Sum(nil), name: entry.name, records: 1, bytes: int64(len(entry.raw)),
				updated: entry.updated, setting: key, secret: entry.secret}
			if !item.kind.whole {
				// Entries of several settings share the kind.
				unit.id, unit.entry = workspaceEntryID(key, entry.id), entry.id
				unit.name = strings.TrimPrefix(item.name, ".") + ": " + entry.name
			}
			entries = append(entries, unit)
		}
		if !ok {
			item.unreadable, item.records = true, 1
			return
		}
	}
	if !list {
		return
	}
	slices.SortFunc(entries, func(a, b *workspaceItem) int { return strings.Compare(a.id, b.id) })
	item.entries, item.records = append([]*workspaceItem{}, entries...), int64(len(entries))
}

// workspaceListEntries reads the entries of one setting. list is false for a setting that holds a single value. Entries
// in taken are left out of a list that only repeats another one.
func workspaceListEntries(key, userID string, settings map[string]string, taken map[string]bool) (entries []workspaceListEntry, list, ok bool) {
	raw := []byte(settings[key])
	merged := func(parse func(raw json.RawMessage) (mergeset.Set, bool)) ([]workspaceListEntry, bool, bool) {
		set, ok := parse(raw)
		if !ok {
			return nil, true, false
		}
		for _, item := range set.Live() {
			encoded, err := json.Marshal(item)
			if err != nil {
				return nil, true, false
			}
			label := struct {
				Name string `json:"name"`
			}{}
			_ = json.Unmarshal(item.Value, &label)
			if label.Name == "" {
				label.Name = item.ID
			}
			entries = append(entries, workspaceListEntry{id: item.ID, name: label.Name, raw: encoded, updated: item.At})
		}
		return entries, true, true
	}
	shared := func(raw json.RawMessage) (mergeset.Set, bool) {
		var stored struct {
			Items []mergeset.Item `json:"items"`
		}
		err := json.Unmarshal(raw, &stored)
		return mergeset.Set{Items: stored.Items}, err == nil
	}
	repeated := func(skip func(id string) bool) ([]workspaceListEntry, bool, bool) {
		entries, _, ok := merged(shared)
		return slices.DeleteFunc(entries, func(entry workspaceListEntry) bool { return skip(entry.id) }), true, ok
	}
	switch key {
	case "user.ai.models." + userID, "user.voice_profiles." + userID:
		return workspaceObjectList(raw, "profiles")
	case "user.ai.skills." + userID:
		return workspaceObjectList(raw, "overrides")
	case "forward.rules_shared.user." + userID:
		return repeated(func(id string) bool { return taken[id] }) // the rules in the table
	case "ai.production_environments.user." + userID:
		names, ok := workspaceProductionNames(settings[key])
		for _, name := range names {
			entries = append(entries, workspaceListEntry{id: name, name: name, raw: []byte(name)})
		}
		return entries, true, ok
	case "ai.production_environments_shared.user." + userID:
		names, _ := workspaceProductionNames(settings["ai.production_environments.user."+userID])
		return repeated(func(id string) bool { return slices.Contains(names, id) })
	}
	name, found := strings.CutPrefix(key, account.PreferenceUserKeyPrefix(userID))
	if found && workspaceOrderedList(name) {
		entries, ok := orderedListEntries(name, raw)
		return entries, true, ok
	}
	if found && account.PreferenceKeyMerged(name) {
		return merged(func(raw json.RawMessage) (mergeset.Set, bool) { return account.ParseMergedPreference(name, raw) })
	}
	return nil, false, true
}

func workspaceProductionNames(value string) ([]string, bool) {
	var names []string
	if value == "" {
		return nil, true
	}
	err := json.Unmarshal([]byte(value), &names)
	return guard.NormalizeProductionEnvironments(names), err == nil
}

func workspaceObjectList(raw []byte, field string) (entries []workspaceListEntry, list, ok bool) {
	var stored map[string]json.RawMessage
	var values []json.RawMessage
	if json.Unmarshal(raw, &stored) != nil || stored[field] != nil && json.Unmarshal(stored[field], &values) != nil {
		return nil, true, false
	}
	for _, value := range values {
		var entry struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			APIKey    string `json:"apiKey"`
			UpdatedAt int64  `json:"updatedAt"`
		}
		var compact bytes.Buffer
		if json.Unmarshal(value, &entry) != nil || json.Compact(&compact, value) != nil {
			return nil, true, false
		}
		if field == "overrides" {
			entry.ID = entry.Name
		}
		entries = append(entries, workspaceListEntry{id: entry.ID, name: entry.Name, raw: compact.Bytes(), updated: entry.UpdatedAt, secret: entry.APIKey != ""})
	}
	return entries, true, true
}

// workspaceEntryObject is the object of a merged preference with one entry of the list, which the device joins with the
// list of the account.
func workspaceEntryObject(collected *localCollection, key, id string) (object E2EEWorkspaceObject, ok bool) {
	held, found := collected.objects[preferenceObjectPrefix+key]
	if !found {
		return object, false
	}
	var payload preferenceObject
	if json.Unmarshal(held.plaintext, &payload) != nil {
		return object, false
	}
	if workspaceOrderedList(key) {
		entries, ok := orderedListEntries(key, payload.Value)
		index := slices.IndexFunc(entries, func(entry workspaceListEntry) bool { return entry.id == id })
		if !ok || index < 0 {
			return object, false
		}
		payload.Value = json.RawMessage("[" + string(entries[index].raw) + "]")
	} else {
		set, ok := account.ParseMergedPreference(key, payload.Value)
		if !ok {
			return object, false
		}
		item, ok := set.Get(id)
		if !ok || item.Removed {
			return object, false
		}
		payload.Value = json.RawMessage(mergeset.New([]mergeset.Item{item}).JSON())
	}
	encoded, err := marshalObject(payload)
	return E2EEWorkspaceObject{ID: payload.ID, Kind: KindPreference, Payload: encoded}, err == nil
}

// E2EEWorkspaceReference is another item of the server that an item refers to, such as the group of a host.
type E2EEWorkspaceReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
	// State is the decision about the item it refers to.
	State E2EEWorkspaceItemState `json:"state"`
}

// workspaceTargetKinds are the kinds something else can refer to. Their item ids are the ids of their objects.
var workspaceTargetKinds = []string{"hosts", "groups", "credentials", "snippets", "ai_profiles", "voice_profiles"}

// references finds the items that the objects name. It looks at every text of an object instead of a list of fields, so
// a reference in the options of a host or in a field of a later version counts as well.
func (v *workspaceView) references(self *workspaceItem, objects []E2EEWorkspaceObject) (found []E2EEWorkspaceReference) {
	if v.targets == nil {
		v.targets = map[string][]*workspaceItem{}
		for _, unit := range v.units {
			if slices.Contains(workspaceTargetKinds, unit.kind.name) {
				v.targets[unit.id] = append(v.targets[unit.id], unit)
			}
		}
	}
	seen := map[*workspaceItem]bool{self: true}
	for _, object := range objects {
		visitTexts("", object.Payload, func(name, text string) {
			// A short id, which only old profiles have, could be any word.
			if len(text) < 16 && !strings.HasSuffix(name, "Id") {
				return
			}
			for _, target := range v.targets[text] {
				if !seen[target] {
					seen[target] = true
					found = append(found, E2EEWorkspaceReference{Kind: target.kind.name, ID: target.id, Name: target.name, State: v.stateOf(target)})
				}
			}
		})
	}
	slices.SortFunc(found, func(a, b E2EEWorkspaceReference) int { return strings.Compare(a.Kind+"\x00"+a.ID, b.Kind+"\x00"+b.ID) })
	return found
}

// visitTexts calls visit for every text in a JSON value, also inside a text that is JSON itself.
func visitTexts(name string, raw []byte, visit func(name, text string)) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return
	}
	if _, err := decoder.Token(); err != io.EOF {
		return
	}
	var walk func(name string, value any)
	walk = func(name string, value any) {
		switch value := value.(type) {
		case string:
			visit(name, value)
			if trimmed := strings.TrimSpace(value); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
				visitTexts(name, []byte(trimmed), visit)
			}
		case []any:
			for _, entry := range value {
				walk(name, entry)
			}
		case map[string]any:
			for key, entry := range value {
				walk(key, entry)
			}
		}
	}
	walk(name, value)
}

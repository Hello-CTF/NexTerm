package sync

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/account"
)

// Two preferences are plain lists that the user wrote. Sync replaces them as a whole, but a transfer decides about each
// entry, like in a list that merges.

const (
	quickCommandsKey   = "terminal.quickCommands"
	layoutTemplatesKey = "workspace.layoutTemplates"
)

func workspaceOrderedList(key string) bool {
	return key == quickCommandsKey || key == layoutTemplatesKey
}

// orderedEntryName returns what tells an entry from the others. A quick command has no id, only its label.
func orderedEntryName(key string, raw []byte) (id, name string, ok bool) {
	var entry struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Label string `json:"label"`
	}
	if json.Unmarshal(raw, &entry) != nil {
		return "", "", false
	}
	if key == quickCommandsKey {
		return entry.Label, entry.Label, entry.Label != ""
	}
	return entry.ID, entry.Name, entry.ID != ""
}

// orderedListEntries reads a list. A second quick command with the same label gets a number.
func orderedListEntries(key string, value []byte) (entries []workspaceListEntry, ok bool) {
	var values []json.RawMessage
	if json.Unmarshal(value, &values) != nil {
		return nil, false
	}
	seen := map[string]bool{}
	for _, raw := range values {
		base, name, ok := orderedEntryName(key, raw)
		var compact bytes.Buffer
		if !ok || json.Compact(&compact, raw) != nil {
			return nil, false
		}
		id := base
		for number := 2; key == quickCommandsKey && seen[id]; number++ {
			id = fmt.Sprintf("%s#%d", base, number)
		}
		if seen[id] {
			return nil, false
		}
		seen[id] = true
		entries = append(entries, workspaceListEntry{id: id, name: name, raw: compact.Bytes()})
	}
	return entries, true
}

// ofOrderedEntry reports whether the item is the entry, or one of several with the same label.
func ofOrderedEntry(entry, itemID, setting string) bool {
	if itemID == workspaceEntryID(setting, entry) {
		return true
	}
	number, found := strings.CutPrefix(itemID, setting+"#"+entry+"#")
	count, err := strconv.Atoi(number)
	return found && err == nil && count > 1 && strings.HasSuffix(setting, "."+quickCommandsKey)
}

func preferenceOf(payload []byte) (preference preferenceObject) {
	_ = json.Unmarshal(payload, &preference)
	return preference
}

func isListPreference(payload []byte) bool {
	key := preferenceOf(payload).Key
	return workspaceOrderedList(key) || account.PreferenceKeyMerged(key)
}

// addsQuickCommand: the version of the server is added next to the one of the account, so nothing is replaced.
func addsQuickCommand(object E2EEWorkspaceObject) bool {
	return object.Kind == KindPreference && preferenceOf(object.Payload).Key == quickCommandsKey
}

// orderedLists reads the entry of the server and the list of the account. list is false for every other preference.
func orderedLists(server, held []byte) (key string, theirs, ours []json.RawMessage, list, ok bool) {
	incoming, current := preferenceOf(server), preferenceOf(held)
	if !workspaceOrderedList(incoming.Key) {
		return "", nil, nil, false, false
	}
	ok = incoming.Key == current.Key && json.Unmarshal(incoming.Value, &theirs) == nil && json.Unmarshal(current.Value, &ours) == nil && len(theirs) == 1
	return incoming.Key, theirs, ours, true, ok
}

func holdsOrderedEntry(server, held []byte) (holds, list bool) {
	key, theirs, ours, list, ok := orderedLists(server, held)
	if !ok {
		return false, list
	}
	id, _, _ := orderedEntryName(key, theirs[0])
	return slices.ContainsFunc(ours, func(raw json.RawMessage) bool {
		other, _, ok := orderedEntryName(key, raw)
		return ok && other == id
	}), true
}

// holdsSameOrdered reports whether the list has the entry of the server with the same content.
func holdsSameOrdered(server, held []byte) bool {
	key, theirs, ours, _, ok := orderedLists(server, held)
	return ok && holdsOrderedCopy(key, ours, theirs[0])
}

// orderedTransfer is mergedTransfer for these lists. An entry that the account has in another version is the decision of
// the user. The layout of the server then takes its place; a quick command is added, because a label is no identity.
func orderedTransfer(server, held []byte, useServer bool, now int64) (merged []byte, all, list bool) {
	key, theirs, ours, list, ok := orderedLists(server, held)
	if !ok {
		return nil, false, list
	}
	id, _, _ := orderedEntryName(key, theirs[0])
	same := -1
	for index, raw := range ours {
		other, _, ok := orderedEntryName(key, raw)
		if !ok {
			return nil, false, true
		}
		if other != id {
			continue
		}
		same = index
	}
	if holdsOrderedCopy(key, ours, theirs[0]) {
		return held, true, true
	}
	switch {
	case same >= 0 && !useServer:
		return nil, false, true
	case same >= 0 && key == layoutTemplatesKey:
		ours[same] = theirs[0]
	default:
		ours = append(ours, theirs[0])
	}
	value, err := json.Marshal(ours)
	if err != nil {
		return nil, false, true
	}
	if _, err := account.NormalizePreferenceValue(key, value); err != nil {
		return nil, false, true // the list is full
	}
	current := preferenceOf(held)
	current.Value, current.UpdatedAt = value, max(now, current.UpdatedAt+1)
	merged, err = marshalObject(current)
	return merged, err == nil, true
}

// joinOrderedLists adds the entries of the device that the account does not have to the list of the account. When both
// have an entry in another version, the one of the account stays as it is and the one of the device becomes a copy. full
// is set when there is no room for that; without full and ok this version cannot read one of the lists.
func joinOrderedLists(held, device []byte, now int64) (joined []byte, full, ok bool) {
	if sameContent(held, device) {
		return device, false, true
	}
	list, other := preferenceOf(held), preferenceOf(device)
	key := list.Key
	var ours, theirs []json.RawMessage
	if key != other.Key || !validPreference(list) || !validPreference(other) || json.Unmarshal(list.Value, &ours) != nil || json.Unmarshal(other.Value, &theirs) != nil {
		return nil, false, false
	}
	all := slices.Clone(ours)
	for _, raw := range theirs {
		if holdsOrderedCopy(key, all, raw) {
			continue
		}
		id, _, _ := orderedEntryName(key, raw)
		if slices.ContainsFunc(ours, func(entry json.RawMessage) bool {
			other, _, _ := orderedEntryName(key, entry)
			return other == id
		}) {
			var err error
			if raw, err = copyOrderedEntry(key, raw, slices.Concat(all, theirs)); err != nil {
				return nil, false, false
			}
		}
		all = append(all, raw)
	}
	value, err := json.Marshal(all)
	if err != nil {
		return nil, false, false
	}
	list.Value, list.UpdatedAt = value, max(now, list.UpdatedAt+1, other.UpdatedAt+1)
	if !validPreference(list) {
		return nil, onlyTooLong(key, all), false
	}
	joined, err = marshalObject(list)
	return joined, false, err == nil
}

// onlyTooLong reports whether nothing but its length is wrong with a list: every entry is valid, and no two layout
// templates have one id.
func onlyTooLong(key string, entries []json.RawMessage) bool {
	seen := map[string]bool{}
	for _, entry := range entries {
		id, _, _ := orderedEntryName(key, entry)
		if key == layoutTemplatesKey && seen[id] || !validPreference(preferenceObject{Key: key, Value: slices.Concat([]byte("["), entry, []byte("]"))}) {
			return false
		}
		seen[id] = true
	}
	return true
}

func validPreference(preference preferenceObject) bool {
	_, err := account.NormalizePreferenceValue(preference.Key, preference.Value)
	return err == nil
}

// orderedNameField is the field with the name of an entry, and how many characters it takes.
func orderedNameField(key string) (field string, limit int) {
	if key == quickCommandsKey {
		return "label", 32
	}
	return "name", 64
}

// copyOrderedEntry gives an entry an id of its own and a name that none of the others has. The id depends only on the
// content, so the same entry never becomes a second copy.
func copyOrderedEntry(key string, raw json.RawMessage, others []json.RawMessage) (json.RawMessage, error) {
	fields, ok := decodeFields(raw)
	_, name, named := orderedEntryName(key, raw)
	if !ok || !named {
		return nil, errors.New("the entry of a list cannot be read")
	}
	taken, usedIDs := map[string]bool{}, map[string]bool{}
	for _, other := range others {
		id, name, _ := orderedEntryName(key, other)
		taken[sameName(name)], usedIDs[id] = true, true
	}
	field, limit := orderedNameField(key)
	for number := 2; ; number++ {
		if next := numberedName(name, number, limit); !taken[sameName(next)] {
			fields[field] = next
			break
		}
	}
	if key == layoutTemplatesKey {
		number := 0 // the user can have changed what is there under the first one
		for usedIDs[orderedCopyID(raw, number)] {
			number++
		}
		fields["id"] = orderedCopyID(raw, number)
	}
	return json.Marshal(fields)
}

func numberedName(name string, number, limit int) string {
	suffix := fmt.Sprintf(" (%d)", number)
	name, _ = cutText(name, limit-len(suffix))
	return name + suffix
}

func orderedCopyID(raw json.RawMessage, number int) string {
	fields, _ := decodeFields(raw)
	content, _ := json.Marshal([]any{fields, number})
	return fmt.Sprintf("%x", sha256.Sum256(content))[:32]
}

// holdsOrderedCopy reports whether the list has the entry with the same content, as itself or as the copy that
// copyOrderedEntry made of it. A copy the user renamed counts for a layout template, which has an id.
func holdsOrderedCopy(key string, list []json.RawMessage, raw json.RawMessage) bool {
	want, ok := decodeFields(raw)
	if !ok {
		return false
	}
	copies := map[string]bool{}
	for number := range len(list) {
		copies[orderedCopyID(raw, number)] = true
	}
	id, name, _ := orderedEntryName(key, raw)
	field, limit := orderedNameField(key)
	return slices.ContainsFunc(list, func(entry json.RawMessage) bool {
		held, ok := decodeFields(entry)
		if !ok {
			return false
		}
		other, otherName, _ := orderedEntryName(key, entry)
		if other != id {
			if key == layoutTemplatesKey {
				if !copies[other] {
					return false
				}
				held["id"] = want["id"]
			} else {
				start := strings.LastIndex(otherName, "(")
				number, err := strconv.Atoi(strings.TrimSuffix(otherName[start+1:], ")"))
				if err != nil || number < 2 || numberedName(name, number, limit) != otherName {
					return false
				}
			}
			held[field] = want[field]
		}
		return reflect.DeepEqual(held, want)
	})
}

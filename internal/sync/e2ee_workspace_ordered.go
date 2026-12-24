package sync

import (
	"bytes"
	"encoding/json"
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
		first, _ := decodeFields(theirs[0])
		second, _ := decodeFields(raw)
		if reflect.DeepEqual(first, second) {
			return held, true, true
		}
		same = index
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

// joinOrderedLists adds the entries of the device that the account does not have to the list of the account. different is
// set when both have an entry in another version. The layout of the device then takes the place of the other one, as its
// newer list would have done; of a quick command both stay. ok is false when the result has no room.
func joinOrderedLists(held, device []byte, now int64) (joined []byte, different, ok bool) {
	if sameContent(held, device) {
		return device, false, true
	}
	list, other := preferenceOf(held), preferenceOf(device)
	key := list.Key
	var ours, theirs []json.RawMessage
	if key != other.Key || json.Unmarshal(list.Value, &ours) != nil || json.Unmarshal(other.Value, &theirs) != nil {
		return nil, false, false
	}
	all := slices.Clone(ours)
	for _, raw := range theirs {
		id, _, named := orderedEntryName(key, raw)
		same, equal := -1, false
		for index, entry := range ours {
			if other, _, _ := orderedEntryName(key, entry); other == id {
				same, equal = index, equal || sameValue(entry, raw)
			}
		}
		switch {
		case !named:
			return nil, false, false
		case equal:
		case same >= 0 && key == layoutTemplatesKey:
			all[same], different = raw, true
		default:
			all, different = append(all, raw), different || same >= 0
		}
	}
	value, err := json.Marshal(all)
	if err != nil {
		return nil, false, false
	}
	if _, err := account.NormalizePreferenceValue(key, value); err != nil {
		return nil, different, false
	}
	list.Value, list.UpdatedAt = value, max(now, list.UpdatedAt+1, other.UpdatedAt+1)
	joined, err = marshalObject(list)
	return joined, different, err == nil
}

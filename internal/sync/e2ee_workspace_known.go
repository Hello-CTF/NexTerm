package sync

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
)

// workspaceKnown is everything this device knows while a transfer runs: what the account holds, and what this device
// holds itself, whatever its sync switches say. A later round would bring the two together, and the newer one wins there
// without a question. So the transfer compares with both.
type workspaceKnown struct {
	read    map[string][32]byte    // the version of each object of the account that was looked at, by wire id
	account map[string]knownObject // by wire id
	byID    map[string]knownObject // of the account
	device  map[string]knownObject // by id
	// offered are the objects of this transfer by id, and brought those it copied. Neither was trusted before.
	offered map[string]knownObject
	brought map[string]bool
	// named lists the entries that were trusted before this transfer by space and name.
	named map[entryName][]string
}

type knownObject struct {
	localObject
	id    string
	names []entryName
	key   *knownHostObject
}

// entryName is the name of an entry. space keeps the kinds, and the lists among the preferences, apart.
type entryName struct{ space, id, name string }

func describeObject(id, kind string, payload []byte) knownObject {
	object := knownObject{localObject: localObject{kind, payload}, id: id, names: entryNames(id, kind, payload)}
	if kind == KindKnownHost {
		var key knownHostObject
		if json.Unmarshal(payload, &key) == nil {
			object.key = &key
		}
	}
	return object
}

// entryNames reads how the user knows an object.
func entryNames(id, kind string, payload []byte) []entryName {
	var named struct {
		Name    string `json:"name"`
		Topic   string `json:"topic"`
		Host    string `json:"host"`
		Port    int32  `json:"port"`
		KeyType string `json:"keyType"`
	}
	switch kind {
	case KindTombstone, KindTranscript, KindSnippetSteps:
		return nil
	case KindPreference:
		preference := preferenceOf(payload)
		var names []entryName
		if entries, ok := orderedListEntries(preference.Key, preference.Value); workspaceOrderedList(preference.Key) && ok {
			for _, entry := range entries {
				names = append(names, entryName{preference.Key, entry.id, entry.name})
			}
		} else if account.PreferenceKeyMerged(preference.Key) {
			set, _ := account.ParseMergedPreference(preference.Key, preference.Value)
			for _, entry := range set.Live() {
				var value struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(entry.Value, &value)
				names = append(names, entryName{preference.Key, entry.ID, cmp.Or(value.Name, entry.ID)})
			}
		} else {
			names = []entryName{{preference.Key, id, preference.Key}}
		}
		return names
	}
	if json.Unmarshal(payload, &named) != nil {
		return nil
	}
	if kind == KindKnownHost {
		return []entryName{{kind, id, fmt.Sprintf("%s:%d", named.Host, named.Port)}}
	}
	return []entryName{{kind, id, cmp.Or(named.Name, named.Topic, id)}}
}

// sameName compares names the way they look: without case, extra space and invisible characters.
func sameName(name string) string {
	visible := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsGraphic(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, name)
	return strings.Join(strings.Fields(visible), " ")
}

// load brings the picture up to date with the verified list of the account and with this device. The server sees no kinds,
// so every object that is new since the last time has to be opened once.
func (k *workspaceKnown) load(ctx context.Context, a *encryptedAccount) error {
	if k.read == nil {
		k.read, k.account = map[string][32]byte{}, map[string]knownObject{}
		k.offered, k.brought = map[string]knownObject{}, map[string]bool{}
	}
	if a.refs == nil {
		if err := a.loadRefs(ctx); err != nil {
			return err
		}
	}
	for wire := range k.read {
		if _, listed := a.refs[wire]; !listed {
			delete(k.read, wire)
			delete(k.account, wire)
		}
	}
	// Recordings are large, and this device knows its own.
	var recordings []string
	if err := a.engine.store.GORM().WithContext(ctx).Table("transcript").Pluck("id", &recordings).Error; err != nil {
		return syncDBError(err)
	}
	skip := map[string]bool{}
	for _, id := range recordings {
		skip[a.keys.WireID(id)] = true
	}
	var changed []string
	for wire, ref := range a.refs {
		if seen, ok := k.read[wire]; !skip[wire] && (!ok || seen != ref.hash) {
			changed = append(changed, wireAliasPrefix+wire)
		}
	}
	slices.Sort(changed)
	for part := range slices.Chunk(changed, 500) {
		objects, err := pullAccount(ctx, a, part)
		if err != nil {
			return err
		}
		for alias, object := range objects {
			wire := a.wireID(alias)
			delete(k.account, wire)
			// It was asked for by its alias, so the id says nothing about whether it could be read.
			if object.kind != "" && !object.unknown && !object.retired && object.kind != KindTombstone && object.kind != KindTranscript {
				k.account[wire] = describeObject(object.id, object.kind, object.plaintext)
			}
			k.read[wire] = a.refs[wire].hash
		}
	}
	k.byID = map[string]knownObject{}
	for _, object := range k.account {
		k.byID[object.id] = object
	}
	local, err := a.engine.collectLocalKinds(ctx, &SyncReport{}, allKindOptIn(), a.userID, func(kind string) bool { return kind != KindTranscript })
	if err != nil {
		return err
	}
	k.device = map[string]knownObject{}
	for id, object := range local {
		k.device[id] = describeObject(id, object.kind, object.plaintext)
	}
	k.named = map[entryName][]string{}
	for _, known := range []map[string]knownObject{k.byID, k.device} {
		for id, object := range known {
			if compareDeleted(object.kind, object.plaintext) {
				continue
			}
			for _, name := range object.names {
				if !k.brought[id] {
					space := entryName{space: name.space, name: sameName(name.name)}
					k.named[space] = append(k.named[space], name.id)
				}
			}
		}
	}
	return nil
}

func (k *workspaceKnown) offer(items []E2EEWorkspacePageItem) {
	for _, item := range items {
		for _, object := range item.Objects {
			if object.Kind == KindAsset || object.Kind == KindCredential || object.Kind == KindGroup || object.Kind == KindSnippet || object.Kind == KindAIProfile {
				k.offered[object.ID] = describeObject(object.ID, object.Kind, object.Payload)
			}
		}
	}
}

// find returns what is known under an id. trusted is false for what only this transfer brings.
func (k *workspaceKnown) find(id string) (object knownObject, trusted, found bool) {
	if object, found = k.byID[id]; !found {
		if object, found = k.device[id]; found && object.kind == KindTombstone {
			found = false
		}
	}
	if found {
		return object, !k.brought[id], true
	}
	object, found = k.offered[id]
	return object, false, found
}

// text shows a value. The id of an entry becomes its name, and that of a host its address as well.
func (k *workspaceKnown) text(field contentField) (text string, inTransfer, missing bool) {
	var id string
	if json.Unmarshal(field.value, &id) != nil || !strings.HasSuffix(field.key, "Id") || id == "" {
		return plainText(field.value), false, false
	}
	object, trusted, found := k.find(id)
	if !found || len(object.names) == 0 {
		return id, false, ids.Valid(id)
	}
	text = object.names[0].name
	if object.kind == KindAsset {
		var asset assetObject
		_ = json.Unmarshal(object.plaintext, &asset)
		if asset.Host != nil && *asset.Host != "" {
			text += " (" + *asset.Host
			if asset.Port != nil {
				text += fmt.Sprintf(":%d", *asset.Port)
			}
			text += ")"
		}
	}
	return text, !trusted, false
}

// nameOf returns the name of an item, and whether the account or this device has another entry with it.
func (k *workspaceKnown) nameOf(objects []E2EEWorkspaceObject) (name string, cut, exists bool) {
	for _, object := range objects {
		for _, entry := range entryNames(object.ID, object.Kind, object.Payload) {
			if name == "" {
				name = entry.name
			}
			if object.Kind == KindKnownHost || object.Kind == KindMemory {
				continue // compared by host and key, and a topic is no name
			}
			held := k.named[entryName{space: entry.space, name: sameName(entry.name)}]
			exists = exists || slices.ContainsFunc(held, func(id string) bool { return id != entry.id })
		}
	}
	name, cut = cutText(name, maxWorkspaceNameRunes)
	return name, cut, exists
}

// groupHasDefaults reports whether the host in the payload could get a credential, a user or a jump host from its group.
// A group that nobody knows could still arrive.
func (k *workspaceKnown) groupHasDefaults(payload []byte) bool {
	var asset assetObject
	_ = json.Unmarshal(payload, &asset)
	seen := map[string]bool{}
	for next := asset.GroupID; next != nil && *next != "" && !seen[*next]; {
		seen[*next] = true
		object, _, found := k.find(*next)
		var group groupObject
		if !found || json.Unmarshal(object.plaintext, &group) != nil || group.hasDefaults() {
			return true
		}
		next = group.ParentID
	}
	return false
}

func sameHost(a, b knownHostObject) bool {
	return strings.EqualFold(strings.TrimSpace(a.Host), strings.TrimSpace(b.Host)) && a.Port == b.Port
}

// hostKey returns the key that has the place of another one: a device trusts one key per host, port and key type whatever
// its id is, and the newer one wins. other is a key of another type for a host that was known before this transfer.
// planned are the keys of the page that is being put together.
func (k *workspaceKnown) hostKey(key knownHostObject, planned []knownHostObject) (same *knownHostObject, inAccount bool, other *knownHostObject) {
	for index, known := range []map[string]knownObject{k.byID, k.device} {
		for _, id := range slices.Sorted(maps.Keys(known)) {
			held := known[id].key
			if held == nil || !sameHost(*held, key) {
				continue
			}
			if held.KeyType != key.KeyType {
				if !k.brought[id] {
					other = held
				}
			} else if same == nil || inAccount == (index == 0) && held.AddedAt > same.AddedAt {
				same, inAccount = held, index == 0
			}
		}
	}
	for _, held := range planned {
		if sameHost(held, key) && held.KeyType == key.KeyType {
			same, inAccount = &held, true
		}
	}
	return same, inAccount, other
}

// deviceVersion returns what this device holds in the place of an object. Of a list that merges it is the one entry that
// the object names, because the others are none of the transfer's business.
func (k *workspaceKnown) deviceVersion(object E2EEWorkspaceObject) (accountObject, bool) {
	held, found := k.device[object.ID]
	if !found {
		return accountObject{}, false
	}
	payload := held.plaintext
	if _, _, merges := mergedLists(object.Payload, payload); merges {
		if payload, found = entryVersion(object.Payload, payload); !found {
			return accountObject{}, false
		}
	}
	return accountObject{openedObject: openedObject{id: object.ID, kind: held.kind, plaintext: payload}}, true
}

// entryVersion returns the list of held with nothing but the entry that the list of the server holds.
func entryVersion(server, held []byte) (payload []byte, found bool) {
	preference := preferenceOf(held)
	if key, theirs, ours, _, ok := orderedLists(server, held); ok {
		id, _, _ := orderedEntryName(key, theirs[0])
		for _, raw := range ours {
			if other, _, _ := orderedEntryName(key, raw); other == id {
				preference.Value, found = json.RawMessage("["+string(raw)+"]"), true
				break
			}
		}
	} else if theirs, ours, ok := mergedLists(server, held); ok {
		var one mergeset.Set
		for _, entry := range theirs.Items {
			if own, held := ours.Get(entry.ID); held {
				one.Items, found = append(one.Items, own), true
			}
		}
		preference.Value = json.RawMessage(one.JSON())
	}
	if !found {
		return nil, false
	}
	payload, err := marshalObject(preference)
	return payload, err == nil
}

// hasHost reports whether the account trusts any key of the host.
func (k *workspaceKnown) hasHost(key knownHostObject) bool {
	for _, object := range k.byID {
		if object.key != nil && sameHost(*object.key, key) {
			return true
		}
	}
	return false
}

// trustsHost reports whether the account or this device trusted any key of the host before this transfer.
func (k *workspaceKnown) trustsHost(key knownHostObject) bool {
	for _, known := range []map[string]knownObject{k.byID, k.device} {
		for id, object := range known {
			if object.key != nil && sameHost(*object.key, key) && !k.brought[id] {
				return true
			}
		}
	}
	return false
}

// Package mergeset holds lists that several devices edit at once. Each entry carries its own time, a removal stays in
// the list as an entry, and two copies merge entry by entry, so no device drops what another one added.
package mergeset

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"unicode/utf8"
)

const (
	// MaxItems and MaxBytes bound a list; MaxRemoved bounds the removals it remembers, the newest first. NewWithin
	// gives a list another byte limit.
	MaxItems   = 1000
	MaxRemoved = 200
	MaxBytes   = 48 << 10
	maxIDBytes = 200
)

// Item is one entry. At is when it was last changed, in Unix milliseconds.
type Item struct {
	ID      string          `json:"id"`
	At      int64           `json:"at"`
	Removed bool            `json:"removed,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
}

// Set is sorted by ID and holds each ID once.
type Set struct {
	Items []Item `json:"items"`
	// maxBytes is the byte limit of this list; zero is MaxBytes.
	maxBytes int
}

// wins orders two versions of one entry: the later one, on a tie the one that is not removed, then the larger value.
func (i Item) wins(other Item) bool {
	if i.At != other.At {
		return i.At > other.At
	}
	if i.Removed != other.Removed {
		return other.Removed
	}
	return bytes.Compare(i.Value, other.Value) > 0
}

// New builds a set from items in any order, keeping the winning version of a repeated ID.
func New(items []Item) Set { return NewWithin(0, items) }

// NewWithin is New for a list that may hold maxBytes instead of MaxBytes. Every copy of one list needs the same limit,
// or copies forget different removals.
func NewWithin(maxBytes int, items []Item) Set {
	byID := make(map[string]Item, len(items))
	for _, item := range items {
		if item.Removed {
			item.Value = nil
		}
		if held, found := byID[item.ID]; !found || item.wins(held) {
			byID[item.ID] = item
		}
	}
	set := Set{Items: make([]Item, 0, len(byID)), maxBytes: maxBytes}
	for _, item := range byID {
		set.Items = append(set.Items, item)
	}
	set.trim()
	slices.SortFunc(set.Items, func(a, b Item) int { return cmp.Compare(a.ID, b.ID) })
	return set
}

func (s Set) byteLimit() int { return cmp.Or(s.maxBytes, MaxBytes) }

// trim forgets the oldest removals above the limits. Entries that are not removed always stay.
func (s *Set) trim() {
	var removed []Item
	kept := s.Items[:0]
	size := len(`{"items":[]}`)
	itemSize := func(item Item) int {
		encoded, _ := json.Marshal(item)
		return len(encoded) + 1
	}
	for _, item := range s.Items {
		if item.Removed {
			removed = append(removed, item)
			continue
		}
		size += itemSize(item)
		kept = append(kept, item)
	}
	slices.SortFunc(removed, func(a, b Item) int { return cmp.Or(cmp.Compare(b.At, a.At), cmp.Compare(a.ID, b.ID)) })
	for index, item := range removed {
		size += itemSize(item)
		if index >= MaxRemoved || len(kept) >= MaxItems || size > s.byteLimit() {
			break
		}
		kept = append(kept, item)
	}
	s.Items = kept
}

// Parse reads a set strictly. value checks and normalizes the value of an entry that is not removed; maxBytes is the
// limit of the list, zero for MaxBytes.
func Parse(raw json.RawMessage, maxBytes int, value func(id string, raw json.RawMessage) (json.RawMessage, bool)) (Set, bool) {
	var wire Set
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&wire) != nil || decoder.More() || wire.Items == nil {
		return Set{}, false
	}
	for index := range wire.Items {
		item := &wire.Items[index]
		if item.ID == "" || len(item.ID) > maxIDBytes || !utf8.ValidString(item.ID) || item.At <= 0 {
			return Set{}, false
		}
		if item.Removed {
			continue
		}
		normalized, ok := value(item.ID, item.Value)
		if !ok {
			return Set{}, false
		}
		item.Value = normalized
	}
	return NewWithin(maxBytes, wire.Items), true
}

// Fits reports whether the entries that are not removed stay within the limits.
func (s Set) Fits() bool { return len(s.Items) <= MaxItems && len(s.JSON()) <= s.byteLimit() }

// JSON is the canonical encoding: equal sets have equal bytes.
func (s Set) JSON() string {
	if s.Items == nil {
		s.Items = []Item{}
	}
	encoded, err := json.Marshal(s)
	if err != nil {
		return `{"items":[]}`
	}
	return string(encoded)
}

func (s Set) Equal(other Set) bool { return s.JSON() == other.JSON() }

// Live returns the entries that are not removed.
func (s Set) Live() []Item {
	return slices.DeleteFunc(slices.Clone(s.Items), func(item Item) bool { return item.Removed })
}

func (s Set) Get(id string) (Item, bool) {
	index, found := slices.BinarySearchFunc(s.Items, id, func(item Item, id string) int { return cmp.Compare(item.ID, id) })
	if !found {
		return Item{}, false
	}
	return s.Items[index], true
}

// Merge is commutative, associative and idempotent, so copies converge whatever the order they meet in.
func Merge(a, b Set) Set {
	return NewWithin(max(a.maxBytes, b.maxBytes), append(slices.Clone(a.Items), b.Items...))
}

// Outcome says what to do with the local copy after a remote one arrived.
type Outcome struct {
	Set      Set
	Revision int64
	// Write is set when the local copy has to be stored again, Changed when its entries changed.
	Write, Changed bool
	// Same is set when the local copy now equals the remote one. Otherwise its revision is newer, so it is sent.
	Same bool
}

func Reconcile(local Set, localRevision int64, remote Set, remoteRevision int64) Outcome {
	merged := Merge(local, remote)
	out := Outcome{Set: merged, Changed: !merged.Equal(local), Same: merged.Equal(remote)}
	switch {
	case out.Same:
		out.Revision = remoteRevision
	case !out.Changed && localRevision > remoteRevision:
		out.Revision = localRevision
	default:
		out.Revision = max(localRevision, remoteRevision) + 1
	}
	out.Write = out.Changed || out.Revision != localRevision
	return out
}

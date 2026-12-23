package e2ee

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
)

const (
	magicLog = "NXL1"

	// MaxMembers caps the devices of one account. Every entry carries the epoch key sealed to each of them.
	MaxMembers = 64
	// MaxEntryBytes is enough for an entry with MaxMembers devices.
	MaxEntryBytes = 512 << 10

	maxSealedBytes = 2048
	maxLinkBytes   = 128

	labelEntrySign  = "nexterm/e2ee/log-entry/v1"
	labelEntryIntro = "nexterm/e2ee/log-recovery-intro/v1"
	labelEntryHash  = "nexterm/e2ee/log-hash/v1"
	labelEpochSeal  = "nexterm/e2ee/epoch-seal/v1"
	labelEpochLink  = "nexterm/e2ee/epoch-link/v1"
	labelEpochCheck = "nexterm/e2ee/epoch-commitment/v1"
	labelIDCheck    = "nexterm/e2ee/id-key-commitment/v1"
)

// Action is what a log entry does.
type Action byte

const (
	ActionCreate Action = iota + 1
	ActionAdd
	ActionRevoke
	ActionReplaceKey
	ActionDisable
	// ActionKeep changes nothing but the end of the log; see Keep.
	ActionKeep
)

var (
	// ErrInvalidLog reports a log that breaks the rules. The server, or a party without the right keys, altered it.
	ErrInvalidLog = errors.New("e2ee: invalid key log")
	// ErrNotMember reports a device that the current state does not list.
	ErrNotMember = errors.New("e2ee: device is not a member")
	// ErrDisabled reports a change of a log that ended with a disable entry.
	ErrDisabled = errors.New("e2ee: encryption was turned off")
	// ErrStaleKeys reports a keyring that does not belong to the state it is used with; unlock the state again.
	ErrStaleKeys = errors.New("e2ee: keys do not belong to this state")
	// ErrTooManyMembers reports an account that has reached MaxMembers.
	ErrTooManyMembers = errors.New("e2ee: too many devices")
	// ErrWrongAccountKey reports a well-formed account key that does not belong to this log.
	ErrWrongAccountKey = errors.New("e2ee: account key does not match")
)

func invalid(reason string) error { return fmt.Errorf("%w: %s", ErrInvalidLog, reason) }

type entry struct {
	tag       [hashSize]byte
	index     uint64
	prev      [hashSize]byte
	action    Action
	createdAt int64
	epoch     uint32
	subject   [deviceIDSize]byte
	members   []Member
	recovery  publicKeys

	epochCheck [hashSize]byte
	idCheck    [hashSize]byte
	// sealed holds the epoch key and the id key for each member, in order, and then for the recovery key.
	sealed [][]byte
	// link is the previous epoch key under this one, present when the epoch changes.
	link []byte

	byRecovery bool
	signer     [deviceIDSize]byte
	signature  []byte
	// intro is the signature of a recovery key that this entry introduces.
	intro []byte
}

func (e *entry) introducesRecovery() bool {
	return e.action == ActionCreate || e.action == ActionReplaceKey
}

func (e *entry) body() []byte {
	w := newWriter(magicLog)
	w.raw(e.tag[:])
	w.u64(e.index)
	w.raw(e.prev[:])
	w.u8(byte(e.action))
	w.u64(uint64(e.createdAt))
	w.u32(e.epoch)
	w.raw(e.subject[:])
	w.u32(uint32(len(e.members)))
	for _, m := range e.members {
		m.encode(w)
	}
	e.recovery.encode(w)
	w.raw(e.epochCheck[:])
	w.raw(e.idCheck[:])
	for _, s := range e.sealed {
		w.bytes(s)
	}
	w.bytes(e.link)
	if e.byRecovery {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.raw(e.signer[:])
	return w.buf
}

func (e *entry) marshal(body []byte) []byte {
	return slices.Concat(body, e.signature, e.intro)
}

func parseEntry(data []byte) (*entry, []byte, error) {
	if len(data) > MaxEntryBytes {
		return nil, nil, ErrMalformed
	}
	r := newReader(data, magicLog)
	e := &entry{}
	e.tag = r.array32()
	e.index = r.u64()
	e.prev = r.array32()
	e.action = Action(r.u8())
	e.createdAt = int64(r.u64())
	e.epoch = r.u32()
	copy(e.subject[:], r.raw(deviceIDSize))
	count := r.u32()
	if count == 0 || count > MaxMembers {
		r.fail(ErrMalformed)
	}
	for i := uint32(0); i < count && r.err == nil; i++ {
		e.members = append(e.members, decodeMember(r))
	}
	e.recovery = decodePublicKeys(r)
	e.epochCheck = r.array32()
	e.idCheck = r.array32()
	for i := uint32(0); i <= count && r.err == nil; i++ {
		e.sealed = append(e.sealed, r.bytes(maxSealedBytes))
	}
	e.link = r.bytes(maxLinkBytes)
	switch r.u8() {
	case 0:
	case 1:
		e.byRecovery = true
	default:
		r.fail(ErrMalformed)
	}
	copy(e.signer[:], r.raw(deviceIDSize))
	bodyLen := len(data) - len(r.buf)
	e.signature = r.raw(ed25519.SignatureSize)
	if e.introducesRecovery() {
		e.intro = r.raw(ed25519.SignatureSize)
	}
	if err := r.done(); err != nil {
		return nil, nil, err
	}
	return e, data[:bodyLen], nil
}

func signed(label string, body []byte) []byte {
	return slices.Concat([]byte(label), []byte{0}, body)
}

// Point names one position of a log. Two parties that agree on a point agree on everything before it.
type Point struct {
	Tag    [hashSize]byte
	Length uint64
	Head   [hashSize]byte
}

// State is a key log that is consistent in itself. That does not make it the account's log: the server can invent a
// complete one around a device's public keys. Before use it must be authenticated by the pin of this device, by the pin
// received during an approval, or by MatchesAccountKey. It is immutable; Append returns a new one.
type State struct {
	tag      [hashSize]byte
	heads    [][hashSize]byte
	last     *entry
	disabled bool
	// rekeyed is the index of the entry that started the current epoch.
	rekeyed    uint64
	recovery   publicKeys
	epochCheck map[uint32][hashSize]byte
	links      map[uint32][]byte
	// used remembers every id and key, so a removed device cannot return under its old identity.
	used map[string]bool
	// added is the creation time of the entry that added each device, by its id.
	added map[string]int64
}

// OpenLog verifies a whole log from its first entry. See State for what that does not prove.
func OpenLog(entries [][]byte) (*State, error) {
	if len(entries) == 0 {
		return nil, invalid("no entries")
	}
	s := &State{epochCheck: map[uint32][hashSize]byte{}, links: map[uint32][]byte{}, used: map[string]bool{}, added: map[string]int64{}}
	for _, data := range entries {
		if err := s.apply(data); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Append verifies the next entry and returns the state after it.
func (s *State) Append(data []byte) (*State, error) {
	next := *s
	next.heads = slices.Clone(s.heads)
	next.epochCheck = maps.Clone(s.epochCheck)
	next.links = maps.Clone(s.links)
	next.used = maps.Clone(s.used)
	next.added = maps.Clone(s.added)
	if err := next.apply(data); err != nil {
		return nil, err
	}
	return &next, nil
}

func (s *State) Point() Point {
	return Point{Tag: s.tag, Length: uint64(len(s.heads)), Head: s.heads[len(s.heads)-1]}
}

// Contains reports whether the log passed through the given point.
func (s *State) Contains(p Point) bool {
	return p.Tag == s.tag && p.Length > 0 && p.Length <= uint64(len(s.heads)) && s.heads[p.Length-1] == p.Head
}

// Follows reports whether an entry was made for the end of this log. False means that another device was faster or that
// the logs forked, which Append reports with the same error as an entry that breaks the rules.
func (s *State) Follows(data []byte) bool {
	e, _, err := parseEntry(data)
	return err == nil && e.tag == s.tag && e.index == uint64(len(s.heads)) && e.prev == s.heads[len(s.heads)-1]
}

// LastAction is what the newest entry did.
func (s *State) LastAction() Action { return s.last.action }

func (s *State) Epoch() uint32     { return s.last.epoch }
func (s *State) Disabled() bool    { return s.disabled }
func (s *State) Members() []Member { return slices.Clone(s.last.members) }

func (s *State) member(id [deviceIDSize]byte) (int, bool) {
	i := slices.IndexFunc(s.last.members, func(m Member) bool { return m.id == id })
	return i, i >= 0
}

// Has reports whether exactly this device, with these keys, is a member.
func (s *State) Has(d *Device) bool {
	i, ok := s.member(d.id)
	return ok && s.last.members[i].keys.equal(d.keys.public())
}

// MatchesAccountKey reports whether the account key is the current one of this log. The introduction signature then
// proves the log up to the entry that introduced the key. Later entries are only as good as the members of that time: a
// device that was removed since can, together with the server, continue the log from before its removal and add others.
// Removing a lost device therefore has to come with a new account key, and a device that enrols by typing the key has to
// show the member list before it uploads anything.
func (s *State) MatchesAccountKey(k *AccountKey) bool {
	pair, err := k.recovery()
	return err == nil && s.recovery.equal(pair.public())
}

func (s *State) apply(data []byte) error {
	data = bytes.Clone(data)
	e, body, err := parseEntry(data)
	if err != nil {
		return err
	}
	if s.disabled {
		return ErrDisabled
	}
	if e.index != uint64(len(s.heads)) {
		return invalid("wrong index")
	}
	if e.index == 0 {
		if err := checkCreate(e); err != nil {
			return err
		}
		s.tag = e.tag
	} else if err := s.checkNext(e); err != nil {
		return err
	}
	signer := e.recovery.sign
	if e.index > 0 {
		signer = s.recovery.sign
	}
	if !e.byRecovery {
		// The signer must have been a member before this entry; only the first entry is signed by the device it adds.
		members := e.members
		if e.index > 0 {
			members = s.last.members
		}
		i := slices.IndexFunc(members, func(m Member) bool { return m.id == e.signer })
		if i < 0 {
			return invalid("unknown signer")
		}
		signer = members[i].keys.sign
	}
	if !ed25519.Verify(signer, signed(labelEntrySign, body), e.signature) {
		return invalid("bad signature")
	}
	if e.introducesRecovery() && !ed25519.Verify(e.recovery.sign, signed(labelEntryIntro, body), e.intro) {
		return invalid("recovery key did not sign its introduction")
	}
	if e.introducesRecovery() {
		if s.used[string(e.recovery.sign)] || s.used[string(e.recovery.seal)] {
			return invalid("key used before")
		}
		s.used[string(e.recovery.sign)], s.used[string(e.recovery.seal)] = true, true
	}
	if e.action == ActionCreate || e.action == ActionAdd {
		m := e.members[len(e.members)-1]
		for _, key := range []string{string(m.id[:]), string(m.keys.sign), string(m.keys.seal)} {
			if s.used[key] {
				return invalid("device used before")
			}
			s.used[key] = true
		}
		s.added[m.ID()] = e.createdAt
	}
	if s.last == nil || e.epoch != s.last.epoch {
		s.rekeyed = e.index
		s.epochCheck[e.epoch] = e.epochCheck
		if len(e.link) > 0 {
			s.links[e.epoch] = bytes.Clone(e.link) // do not keep the whole entry in memory
		}
	}
	s.heads = append(s.heads, labelledHash(labelEntryHash, data))
	s.recovery = e.recovery
	s.disabled = e.action == ActionDisable
	s.last = e
	return nil
}

func checkCreate(e *entry) error {
	switch {
	case e.action != ActionCreate, e.prev != [hashSize]byte{}, e.epoch != 1, len(e.link) != 0:
		return invalid("wrong first entry")
	case len(e.members) != 1, e.members[0].id != e.subject, e.byRecovery, e.signer != e.subject:
		return invalid("wrong first member")
	}
	return nil
}

func (s *State) checkNext(e *entry) error {
	if e.tag != s.tag || e.prev != s.heads[len(s.heads)-1] {
		return invalid("does not follow the previous entry")
	}
	if e.idCheck != s.last.idCheck {
		return invalid("id key changed")
	}
	if e.byRecovery && e.signer != ([deviceIDSize]byte{}) {
		return invalid("ambiguous signer")
	}
	none := [deviceIDSize]byte{}
	want := s.last.members
	rekey, sameRecovery := false, true
	switch e.action {
	case ActionAdd:
		added := e.members[len(e.members)-1]
		if added.id != e.subject || e.subject == none {
			return invalid("wrong subject")
		}
		want = append(slices.Clone(want), added)
	case ActionRevoke:
		i, ok := s.member(e.subject)
		if !ok {
			return invalid("wrong subject")
		}
		// A device that removes itself would choose the key it is supposed to lose.
		if !e.byRecovery && e.signer == e.subject {
			return invalid("device removed itself")
		}
		want = slices.Delete(slices.Clone(want), i, i+1)
		rekey = true
	case ActionReplaceKey:
		if e.subject != none {
			return invalid("wrong subject")
		}
		rekey, sameRecovery = true, false
	case ActionDisable, ActionKeep:
		if e.subject != none {
			return invalid("wrong subject")
		}
	default:
		return invalid("unknown action")
	}
	if !slices.EqualFunc(e.members, want, Member.equal) {
		return invalid("member list does not match the action")
	}
	if e.recovery.equal(s.recovery) != sameRecovery {
		return invalid("recovery key does not match the action")
	}
	if rekey {
		if e.epoch != s.last.epoch+1 || e.epoch == 0 || e.epochCheck == s.last.epochCheck || len(e.link) == 0 {
			return invalid("epoch did not change")
		}
	} else if e.epoch != s.last.epoch || e.epochCheck != s.last.epochCheck || len(e.link) != 0 {
		return invalid("epoch changed")
	}
	return nil
}

// Keyring holds the secrets of an account's epochs.
type Keyring struct {
	redacted
	tag    [hashSize]byte
	idKey  [keySize]byte
	epoch  uint32
	epochs map[uint32][keySize]byte
}

func (k *Keyring) Epoch() uint32 { return k.epoch }

func epochBytes(epoch uint32) []byte { return binary.BigEndian.AppendUint32(nil, epoch) }

func epochCheck(tag [hashSize]byte, epoch uint32, key [keySize]byte) [hashSize]byte {
	return labelledHash(labelEpochCheck, tag[:], epochBytes(epoch), key[:])
}

func idCheck(tag [hashSize]byte, key [keySize]byte) [hashSize]byte {
	return labelledHash(labelIDCheck, tag[:], key[:])
}

func sealInfo(e *entry, recipient []byte) []byte {
	return slices.Concat([]byte(labelEpochSeal), []byte{0}, e.tag[:],
		binary.BigEndian.AppendUint64(nil, e.index), epochBytes(e.epoch), recipient)
}

func memberRecipient(id [deviceIDSize]byte) []byte { return append([]byte{'m'}, id[:]...) }

var recoveryRecipient = []byte{'r'}

func gcm(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // every key is derived with a fixed length
	}
	out, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return out
}

func sealBox(key, plaintext, aad []byte) []byte {
	box := gcm(key)
	out := make([]byte, box.NonceSize(), box.NonceSize()+len(plaintext)+box.Overhead())
	_, _ = rand.Read(out)
	return box.Seal(out, out, plaintext, aad)
}

func openBox(key, sealed, aad []byte) ([]byte, error) {
	box := gcm(key)
	if len(sealed) < box.NonceSize()+box.Overhead() {
		return nil, ErrMalformed
	}
	return box.Open(nil, sealed[:box.NonceSize()], sealed[box.NonceSize():], aad)
}

// Unlock opens the account's epoch keys with the keys of a member device. It works on an unauthenticated State too.
func (s *State) Unlock(d *Device) (*Keyring, error) {
	if !s.Has(d) {
		return nil, ErrNotMember
	}
	i, _ := s.member(d.id)
	return s.unlock(d.keys, s.last.sealed[i], memberRecipient(d.id))
}

// UnlockWithAccountKey opens the epoch keys with the account key.
func (s *State) UnlockWithAccountKey(k *AccountKey) (*Keyring, error) {
	pair, err := k.recovery()
	if err != nil {
		return nil, err
	}
	if !s.recovery.equal(pair.public()) {
		return nil, ErrWrongAccountKey
	}
	return s.unlock(pair, s.last.sealed[len(s.last.sealed)-1], recoveryRecipient)
}

func (s *State) unlock(pair *keyPair, sealed, recipient []byte) (*Keyring, error) {
	plain, err := hpke.Open(pair.seal, kdf(), aead(), sealInfo(s.last, recipient), sealed)
	if err != nil || len(plain) != 2*keySize {
		return nil, invalid("epoch key does not open")
	}
	ring := &Keyring{tag: s.tag, epoch: s.last.epoch, epochs: map[uint32][keySize]byte{}}
	key := [keySize]byte(plain[:keySize])
	ring.idKey = [keySize]byte(plain[keySize:])
	if idCheck(s.tag, ring.idKey) != s.last.idCheck {
		return nil, invalid("wrong id key")
	}
	for epoch := s.last.epoch; ; epoch-- {
		if epochCheck(s.tag, epoch, key) != s.epochCheck[epoch] {
			return nil, invalid("wrong epoch key")
		}
		ring.epochs[epoch] = key
		if epoch == 1 {
			return ring, nil
		}
		previous, err := openBox(derive(key[:], labelEpochLink), s.links[epoch], sealLinkAAD(s.tag, epoch))
		if err != nil || len(previous) != keySize {
			return nil, invalid("previous epoch key does not open")
		}
		key = [keySize]byte(previous)
	}
}

func sealLinkAAD(tag [hashSize]byte, epoch uint32) []byte {
	return slices.Concat([]byte(labelEpochLink), []byte{0}, tag[:], epochBytes(epoch))
}

// Signer authorizes a change of the log.
type Signer struct {
	redacted
	recovery bool
	id       [deviceIDSize]byte
	key      ed25519.PrivateKey
}

func (d *Device) Signer() Signer { return Signer{id: d.id, key: d.keys.sign} }

// Signer lets a device that only has the account key enrol itself or remove others.
func (k *AccountKey) Signer() (Signer, error) {
	pair, err := k.recovery()
	if err != nil {
		return Signer{}, err
	}
	return Signer{recovery: true, key: pair.sign}, nil
}

// Change is a new log entry, the state after it and the keys that state uses. State and Keys are valid only once the
// server has accepted the entry. When another device was faster they must be dropped, not merged.
type Change struct {
	Entry []byte
	State *State
	Keys  *Keyring
}

// CreateLog starts the log of an account with this device as its only member.
func CreateLog(k *AccountKey, d *Device, label string, now int64) (*Change, error) {
	pair, err := k.recovery()
	if err != nil {
		return nil, err
	}
	ring := &Keyring{tag: random32(), idKey: random32(), epoch: 1, epochs: map[uint32][keySize]byte{1: random32()}}
	e := &entry{tag: ring.tag, action: ActionCreate, createdAt: now, epoch: 1, subject: d.id,
		members: []Member{d.Member(label)}, recovery: pair.public()}
	return finish(nil, e, ring, d.Signer(), pair)
}

// Add makes a device a member. The caller must have confirmed the member's keys with the user first.
func (s *State) Add(by Signer, ring *Keyring, m Member, now int64) (*Change, error) {
	if len(s.last.members) >= MaxMembers {
		return nil, ErrTooManyMembers
	}
	e := s.next(ActionAdd, now)
	e.subject = m.id
	e.members = append(e.members, m)
	return finish(s, e, ring, by, nil)
}

// Revoke removes a device and starts a new epoch. The caller must publish a manifest signed under the new state in the
// same step, because manifests of the old epoch stop being valid. The id key stays, so a removed device that sees the
// server's data can still test whether an object id it guesses exists.
func (s *State) Revoke(by Signer, ring *Keyring, deviceID string, now int64) (*Change, error) {
	i := slices.IndexFunc(s.last.members, func(m Member) bool { return m.ID() == deviceID })
	if i < 0 {
		return nil, ErrNotMember
	}
	e := s.next(ActionRevoke, now)
	e.subject = e.members[i].id
	e.members = slices.Delete(e.members, i, i+1)
	next, err := s.rekey(ring, e)
	if err != nil {
		return nil, err
	}
	return finish(s, e, next, by, nil)
}

// ReplaceAccountKey makes a new account key valid instead of the current one and starts a new epoch. The manifest rule
// of Revoke applies, and the server's reset token hash must be replaced in the same step.
func (s *State) ReplaceAccountKey(by Signer, ring *Keyring, k *AccountKey, now int64) (*Change, error) {
	pair, err := k.recovery()
	if err != nil {
		return nil, err
	}
	e := s.next(ActionReplaceKey, now)
	e.recovery = pair.public()
	next, err := s.rekey(ring, e)
	if err != nil {
		return nil, err
	}
	return finish(s, e, next, by, pair)
}

// Disable ends the log. Other devices return to an ordinary account only after they see this entry.
func (s *State) Disable(by Signer, ring *Keyring, now int64) (*Change, error) {
	return finish(s, s.next(ActionDisable, now), ring, by, nil)
}

// Keep takes back a disable entry that was made for this end of the log and has left the device. It stays valid for its
// signer's key, but it does not continue the log any more, so no device that has seen the new entry accepts it.
func (s *State) Keep(by Signer, ring *Keyring, now int64) (*Change, error) {
	return finish(s, s.next(ActionKeep, now), ring, by, nil)
}

func (s *State) next(action Action, now int64) *entry {
	return &entry{tag: s.tag, index: uint64(len(s.heads)), prev: s.heads[len(s.heads)-1], action: action, createdAt: now,
		epoch: s.last.epoch, members: slices.Clone(s.last.members), recovery: s.recovery}
}

// rekey checks the old key against the log first. A key left over from a change that lost a race has the right epoch
// number but another value, and linking it would lock everybody out for good.
func (s *State) rekey(k *Keyring, e *entry) (*Keyring, error) {
	if k.tag != s.tag || k.epoch != s.last.epoch || k.epoch == ^uint32(0) ||
		epochCheck(k.tag, k.epoch, k.epochs[k.epoch]) != s.last.epochCheck || idCheck(k.tag, k.idKey) != s.last.idCheck {
		return nil, ErrStaleKeys
	}
	next := &Keyring{tag: k.tag, idKey: k.idKey, epoch: k.epoch + 1, epochs: maps.Clone(k.epochs)}
	key, previous := random32(), k.epochs[k.epoch]
	next.epochs[next.epoch] = key
	e.epoch = next.epoch
	e.link = sealBox(derive(key[:], labelEpochLink), previous[:], sealLinkAAD(k.tag, next.epoch))
	return next, nil
}

func finish(s *State, e *entry, ring *Keyring, by Signer, introduced *keyPair) (*Change, error) {
	if ring.tag != e.tag || ring.epoch != e.epoch {
		return nil, ErrStaleKeys
	}
	key := ring.epochs[ring.epoch]
	e.epochCheck = epochCheck(e.tag, e.epoch, key)
	e.idCheck = idCheck(e.tag, ring.idKey)
	secret := slices.Concat(key[:], ring.idKey[:])
	seal := func(public []byte, recipient []byte) error {
		target, err := kem().NewPublicKey(public)
		if err != nil {
			return ErrMalformed
		}
		box, err := hpke.Seal(target, kdf(), aead(), sealInfo(e, recipient), secret)
		e.sealed = append(e.sealed, box)
		return err
	}
	for _, m := range e.members {
		if err := seal(m.keys.seal, memberRecipient(m.id)); err != nil {
			return nil, err
		}
	}
	if err := seal(e.recovery.seal, recoveryRecipient); err != nil {
		return nil, err
	}
	e.byRecovery, e.signer = by.recovery, by.id
	body := e.body()
	e.signature = ed25519.Sign(by.key, signed(labelEntrySign, body))
	if introduced != nil {
		e.intro = ed25519.Sign(introduced.sign, signed(labelEntryIntro, body))
	}
	change := &Change{Entry: e.marshal(body), Keys: ring}
	// The builder goes through the same checks as a foreign entry, so it cannot publish one that others refuse.
	var err error
	if s == nil {
		change.State, err = OpenLog([][]byte{change.Entry})
	} else {
		change.State, err = s.Append(change.Entry)
	}
	if err != nil {
		return nil, err
	}
	return change, nil
}

package e2ee

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type account struct {
	t       *testing.T
	key     *AccountKey
	entries [][]byte
	state   *State
	ring    *Keyring
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func device(t *testing.T) *Device { t.Helper(); return must[*Device](t)(NewDevice()) }

func newAccount(t *testing.T) (*account, *Device) {
	t.Helper()
	a, d := &account{t: t, key: NewAccountKey()}, device(t)
	a.take(CreateLog(a.key, d, "first", 1000))
	return a, d
}

func (a *account) take(c *Change, err error) {
	a.t.Helper()
	if err != nil {
		a.t.Fatal(err)
	}
	a.entries, a.state, a.ring = append(a.entries, c.Entry), c.State, c.Keys
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got error %v, want %v", err, want)
	}
}

func TestAccountKeyText(t *testing.T) {
	k := NewAccountKey()
	text := k.Text()
	if len(text) != 14*4+13 {
		t.Fatalf("unexpected length of %q", text)
	}
	messy := strings.ToLower(strings.ReplaceAll(text, "-", " \n"))
	messy = strings.NewReplacer("0", "o", "1", "l").Replace(messy)
	if got := must[*AccountKey](t)(ParseAccountKey(messy)); got.secret != k.secret {
		t.Fatal("key changed on the way through text")
	}
	replacement := byte('7')
	if text[10] == replacement {
		replacement = '8'
	}
	for _, bad := range []string{"", text[:len(text)-1], text + "0", text[:10] + string(replacement) + text[11:], "密钥"} {
		if _, err := ParseAccountKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if ResetTokenHash(k.ResetToken()) == k.ResetToken() || k.ResetToken() == NewAccountKey().ResetToken() {
		t.Fatal("reset token is not derived correctly")
	}
}

func TestLifecycleKeepsEveryObjectReadable(t *testing.T) {
	a, first := newAccount(t)
	type stored struct {
		wire string
		blob []byte
		o    Object
	}
	var objects []stored
	seal := func(id string) {
		o := Object{Kind: "asset", ID: id, Content: []byte("content of " + id)}
		wire, blob, err := a.ring.Seal(o)
		if err != nil {
			t.Fatal(err)
		}
		objects = append(objects, stored{wire, blob, o})
	}
	check := func(who string, ring *Keyring) {
		t.Helper()
		for _, s := range objects {
			got, err := ring.Open(s.wire, s.blob)
			if err != nil || got.ID != s.o.ID || got.Kind != s.o.Kind || !bytes.Equal(got.Content, s.o.Content) {
				t.Fatalf("%s cannot read %s: %v", who, s.o.ID, err)
			}
		}
	}
	seal("epoch-1")
	second, third := device(t), device(t)
	a.take(a.state.Add(first.Signer(), a.ring, second.Member("second"), 1001))
	a.take(a.state.Add(must[Signer](t)(a.key.Signer()), a.ring, third.Member("third"), 1002))
	oldRing := must[*Keyring](t)(a.state.Unlock(third))
	a.take(a.state.Revoke(first.Signer(), a.ring, third.ID(), 1003))
	seal("epoch-2")
	oldKey := a.key
	a.key = NewAccountKey()
	a.take(a.state.ReplaceAccountKey(second.Signer(), a.ring, a.key, 1004))
	seal("epoch-3")

	reopened := must[*State](t)(OpenLog(a.entries))
	check("first", must[*Keyring](t)(reopened.Unlock(first)))
	check("second", must[*Keyring](t)(reopened.Unlock(second)))
	check("account key", must[*Keyring](t)(reopened.UnlockWithAccountKey(a.key)))

	_, err := reopened.Unlock(third)
	wantErr(t, err, ErrNotMember)
	_, err = oldRing.Open(objects[1].wire, objects[1].blob)
	wantErr(t, err, ErrUnknownEpoch)
	_, err = reopened.UnlockWithAccountKey(oldKey)
	wantErr(t, err, ErrWrongAccountKey)

	a.take(a.state.Disable(second.Signer(), a.ring, 1005))
	if !a.state.Disabled() {
		t.Fatal("log is not disabled")
	}
	_, err = a.state.Add(first.Signer(), a.ring, device(t).Member("late"), 1006)
	wantErr(t, err, ErrDisabled)
	_, _, err = a.state.SignManifest(first, nil, nil)
	wantErr(t, err, ErrDisabled)
}

func TestDeviceAndMemberRoundTrip(t *testing.T) {
	a, d := newAccount(t)
	restored := must[*Device](t)(ParseDevice(d.Marshal()))
	must[*Keyring](t)(a.state.Unlock(restored))
	m := d.Member(strings.Repeat("机", 100))
	if len(m.Label) > MaxLabelBytes || !strings.HasPrefix(strings.Repeat("机", 100), m.Label) {
		t.Fatalf("label was cut wrongly: %q", m.Label)
	}
	if got := must[Member](t)(ParseMember(m.Marshal())); !got.equal(m) {
		t.Fatal("member changed")
	}
}

func TestLogRejectsAnyChangedByte(t *testing.T) {
	a, first := newAccount(t)
	a.take(a.state.Add(first.Signer(), a.ring, device(t).Member("second"), 1001))
	prefix := must[*State](t)(OpenLog(a.entries[:1]))
	if !prefix.Follows(a.entries[1]) || prefix.Follows(a.entries[0]) || a.state.Follows(a.entries[1]) || prefix.Follows(nil) {
		t.Fatal("Follows does not recognize the next entry")
	}
	if prefix.LastAction() != ActionCreate || a.state.LastAction() != ActionAdd {
		t.Fatal("wrong last action")
	}
	for i := range a.entries[1] {
		changed := bytes.Clone(a.entries[1])
		changed[i] ^= 1
		if _, err := prefix.Append(changed); err == nil {
			t.Fatalf("accepted a change of byte %d", i)
		}
	}
	for i := range a.entries[0] {
		changed := bytes.Clone(a.entries[0])
		changed[i] ^= 1
		if _, err := OpenLog([][]byte{changed}); err == nil {
			t.Fatalf("accepted a change of byte %d of the first entry", i)
		}
	}
	for _, order := range [][][]byte{nil, {a.entries[1]}, {a.entries[0], a.entries[0]}, {a.entries[1], a.entries[0]}, {a.entries[0], append(bytes.Clone(a.entries[1]), 0)}} {
		if _, err := OpenLog(order); err == nil {
			t.Fatal("accepted a wrong sequence")
		}
	}
}

// forge signs an entry without the builder's checks, as an attacker who holds a valid signing key can.
func forge(t *testing.T, s *State, by Signer, change func(*entry)) []byte {
	t.Helper()
	e := s.next(ActionAdd, 2000)
	e.epochCheck, e.idCheck = s.last.epochCheck, s.last.idCheck
	change(e)
	for range len(e.members) + 1 {
		e.sealed = append(e.sealed, []byte("sealed"))
	}
	e.byRecovery, e.signer = by.recovery, by.id
	body := e.body()
	e.signature = ed25519.Sign(by.key, signed(labelEntrySign, body))
	if e.introducesRecovery() {
		e.intro = make([]byte, ed25519.SignatureSize)
	}
	return e.marshal(body)
}

func TestLogRejectsForbiddenChanges(t *testing.T) {
	a, first := newAccount(t)
	second, removed, outsider := device(t), device(t), device(t)
	a.take(a.state.Add(first.Signer(), a.ring, second.Member("second"), 1001))
	a.take(a.state.Add(first.Signer(), a.ring, removed.Member("removed"), 1002))
	a.take(a.state.Revoke(first.Signer(), a.ring, removed.ID(), 1003))
	add := func(m Member) func(*entry) {
		return func(e *entry) { e.subject = m.id; e.members = append(e.members, m) }
	}
	if _, err := a.state.Append(forge(t, a.state, first.Signer(), add(outsider.Member("ok")))); err != nil {
		t.Fatalf("the forging helper does not build a valid entry: %v", err)
	}
	rekey := func(e *entry) {
		e.epoch++
		e.epochCheck[0] ^= 1
		e.link = []byte("link")
	}
	cases := map[string]struct {
		by     Signer
		change func(*entry)
	}{
		"device adds itself":              {outsider.Signer(), add(outsider.Member("x"))},
		"removed device signs":            {removed.Signer(), add(outsider.Member("x"))},
		"removed device returns":          {first.Signer(), add(removed.Member("x"))},
		"hidden second device":            {first.Signer(), func(e *entry) { add(outsider.Member("x"))(e); e.members = append(e.members, device(t).Member("y")) }},
		"subject differs from new device": {first.Signer(), func(e *entry) { add(outsider.Member("x"))(e); e.subject = first.id }},
		"add renames a member":            {first.Signer(), func(e *entry) { e.members[0].Label = "other"; add(outsider.Member("x"))(e) }},
		"add swaps a member's keys":       {first.Signer(), func(e *entry) { e.members[1].keys = device(t).keys.public(); add(outsider.Member("x"))(e) }},
		"add changes the epoch":           {first.Signer(), func(e *entry) { add(outsider.Member("x"))(e); rekey(e) }},
		"add changes the recovery key": {first.Signer(), func(e *entry) {
			add(outsider.Member("x"))(e)
			e.recovery = device(t).keys.public()
		}},
		"add changes the id key": {first.Signer(), func(e *entry) { add(outsider.Member("x"))(e); e.idCheck[0] ^= 1 }},
		"revoke keeps the epoch": {first.Signer(), func(e *entry) {
			e.action, e.subject, e.members = ActionRevoke, second.id, e.members[:1]
		}},
		"revoke keeps the device": {first.Signer(), func(e *entry) { e.action, e.subject = ActionRevoke, second.id; rekey(e) }},
		"device removes itself": {second.Signer(), func(e *entry) {
			e.action, e.subject, e.members = ActionRevoke, second.id, e.members[:1]
			rekey(e)
		}},
		"new recovery key without its signature": {first.Signer(), func(e *entry) {
			e.action, e.recovery = ActionReplaceKey, device(t).keys.public()
			rekey(e)
		}},
		"disable removes a member": {first.Signer(), func(e *entry) { e.action, e.members = ActionDisable, e.members[:1] }},
		"keep removes a member":    {first.Signer(), func(e *entry) { e.action, e.members = ActionKeep, e.members[:1] }},
		"keep names a device":      {first.Signer(), func(e *entry) { e.action, e.subject = ActionKeep, second.id }},
		"keep changes the epoch":   {first.Signer(), func(e *entry) { e.action = ActionKeep; rekey(e) }},
		"keep by an outsider":      {outsider.Signer(), func(e *entry) { e.action = ActionKeep }},
		"second create":            {first.Signer(), func(e *entry) { e.action = ActionCreate }},
		"unknown action":           {first.Signer(), func(e *entry) { e.action = 9 }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := a.state.Append(forge(t, a.state, c.by, c.change))
			wantErr(t, err, ErrInvalidLog)
		})
	}
	if _, err := a.state.Revoke(first.Signer(), a.ring, removed.ID(), 1004); !errors.Is(err, ErrNotMember) {
		t.Fatalf("revoking a removed device: %v", err)
	}
}

// A disable entry that was signed and then taken back.
func TestKeepTakesBackDisable(t *testing.T) {
	a, first := newAccount(t)
	pin := must[Pin](t)(signedPin(a, first))
	disabled := must[*Change](t)(a.state.Disable(first.Signer(), a.ring, 1001))
	kept := must[*Change](t)(a.state.Keep(first.Signer(), a.ring, 1002))
	if err := pin.CheckDisabled(disabled.State); err != nil {
		t.Fatal(err) // whoever has not seen the new entry can still be shown the old one
	}
	if _, err := kept.State.Append(disabled.Entry); !errors.Is(err, ErrInvalidLog) {
		t.Fatalf("append = %v", err)
	}
	_, after, err := kept.State.SignManifest(first, &pin, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := after.CheckDisabled(disabled.State); !errors.Is(err, ErrRollback) {
		t.Fatalf("check = %v", err)
	}
	if kept.State.Epoch() != a.state.Epoch() || kept.State.Disabled() || !kept.State.Has(first) {
		t.Fatal("keep changed the account")
	}
	if _, err := kept.State.Disable(first.Signer(), kept.Keys, 1003); err != nil {
		t.Fatal(err)
	}
}

func signedPin(a *account, d *Device) (Pin, error) {
	_, pin, err := a.state.SignManifest(d, nil, nil)
	return pin, err
}

// The server knows the recovery public keys. It must not be able to use them in a log of its own.
func TestAccountKeyHolderRejectsInventedLog(t *testing.T) {
	a, _ := newAccount(t)
	attacker := device(t)
	attackerKey := NewAccountKey()
	invented := must[*Change](t)(CreateLog(attackerKey, attacker, "first", 1))
	if invented.State.MatchesAccountKey(a.key) {
		t.Fatal("a foreign log matches the account key")
	}

	e, _, err := parseEntry(invented.Entry)
	if err != nil {
		t.Fatal(err)
	}
	e.recovery = a.state.recovery
	body := e.body()
	e.signature = ed25519.Sign(attacker.keys.sign, signed(labelEntrySign, body))
	pair := must[*keyPair](t)(attackerKey.recovery())
	e.intro = ed25519.Sign(pair.sign, signed(labelEntryIntro, body))
	_, err = OpenLog([][]byte{e.marshal(body)})
	wantErr(t, err, ErrInvalidLog)

	replace := forge(t, invented.State, attacker.Signer(), func(e *entry) {
		e.action, e.recovery = ActionReplaceKey, a.state.recovery
		e.epoch++
		e.epochCheck[0] ^= 1
		e.link = []byte("link")
	})
	_, err = invented.State.Append(replace)
	wantErr(t, err, ErrInvalidLog)
}

func TestUnlockRejectsWrongEpochKey(t *testing.T) {
	a, first := newAccount(t)
	second := device(t)
	bad := &Keyring{tag: a.ring.tag, idKey: a.ring.idKey, epoch: 1, epochs: map[uint32][keySize]byte{1: random32()}}
	if _, err := a.state.Add(first.Signer(), bad, second.Member("second"), 1); err == nil {
		t.Fatal("a member could hand another key to the new device")
	}
	entry := forge(t, a.state, first.Signer(), func(e *entry) {
		m := second.Member("second")
		e.subject, e.members = m.id, append(e.members, m)
	})
	s := must[*State](t)(a.state.Append(entry))
	_, err := s.Unlock(second)
	wantErr(t, err, ErrInvalidLog)
}

func TestMemberLimitFitsOneEntry(t *testing.T) {
	a, first := newAccount(t)
	label := strings.Repeat("n", MaxLabelBytes)
	for len(a.state.Members()) < MaxMembers {
		a.take(a.state.Add(first.Signer(), a.ring, device(t).Member(label), 1))
	}
	if n := len(a.entries[len(a.entries)-1]); n > MaxEntryBytes {
		t.Fatalf("entry has %d bytes", n)
	}
	_, err := a.state.Add(first.Signer(), a.ring, device(t).Member(label), 1)
	wantErr(t, err, ErrTooManyMembers)
}

func TestObjectBinding(t *testing.T) {
	a, _ := newAccount(t)
	other, _ := newAccount(t)
	wire, blob, err := a.ring.Seal(Object{Kind: "preference", ID: "preference/theme", Content: []byte("dark")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire, "theme") || bytes.Contains(blob, []byte("preference")) {
		t.Fatal("the id or kind is visible")
	}
	if wire == other.ring.WireID("preference/theme") {
		t.Fatal("wire ids are the same in two accounts")
	}
	for i := range blob {
		changed := bytes.Clone(blob)
		changed[i] ^= 1
		if _, err := a.ring.Open(wire, changed); err == nil {
			t.Fatalf("accepted a change of byte %d", i)
		}
	}
	for n := range blob {
		if _, err := a.ring.Open(wire, blob[:n]); err == nil {
			t.Fatalf("accepted %d of %d bytes", n, len(blob))
		}
	}
	_, err = a.ring.Open(a.ring.WireID("preference/font"), blob)
	wantErr(t, err, ErrObject)
	_, err = other.ring.Open(wire, blob)
	wantErr(t, err, ErrObject)
	for _, bad := range []Object{{Kind: "", ID: "a"}, {Kind: "a", ID: ""}, {Kind: "a", ID: strings.Repeat("a", 129)}, {Kind: "a", ID: "\xff"}} {
		if _, _, err := a.ring.Seal(bad); err == nil {
			t.Errorf("sealed %+v", bad)
		}
	}
}

func TestPaddingHidesSmallDifferences(t *testing.T) {
	a, _ := newAccount(t)
	size := func(n int) int {
		content := bytes.Repeat([]byte{0}, n)
		wire, blob, err := a.ring.Seal(Object{Kind: "asset", ID: "a", Content: content})
		if err != nil {
			t.Fatal(err)
		}
		got := must[Object](t)(a.ring.Open(wire, blob))
		if !bytes.Equal(got.Content, content) {
			t.Fatalf("content of %d zero bytes changed", n)
		}
		return len(blob)
	}
	if size(0) != size(200) {
		t.Fatal("small objects differ in size")
	}
	for _, n := range []int{1000, 5000, 70000, 1 << 20} {
		if got := size(n); got > n+n*12/100+400 {
			t.Errorf("%d bytes became %d", n, got)
		}
	}
	for n := 257; n < 1<<16; n++ {
		p := paddedSize(n)
		if p < n || p > n+n*12/100+1 || paddedSize(p) != p {
			t.Fatalf("paddedSize(%d) = %d", n, p)
		}
	}
}

func refs(a *account, ids ...string) (out []BlobRef) {
	for _, id := range ids {
		out = append(out, BlobRef{WireID: a.ring.WireID(id), Hash: BlobHash([]byte(id))})
	}
	return out
}

func (a *account) sign(d *Device, previous *Pin, list []BlobRef) ([]byte, Pin) {
	a.t.Helper()
	data, pin, err := a.state.SignManifest(d, previous, list)
	if err != nil {
		a.t.Fatal(err)
	}
	return data, pin
}

func TestManifestDetectsChangedObjects(t *testing.T) {
	a, first := newAccount(t)
	list := refs(a, "a", "b", "c")
	data, _ := a.sign(first, nil, list)
	m := must[*Manifest](t)(a.state.VerifyManifest(data))
	reversed := slices.Clone(list)
	slices.Reverse(reversed)
	if err := m.Check(reversed); err != nil {
		t.Fatalf("the order of the list matters: %v", err)
	}
	swapped := slices.Clone(list)
	swapped[0].Hash, swapped[1].Hash = swapped[1].Hash, swapped[0].Hash
	for name, bad := range map[string][]BlobRef{
		"missing":   list[:2],
		"extra":     append(slices.Clone(list), refs(a, "d")...),
		"duplicate": append(slices.Clone(list[:2]), list[1]),
		"swapped":   swapped,
		"empty":     nil,
		"bad id":    {{WireID: "x"}},
	} {
		if err := m.Check(bad); !errors.Is(err, ErrObjectSet) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for i := range data {
		changed := bytes.Clone(data)
		changed[i] ^= 1
		if _, err := a.state.VerifyManifest(changed); err == nil {
			t.Fatalf("accepted a change of byte %d", i)
		}
	}
	if len(data) > MaxManifestBytes {
		t.Fatalf("manifest has %d bytes", len(data))
	}
}

func TestRemovedDeviceCannotSignManifests(t *testing.T) {
	a, first := newAccount(t)
	second := device(t)
	a.take(a.state.Add(first.Signer(), a.ring, second.Member("second"), 1))
	before := a.state
	old, _ := a.sign(second, nil, refs(a, "a"))
	oldByFirst, _ := a.sign(first, nil, refs(a, "a"))
	a.take(a.state.Revoke(first.Signer(), a.ring, second.ID(), 2))
	for name, data := range map[string][]byte{"by the removed device": old, "by a member before the change": oldByFirst} {
		if _, err := a.state.VerifyManifest(data); !errors.Is(err, ErrInvalidManifest) {
			t.Errorf("manifest %s: %v", name, err)
		}
	}
	late, _, err := before.SignManifest(second, nil, refs(a, "a", "planted"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.state.VerifyManifest(late)
	wantErr(t, err, ErrInvalidManifest)
	if _, _, err := a.state.SignManifest(second, nil, nil); !errors.Is(err, ErrNotMember) {
		t.Fatalf("removed device signed: %v", err)
	}
}

func TestPinDetectsRollback(t *testing.T) {
	a, first := newAccount(t)
	oldState := a.state
	d1, p1 := a.sign(first, nil, refs(a, "a"))
	d2, p2 := a.sign(first, &p1, refs(a, "a", "b"))
	fork, forkPin := a.sign(first, &p1, refs(a, "a", "c"))
	forkNext, _ := a.sign(first, &forkPin, refs(a, "a", "c"))
	d3, p3 := a.sign(first, &p2, refs(a, "b"))

	for _, step := range []struct {
		from      Pin
		manifests [][]byte
		to        Pin
	}{{p1, [][]byte{d1}, p1}, {p1, [][]byte{d2}, p2}, {p1, [][]byte{d2, d3}, p3}, {p2, [][]byte{d3}, p3}} {
		got, m, err := step.from.Advance(a.state, step.manifests)
		if err != nil || got != step.to || m.Version != step.to.Version() {
			t.Fatalf("version %d to %d: %v", step.from.Version(), step.to.Version(), err)
		}
	}
	for name, manifests := range map[string][][]byte{
		"nothing":                      nil,
		"older":                        {d1},
		"other content, same version":  {fork},
		"successor of another history": {forkNext},
		"whole other history":          {fork, forkNext},
		"gap":                          {d3, d3},
		"repeated":                     {d2, d2},
	} {
		if got, _, err := p2.Advance(a.state, manifests); !errors.Is(err, ErrRollback) || got != p2 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := p1.Advance(a.state, [][]byte{d3}); !errors.Is(err, ErrRollback) {
		t.Errorf("missing version: %v", err)
	}

	a.take(a.state.Add(first.Signer(), a.ring, device(t).Member("second"), 1))
	d4, p4 := a.sign(first, &p3, refs(a, "a", "b"))
	if _, _, err := p3.Advance(a.state, [][]byte{d4}); err != nil {
		t.Fatal(err)
	}
	_, _, err := p4.Advance(oldState, [][]byte{d4})
	wantErr(t, err, ErrRollback)
	_, _, err = oldState.SignManifest(first, &p4, nil)
	wantErr(t, err, ErrRollback)
	stranger, strangerDevice := newAccount(t)
	foreign, _ := stranger.sign(strangerDevice, nil, nil)
	_, _, err = p4.Advance(stranger.state, [][]byte{foreign})
	wantErr(t, err, ErrRollback)
	_, _, err = p4.Advance(a.state, [][]byte{foreign})
	wantErr(t, err, ErrRollback)
	if got := must[Pin](t)(ParsePin(p4.Marshal())); got != p4 {
		t.Fatal("pin changed in storage")
	}

	wantErr(t, p4.CheckDisabled(a.state), ErrRollback)
	a.take(a.state.Disable(first.Signer(), a.ring, 3))
	if err := p4.CheckDisabled(a.state); err != nil {
		t.Fatal(err)
	}
	_, _, err = p4.Advance(a.state, [][]byte{d4})
	wantErr(t, err, ErrDisabled)
}

func TestRestoredServer(t *testing.T) {
	a, first := newAccount(t)
	backup, backupPin := a.sign(first, nil, refs(a, "a"))
	_, pin := a.sign(first, &backupPin, refs(a, "a", "b"))
	_, _, err := pin.Advance(a.state, [][]byte{backup})
	wantErr(t, err, ErrRollback)
	if got, _, err := pin.AcceptRestored(a.state, backup); err != nil || got != backupPin {
		t.Fatalf("restore: %v", err)
	}
	fake, fakeDevice := newAccount(t)
	foreign, _ := fake.sign(fakeDevice, nil, nil)
	_, _, err = pin.AcceptRestored(fake.state, foreign)
	wantErr(t, err, ErrRollback)
}

func TestChainFromStoredManifest(t *testing.T) {
	a, first := newAccount(t)
	d1, p1 := a.sign(first, nil, nil)
	before := a.state
	a.take(a.state.ReplaceAccountKey(first.Signer(), a.ring, NewAccountKey(), 1))
	d2, p2 := a.sign(first, &p1, nil)
	c := must[*Chain](t)(ChainAfter(d1))
	if err := c.Add(d2); err != nil {
		t.Fatal(err)
	}
	if got, _, err := c.Finish(a.state); err != nil || got != p2 {
		t.Fatalf("chain over an epoch change: %v", err)
	}
	c = must[*Chain](t)(ChainAfter(d1))
	if err := c.Add(d2); err != nil {
		t.Fatal(err)
	}
	wantErr(t, c.Add(d1), ErrRollback)
	_, _, err := c.Finish(a.state)
	wantErr(t, err, ErrRollback)

	// The log must continue the one the starting manifest was made for.
	c = must[*Chain](t)(ChainAfter(d2))
	if err := c.Add(d2); err != nil {
		t.Fatal(err)
	}
	_, _, err = c.Finish(before)
	wantErr(t, err, ErrRollback)
}

// The chain may pass through manifests of devices and epochs that are gone, but it may not end with one.
func TestPinAdvancesAcrossRevocation(t *testing.T) {
	a, first := newAccount(t)
	second := device(t)
	a.take(a.state.Add(first.Signer(), a.ring, second.Member("second"), 1))
	_, p1 := a.sign(first, nil, refs(a, "a"))
	bySecond, p2 := a.sign(second, &p1, refs(a, "a", "b"))
	a.take(a.state.Revoke(first.Signer(), a.ring, second.ID(), 2))
	after, p3 := a.sign(first, &p2, refs(a, "a", "b"))
	got, _, err := p1.Advance(a.state, [][]byte{bySecond, after})
	if err != nil || got != p3 {
		t.Fatalf("chain across the revocation: %v", err)
	}
	_, _, err = p1.Advance(a.state, [][]byte{bySecond})
	wantErr(t, err, ErrInvalidManifest)
	_, _, err = p2.Advance(a.state, [][]byte{bySecond})
	wantErr(t, err, ErrInvalidManifest)
}

// Two devices change the epoch at once and one loses. Its leftover key has the right number but not the right value.
func TestStaleKeysCannotLockTheAccount(t *testing.T) {
	a, first := newAccount(t)
	second, third := device(t), device(t)
	a.take(a.state.Add(first.Signer(), a.ring, second.Member("second"), 1))
	a.take(a.state.Add(first.Signer(), a.ring, third.Member("third"), 2))
	lost := must[*Change](t)(a.state.Revoke(second.Signer(), a.ring, third.ID(), 3))
	a.take(a.state.Revoke(first.Signer(), a.ring, third.ID(), 3))
	if lost.Keys.Epoch() != a.ring.Epoch() {
		t.Fatal("the race did not happen")
	}
	_, err := a.state.ReplaceAccountKey(second.Signer(), lost.Keys, NewAccountKey(), 4)
	wantErr(t, err, ErrStaleKeys)
	_, err = a.state.Revoke(first.Signer(), lost.Keys, second.ID(), 4)
	wantErr(t, err, ErrStaleKeys)
	if _, err = a.state.Add(second.Signer(), lost.Keys, device(t).Member("fourth"), 4); err == nil {
		t.Fatal("stale keys were accepted")
	}
	a.take(a.state.ReplaceAccountKey(second.Signer(), must[*Keyring](t)(a.state.Unlock(second)), NewAccountKey(), 4))
	must[*Keyring](t)(a.state.Unlock(first))
}

func TestSecretsAreNotPrinted(t *testing.T) {
	a, d := newAccount(t)
	signer := must[Signer](t)(a.key.Signer())
	invite := must[*Invite](t)(NewInvite("r"))
	for _, v := range []any{a.key, *a.key, d, *d, a.ring, *a.ring, signer, invite, *invite, *d.keys, struct{ K *AccountKey }{a.key}} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%x"} {
			if got := fmt.Sprintf(format, v); len(got) > 80 {
				t.Errorf("%T with %s prints %d bytes", v, format, len(got))
			}
		}
	}
}

func TestInviteApproval(t *testing.T) {
	a, first := newAccount(t)
	joiner := device(t)
	m, invite := joiner.Member("phone"), must[*Invite](t)(NewInvite("r1"))
	scanned := must[*Invite](t)(ParseInvite(invite.Text()))
	if scanned.RequestID != "r1" || scanned.secret != invite.secret {
		t.Fatal("the QR text changed the invite")
	}
	for _, bad := range []string{"", invitePrefix, invite.Text()[1:], invite.Text() + "0", strings.ToLower(invite.Text())} {
		if _, err := ParseInvite(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	join := invite.Join(m)
	if got := must[Member](t)(scanned.OpenJoin(join)); !got.equal(m) {
		t.Fatal("member changed")
	}
	other := &Invite{RequestID: "r2", secret: invite.secret}
	for _, id := range []string{"", strings.Repeat("r", maxRequestIDBytes+1)} {
		if _, err := NewInvite(id); err == nil {
			t.Errorf("accepted a request id of %d bytes", len(id))
		}
	}
	_, err := other.OpenJoin(join)
	wantErr(t, err, ErrPairing)
	_, err = must[*Invite](t)(NewInvite("r1")).OpenJoin(join)
	wantErr(t, err, ErrPairing)
	old, oldPin := a.sign(first, nil, refs(a, "a"))
	current, pin := a.sign(first, &oldPin, refs(a, "a", "b"))
	a.take(a.state.Add(first.Signer(), a.ring, m, 1))
	pin, _, err = pin.Advance(a.state, [][]byte{current})
	if err != nil {
		t.Fatal(err)
	}
	approve := scanned.Approve(m, pin)
	received := must[Pin](t)(invite.OpenApprove(m, approve))
	a.checkJoin(received, joiner, old, current)
	_, err = invite.OpenApprove(device(t).Member("phone"), approve)
	wantErr(t, err, ErrPairing)
	for i := range join {
		changed := bytes.Clone(join)
		changed[i] ^= 1
		if _, err := scanned.OpenJoin(changed); err == nil {
			t.Fatalf("accepted a change of byte %d of the join message", i)
		}
	}
	for i := range approve {
		changed := bytes.Clone(approve)
		changed[i] ^= 1
		if _, err := invite.OpenApprove(m, changed); err == nil {
			t.Fatalf("accepted a change of byte %d of the approval", i)
		}
	}
}

// checkJoin finishes an approval. The server must not be able to start the new device on older objects.
func (a *account) checkJoin(pin Pin, joiner *Device, old, current []byte) {
	a.t.Helper()
	if _, m, err := pin.Join(a.state, joiner, [][]byte{current}); err != nil || m.Count != 2 {
		a.t.Fatalf("join: %v", err)
	}
	_, _, err := pin.Join(a.state, joiner, [][]byte{old})
	wantErr(a.t, err, ErrRollback)
	_, _, err = pin.Join(a.state, device(a.t), [][]byte{current})
	wantErr(a.t, err, ErrNotMember)
	fake, fakeDevice := newAccount(a.t)
	manifest, _ := fake.sign(fakeDevice, nil, nil)
	_, _, err = pin.Join(fake.state, joiner, [][]byte{manifest})
	wantErr(a.t, err, ErrRollback)
}

func TestCodeApproval(t *testing.T) {
	a, first := newAccount(t)
	joiner := device(t)
	old, oldPin := a.sign(first, nil, refs(a, "a"))
	current, approverPin := a.sign(first, &oldPin, refs(a, "a", "b"))
	j, commitment := NewCodeJoiner("r1", joiner.Member("phone"))
	approver, offer, err := NewCodeApprover("r1", commitment, approverPin)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := approver.Check("00000000"); !errors.Is(err, ErrPairing) {
		t.Fatalf("checked before the reveal: %v", err)
	}
	reveal, code, err := j.Accept(offer)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := j.Accept(offer); !errors.Is(err, ErrPairing) {
		t.Fatalf("second offer: %v", err)
	}
	if err := approver.Receive(reveal); err != nil {
		t.Fatal(err)
	}
	wantErr(t, approver.Receive(reveal), ErrPairing)
	if _, _, err := approver.Check("x"); !errors.Is(err, ErrPairingCode) {
		t.Fatalf("typo: %v", err)
	}
	m, confirm, err := approver.Check(code[:4] + " " + code[4:])
	if err != nil {
		t.Fatal(err)
	}
	a.take(a.state.Add(first.Signer(), a.ring, m, 1))
	if _, err := j.Confirm("x"); !errors.Is(err, ErrPairingCode) {
		t.Fatalf("typo: %v", err)
	}
	a.checkJoin(must[Pin](t)(j.Confirm(confirm)), joiner, old, current)
}

func TestCodeApprovalUnderAttack(t *testing.T) {
	a, first := newAccount(t)
	fake, fakeDevice := newAccount(t)
	_, pin := a.sign(first, nil, nil)
	_, fakePin := fake.sign(fakeDevice, nil, nil)
	j, joinerCommitment := NewCodeJoiner("r1", device(t).Member("phone"))
	mallory, ownCommitment := NewCodeJoiner("r1", device(t).Member("phone"))
	approver, offer, err := NewCodeApprover("r1", ownCommitment, pin)
	if err != nil {
		t.Fatal(err)
	}
	_, forged, err := NewCodeApprover("r1", joinerCommitment, fakePin)
	if err != nil {
		t.Fatal(err)
	}
	reveal, code, err := j.Accept(forged)
	if err != nil {
		t.Fatal(err)
	}
	wantErr(t, approver.Receive(reveal), ErrPairing)
	own, _, err := mallory.Accept(offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := approver.Receive(own); err != nil {
		t.Fatal(err)
	}
	for range codeAttempts {
		if _, _, err := approver.Check(code); !errors.Is(err, ErrPairingCode) {
			t.Fatalf("the relayed code was accepted: %v", err)
		}
	}
	_, _, err = approver.Check(code)
	wantErr(t, err, ErrPairing)
	for range codeAttempts {
		_, _ = j.Confirm("x")
	}
	_, err = j.Confirm(j.confirm)
	wantErr(t, err, ErrPairing)
}

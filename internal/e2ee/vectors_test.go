package e2ee

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateVectors = flag.Bool("update-vectors", false, "write new format vectors")

// vectors are bytes of the released formats. Regenerating them after a release would hide a format change that locks
// users out, so a new format needs a new suite byte and new vectors beside these.
type vectors struct {
	AccountKey string   `json:"accountKey"`
	ResetHash  string   `json:"resetTokenHash"`
	Device     string   `json:"device"`
	Log        []string `json:"log"`
	Objects    []struct {
		WireID  string `json:"wireId"`
		Blob    string `json:"blob"`
		Kind    string `json:"kind"`
		ID      string `json:"id"`
		Content string `json:"content"`
	} `json:"objects"`
	Manifests []string `json:"manifests"`
	Pin       string   `json:"pin"`
	Join      struct {
		Invite  string `json:"invite"`
		Member  string `json:"member"`
		Join    string `json:"joinMessage"`
		Approve string `json:"approveMessage"`
		Commit  string `json:"commitMessage"`
		Offer   string `json:"offerMessage"`
		Reveal  string `json:"revealMessage"`
		Code    string `json:"code"`
		Confirm string `json:"confirm"`
	} `json:"join"`
}

var vectorPath = filepath.Join("testdata", "suite1.json")

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func writeVectors(t *testing.T) {
	a, first := newAccount(t)
	second := device(t)
	v := vectors{Device: b64(first.Marshal())}
	add := func(kind, id, content string) {
		wire, blob, err := a.ring.Seal(Object{Kind: kind, ID: id, Content: []byte(content)})
		if err != nil {
			t.Fatal(err)
		}
		v.Objects = append(v.Objects, struct {
			WireID  string `json:"wireId"`
			Blob    string `json:"blob"`
			Kind    string `json:"kind"`
			ID      string `json:"id"`
			Content string `json:"content"`
		}{wire, b64(blob), kind, id, content})
	}
	add("asset", "a1", `{"id":"a1"}`)
	a.take(a.state.Add(first.Signer(), a.ring, second.Member("second"), 1001))
	a.take(a.state.Revoke(first.Signer(), a.ring, second.ID(), 1002))
	add("preference", "preference/theme", "dark")
	a.key = NewAccountKey()
	a.take(a.state.ReplaceAccountKey(first.Signer(), a.ring, a.key, 1003))
	add("tombstone", "a2", "")
	for _, e := range a.entries {
		v.Log = append(v.Log, b64(e))
	}
	v.AccountKey, v.ResetHash = a.key.Text(), ResetTokenHash(a.key.ResetToken())
	m1, p1 := a.sign(first, nil, refs(a, "a1"))
	m2, p2 := a.sign(first, &p1, refs(a, "a1", "a2"))
	v.Manifests, v.Pin = []string{b64(m1), b64(m2)}, b64(p2.Marshal())
	m, invite := second.Member("second"), NewInvite("r1")
	v.Join.Invite, v.Join.Member = invite.Text(), b64(m.Marshal())
	v.Join.Join, v.Join.Approve = b64(invite.Join(m)), b64(invite.Approve(m, a.state.Point()))
	joiner, commit := NewCodeJoiner("r1", m)
	approver, offer, err := NewCodeApprover("r1", commit, a.state.Point())
	if err != nil {
		t.Fatal(err)
	}
	reveal, code, err := joiner.Accept(offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := approver.Receive(reveal); err != nil {
		t.Fatal(err)
	}
	_, confirm, err := approver.Check(code)
	if err != nil {
		t.Fatal(err)
	}
	v.Join.Commit, v.Join.Offer, v.Join.Reveal = b64(commit), b64(offer), b64(reveal)
	v.Join.Code, v.Join.Confirm = code, confirm
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vectorPath, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFormatVectors(t *testing.T) {
	if *updateVectors {
		writeVectors(t)
	}
	raw, err := os.ReadFile(vectorPath)
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	dec := func(s string) []byte { t.Helper(); return must[[]byte](t)(base64.StdEncoding.DecodeString(s)) }
	var entries [][]byte
	for _, e := range v.Log {
		entries = append(entries, dec(e))
	}
	state := must[*State](t)(OpenLog(entries))
	d := must[*Device](t)(ParseDevice(dec(v.Device)))
	key := must[*AccountKey](t)(ParseAccountKey(v.AccountKey))
	if key.Text() != v.AccountKey || ResetTokenHash(key.ResetToken()) != v.ResetHash {
		t.Error("account key derivation changed")
	}
	for name, ring := range map[string]*Keyring{
		"device":      must[*Keyring](t)(state.Unlock(d)),
		"account key": must[*Keyring](t)(state.UnlockWithAccountKey(key)),
	} {
		for _, o := range v.Objects {
			got, err := ring.Open(o.WireID, dec(o.Blob))
			if err != nil || got.Kind != o.Kind || got.ID != o.ID || string(got.Content) != o.Content {
				t.Errorf("%s: object %s: %+v, %v", name, o.ID, got, err)
			}
		}
	}
	first, _, err := state.Trust(dec(v.Manifests[0]))
	if err != nil {
		t.Fatal(err)
	}
	pin, _, err := first.Advance(state, [][]byte{dec(v.Manifests[1])})
	if err != nil || b64(pin.Marshal()) != v.Pin {
		t.Errorf("manifest or pin format changed: %v", err)
	}
	member := must[Member](t)(ParseMember(dec(v.Join.Member)))
	invite := must[*Invite](t)(ParseInvite(v.Join.Invite))
	if got, err := invite.OpenJoin(dec(v.Join.Join)); err != nil || !got.equal(member) {
		t.Errorf("join message changed: %v", err)
	}
	if got, err := invite.OpenApprove(member, dec(v.Join.Approve)); err != nil || got != state.Point() {
		t.Errorf("approve message changed: %v", err)
	}
	offer, reveal := newReader(dec(v.Join.Offer), magicOffer), newReader(dec(v.Join.Reveal), magicReveal)
	o := codeOffer{nonce: offer.array32(), point: decodePoint(offer)}
	opened := codeReveal{member: decodeMember(reveal), nonce: reveal.array32()}
	if offer.done() != nil || reveal.done() != nil {
		t.Fatal("code messages changed")
	}
	commit := pairCommitment("r1", opened)
	if code, confirm := pairCodes("r1", opened, o); code != v.Join.Code || confirm != v.Join.Confirm ||
		!bytes.Equal(dec(v.Join.Commit)[magicSize+1:], commit[:]) {
		t.Error("approval codes changed")
	}
}

func FuzzParsers(f *testing.F) {
	raw, err := os.ReadFile(vectorPath)
	if err != nil {
		f.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		f.Fatal(err)
	}
	seeds := append([]string{v.Device, v.Manifests[1], v.Pin, v.Join.Member, v.Objects[0].Blob, v.Join.Join, v.Join.Approve, v.Join.Commit, v.Join.Offer, v.Join.Reveal}, v.Log...)
	for _, s := range seeds {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	first, err := base64.StdEncoding.DecodeString(v.Log[0])
	if err != nil {
		f.Fatal(err)
	}
	state, err := OpenLog([][]byte{first})
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte(v.Join.Invite))
	invite, err := ParseInvite(v.Join.Invite)
	if err != nil {
		f.Fatal(err)
	}
	member, err := invite.OpenJoin(decodeSeed(f, v.Join.Join))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if e, body, err := parseEntry(data); err == nil && string(e.marshal(body)) != string(data) {
			t.Error("entry is not canonical")
		} else if err == nil && string(e.body()) != string(body) {
			t.Error("entry body is not canonical")
		}
		if m, err := ParseMember(data); err == nil && string(m.Marshal()) != string(data) {
			t.Error("member is not canonical")
		}
		if d, err := ParseDevice(data); err == nil && string(d.Marshal()) != string(data) {
			t.Error("device is not canonical")
		}
		if p, err := ParsePin(data); err == nil && string(p.Marshal()) != string(data) {
			t.Error("pin is not canonical")
		}
		_, _ = OpenLog([][]byte{data})
		_, _ = state.Append(data)
		_, _ = state.VerifyManifest(data)
		_, _ = ObjectEpoch(data)
		_, _ = ParseAccountKey(string(data))
		_, _ = invite.OpenJoin(data)
		_, _ = invite.OpenApprove(member, data)
		_, _, _ = NewCodeApprover("r1", data, state.Point())
		joiner, commit := NewCodeJoiner("r1", member)
		_, _, _ = joiner.Accept(data)
		if approver, _, err := NewCodeApprover("r1", commit, state.Point()); err != nil || approver.Receive(data) == nil {
			t.Error("a reveal that was not committed to was accepted")
		}
		if v, err := ParseInvite(string(data)); err == nil && v.Text() != string(data) {
			t.Error("invite is not canonical")
		}
	})
}

func decodeSeed(f *testing.F, text string) []byte {
	f.Helper()
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		f.Fatal(err)
	}
	return data
}

package e2ee

import (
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
	Manifest string `json:"manifest"`
	Pin      string `json:"pin"`
	Join     struct {
		Secret  string `json:"secret"`
		Member  string `json:"member"`
		MAC     string `json:"mac"`
		Approve string `json:"approveMac"`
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
	v.AccountKey, v.ResetHash = a.key.Format(), ResetTokenHash(a.key.ResetToken())
	manifest, pin := a.sign(first, nil, refs(a, "a1", "a2"))
	v.Manifest, v.Pin = b64(manifest), b64(pin.Marshal())
	m, secret := second.Member("second"), NewPairingSecret()
	v.Join.Secret, v.Join.Member = b64(secret[:]), b64(m.Marshal())
	v.Join.MAC, v.Join.Approve = b64(secret.JoinMAC("r1", m)), b64(secret.ApproveMAC("r1", m, a.state.Point()))
	v.Join.Code, v.Join.Confirm = pairCodes("r1", CodeReveal{Member: m, Nonce: secret}, CodeOffer{Nonce: secret, Point: a.state.Point()})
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
	if key.Format() != v.AccountKey || ResetTokenHash(key.ResetToken()) != v.ResetHash {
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
	m := must[*Manifest](t)(state.VerifyManifest(dec(v.Manifest)))
	if b64(NewPin(state, m).Marshal()) != v.Pin {
		t.Error("pin format changed")
	}
	member := must[Member](t)(ParseMember(dec(v.Join.Member)))
	secret := PairingSecret(dec(v.Join.Secret))
	if b64(secret.JoinMAC("r1", member)) != v.Join.MAC || b64(secret.ApproveMAC("r1", member, state.Point())) != v.Join.Approve {
		t.Error("pairing MAC changed")
	}
	code, confirm := pairCodes("r1", CodeReveal{Member: member, Nonce: secret}, CodeOffer{Nonce: secret, Point: state.Point()})
	if code != v.Join.Code || confirm != v.Join.Confirm {
		t.Error("pairing codes changed")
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
	seeds := append([]string{v.Device, v.Manifest, v.Pin, v.Join.Member, v.Objects[0].Blob}, v.Log...)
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
	})
}

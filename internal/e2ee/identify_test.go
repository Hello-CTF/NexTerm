package e2ee

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
)

func TestSessionStatement(t *testing.T) {
	a, first := newAccount(t)
	second := device(t)
	a.take(a.state.Add(first.Signer(), a.ring, second.Member("second"), 2000))
	statement := must[[]byte](t)(a.state.SignSession(second, "user", "session"))
	if !a.state.VerifySession(second.ID(), "user", "session", statement) {
		t.Fatal("the statement does not verify")
	}
	other, _ := newAccount(t)
	for name, ok := range map[string]bool{
		"another device":  a.state.VerifySession(first.ID(), "user", "session", statement),
		"another user":    a.state.VerifySession(second.ID(), "user2", "session", statement),
		"another session": a.state.VerifySession(second.ID(), "user", "session2", statement),
		"moved boundary":  a.state.VerifySession(second.ID(), "users", "ession", statement),
		"another account": other.state.VerifySession(second.ID(), "user", "session", statement),
		"unknown device":  a.state.VerifySession("xx", "user", "session", statement),
		"no statement":    a.state.VerifySession(second.ID(), "user", "session", nil),
	} {
		if ok {
			t.Errorf("%s: the statement verifies", name)
		}
	}
	if a.state.Removed(second.ID()) {
		t.Error("a member counts as removed")
	}
	if a.state.AddedAt(first.ID()) != 1000 || a.state.AddedAt(second.ID()) != 2000 || a.state.AddedAt("xx") != 0 {
		t.Errorf("added at %d and %d", a.state.AddedAt(first.ID()), a.state.AddedAt(second.ID()))
	}
	a.take(a.state.Revoke(first.Signer(), a.ring, second.ID(), 3000))
	if a.state.VerifySession(second.ID(), "user", "session", statement) {
		t.Error("the statement of a removed device verifies")
	}
	if _, err := a.state.SignSession(second, "user", "session"); err == nil {
		t.Error("a removed device makes a statement")
	}
	if !a.state.Removed(second.ID()) || a.state.Removed(first.ID()) || a.state.Removed(device(t).ID()) || a.state.Removed("xx") {
		t.Error("removed devices are not told from the others")
	}
}

// The fingerprint is compared between two versions of the app, and the statement is checked by another one.
func TestIdentifyVectors(t *testing.T) {
	var v vectors
	if err := json.Unmarshal(must[[]byte](t)(os.ReadFile(vectorPath)), &v); err != nil {
		t.Fatal(err)
	}
	dec := func(s string) []byte { return must[[]byte](t)(base64.StdEncoding.DecodeString(s)) }
	d := must[*Device](t)(ParseDevice(dec(v.Device)))
	if got := d.Member("any name").Fingerprint(); got != "VA3X-856P-ZH0K" {
		t.Errorf("fingerprint = %s", got)
	}
	state := must[*State](t)(OpenLog([][]byte{dec(v.Log[0])}))
	if got := b64(must[[]byte](t)(state.SignSession(d, "user", "session"))); got != "ipqfT8z8DW50has4NgYX6xQ+pR0i7NgGRrAwVpXBWSFzeCF11OKZNgOZVd9xWPX4AbSqIFPewUu318kdmKFpAg==" {
		t.Errorf("statement = %s", got)
	}
}

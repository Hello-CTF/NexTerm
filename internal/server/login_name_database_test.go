package server

import (
	"net/http"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
)

func TestNamesWithCapitalsOutsideASCIIDatabase(t *testing.T) {
	fixture := newAccountFixtureOn(t, dbtest.NewFixture(t).OpenStore(t), AuthOn, "127.0.0.1:0")
	fixture.initSuperadmin(t, "Ägir", "password-admin")
	if err := fixture.accounts.SetRegistrationEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	register := func(name, password string) (int, string) {
		t.Helper()
		body, recoveryKey, _ := envelopeBody(t, password)
		call := fixture.call(t, http.MethodPost, "/auth/register", mergeBody(body, map[string]any{"username": name, "password": password}), nil, "", nil)
		return call.status, recoveryKey
	}
	status, recoveryKey := register("Ünal", "password-a1")
	if status != http.StatusOK {
		t.Fatalf("register = %d", status)
	}
	for name, password := range map[string]string{"Ägir": "password-admin", "ägir": "password-admin", "Ünal": "password-a1", "ünal": "password-a1", "ÜNAL": "password-a1"} {
		if status, _ := fixture.signIn(t, name, password); status != http.StatusOK {
			t.Errorf("sign in as %s = %d", name, status)
		}
	}
	for _, name := range []string{"Ünal", "ünal", "ÜNAL"} {
		if status, _ := register(name, "password-b1"); status != http.StatusBadRequest {
			t.Errorf("register %s again = %d", name, status)
		}
	}
	reset, _, _ := envelopeBody(t, "password-a2")
	call := fixture.call(t, http.MethodPost, "/auth/recovery/reset",
		mergeBody(reset, map[string]any{"username": "Ünal", "recovery_key": recoveryKey, "new_password": "password-a2"}), nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("recovery = %d %v", call.status, call.body)
	}
	if status, _ := fixture.signIn(t, "Ünal", "password-a2"); status != http.StatusOK {
		t.Fatalf("sign in after the recovery = %d", status)
	}
}

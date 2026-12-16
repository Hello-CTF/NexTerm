package store

import (
	"context"
	"encoding/json"
	"testing"
)

// A WinRM asset's authentication method is stored as the transport reads it, so checks on the stored value agree
// with the connection whatever case the client sent.
func TestWinRMAuthStoredNormalized(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	auth := func(optionsJSON string) string {
		t.Helper()
		var options struct {
			Auth string `json:"auth"`
		}
		if err := json.Unmarshal([]byte(optionsJSON), &options); err != nil {
			t.Fatal(err)
		}
		return options.Auth
	}
	row, err := db.AssetCreate(ctx, AssetInput{Kind: "winrm", Name: "dc", OptionsJSON: `{"auth":"Kerberos","kerberosKdc":"10.0.0.5"}`})
	if err != nil {
		t.Fatal(err)
	}
	if got := auth(row.OptionsJSON); got != "kerberos" {
		t.Fatalf("created auth = %q, want kerberos", got)
	}
	updated := `{"auth":" KERBEROS ","kerberosKdc":"10.0.0.5"}`
	row, err = db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &updated})
	if err != nil {
		t.Fatal(err)
	}
	if got := auth(row.OptionsJSON); got != "kerberos" {
		t.Fatalf("updated auth = %q, want kerberos", got)
	}
	// Other kinds keep their options as written.
	other, err := db.AssetCreate(ctx, AssetInput{Kind: "local", Name: "local", OptionsJSON: `{"auth":"Kerberos"}`})
	if err != nil {
		t.Fatal(err)
	}
	if other.OptionsJSON != `{"auth":"Kerberos"}` {
		t.Fatalf("a non-WinRM asset's options changed: %s", other.OptionsJSON)
	}
}

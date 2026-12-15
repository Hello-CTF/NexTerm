package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func TestNormalizePasteDir(t *testing.T) {
	cases := map[string]string{
		"":              "",
		"   ":           "",
		"/":             "/",
		"//":            "/",
		"/tmp/":         "/tmp",
		" /srv//up/./ ": "/srv/up",
		"/a b/c":        "/a b/c",
	}
	for input, want := range cases {
		got, err := normalizePasteDir(input)
		if err != nil || got != want {
			t.Fatalf("normalizePasteDir(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"tmp", "./tmp", "/tmp/../etc", "/..", "/tmp\n", "/tmp\x00x", "/a\u202eb", "C:\\Temp"} {
		if _, err := normalizePasteDir(input); err == nil {
			t.Fatalf("normalizePasteDir(%q) accepted an invalid path", input)
		}
	}
}

func TestAssetPasteOptionsValidatedOnWrite(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	row, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "chroot", Host: ptr("10.0.0.2"),
		OptionsJSON: `{"pasteUploadDir":"/","pasteTerminalDir":"/tmp/"}`})
	if err != nil {
		t.Fatal(err)
	}
	if row.OptionsJSON != `{"pasteUploadDir":"/","pasteTerminalDir":"/tmp/"}` {
		t.Fatalf("options not stored as written: %s", row.OptionsJSON)
	}
	for _, options := range []string{
		`{"pasteUploadDir":"tmp"}`,
		`{"pasteUploadDir":"/srv/../etc"}`,
		`{"pasteUploadDir":"/tmp\u0007"}`,
		`{"pasteUploadDir":42}`,
		`{"pasteTerminalDir":"/tmp"}`,
		`{"pasteNoRandomDir":"yes"}`,
		`{"pasteNoRandomDir":1}`,
		`{"backupBeforeOverwrite":"yes"}`,
		`{"backupBeforeOverwrite":1}`,
		`{"backupBeforeOverwrite":{}}`,
	} {
		_, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "bad", Host: ptr("10.0.0.3"), OptionsJSON: options})
		requireCode(t, err, ipc.CodeBadParam)
		value := options
		_, err = db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &value})
		requireCode(t, err, ipc.CodeBadParam)
	}
	flat := `{"pasteUploadDir":"/","pasteTerminalDir":"/tmp","pasteNoRandomDir":true}`
	if _, err := db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &flat}); err != nil {
		t.Fatalf("a boolean pasteNoRandomDir must be accepted: %v", err)
	}
	cleared := `{"pasteUploadDir":""}`
	if _, err := db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &cleared}); err != nil {
		t.Fatal(err)
	}
}

func TestAssetBackupBeforeOverwriteOption(t *testing.T) {
	cases := map[string]bool{
		``:                                     false,
		`{}`:                                   false,
		`not json`:                             false,
		`{"backupBeforeOverwrite":null}`:       false,
		`{"backupBeforeOverwrite":false}`:      false,
		`{"backupBeforeOverwrite":"true"}`:     false,
		`{"backupBeforeOverwrite":true}`:       true,
		`{"pasteNoRandomDir":true}`:            false,
		`{"a":1,"backupBeforeOverwrite":true}`: true,
	}
	for raw, want := range cases {
		if got := AssetBackupBeforeOverwrite(raw); got != want {
			t.Fatalf("AssetBackupBeforeOverwrite(%q) = %v, want %v", raw, got, want)
		}
	}
	ctx := context.Background()
	db := testStore(t)
	row, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "bak", Host: ptr("10.0.0.4"), OptionsJSON: `{"backupBeforeOverwrite":true}`})
	if err != nil {
		t.Fatalf("a boolean backupBeforeOverwrite must be accepted: %v", err)
	}
	if !AssetBackupBeforeOverwrite(row.OptionsJSON) {
		t.Fatalf("stored options lost the flag: %s", row.OptionsJSON)
	}
}

func TestAssetWakeOptionsValidatedOnWrite(t *testing.T) {
	db := testStore(t)
	ctx := t.Context()
	row, err := db.AssetCreate(ctx, AssetInput{Kind: "rdp", Name: "wake", Host: ptr("10.0.0.5"),
		OptionsJSON: `{"wakeMac":"AA:BB:CC:DD:EE:01","wakeBroadcast":"10.0.0.255","wakePort":7}`})
	if err != nil {
		t.Fatal(err)
	}
	for _, options := range []string{`{"wakeMac":"AABBCCDDEE01"}`, `{"wakeMac":"AA:BB:CC:DD:EE:01","wakeBroadcast":"localhost"}`, `{"wakePort":99999}`} {
		if _, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "bad", Host: ptr("10.0.0.6"), OptionsJSON: options}); err == nil {
			t.Fatalf("create accepted %s", options)
		}
		value := options
		if _, err := db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &value}); err == nil {
			t.Fatalf("update accepted %s", options)
		}
	}
}

func TestAssetEditKeepsUnchangedStoredWakeAndViaValues(t *testing.T) {
	db := testStore(t)
	ctx := t.Context()
	row, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "old", Host: ptr("10.0.0.7"), OptionsJSON: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	// A row that arrived by sync or from an older build may hold values the user-write rules would refuse.
	stored := `{"wakeMac":"not-a-mac","wakePort":"x","viaAssetId":5,"futureOption":1}`
	if err := db.db.Exec("UPDATE asset SET options_json = ? WHERE id = ?", stored, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	renamed := stored
	if _, err := db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &renamed}); err != nil {
		t.Fatalf("saving unchanged wake values was blocked: %v", err)
	}
	changed := `{"wakeMac":"still-bad","wakePort":"x","viaAssetId":5}`
	if _, err := db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &changed}); err == nil {
		t.Fatal("a changed invalid wake value was accepted")
	}
	fixed := `{"wakeMac":"AA:BB:CC:DD:EE:01","viaAssetId":5}`
	if _, err := db.AssetUpdate(ctx, row.ID, AssetPatch{OptionsJSON: &fixed}); err != nil {
		t.Fatalf("a valid wake value with an odd viaAssetId was blocked: %v", err)
	}
}

// The reason a paste directory is rejected stays a message of its own behind the label, so the interface can
// translate both.
func TestAssetPasteOptionsErrorWrapsTheReason(t *testing.T) {
	for key, label := range map[string]string{
		AssetOptionPasteUploadDir:   "The paste upload directory is invalid: ",
		AssetOptionPasteTerminalDir: "The corresponding path in the terminal is invalid: ",
	} {
		err := validateAssetPasteOptions(`{"pasteUploadDir":"/srv","` + key + `":"tmp"}`)
		var appErr *ipc.Error
		if !errors.As(err, &appErr) || appErr.Message != "Argument error: "+label+"The path must be an absolute path starting with /" {
			t.Fatalf("%s error = %v", key, err)
		}
		if !errors.Is(err, errString("The path must be an absolute path starting with /")) {
			t.Fatalf("%s error does not wrap the reason: %v", key, err)
		}
	}
}

package production

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// An endpoint conflict is the same address under another name: the default is still to skip it, and choosing to
// import it keeps both assets. A second import of the same file is then a no-op.
func TestSSHImportEndpointConflictKeepBoth(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dispatcher, database, _, _ := sshImportTestRig(t)
	configPath := filepath.Join(t.TempDir(), "config")
	content := "Host db\n  HostName db.example.com\n  User postgres\n\n" +
		"Host db-alias\n  HostName db.example.com\n  User postgres\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	host, port, user := "db.example.com", int32(22), "postgres"
	if _, err := database.AssetCreate(ctx, store.AssetInput{
		Kind: "ssh", Name: "db-existing", Host: &host, Port: &port, Username: &user, OptionsJSON: "{}",
	}); err != nil {
		t.Fatal(err)
	}

	request := `{"args":{"source":"ssh-config","path":` + strconvQuote(configPath) + `}}`
	preview := sshImportPreview(t, dispatcher, request)
	db := previewHost(t, preview, "db")
	alias := previewHost(t, preview, "db-alias")
	if db.Action != "conflict-endpoint" || alias.Action != "conflict-endpoint" {
		t.Fatalf("actions = %q %q, want conflict-endpoint for both", db.Action, alias.Action)
	}
	result, response := sshImportApply(t, dispatcher, sshImportApplyRequestBody(t, sshImportApplyRequest{
		Source: "ssh-config", Path: configPath,
		Hosts: []sshImportItemAction{{ID: db.ID, Action: "import"}, {ID: alias.ID, Action: "skip"}},
	}))
	if !response.OK {
		t.Fatalf("apply failed: %+v", response.Error)
	}
	if result.AssetsCreated != 1 || result.Skipped != 1 {
		t.Fatalf("apply result = %+v, want db created and db-alias skipped", result)
	}
	names := map[string]int{}
	rows, err := database.AssetList(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		names[row.Name]++
	}
	if names["db"] != 1 || names["db-existing"] != 1 || names["db-alias"] != 0 {
		t.Fatalf("assets = %v, want db next to db-existing", names)
	}

	again := sshImportPreview(t, dispatcher, request)
	if got := previewHost(t, again, "db").Action; got != "skip-duplicate" {
		t.Fatalf("re-import db action = %q, want skip-duplicate", got)
	}
}

// A ProxyJump written as an address becomes a jump asset of its own; the hosts behind it are linked to it, and the
// dropped ProxyCommand of another host stays visible in the preview.
func TestSSHImportLiteralJumpAndProxyCommand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dispatcher, database, _, _ := sshImportTestRig(t)
	configPath := filepath.Join(t.TempDir(), "config")
	content := "Host web  # behind the bastion\n  HostName web.internal\n  User deploy\n  ProxyJump admin@10.0.0.1:2200\n\n" +
		"Host legacy\n  HostName legacy.internal\n  ProxyCommand ssh -W %h:%p 10.0.0.1\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	request := `{"args":{"source":"ssh-config","path":` + strconvQuote(configPath) + `}}`
	preview := sshImportPreview(t, dispatcher, request)
	web := previewHost(t, preview, "web")
	jump := previewHost(t, preview, "10.0.0.1")
	legacy := previewHost(t, preview, "legacy")
	if web.Action != "add" || jump.Action != "add" {
		t.Fatalf("actions web=%q jump=%q, want add for both: %v", web.Action, jump.Action, web.Warnings)
	}
	if jump.Port != 2200 || jump.Username != "admin" {
		t.Fatalf("generated jump = %+v", jump)
	}
	if !strings.Contains(strings.Join(legacy.Warnings, " "), "ProxyCommand") {
		t.Fatalf("legacy warnings = %v, want the dropped ProxyCommand", legacy.Warnings)
	}
	_, response := sshImportApply(t, dispatcher, sshImportApplyRequestBody(t, sshImportApplyRequest{
		Source: "ssh-config", Path: configPath,
		Hosts: []sshImportItemAction{{ID: web.ID, Action: "import"}, {ID: jump.ID, Action: "import"}, {ID: legacy.ID, Action: "import"}},
	}))
	if !response.OK {
		t.Fatalf("apply failed: %+v", response.Error)
	}
	webRow, err := database.AssetGet(ctx, sshImportAssetIDByName(t, database, "web"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := assetOptions(t, webRow)["jumpAssetId"], sshImportAssetIDByName(t, database, "10.0.0.1"); got != want {
		t.Fatalf("web jumpAssetId = %v, want the generated jump asset %s", got, want)
	}

	again := sshImportPreview(t, dispatcher, request)
	for _, host := range again.Hosts {
		if host.Action != "skip-duplicate" {
			t.Fatalf("re-import %s action = %q, want skip-duplicate", host.Alias, host.Action)
		}
	}
	if len(again.Hosts) != 2 {
		t.Fatalf("re-import lists %d hosts, want web and legacy only (the jump is an existing asset now)", len(again.Hosts))
	}
}

// Pasted config text reads nothing from the server, so an account user on a multi-user server can import it: the
// Include and the key file it names are reported instead of read, and the asset gets an auth kind the server allows.
func TestSSHImportPastedTextOnMultiUserServer(t *testing.T) {
	dispatcher, database, _, planner := sshImportTestRigModeWithMaster(t, false, true)
	planner.multiUser = true
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath, _ := sshImportTestKeyFile(t, dir)
	secret := filepath.Join(dir, "extra.conf")
	if err := os.WriteFile(secret, []byte("Host server-only\n  HostName server-only.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := "Include " + secret + "\nHost web\n  HostName web.example.com\n  User deploy\n  IdentityFile " + keyPath + "\n\nHost db\n  HostName db.example.com\n  ProxyJump ops@10.2.2.2:2200\n"
	request, err := json.Marshal(map[string]any{"args": map[string]any{"source": "ssh-config", "text": text}})
	if err != nil {
		t.Fatal(err)
	}
	preview := sshImportPreview(t, dispatcher, string(request))
	if len(preview.Keys) != 0 || len(preview.Hosts) != 3 {
		t.Fatalf("preview = %d hosts %d keys, want web, db, the generated jump and no key", len(preview.Hosts), len(preview.Keys))
	}
	web := previewHost(t, preview, "web")
	if !strings.Contains(strings.Join(web.Warnings, " "), "IdentityFile") {
		t.Fatalf("web warnings = %v, want the unread IdentityFile", web.Warnings)
	}
	reported := false
	for _, diagnostic := range preview.Diagnostics {
		if diagnostic.Code == "include-not-read" {
			reported = true
		}
	}
	if !reported {
		t.Fatalf("diagnostics = %+v, want the unread Include", preview.Diagnostics)
	}

	owner := ipc.WithUserID(t.Context(), "user-a")
	ownerPreview := dispatcher.Dispatch(owner, ipc.Request{Command: "ssh_import_preview", Args: json.RawMessage(request)}, ipc.Environment{})
	if !ownerPreview.OK {
		t.Fatalf("account user preview of pasted text = %+v", ownerPreview.Error)
	}
	for _, body := range []map[string]any{
		{"source": "ssh-home", "text": text},
		{"source": "ssh-config", "text": strings.Repeat("# filler\n", maxImportTextBytes/9+1)},
	} {
		raw, _ := json.Marshal(map[string]any{"args": body})
		if response := dispatchStoreTest(dispatcher, "ssh_import_preview", string(raw)); response.OK || response.Error == nil || response.Error.Code != ipc.CodeBadParam {
			t.Fatalf("preview %v = %+v, want bad param", body["source"], response)
		} else if body["source"] == "ssh-config" && !strings.Contains(response.Error.Message, "size limit of 1 MiB") {
			t.Fatalf("message = %q, want the limit in the unit of the dialog", response.Error.Message)
		}
	}

	// The account user applies their own preview: ids are derived per caller from the same text.
	var owned sshImportPreviewDTO
	requireStoreTestResponse(t, ownerPreview, &owned)
	apply := sshImportApplyRequest{Source: "ssh-config", Text: text}
	for _, host := range owned.Hosts {
		apply.Hosts = append(apply.Hosts, sshImportItemAction{ID: host.ID, Action: "import"})
	}
	ownerApply := dispatcher.Dispatch(owner, ipc.Request{Command: "ssh_import_apply", Args: json.RawMessage(sshImportApplyRequestBody(t, apply))}, ipc.Environment{})
	var result sshImportApplyDTO
	requireStoreTestResponse(t, ownerApply, &result)
	if result.AssetsCreated != 3 || result.CredentialsCreated != 0 {
		t.Fatalf("apply result = %+v, want web, db and the generated jump", result)
	}
	rows, err := database.AssetList(owner, false)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]store.AssetRow{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	webRow, db, jump := byName["web"], byName["db"], byName["10.2.2.2"]
	if webRow.AuthKind == nil || *webRow.AuthKind != "key" || webRow.KeyPath != nil || webRow.CredID != nil {
		t.Fatalf("web auth = %v keyPath=%v cred=%v, want key auth without a server key path", webRow.AuthKind, webRow.KeyPath, webRow.CredID)
	}
	// The server has no agent of the account user's own.
	if db.AuthKind == nil || *db.AuthKind != "password" {
		t.Fatalf("db auth = %v, want password", db.AuthKind)
	}
	if jump.ID == "" || assetOptions(t, db)["jumpAssetId"] != jump.ID {
		t.Fatalf("db jump = %v, want the generated jump asset %q", assetOptions(t, db)["jumpAssetId"], jump.ID)
	}
	if !strings.Contains(strings.Join(result.Warnings, " "), "ssh-agent") {
		t.Fatalf("warnings = %v, want the auth change reported", result.Warnings)
	}
}

// Copying keys stores the key content in the vault so it syncs; a key that cannot be opened stays a file reference
// and the result says why.
func TestSSHImportCopyKeysIntoVault(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dispatcher, database, credentialVault, _ := sshImportTestRig(t)
	dir := t.TempDir()
	plainPath, _ := sshImportWriteKeyFile(t, dir, "id_plain", "")
	lockedPath, _ := sshImportWriteKeyFile(t, dir, "id_locked", "correct horse")
	wrongPath, _ := sshImportWriteKeyFile(t, dir, "id_wrong", "right")
	missingPath, _ := sshImportWriteKeyFile(t, dir, "id_missing", "right")
	configPath := filepath.Join(dir, "config")
	content := "Host plain\n  HostName plain.example.com\n  IdentityFile " + plainPath + "\n\n" +
		"Host locked\n  HostName locked.example.com\n  IdentityFile " + lockedPath + "\n\n" +
		"Host wrong\n  HostName wrong.example.com\n  IdentityFile " + wrongPath + "\n\n" +
		"Host missing\n  HostName missing.example.com\n  IdentityFile " + missingPath + "\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	preview := sshImportPreview(t, dispatcher, `{"args":{"source":"ssh-config","path":`+strconvQuote(configPath)+`}}`)
	if previewKey(t, preview, "id_plain").Encrypted || !previewKey(t, preview, "id_locked").Encrypted {
		t.Fatalf("preview does not tell encrypted keys apart: %+v", preview.Keys)
	}
	request := sshImportApplyRequest{Source: "ssh-config", Path: configPath, CopyKeys: true, KeyPassphrases: map[string]string{
		previewKey(t, preview, "id_locked").ID: "correct horse",
		previewKey(t, preview, "id_wrong").ID:  "not it",
	}}
	for _, host := range preview.Hosts {
		request.Hosts = append(request.Hosts, sshImportItemAction{ID: host.ID, Action: "import"})
	}
	for _, key := range preview.Keys {
		request.Keys = append(request.Keys, sshImportItemAction{ID: key.ID, Action: "import"})
	}
	result, response := sshImportApply(t, dispatcher, sshImportApplyRequestBody(t, request))
	if !response.OK {
		t.Fatalf("apply failed: %+v", response.Error)
	}
	outcomes := map[string]sshImportKeyResultDTO{}
	for _, key := range result.Keys {
		outcomes[key.Name] = key
	}
	for name, want := range map[string]string{"id_plain": "copied", "id_locked": "copied", "id_wrong": "referenced", "id_missing": "referenced"} {
		if outcomes[name].Outcome != want {
			t.Errorf("%s outcome = %+v, want %s", name, outcomes[name], want)
		}
	}
	if !strings.Contains(outcomes["id_wrong"].Reason, "passphrase is incorrect") || !strings.Contains(outcomes["id_missing"].Reason, "none was provided") {
		t.Errorf("reasons = %q / %q", outcomes["id_wrong"].Reason, outcomes["id_missing"].Reason)
	}
	if outcomes["id_plain"].Reason != "" {
		t.Errorf("copied key carries a reason: %q", outcomes["id_plain"].Reason)
	}

	payloads := map[string]vault.PrivateKeyPayload{}
	ids := map[string]string{}
	rows, err := database.CredentialList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		plaintext, err := credentialVault.DecryptCredentialString(ctx, row)
		if err != nil {
			t.Fatal(err)
		}
		payloads[row.Name] = vault.ParsePrivateKeyPayload(plaintext)
		ids[row.Name] = row.ID
	}
	plainPEM, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := payloads["id_plain"]; got.Key == nil || *got.Key != string(plainPEM) || got.File != nil || got.Passphrase != nil {
		t.Errorf("id_plain payload: key=%v file=%v, want the file content and no path", got.Key != nil, got.File)
	}
	if got := payloads["id_locked"]; got.Key == nil || got.File != nil || got.Passphrase == nil || *got.Passphrase != "correct horse" {
		t.Errorf("id_locked payload: key=%v file=%v passphrase=%v, want content with its passphrase", got.Key != nil, got.File, got.Passphrase != nil)
	}
	for name, path := range map[string]string{"id_wrong": wrongPath, "id_missing": missingPath} {
		if got := payloads[name]; got.Key != nil || got.File == nil || *got.File != path {
			t.Errorf("%s payload: key=%v file=%v, want a reference to %s", name, got.Key != nil, got.File, path)
		}
	}
	lockedRow, err := database.AssetGet(ctx, sshImportAssetIDByName(t, database, "locked"))
	if err != nil {
		t.Fatal(err)
	}
	if lockedRow.CredID == nil || *lockedRow.CredID != ids["id_locked"] {
		t.Errorf("host locked is not bound to the copied credential: %v", lockedRow.CredID)
	}
}

// Without the option keys are referenced by path as before.
func TestSSHImportKeysReferencedByDefault(t *testing.T) {
	t.Parallel()
	dispatcher, _, _, _ := sshImportTestRig(t)
	dir := t.TempDir()
	keyPath, _ := sshImportTestKeyFile(t, dir)
	configPath := sshImportTestConfig(t, dir, keyPath)
	preview := sshImportPreview(t, dispatcher, `{"args":{"source":"ssh-config","path":`+strconvQuote(configPath)+`}}`)
	key := previewKey(t, preview, "id_ed25519")
	result, response := sshImportApply(t, dispatcher, sshImportApplyRequestBody(t, sshImportApplyRequest{
		Source: "ssh-config", Path: configPath, Keys: []sshImportItemAction{{ID: key.ID, Action: "import"}},
	}))
	if !response.OK {
		t.Fatalf("apply failed: %+v", response.Error)
	}
	if len(result.Keys) != 1 || result.Keys[0].Outcome != "referenced" || result.Keys[0].Reason != "" || result.Keys[0].ID != key.ID {
		t.Fatalf("key results = %+v, want one plain file reference", result.Keys)
	}
}

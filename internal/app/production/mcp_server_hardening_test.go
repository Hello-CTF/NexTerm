package production

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// superadmin creates a super administrator and signs it in.
func (h *mcpServerHarness) superadmin(t *testing.T) (*account.User, *http.Cookie, string) {
	t.Helper()
	ctx := context.Background()
	root, err := h.accounts.CreateUser(ctx, "root", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.database.GORM().Model(&model.AppUser{}).Where("id = ?", root.ID).Update("role", "superadmin").Error; err != nil {
		t.Fatal(err)
	}
	cookie, csrf := h.login(t, root)
	return root, cookie, csrf
}

// send makes an account API request and returns its status and decoded body.
func (h *mcpServerHarness) send(t *testing.T, method, path string, cookie *http.Cookie, csrf string, body any) (int, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	request, err := http.NewRequest(method, h.http.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		request.Header.Set("X-NexTerm-CSRF", csrf)
	}
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	decoded := map[string]any{}
	_ = json.NewDecoder(response.Body).Decode(&decoded)
	return response.StatusCode, decoded
}

// auditPayloads returns the payloads of the audit rows of a source and kind the context's account may read.
func (h *mcpServerHarness) auditPayloads(t *testing.T, ctx context.Context, source, kind string) []map[string]any {
	t.Helper()
	rows, err := h.database.AuditQuery(ctx, store.AuditQuery{Source: &source, Kind: &kind, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	payloads := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var payload map[string]any
		if err := json.Unmarshal([]byte(row.PayloadJSON), &payload); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

func (h *mcpServerHarness) tokenCount(t *testing.T, user *account.User) int {
	t.Helper()
	listed, err := h.runtime.dbTokens.List(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	return len(listed)
}

func TestMCPServerRevokesTokensWhenCredentialsChange(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	ctx := context.Background()
	root, rootCookie, rootCSRF := h.superadmin(t)
	carol, err := h.accounts.CreateUser(ctx, "carol", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	aliceSecret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeReadOnly)
	h.token(t, h.alice, "cursor", mcpserver.ScopeReadOnly)
	h.token(t, h.bob, "claude", mcpserver.ScopeReadOnly)
	carolSecret, _ := h.token(t, carol, "claude", mcpserver.ScopeReadOnly)
	rootSecret, _ := h.token(t, root, "claude", mcpserver.ScopeReadOnly)
	session := h.mustConnect(t, aliceSecret)

	// Disabling the account revokes its tokens, so enabling it again brings none back.
	if status, body := h.send(t, http.MethodPost, "/admin/users/"+h.alice.ID+"/disable", rootCookie, rootCSRF, nil); status != http.StatusOK {
		t.Fatalf("disable = %d %v", status, body)
	}
	if count := h.tokenCount(t, h.alice); count != 0 {
		t.Fatalf("alice keeps %d tokens after being disabled", count)
	}
	if _, isError, err := callText(t, session, "list_assets", map[string]any{}); err == nil && !isError {
		t.Fatal("a disabled account's session still calls tools")
	}
	if err := h.accounts.SetUserDisabled(ctx, h.alice.ID, false); err != nil {
		t.Fatal(err)
	}
	h.refused(t, aliceSecret, http.StatusUnauthorized, "invalid token")

	// An administrator's password reset, two-factor reset included, revokes them too.
	if status, body := h.send(t, http.MethodPost, "/admin/users/"+h.bob.ID+"/reset", rootCookie, rootCSRF, nil); status != http.StatusOK {
		t.Fatalf("reset = %d %v", status, body)
	}
	if count := h.tokenCount(t, h.bob); count != 0 {
		t.Fatalf("bob keeps %d tokens after a reset", count)
	}
	resets := h.auditPayloads(t, ipc.WithRole(ipc.WithUserID(ctx, root.ID), "superadmin"), "auth", "admin_reset_user")
	if len(resets) != 1 || !strings.Contains(string(mustJSON(t, resets[0]["fields"])), "mcp_tokens") {
		t.Fatalf("reset audit = %+v", resets)
	}

	// Changing one's own password revokes one's tokens, and only those.
	carolCookie, carolCSRF := h.login(t, carol)
	_, envelopes, _, err := vault.GenerateUserDEKEnvelopes("synthetic-password-2")
	if err != nil {
		t.Fatal(err)
	}
	change := map[string]any{
		"old_password": "synthetic-password-1", "new_password": "synthetic-password-2",
		"dek_envelope": envelopes.DEKEnvelope, "kdf_salt": envelopes.KDFSalt, "kdf_params": envelopes.KDFParams,
		"recovery_envelope": envelopes.RecoveryEnvelope, "recovery_hash": envelopes.RecoveryHash,
	}
	if status, body := h.send(t, http.MethodPost, "/auth/password", carolCookie, carolCSRF, change); status != http.StatusOK {
		t.Fatalf("password change = %d %v", status, body)
	}
	if count := h.tokenCount(t, carol); count != 0 {
		t.Fatalf("carol keeps %d tokens after changing her password", count)
	}
	h.refused(t, carolSecret, http.StatusUnauthorized, "invalid token")
	if _, err := h.connect(t, rootSecret); err != nil {
		t.Fatalf("an unaffected account's token = %v", err)
	}
}

func TestMCPServerAuditsTokenChangesAndRefusedCalls(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	ctx := context.Background()
	root, rootCookie, rootCSRF := h.superadmin(t)
	aliceCtx := ipc.WithUserID(ctx, h.alice.ID)
	cookie, csrf := h.login(t, h.alice)
	created := h.rpc(t, cookie, csrf, "mcp_token_create", map[string]any{"name": "laptop", "scope": "operate"})
	if !created.OK {
		t.Fatalf("create = %+v", created)
	}
	var secret mcpTokenSecretDTO
	if err := json.Unmarshal(mustJSON(t, created.Data), &secret); err != nil {
		t.Fatal(err)
	}
	rotated := h.rpc(t, cookie, csrf, "mcp_token_rotate", map[string]any{"id": secret.Token.ID})
	if !rotated.OK {
		t.Fatalf("rotate = %+v", rotated)
	}
	var fresh mcpTokenSecretDTO
	if err := json.Unmarshal(mustJSON(t, rotated.Data), &fresh); err != nil {
		t.Fatal(err)
	}
	if revoked := h.rpc(t, cookie, csrf, "mcp_token_revoke", map[string]any{"id": secret.Token.ID}); !revoked.OK {
		t.Fatalf("revoke = %+v", revoked)
	}
	for _, kind := range []string{"mcp_token_create", "mcp_token_rotate", "mcp_token_revoke"} {
		rows := h.auditPayloads(t, aliceCtx, "auth", kind)
		if len(rows) != 1 || rows[0]["token_id"] != secret.Token.ID || rows[0]["token"] != "laptop" || rows[0]["actor_id"] != h.alice.ID {
			t.Fatalf("%s audit = %+v", kind, rows)
		}
		encoded := string(mustJSON(t, rows[0]))
		if strings.Contains(encoded, secret.Secret) || strings.Contains(encoded, fresh.Secret) {
			t.Fatalf("%s audit holds a secret: %s", kind, encoded)
		}
	}

	// An administrator's revocation names the token it revoked.
	_, other := h.token(t, h.alice, "cursor", mcpserver.ScopeReadOnly)
	if status, body := h.send(t, http.MethodDelete, "/admin/mcp/tokens/"+other.ID, rootCookie, rootCSRF, nil); status != http.StatusOK {
		t.Fatalf("admin revoke = %d %v", status, body)
	}
	revokes := h.auditPayloads(t, ipc.WithRole(ipc.WithUserID(ctx, root.ID), "superadmin"), "auth", "admin_revoke_mcp_token")
	if len(revokes) != 1 || revokes[0]["token_id"] != other.ID || revokes[0]["token"] != "cursor" || revokes[0]["target_user_id"] != h.alice.ID {
		t.Fatalf("admin revoke audit = %+v", revokes)
	}

	// A call refused by the account check is recorded in the account's log.
	_, live := h.token(t, h.alice, "live", mcpserver.ScopeReadOnly)
	if err := h.accounts.SetMFARequired(ctx, true); err != nil {
		t.Fatal(err)
	}
	caller := mcpserver.Caller{TokenID: live.ID, TokenName: "live", OwnerID: h.alice.ID, Scope: mcpserver.ScopeReadOnly, SessionID: "refused", ClientName: "probe"}
	result, err := h.runtime.Call(ctx, caller, "list_assets", nil)
	if err != nil || !result.IsError || !strings.Contains(result.Text, "two-factor") {
		t.Fatalf("refused call = %+v, %v", result, err)
	}
	calls := h.auditPayloads(t, aliceCtx, "ai", "mcp_call")
	if len(calls) != 1 || calls[0]["ok"] != false || calls[0]["tokenId"] != live.ID || calls[0]["userId"] != h.alice.ID || !strings.Contains(calls[0]["error"].(string), "two-factor") {
		t.Fatalf("refused call audit = %+v", calls)
	}

	// Nothing is written in the name of an account being deleted, whose rows are going away.
	if err := h.accounts.SetMFARequired(ctx, false); err != nil {
		t.Fatal(err)
	}
	_, bobToken := h.token(t, h.bob, "leaving", mcpserver.ScopeReadOnly)
	if _, err := h.accounts.BeginDeleteUser(ctx, h.bob.ID, ""); err != nil {
		t.Fatal(err)
	}
	gone := mcpserver.Caller{TokenID: bobToken.ID, TokenName: "leaving", OwnerID: h.bob.ID, Scope: mcpserver.ScopeReadOnly, SessionID: "gone"}
	if result, err := h.runtime.Call(ctx, gone, "list_assets", nil); err != nil || !result.IsError || !strings.Contains(result.Text, "being deleted") {
		t.Fatalf("a deleting account's call = %+v, %v", result, err)
	}
	if rows := h.auditPayloads(t, ipc.WithUserID(ctx, h.bob.ID), "ai", "mcp_call"); len(rows) != 0 {
		t.Fatalf("a deleting account got audit rows: %+v", rows)
	}
}

func TestMCPServerRechecksTheSwitchAndTheAccountForEveryCall(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	ctx := context.Background()
	_, info := h.token(t, h.alice, "claude", mcpserver.ScopeOperate)
	caller := mcpserver.Caller{TokenID: info.ID, TokenName: "claude", OwnerID: h.alice.ID, Scope: mcpserver.ScopeOperate, SessionID: "direct"}
	// A request that passed the switch just before it was turned off does not run its call.
	if err := h.accounts.SetMCPEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if result, err := h.runtime.Call(ctx, caller, "list_assets", nil); err != nil || !result.IsError || !strings.Contains(result.Text, "turned off") {
		t.Fatalf("call after MCP was turned off = %+v, %v", result, err)
	}
	if err := h.accounts.SetMCPEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}

	// An account that may no longer use MCP when its owner confirms does not run the confirmed call.
	cookie, _ := h.login(t, h.alice)
	events := h.events(t, cookie)
	done := make(chan mcpserver.CallResult, 1)
	go func() {
		result, _ := h.runtime.Call(ctx, caller, "asset_create", json.RawMessage(`{"kind":"ssh","name":"from-mcp","host":"10.0.0.9"}`))
		done <- result
	}()
	var pending []mcpserver.Approval
	select {
	case pending = <-events:
	case <-time.After(10 * time.Second):
		t.Fatal("alice was not asked")
	}
	if err := h.accounts.SetMFARequired(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := h.runtime.approvals.Answer(h.alice.ID, pending[0].ID, mcpserver.ApprovalAnswer{Allow: true}); err != nil {
		t.Fatal(err)
	}
	result := <-done
	if !result.IsError || !strings.Contains(result.Text, "cannot use MCP now") {
		t.Fatalf("confirmed call of a locked account = %+v", result)
	}
	if rows, err := h.database.AssetList(ipc.WithUserID(ctx, h.alice.ID), false); err != nil || len(rows) != 1 {
		t.Fatalf("alice's assets = %d, %v", len(rows), err)
	}
}

func TestMCPServerRequiringTwoFactorEndsWhatAccountsWithoutItHaveOpen(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	_, rootCookie, rootCSRF := h.superadmin(t)
	secret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeOperate)
	cookie, _ := h.login(t, h.alice)
	events := h.events(t, cookie)
	session := h.mustConnect(t, secret)
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "asset_create", Arguments: map[string]any{"kind": "ssh", "name": "from-mcp", "host": "10.0.0.9"}})
		done <- err
	}()
	select {
	case <-events:
	case <-time.After(10 * time.Second):
		t.Fatal("alice was not asked")
	}
	if status, body := h.send(t, http.MethodPut, "/admin/settings", rootCookie, rootCSRF, map[string]any{"registration_open": false, "mfa_required": true}); status != http.StatusOK {
		t.Fatalf("require two-factor = %d %v", status, body)
	}
	// The call waiting for alice ends now, not when its confirmation would time out.
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the call kept waiting after two-factor authentication became required")
	}
	if pending := h.runtime.approvals.List(h.alice.ID); len(pending) != 0 {
		t.Fatalf("alice's approvals = %+v", pending)
	}
}

func TestMCPServerThrottlesTokenGuessingByAddress(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	root, _, _ := h.superadmin(t)
	secret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeReadOnly)
	throttled := false
	for range 100 {
		status, _ := h.probe(t, "nxm_guess")
		if status == http.StatusTooManyRequests {
			throttled = true
			break
		}
		if status != http.StatusUnauthorized {
			t.Fatalf("a wrong secret = %d", status)
		}
	}
	if !throttled {
		t.Fatal("guessing secrets from one address was never slowed down")
	}
	// Everyone behind the same proxy or NAT shares the address: a valid secret still opens.
	if status, body := h.probe(t, secret); status != http.StatusOK {
		t.Fatalf("a valid secret from the throttled address = %d %q", status, body)
	}
	failures := h.auditPayloads(t, ipc.WithRole(ipc.WithUserID(context.Background(), root.ID), "superadmin"), "auth", "login_failure")
	if len(failures) == 0 || failures[0]["stage"] != "mcp_token" {
		t.Fatalf("failure records = %+v", failures)
	}
}

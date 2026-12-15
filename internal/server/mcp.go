package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// MCPService is the MCP endpoint the server mounts at /mcp. Clients authenticate with an account's bearer token,
// never with a login session, and every call runs as the token's account.
type MCPService interface {
	http.Handler
	// Bind supplies the account checks; the endpoint refuses requests until it is bound.
	Bind(binding mcpserver.AccountBinding)
	// CloseOwner ends what an account's tokens still have open.
	CloseOwner(ownerID string)
	// CloseAll ends every session and call.
	CloseAll()
	AdminTokens(ctx context.Context) ([]mcpserver.OwnedToken, error)
	// AdminRevoke revokes any account's token and returns what it was.
	AdminRevoke(ctx context.Context, id string) (mcpserver.OwnedToken, error)
	// RevokeOwner revokes every token of an account and ends what they have open.
	RevokeOwner(ctx context.Context, ownerID string) (int, error)
}

// mcpEnabled reports the administrator's switch; it is read on every request, so turning it off applies at once.
func (s *Server) mcpEnabled(ctx context.Context) (bool, error) {
	return s.accounts.MCPEnabled(ctx)
}

// mountMCP serves MCP clients when the server has accounts: tokens belong to accounts, so an open deployment without
// accounts offers no MCP endpoint. Origin checks are the transport guard's: only the server's own and the allowed
// origins reach the endpoint.
func (s *Server) mountMCP(mux *http.ServeMux, service MCPService) {
	if service == nil || s.accounts == nil || s.options.SyncOnly {
		return
	}
	s.mcp = service
	service.Bind(mcpserver.AccountBinding{Check: s.mcpAccountCheck, Enabled: s.mcpEnabled, Present: s.accountPresent})
	s.accounts.OnUserBlocked(service.CloseOwner)
	mux.Handle(mcpserver.Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		enabled, err := s.mcpEnabled(r.Context())
		if err != nil {
			s.logger.Warn("MCP switch unavailable", "error", err)
			http.Error(w, "MCP is unavailable", http.StatusServiceUnavailable)
			return
		}
		if !enabled {
			http.Error(w, "MCP is turned off on this server", http.StatusForbidden)
			return
		}
		// Every secret is verified; one that opens no token counts against its client address, and once the address
		// guessed too often its wrong secrets are answered 429. A valid secret is never held back by its address, which
		// behind a proxy or a shared NAT is also everyone else's. A request without one is no guess.
		if fields := strings.Fields(r.Header.Get("Authorization")); len(fields) != 2 || !strings.EqualFold(fields[0], "bearer") {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "no bearer token", http.StatusUnauthorized)
			return
		}
		key := ipThrottleKey(r, "mcp-bearer")
		writer := &mcpResponseWriter{ResponseWriter: w, controller: http.NewResponseController(w)}
		r = r.WithContext(mcpserver.WithRejectedToken(r.Context(), func() {
			writer.throttled = !s.accountThrottle.mcpBearer.PeekOwn(key)
			s.rejectMCPBearer(r, key)
		}))
		service.ServeHTTP(writer, r)
	}))
}

// mcpGuessingMessage answers a wrong secret from an address that guessed too often.
const mcpGuessingMessage = "too many failed token attempts; try again later\n"

// rejectMCPBearer counts a request whose bearer secret opened no token against its client address and records it,
// a bounded number of times per address and window like failed sign-ins.
func (s *Server) rejectMCPBearer(r *http.Request, key string) {
	s.accountThrottle.mcpBearer.RecordFailure(key)
	if s.audit == nil || s.loginFailureAudit == nil {
		return
	}
	record, failures, suppressed := s.loginFailureAudit.admit("mcp|" + throttleAddress(r))
	if !record {
		return
	}
	payload := map[string]any{"stage": "mcp_token", "failures": failures, "reason": "invalid_token"}
	if suppressed > 0 {
		payload["suppressed_before"] = suppressed
	}
	s.auditAuth(r, "", "login_failure", payload)
}

// revokeMCPTokens revokes every MCP token of an account whose credentials changed or that an administrator disabled
// or reset, and returns how many it revoked. A failure is logged: the account check still refuses a disabled or
// reset account's tokens.
func (s *Server) revokeMCPTokens(ctx context.Context, userID string) int {
	if s.mcp == nil {
		return 0
	}
	revoked, err := s.mcp.RevokeOwner(context.WithoutCancel(ctx), userID)
	if err != nil {
		s.logger.Warn("revoke the account's MCP tokens", "user", userID, "error", err)
	}
	return revoked
}

// closeMCPWithoutTOTP ends the MCP sessions of the accounts without two-factor authentication, when the administrator
// starts requiring it; their next requests are refused by the account check.
func (s *Server) closeMCPWithoutTOTP(ctx context.Context) {
	if s.mcp == nil {
		return
	}
	users, err := s.accounts.ListUsers(ctx)
	if err != nil {
		s.logger.Warn("list accounts to end their MCP sessions", "error", err)
		return
	}
	for _, user := range users {
		if enabled, err := s.accounts.TOTPEnabled(ctx, user.ID); err != nil || !enabled {
			s.mcp.CloseOwner(user.ID)
		}
	}
}

// mcpResponseWriter lifts the write deadline the server's idle timeout sets after every write: a call can wait
// minutes for its owner's confirmation between two writes of the same stream.
type mcpResponseWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	// throttled turns the refusal of a wrong secret into 429 for an address that guessed too often.
	throttled bool
	replaced  bool
}

func (w *mcpResponseWriter) WriteHeader(status int) {
	if w.throttled && status == http.StatusUnauthorized {
		w.replaced = true
		status = http.StatusTooManyRequests
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *mcpResponseWriter) Write(data []byte) (int, error) {
	if w.replaced {
		_, err := w.ResponseWriter.Write([]byte(mcpGuessingMessage))
		return len(data), err
	}
	n, err := w.ResponseWriter.Write(data)
	_ = w.controller.SetWriteDeadline(time.Time{})
	return n, err
}

func (w *mcpResponseWriter) Flush() {
	_ = w.controller.Flush()
	_ = w.controller.SetWriteDeadline(time.Time{})
}

func (w *mcpResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// mcpAccountCheck mirrors what a login session must satisfy: the account exists, is active and not being deleted,
// has no password reset pending, and has two-factor authentication when the administrator requires it. Signing out
// everywhere does not end tokens; they are separate credentials.
func (s *Server) mcpAccountCheck(ctx context.Context, userID string) (string, error) {
	user, err := s.accounts.GetUser(ctx, userID)
	if err != nil {
		var appErr *ipc.Error
		if errors.As(err, &appErr) && appErr.Code == ipc.CodeNotFound {
			return "", mcpserver.RefuseGoneAccount("the token's account no longer exists")
		}
		return "", err
	}
	switch {
	case user.Deleting:
		return "", mcpserver.RefuseGoneAccount("the token's account is being deleted")
	case user.State == account.StateDisabled:
		return "", mcpserver.RefuseAccount("the token's account is disabled")
	case user.State == account.StateResetRequired:
		return "", mcpserver.RefuseAccount("the token's account must complete a password reset first")
	case user.State != account.StateActive:
		return "", mcpserver.RefuseAccount("the token's account is not active")
	}
	required, err := s.accounts.MFARequired(ctx)
	if err != nil {
		return "", err
	}
	if required {
		enabled, err := s.accounts.TOTPEnabled(ctx, userID)
		if err != nil {
			return "", err
		}
		if !enabled {
			return "", mcpserver.RefuseAccount("the token's account must set up two-factor authentication first")
		}
	}
	return string(user.Role), nil
}

// accountPresent reports whether the account has the app open: an event stream, where confirmations arrive.
func (s *Server) accountPresent(userID string) bool {
	return s.sockets.hasUser(socketKindEvents, userID)
}

type adminMCPTokenView struct {
	mcpserver.OwnedToken
	OwnerUsername string `json:"ownerUsername"`
}

func (s *Server) serveAdminMCPTokens(w http.ResponseWriter, r *http.Request) {
	if s.mcp == nil {
		writeAccountJSON(w, http.StatusOK, map[string]any{"tokens": []adminMCPTokenView{}})
		return
	}
	tokens, err := s.mcp.AdminTokens(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	users, err := s.accounts.ListUsers(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	names := make(map[string]string, len(users))
	for _, user := range users {
		names[user.ID] = user.Username
	}
	views := make([]adminMCPTokenView, 0, len(tokens))
	for _, token := range tokens {
		views = append(views, adminMCPTokenView{OwnedToken: token, OwnerUsername: names[token.OwnerID]})
	}
	writeAccountJSON(w, http.StatusOK, map[string]any{"tokens": views})
}

func (s *Server) serveAdminMCPTokenRevoke(w http.ResponseWriter, r *http.Request) {
	if s.mcp == nil {
		writeAccountError(w, http.StatusNotFound, ipc.NewError(ipc.CodeNotFound, msg.T("The token does not exist")))
		return
	}
	id := r.PathValue("id")
	token, err := s.mcp.AdminRevoke(r.Context(), id)
	if err != nil {
		if errors.Is(err, mcpserver.ErrTokenNotFound) {
			writeAccountError(w, http.StatusNotFound, ipc.NewError(ipc.CodeNotFound, msg.T("The token does not exist")))
			return
		}
		writeAccountFailure(w, err)
		return
	}
	noteAdminAudit(r, token.OwnerID, "mcp_token")
	noteAdminAuditDetail(r, "token_id", token.ID)
	noteAdminAuditDetail(r, "token", token.Name)
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

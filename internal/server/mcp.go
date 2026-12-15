package server

import (
	"context"
	"errors"
	"net/http"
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
	// AdminRevoke revokes any account's token and returns the account it belonged to.
	AdminRevoke(ctx context.Context, id string) (string, error)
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
		service.ServeHTTP(&mcpResponseWriter{ResponseWriter: w, controller: http.NewResponseController(w)}, r)
	}))
}

// mcpResponseWriter lifts the write deadline the server's idle timeout sets after every write: a call can wait
// minutes for its owner's confirmation between two writes of the same stream.
type mcpResponseWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
}

func (w *mcpResponseWriter) Write(data []byte) (int, error) {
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
			return "", mcpserver.RefuseAccount("the token's account no longer exists")
		}
		return "", err
	}
	switch {
	case user.Deleting:
		return "", mcpserver.RefuseAccount("the token's account is being deleted")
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
	ownerID, err := s.mcp.AdminRevoke(r.Context(), id)
	if err != nil {
		if errors.Is(err, mcpserver.ErrTokenNotFound) {
			writeAccountError(w, http.StatusNotFound, ipc.NewError(ipc.CodeNotFound, msg.T("The token does not exist")))
			return
		}
		writeAccountFailure(w, err)
		return
	}
	noteAdminAudit(r, ownerID, "mcp_token")
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

package server

import (
	"context"
	"net/http"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

var errSwitchNeedsApp = ipc.NewError(ipc.CodeForbidden, msg.T("Use the NexTerm app to turn end-to-end encryption on or off. A browser cannot keep the keys."))

// mountSwitchRoutes serves turning end-to-end encryption on and off. Only native apps hold keys, so only they may run
// a switch; its state and the way to stop it are open to every session of the account.
func (s *Server) mountSwitchRoutes(mux *routeMux, sync http.Handler) {
	native := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if identity := accountIdentityFrom(r.Context()); identity == nil || !identity.NativeApp {
				writeAccountFailure(w, account.ForNativeSessions(errSwitchNeedsApp))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	guard := func(next http.Handler) http.Handler {
		return s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(next)))
	}
	mux.Handle("POST /sync/e2ee/switch/status", guard(sync))
	mux.Handle("POST /sync/e2ee/switch/cancel", guard(sync))
	mux.Handle("POST /sync/e2ee/switch/begin", guard(native(sync)))
	mux.Handle("POST /sync/e2ee/switch/stage", guard(native(sync)))
	mux.Handle("POST /sync/e2ee/switch/commit", guard(native(sync)))
	mux.Handle("POST /sync/e2ee/switch/disable", guard(native(sync)))
	s.mountWorkspaceRoutes(mux, func(next http.Handler) http.Handler { return guard(native(next)) }, sync)
}

// switchAuthority answers for one request what the account layer has to say about a switch.
func (s *Server) switchAuthority(r *http.Request, identity *account.Identity) *syncservice.E2EESwitchAuthority {
	return &syncservice.E2EESwitchAuthority{
		Refusal: func(ctx context.Context) (syncservice.E2EEReason, error) {
			user, err := s.accounts.GetUser(ctx, identity.UserID)
			if err != nil {
				return "", err
			}
			if s.gatewayAuthKey != "" || s.options.Auth == AuthPlatform {
				if user.Username == account.PlatformOwnerUsername {
					return syncservice.E2EEReasonPlatformAccount, nil
				}
			}
			if user.State != account.StateActive || user.MustChangePassword {
				return syncservice.E2EEReasonPasswordReset, nil
			}
			forbidden, err := s.accounts.E2EEForbidden(ctx)
			if err != nil || !forbidden {
				return "", err
			}
			return syncservice.E2EEReasonForbidden, nil
		},
		Verify: func(ctx context.Context, password, code string) (string, syncservice.E2EEReason, error) {
			return s.verifySwitch(r, identity.UserID, password, code)
		},
		VerifyPassword: func(ctx context.Context, password string) (string, syncservice.E2EEReason, error) {
			hash, refused, err := s.verifySwitchPassword(ctx, identity.UserID, password)
			if err == nil && refused == "" {
				s.accountThrottle.confirm.RecordSuccess(switchThrottleKey(identity.UserID))
			}
			return hash, refused, err
		},
		Exclusive: func(fn func() error) error {
			s.accountRevocationMu.Lock()
			defer s.accountRevocationMu.Unlock()
			if err := fn(); err != nil {
				return err
			}
			s.accounts.SessionsEnded(identity.UserID)
			return nil
		},
		Began: func(disable bool) {
			s.auditSelf(r, identity.UserID, "e2ee_switch_begin", map[string]any{"session_id": identity.SessionID, "disable": disable})
		},
		Cancelled: func(disable bool) {
			s.auditSelf(r, identity.UserID, "e2ee_switch_cancel", map[string]any{"session_id": identity.SessionID, "disable": disable})
		},
		Switched: func(change syncservice.E2EESwitched) { s.encryptionSwitched(r, identity, change) },
		Stop:     func(ctx context.Context) error { return s.StopAccount(ctx, identity.UserID) },
		Audit: func(kind string, detail map[string]any) {
			detail["session_id"] = identity.SessionID
			s.auditSelf(r, identity.UserID, kind, detail)
		},
	}
}

func switchThrottleKey(userID string) string { return "e2ee-switch|" + userID }

func (s *Server) verifySwitchPassword(ctx context.Context, userID, password string) (string, syncservice.E2EEReason, error) {
	key := switchThrottleKey(userID)
	if !s.accountThrottle.confirm.Allow(key) {
		return "", "", syncservice.SwitchThrottled(waitSeconds(s.accountThrottle.confirm.Wait(key)))
	}
	hash, ok, err := s.accounts.VerifyPassword(ctx, userID, password)
	if err != nil {
		return "", "", err
	}
	if !ok {
		s.accountThrottle.confirm.RecordFailure(key)
		return "", syncservice.E2EEReasonWrongPassword, nil
	}
	return hash, "", nil
}

func (s *Server) verifySwitch(r *http.Request, userID, password, code string) (string, syncservice.E2EEReason, error) {
	ctx, key := r.Context(), switchThrottleKey(userID)
	hash, refused, err := s.verifySwitchPassword(ctx, userID, password)
	if err != nil || refused != "" {
		return "", refused, err
	}
	enabled, err := s.accounts.TOTPEnabled(ctx, userID)
	if err != nil {
		return "", "", err
	}
	if enabled {
		if code == "" {
			return "", syncservice.E2EEReasonCodeRequired, nil
		}
		verifyCtx, recoveryUsed := account.TrackRecoveryCodeUse(ctx)
		locked, err := s.mfaAttempt(r, userID, func() error {
			accepted, err := s.accounts.VerifyTOTPLoginCode(verifyCtx, userID, code)
			if err == nil && !accepted {
				err = account.ErrE2EEServerClosed // any refusal: mfaAttempt counts it as a wrong code
			}
			return err
		})
		switch {
		case locked:
			return "", "", syncservice.SwitchThrottled(waitSeconds(s.mfaLock.wait(userID)))
		case isForbiddenError(err):
			s.accountThrottle.confirm.RecordFailure(key)
			return "", syncservice.E2EEReasonWrongTwoFactorCode, nil
		case err != nil:
			return "", "", err
		}
		if recoveryUsed() {
			s.auditRecoveryCodeUse(r, userID, "e2ee_switch")
		}
	}
	s.accountThrottle.confirm.RecordSuccess(key)
	return hash, "", nil
}

// encryptionSwitched ends what still runs for the account after a committed switch. It holds no lock and no transaction,
// as StopAccount needs it.
func (s *Server) encryptionSwitched(r *http.Request, identity *account.Identity, change syncservice.E2EESwitched) {
	ctx := context.WithoutCancel(r.Context())
	if !change.Enabled {
		s.auditSelf(r, identity.UserID, "e2ee_disable", map[string]any{"session_id": identity.SessionID, "objects": change.Objects, "objects_left_out": change.Skipped})
		return
	}
	for _, sessionID := range change.EndedSessions {
		s.cleanupAccount(ctx, identity.UserID, sessionID, sessionID)
		s.closeAccountConnections(sessionID)
	}
	if err := s.StopAccount(ctx, identity.UserID); err != nil {
		s.logger.Error("work of an account goes on after its encryption was turned on", "user", identity.UserID, "error", err)
	}
	s.auditSelf(r, identity.UserID, "e2ee_enable", map[string]any{"session_id": identity.SessionID, "objects": change.Objects,
		"objects_left_out": change.Skipped, "sessions_ended": len(change.EndedSessions), "mcp_tokens_revoked": change.Tokens, "preview_links_revoked": change.Links})
}

// ResumeEncryptionCleanups goes on with what a crash interrupted after a switch. Call it once before serving.
func (s *Server) ResumeEncryptionCleanups(ctx context.Context, sync http.Handler) error {
	if resumer, ok := sync.(interface{ ResumeE2EECleanups(context.Context) error }); ok {
		return resumer.ResumeE2EECleanups(ctx)
	}
	return nil
}

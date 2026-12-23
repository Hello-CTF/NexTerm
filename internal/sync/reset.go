package sync

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// RemoteSignOut is what happened to the server session when this device was signed out for an erase.
type RemoteSignOut string

const (
	// RemoteSignOutNone: this device held no server session.
	RemoteSignOutNone RemoteSignOut = "none"
	// RemoteSignOutRevoked: the server ended the session, or had already ended it.
	RemoteSignOutRevoked RemoteSignOut = "revoked"
	// RemoteSignOutFailed: the server could not be reached or refused; the session stays valid until it expires.
	RemoteSignOutFailed RemoteSignOut = "failed"
)

// remoteSignOutTimeout bounds the server logout so an unreachable server cannot hold up an erase.
const remoteSignOutTimeout = 10 * time.Second

// EraseSignOut reports the server side of SignOutForErase; RemoteErr explains RemoteSignOutFailed.
type EraseSignOut struct {
	Remote    RemoteSignOut
	RemoteErr error
}

// SignOutForErase stops sync, asks the server to end the session this device holds and then forgets the
// session, the login device and the saved link locally. The server logout is best effort: its failure is
// returned in the result, not as an error, and the local sign-out still runs. Account data on the server is
// kept.
func (s *Service) SignOutForErase(ctx context.Context) (EraseSignOut, error) {
	if err := s.requireDesktop(); err != nil {
		return EraseSignOut{}, err
	}
	s.engine.sessionMu.Lock()
	var client *remoteClient
	if s.engine.session != nil {
		client = s.engine.session.client
	}
	s.engine.sessionMu.Unlock()
	// Shutdown stops the sync loop, so no round restores or re-establishes a session behind the erase.
	if err := s.Shutdown(ctx); err != nil {
		return EraseSignOut{}, err
	}
	s.engine.opMu.Lock()
	defer func() {
		s.engine.opMu.Unlock()
		s.notifyLinkChanged()
		_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(ctx)})
	}()
	if client == nil {
		client = s.persistedSessionClient(ctx)
	}
	result := EraseSignOut{Remote: RemoteSignOutNone}
	if client != nil {
		result.Remote, result.RemoteErr = revokeRemoteSession(ctx, client)
	} else if value, found, err := s.store.SettingGet(ctx, settingLinkSession); err == nil && found && value != "" {
		// A saved session the vault cannot open (it is locked) still lives on the server.
		result.Remote = RemoteSignOutFailed
		result.RemoteErr = ipc.NewError(ipc.CodeVaultLocked, msg.T("The saved server session could not be read because the credential vault is locked, so it stays valid on the server until it expires"))
	}
	s.engine.resetSessionLocked()
	s.engine.clearPersistedSession(ctx)
	s.engine.clearDevice(ctx)
	s.endFlows()
	s.settingsMu.Lock()
	err := errors.Join(s.engine.clearE2EE(ctx), s.store.SettingDelete(ctx, settingLink))
	s.settingsMu.Unlock()
	s.dropCronAdoptions(ctx)
	return result, err
}

// persistedSessionClient rebuilds a client from the session saved for login-free restarts, with the saved
// link's TLS and proxy settings when they belong to the same server.
func (s *Service) persistedSessionClient(ctx context.Context) *remoteClient {
	persisted, ok := s.engine.loadPersistedSession(ctx)
	if !ok || persisted.URL == "" {
		return nil
	}
	config := RemoteConfig{URL: persisted.URL, Username: persisted.Username}
	if secret, err := s.linkSecret(ctx); err == nil && secret.URL == persisted.URL {
		config.Insecure = secret.Insecure
		config.Proxy = secret.Proxy
	}
	client, err := newRemoteClient(config)
	if err != nil {
		return nil
	}
	client.setSessionTokens(persisted.CookieToken, persisted.CSRFToken)
	return client
}

// revokeRemoteSession posts the account logout. A 401 means the server no longer knows the session, which is
// the state the logout asks for.
func revokeRemoteSession(ctx context.Context, client *remoteClient) (RemoteSignOut, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteSignOutTimeout)
	defer cancel()
	status, rpcErr, err := client.post(ctx, "/auth/logout", struct{}{}, nil, true)
	if err != nil {
		return RemoteSignOutFailed, err
	}
	switch status {
	case http.StatusOK, http.StatusUnauthorized:
		return RemoteSignOutRevoked, nil
	default:
		if rpcErr != nil {
			return RemoteSignOutFailed, ipc.NewError(rpcErr.Code, msg.Sprintf("The server refused to end the session: %s", rpcErr.Message))
		}
		return RemoteSignOutFailed, ipc.NewError(ipc.CodeInternal, msg.Sprintf("The server refused to end the session: HTTP %d", status))
	}
}

package session

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func (m *Manager) Transport(ctx context.Context, sessionID string) (base.Transport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[sessionID]
	if session == nil {
		return nil, ErrSessionNotFound
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !sessionOwnerAllowed(session, userIDFromContext(ctx)) {
		return nil, ErrForbidden
	}
	if session.closed || session.status != StatusConnected || session.transport == nil {
		return nil, ErrDisconnected
	}
	// Work on the connection means it is still wanted; the idle sweep releases it later if that was the last use.
	session.pendingRelease = nil
	return session.transport.Transport, nil
}

func (m *Manager) CurrentDialer(ctx context.Context, sessionID string) (base.Dialer, error) {
	transport, err := m.Transport(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	dialer, ok := transport.(base.Dialer)
	if !ok {
		return nil, ErrUnsupported
	}
	return dialer, nil
}

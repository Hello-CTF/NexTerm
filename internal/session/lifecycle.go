package session

import (
	"time"
)

// resumeSettleGrace is the brief window after returning from mobile background
// during which an automatic foreground probe does not cut short the initial
// backoff of a freshly restarted reconnect, giving the OS network stack time
// to finish re-associating Wi-Fi or cellular. Explicit user "retry now" always
// bypasses it.
const resumeSettleGrace = 1500 * time.Millisecond

// SetBackground follows a mobile app between background and foreground.
// Returning from background cancels stale pre-suspend reconnect dials, restarts
// sessions that failed with retryable errors while backgrounded, and probes
// connected sessions with a shortened post-resume silence budget so blackholed
// sockets recover promptly.
func (m *Manager) SetBackground(background bool) {
	now := m.now().Round(0)
	m.backgroundMu.Lock()
	since := m.backgroundSince
	if background {
		if since.IsZero() {
			m.backgroundSince = now
		}
		m.backgroundMu.Unlock()
		return
	}
	m.backgroundSince = time.Time{}
	if since.IsZero() {
		m.backgroundMu.Unlock()
		return
	}
	m.resumedAt = now
	m.backgroundMu.Unlock()

	var reconnecting []string
	var failed []string
	var connected []string
	reading := m.livenessClock.read()

	m.mu.Lock()
	if !m.closed {
		for _, session := range m.sessions {
			session.mu.Lock()
			if !session.closed && reconnectable(session.Asset().Kind) {
				switch {
				case session.reconnecting:
					reconnecting = append(reconnecting, session.ID)
				case session.status == StatusFailed && !isNonRetryableReconnectError(session.statusErr):
					failed = append(failed, session.ID)
				case session.status == StatusConnected:
					if _, ok := transportHeartbeater(session.transport); ok && session.livenessGen == session.generation {
						session.liveness.noteResume(reading)
					}
					connected = append(connected, session.ID)
				}
			}
			session.mu.Unlock()
		}
	}
	m.mu.Unlock()

	for _, id := range reconnecting {
		_ = m.startReconnectSupersede(id)
	}
	for _, id := range failed {
		_ = m.startReconnect(id, 0)
	}
	for _, id := range connected {
		sessionID := id
		m.startGoroutine(func() {
			_, _ = m.ProbeLivenessFor(WithOpenAccess(m.ctx), sessionID)
		})
	}
}

func (m *Manager) inResumeSettleWindow() bool {
	m.backgroundMu.Lock()
	resumedAt := m.resumedAt
	m.backgroundMu.Unlock()
	if resumedAt.IsZero() {
		return false
	}
	elapsed := m.now().Round(0).Sub(resumedAt)
	return elapsed >= 0 && elapsed < resumeSettleGrace
}

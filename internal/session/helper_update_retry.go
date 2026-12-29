package session

import (
	"context"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// helperUpdateRetryTimeout bounds the background helper update started when a session's last durable terminal ends.
const helperUpdateRetryTimeout = 10 * time.Minute

// helperUpdateRecheckInterval is the initial delay before a session whose SSH helper update waits for idle tries it
// again. Repeated deferred checks back off up to helperUpdateRecheckMaxMultiplier times the base interval (5m -> 15m -> 30m -> 60m).
const (
	helperUpdateRecheckInterval      = 5 * time.Minute
	helperUpdateRecheckMaxMultiplier = 12
)

// updateWaitingProvider is a durable provider whose helper update waits only for the helper's processes to end.
type updateWaitingProvider interface {
	UpdateWaiting() bool
}

// retryWaitingHelperUpdate resolves the SSH helper again once the session runs and opens no durable terminal, when the
// helper it uses deferred its update only because terminals were running. The resolver checks again that the whole
// helper is idle before it switches builds, so terminals of other clients keep it deferred. The session keeps the
// current provider unless the new resolution succeeds.
func (m *Manager) retryWaitingHelperUpdate(session *Session) {
	m.retryWaitingHelperUpdateWith(session, false)
}

func (m *Manager) retryWaitingHelperUpdateWith(session *Session, silent bool) {
	if m.resolver == nil || session == nil {
		return
	}
	session.mu.Lock()
	transport, generation := session.transport, session.generation
	eligible := !session.closed && session.status == StatusConnected && session.asset.Kind == KindSSH &&
		transport != nil && !session.helperUpdateRetrying && !session.holdsHelperUpdateLocked()
	session.mu.Unlock()
	if !eligible {
		return
	}
	session.durableMu.Lock()
	provider := session.durableProvider
	if session.durableGen != generation || session.durableTransport != transport {
		provider = nil
	}
	session.durableMu.Unlock()
	waiting, ok := provider.(updateWaitingProvider)
	if !ok || !waiting.UpdateWaiting() || matchingBackgroundHelper(session, transport, generation) != nil {
		return
	}
	session.mu.Lock()
	if session.helperUpdateRetrying || session.holdsHelperUpdateLocked() || session.transport != transport || session.generation != generation {
		session.mu.Unlock()
		return
	}
	session.helperUpdateRetrying = true
	endRun := transport.beginHelperRun()
	baseCtx := session.ctx
	if baseCtx == nil {
		baseCtx = m.ctx
	}
	session.mu.Unlock()
	if !m.startGoroutine(func() {
		defer endRun()
		m.runWaitingHelperUpdate(baseCtx, session, transport, generation, provider, silent)
	}) {
		endRun()
		session.mu.Lock()
		session.helperUpdateRetrying = false
		session.mu.Unlock()
	}
}

// holdsHelperUpdateLocked reports a durable terminal of the session that is live or still opening. The caller holds
// session.mu; tab.mu nests inside it.
func (s *Session) holdsHelperUpdateLocked() bool {
	if s.durableOpening > 0 {
		return true
	}
	for _, tab := range s.tabs {
		tab.mu.Lock()
		live := tab.durable != nil && !tab.exited && !tab.closed
		tab.mu.Unlock()
		if live {
			return true
		}
	}
	return false
}

// watchWaitingHelperUpdate starts, at most once per session, the loop that retries a helper update waiting for idle.
// It takes no lock, so it may be called while session locks are held.
func (m *Manager) watchWaitingHelperUpdate(session *Session, provider base.DurableProvider) {
	if m.resolver == nil || session == nil || !providerUpdateWaiting(provider) {
		return
	}
	if !session.helperUpdateRecheck.CompareAndSwap(false, true) {
		return
	}
	if !m.startGoroutine(func() { m.runHelperUpdateRecheck(session) }) {
		session.helperUpdateRecheck.Store(false)
	}
}

func providerUpdateWaiting(provider base.DurableProvider) bool {
	waiting, ok := provider.(updateWaitingProvider)
	return ok && waiting.UpdateWaiting()
}

// nextHelperUpdateRecheckDelay backs off repeated deferred probes: 1x -> 3x -> 6x -> 12x (e.g. 5m -> 15m -> 30m -> 60m).
func nextHelperUpdateRecheckDelay(base, current time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	maxDelay := base * helperUpdateRecheckMaxMultiplier
	if current < base*3 {
		return min(base*3, maxDelay)
	}
	return min(current*2, maxDelay)
}

// runHelperUpdateRecheck retries the waiting helper update with exponential backoff while the session's provider still
// waits for idle. retryWaitingHelperUpdateWith keeps its own conditions: no live durable terminal in this session and
// a resolver that checks the whole helper is idle before switching builds.
func (m *Manager) runHelperUpdateRecheck(session *Session) {
	base := m.helperUpdateRecheckEvery
	delay := base
	var lastGen uint64
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-m.ctx.Done():
			session.helperUpdateRecheck.Store(false)
			return
		case <-timer.C:
		}
		session.mu.Lock()
		closed := session.closed
		gen := session.generation
		holding := session.holdsHelperUpdateLocked()
		session.mu.Unlock()
		session.durableMu.Lock()
		provider := session.durableProvider
		session.durableMu.Unlock()
		if closed || !providerUpdateWaiting(provider) {
			session.helperUpdateRecheck.Store(false)
			// A waiting provider stored after the check above found the loop still marked; take it up again.
			session.durableMu.Lock()
			provider = session.durableProvider
			session.durableMu.Unlock()
			if !closed {
				m.watchWaitingHelperUpdate(session, provider)
			}
			return
		}
		if lastGen != 0 && gen != lastGen {
			delay = base
		}
		lastGen = gen
		if !holding {
			m.retryWaitingHelperUpdateWith(session, true)
			delay = nextHelperUpdateRecheckDelay(base, delay)
		} else {
			delay = base
		}
		timer.Reset(delay)
	}
}

func (m *Manager) runWaitingHelperUpdate(baseCtx context.Context, session *Session, transport *transportHandle, generation uint64, previous base.DurableProvider, silent bool) {
	defer func() {
		session.mu.Lock()
		session.helperUpdateRetrying = false
		session.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(baseCtx, helperUpdateRetryTimeout)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	resolveCtx := ipc.WithHelperProgressScope(ctx, ipc.HelperProgressScope{SessionID: session.ID, AssetID: session.Asset().ID, Silent: silent})
	m.logger.Debug("retrying the deferred helper update after the last durable terminal ended", "session", session.ID)
	provider, err := m.resolver.ResolveDurable(resolveCtx, transport.Transport)
	if err != nil || provider == nil {
		m.logger.Debug("deferred helper update retry did not finish; the current helper stays in use", "session", session.ID, "error", err)
		return
	}
	session.mu.Lock()
	if session.closed || session.transport != transport || session.generation != generation {
		session.mu.Unlock()
		return
	}
	session.durableMu.Lock()
	replaced := session.durableProvider == previous && session.durableGen == generation && session.durableTransport == transport
	if replaced {
		session.durableProvider = provider
	}
	session.durableMu.Unlock()
	session.mu.Unlock()
	if replaced {
		m.watchWaitingHelperUpdate(session, provider)
	}
}

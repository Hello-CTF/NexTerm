package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// durableFailureRetryWindow is how long a failed helper deployment stays in force before a new one is attempted.
const durableFailureRetryWindow = 30 * time.Second

// Durable readiness states reported by PrepareDurable.
const (
	DurableReady       = "ready"
	DurablePreparing   = "preparing"
	DurableUnavailable = "unavailable"
	// DurableDisabled means the asset or account chose regular terminals, so nothing is prepared.
	DurableDisabled = "disabled"
)

// DurableReadiness reports whether a new terminal on a session can be durable right now.
type DurableReadiness struct {
	State  string
	Reason string
}

// PrepareDurable reports the durable terminal readiness of a connected session and, for SSH sessions whose helper
// is neither ready nor deploying, starts the background helper deployment. It never waits for the deployment.
func (m *Manager) PrepareDurable(ctx context.Context, sessionID string) (DurableReadiness, error) {
	return m.prepareDurable(ctx, sessionID, true)
}

// prepareDurable is PrepareDurable; with start false it never launches a deployment, and a session that has
// neither a running deployment nor a stored outcome (a deployment the user cancelled) reports unavailable.
func (m *Manager) prepareDurable(ctx context.Context, sessionID string, start bool) (DurableReadiness, error) {
	connected, err := m.SessionFor(ctx, sessionID)
	if err != nil {
		return DurableReadiness{}, err
	}
	switch connected.Asset().Kind {
	case KindDevice:
		return DurableReadiness{State: DurableReady}, nil
	case KindSSH:
	case KindLocal:
		return m.localDurableReadiness(ctx, connected)
	default:
		return DurableReadiness{State: DurableUnavailable, Reason: msg.T("This type of connection does not support persistent terminals")}, nil
	}
	mode, err := m.terminalModeFor(ctx, connected)
	if err != nil {
		return DurableReadiness{}, err
	}
	if mode == TerminalModeRegular {
		return DurableReadiness{State: DurableDisabled}, nil
	}
	if m.resolver == nil {
		return DurableReadiness{State: DurableUnavailable, Reason: msg.T("This environment has no persistent terminal component")}, nil
	}
	connected.mu.Lock()
	if connected.closed || connected.status != StatusConnected || connected.transport == nil {
		connected.mu.Unlock()
		return DurableReadiness{State: DurableUnavailable, Reason: msg.T("The session is not connected")}, nil
	}
	transport, generation := connected.transport, connected.generation
	connected.mu.Unlock()

	// The running deployment is checked before the stored outcome: a finished deployment stores its outcome before
	// it stops being the running one, so a missing entry means the outcome below is already visible.
	if matchingBackgroundHelper(connected, transport, generation) != nil {
		return DurableReadiness{State: DurablePreparing}, nil
	}
	connected.durableMu.Lock()
	current := connected.durableGen == generation && connected.durableTransport == transport
	provider := connected.durableProvider
	createFailure := connected.durableCreateFailure
	failure := connected.durableFailure
	failedAt := connected.durableFailureAt
	connected.durableMu.Unlock()
	if current && provider != nil {
		if createFailure != nil {
			return DurableReadiness{State: DurableUnavailable, Reason: durableReadinessReason(createFailure)}, nil
		}
		return DurableReadiness{State: DurableReady}, nil
	}
	// A failure stays reported for the same retry window the tab path uses; afterwards a fresh deployment starts.
	if current && failure != nil && m.now().Sub(failedAt) < durableFailureRetryWindow {
		return DurableReadiness{State: DurableUnavailable, Reason: durableReadinessReason(failure)}, nil
	}
	if !start {
		return DurableReadiness{State: DurableUnavailable, Reason: durableReadinessReason(context.Canceled)}, nil
	}
	if _, _, err := m.ensureBackgroundHelper(connected, transport, generation, true); err != nil {
		if errors.Is(err, ErrDisconnected) || errors.Is(err, ErrStaleGeneration) {
			return DurableReadiness{State: DurableUnavailable, Reason: msg.T("The session is not connected")}, nil
		}
		return DurableReadiness{State: DurableUnavailable, Reason: durableReadinessReason(err)}, nil
	}
	return DurableReadiness{State: DurablePreparing}, nil
}

func durableReadinessReason(err error) string {
	switch {
	case errors.Is(err, ErrUnsupported), errors.Is(err, base.ErrUnsupported):
		return msg.T("The target host does not support the persistent terminal component")
	case errors.Is(err, context.Canceled):
		return msg.T("Persistent terminal component deployment was canceled")
	// A helper that needs an upgrade is something the user can act on; the raw protocol error is not.
	case errors.Is(err, supervisor.ErrHelperUpgradeRequired), errors.Is(err, supervisor.ErrClientUpgradeRequired),
		errors.Is(err, supervisor.ErrHelperUnreachable):
		return userMessage(err)
	default:
		return err.Error()
	}
}

// durableUnavailableError wraps ErrDurableUnavailable with why readiness is not ready.
func durableUnavailableError(readiness DurableReadiness) error {
	reason := readiness.Reason
	switch {
	case readiness.State == DurablePreparing:
		reason = msg.T("The persistent terminal component is being prepared")
	case readiness.State == DurableDisabled:
		reason = msg.T("This connection is set to a temporary terminal")
	case reason == "":
		reason = readiness.State
	}
	return fmt.Errorf("%w: %s", ErrDurableUnavailable, reason)
}

// durableWaitPoll is the backstop interval used only when no running deployment exists to wait on, such as a
// local helper that is still starting.
const durableWaitPoll = 50 * time.Millisecond

// WaitDurable starts the helper deployment when needed (see PrepareDurable) and waits until the readiness is
// ready, disabled or unavailable. When timeout elapses first it returns the last readiness (preparing) and a nil
// error; a timeout of zero or less checks once. A cancelled ctx returns its cause. A deployment the user cancelled
// is reported unavailable and is not restarted.
func (m *Manager) WaitDurable(ctx context.Context, sessionID string, timeout time.Duration) (DurableReadiness, error) {
	readiness, err := m.PrepareDurable(ctx, sessionID)
	if err != nil || readiness.State != DurablePreparing || timeout <= 0 {
		return readiness, err
	}
	session, err := m.Session(sessionID)
	if err != nil {
		return DurableReadiness{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		session.mu.Lock()
		transport, generation := session.transport, session.generation
		session.mu.Unlock()
		entry := matchingBackgroundHelper(session, transport, generation)
		var wake <-chan struct{}
		var poll *time.Timer
		var pollC <-chan time.Time
		if entry != nil {
			wake = entry.done
		} else {
			poll = time.NewTimer(durableWaitPoll)
			pollC = poll.C
		}
		stopPoll := func() {
			if poll != nil {
				poll.Stop()
			}
		}
		select {
		case <-wake:
		case <-pollC:
		case <-timer.C:
			stopPoll()
			return readiness, nil
		case <-ctx.Done():
			stopPoll()
			return DurableReadiness{}, context.Cause(ctx)
		}
		stopPoll()
		// Only the first check may start a deployment, so a user's cancel is not undone by the wait.
		if readiness, err = m.prepareDurable(ctx, sessionID, false); err != nil || readiness.State != DurablePreparing {
			return readiness, err
		}
	}
}

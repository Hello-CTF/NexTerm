package sync

import (
	"context"
	"errors"
	"fmt"
	stdsync "sync"
	"time"
)

// Every step of the device flows has a time limit that covers the wait for locks. A step that signs in, reads the
// verified account or changes it holds engine.opMu to its end, so that neither a sync round nor another link comes in
// between; it takes opMu before pairMu and so never keeps the others from pairMu while it waits. Polling and cancelling
// start with pairMu alone and use the open session. When they turn out to need more, they run again with both locks.

var (
	// e2eePairStepTimeout bounds one call, so that a server that does not answer cannot hold a flow.
	e2eePairStepTimeout = 30 * time.Second
	// e2eeChangeTimeout is the limit of the calls that change the account key or the devices.
	e2eeChangeTimeout = 2 * time.Minute
)

type opMode int

const (
	opFree    opMode = iota // the caller holds no lock: take opMu where it is needed
	opHeld                  // the caller holds opMu
	opAvoided               // the caller holds pairMu, so opMu must not be waited for: errNeedOp
)

type opModeKey struct{}

// errNeedOp tells flowStep to run the step again with opMu.
var errNeedOp = errors.New("sync: the step needs the sync lock")

func withOpMode(ctx context.Context, mode opMode) context.Context {
	return context.WithValue(ctx, opModeKey{}, mode)
}

// holdOp makes sure that opMu is held and returns the function that ends it.
func (e *Engine) holdOp(ctx context.Context) (func(), error) {
	mode, _ := ctx.Value(opModeKey{}).(opMode)
	switch mode {
	case opHeld:
		return func() {}, nil
	case opAvoided:
		return nil, errNeedOp
	}
	if err := lockStep(ctx, &e.opMu); err != nil {
		return nil, err
	}
	return e.opMu.Unlock, nil
}

// errLockWait marks a context error from waiting for a lock: it says nothing about the server.
var errLockWait = errors.New("sync is still running on this device")

func lockStep(ctx context.Context, mu *stdsync.Mutex) error {
	if err := lockContext(ctx, mu); err != nil {
		return fmt.Errorf("%w: %w", errLockWait, err)
	}
	return nil
}

// errLinkChanged is why stepGate cancels a step.
var errLinkChanged = errors.New("sync: the link changed")

// stepGate lets a change of the link, which holds opMu, cancel the steps that work without opMu. Those that hold opMu are
// over by then.
type stepGate struct {
	mu      stdsync.Mutex
	closed  bool
	next    int
	running map[int]context.CancelCauseFunc
}

func (g *stepGate) enter(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		cancel(errLinkChanged)
	}
	if g.running == nil {
		g.running = map[int]context.CancelCauseFunc{}
	}
	id := g.next
	g.next++
	g.running[id] = cancel
	return ctx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.running, id)
		cancel(nil)
	}
}

// stop cancels the running steps and those that start before the returned function is called.
func (g *stepGate) stop() func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	for _, cancel := range g.running {
		cancel(errLinkChanged)
	}
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.closed = false
	}
}

// flowStep runs fn under pairMu, and under opMu as well when needOp is set or fn asks for it with errNeedOp.
func (s *Service) flowStep(ctx context.Context, limit time.Duration, needOp bool, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	run := func(mode opMode) (err error) {
		ctx := ctx
		if mode == opAvoided {
			var release func()
			ctx, release = s.stepGate.enter(ctx)
			defer release()
			defer func() {
				if err != nil && errors.Is(context.Cause(ctx), errLinkChanged) {
					err = e2eeFail(E2EEReasonCancelled)
				}
			}()
		}
		if mode == opHeld {
			release, err := s.engine.holdOp(ctx)
			if err != nil {
				return err
			}
			defer release()
		}
		if err := lockStep(ctx, &s.pairMu); err != nil {
			return err
		}
		defer s.pairMu.Unlock()
		return fn(withOpMode(ctx, mode))
	}
	if !needOp {
		if err := run(opAvoided); !errors.Is(err, errNeedOp) {
			return err
		}
	}
	return run(opHeld)
}

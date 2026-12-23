package session

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type transportHandle struct {
	base.Transport
	closed   atomic.Bool
	mu       sync.Mutex
	complete bool
	err      error

	// helperMu guards the count of helper deployments that use this connection; helperIdle is closed when it drops to
	// zero again.
	helperMu   sync.Mutex
	helperRuns int
	helperIdle chan struct{}
}

func newTransportHandle(transport base.Transport) *transportHandle {
	return &transportHandle{Transport: transport}
}

func (t *transportHandle) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.complete {
		return t.err
	}
	t.closed.Store(true)
	t.err = t.Transport.Close()
	t.complete = t.err == nil
	return t.err
}

func (t *transportHandle) IsAlive() bool {
	return !t.closed.Load() && t.Transport.IsAlive()
}

// beginHelperRun marks a helper deployment on this connection until the returned function is called.
func (t *transportHandle) beginHelperRun() (end func()) {
	t.helperMu.Lock()
	defer t.helperMu.Unlock()
	if t.helperRuns == 0 {
		t.helperIdle = make(chan struct{})
	}
	t.helperRuns++
	return sync.OnceFunc(func() {
		t.helperMu.Lock()
		defer t.helperMu.Unlock()
		t.helperRuns--
		if t.helperRuns == 0 {
			close(t.helperIdle)
			t.helperIdle = nil
		}
	})
}

// helperRun returns a channel closed when the running helper deployments end, or nil when none runs.
func (t *transportHandle) helperRun() <-chan struct{} {
	t.helperMu.Lock()
	defer t.helperMu.Unlock()
	return t.helperIdle
}

type channelHandle struct {
	base.Channel
	// attached ends when a reconnect or disconnect gives the channel up;
	// requests on it need not be waited for any longer.
	attached context.Context
	abandon  context.CancelFunc

	mu       sync.Mutex
	complete bool
	err      error

	// writeMu guards writing, which is non-nil while a plain blocking
	// channel write runs and is closed when it returns. A caller that gave
	// up on a stalled write leaves it running, and later writes wait on it
	// so their bytes never interleave with its unsent remainder.
	writeMu sync.Mutex
	writing chan struct{}
}

func newChannelHandle(channel base.Channel) *channelHandle {
	attached, abandon := context.WithCancel(context.Background())
	return &channelHandle{Channel: channel, attached: attached, abandon: abandon}
}

func (c *channelHandle) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.complete {
		return c.err
	}
	c.err = c.Channel.Close()
	c.complete = c.err == nil
	return c.err
}

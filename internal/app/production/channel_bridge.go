package production

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// replacedPageGrace is how long the terminal views of a replaced page stay attached while the new page restores its
// own. A view of the new page drops the old ones of its terminal at once.
const replacedPageGrace = 45 * time.Second

type terminalBridge struct {
	sessions *session.Manager
	factory  ipc.StreamFactory
	enabled  bool
	// replacedGrace is replacedPageGrace; tests shorten it.
	replacedGrace time.Duration

	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	channels map[string]*terminalBridgeChannel
	wg       sync.WaitGroup
}

type terminalBridgeChannel struct {
	receiver *hub.Receiver
	stream   ipc.BinaryStream
	once     sync.Once

	mu           sync.Mutex
	closed       bool
	sweep        *time.Timer
	stopReplaced func()
}

func newTerminalBridge(sessions *session.Manager, factory ipc.StreamFactory) *terminalBridge {
	_, sharedHub := factory.(hub.StreamFactory)
	return &terminalBridge{
		sessions: sessions, factory: factory,
		enabled:  sessions != nil && factory != nil && !sharedHub,
		channels: make(map[string]*terminalBridgeChannel),

		replacedGrace: replacedPageGrace,
	}
}

func (b *terminalBridge) Start(ctx context.Context) error {
	if !b.enabled {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ctx, b.cancel = context.WithCancel(ctx)
	return nil
}

func (b *terminalBridge) Bridge(channelID string) error {
	_, err := b.bridge(channelID)
	return err
}

// bridge reports whether this call opened the channel, so a failed attach can
// close only its own bridge without disrupting an earlier attachment.
func (b *terminalBridge) bridge(channelID string) (bool, error) {
	if !b.enabled {
		return false, nil
	}
	if channelID == "" {
		return false, ipc.BadParam(msg.New("The channel ID cannot be empty"))
	}
	b.mu.Lock()
	if b.ctx == nil {
		b.mu.Unlock()
		return false, ipc.ErrStreamsUnavailable
	}
	if _, exists := b.channels[channelID]; exists {
		b.mu.Unlock()
		return false, nil
	}
	ctx := b.ctx
	b.mu.Unlock()

	receiver, err := b.sessions.Bind(channelID)
	if err != nil {
		return false, err
	}
	stream, err := b.factory.OpenBinary(ctx, ipc.ChannelRef{ID: channelID})
	if err != nil {
		_ = receiver.Close()
		return false, err
	}
	channel := &terminalBridgeChannel{receiver: receiver, stream: stream}
	b.mu.Lock()
	if b.ctx == nil || b.ctx.Err() != nil {
		b.mu.Unlock()
		channel.close()
		return false, context.Canceled
	}
	if _, exists := b.channels[channelID]; exists {
		b.mu.Unlock()
		channel.close()
		return false, nil
	}
	b.channels[channelID] = channel
	b.wg.Add(1)
	b.mu.Unlock()
	go b.run(ctx, channelID, channel)
	channel.watchPage(func() { b.pageReplaced(channelID, channel) })
	return true, nil
}

// pageReplaced keeps the view of a replaced page attached for a while: it holds a temporary terminal open until the
// new page attaches. Its output goes nowhere meanwhile (run).
func (b *terminalBridge) pageReplaced(channelID string, channel *terminalBridgeChannel) {
	b.sessions.ResumeAbandonedChannel(channelID)
	channel.mu.Lock()
	defer channel.mu.Unlock()
	if !channel.closed {
		channel.sweep = time.AfterFunc(b.replacedGrace, func() { b.sweepReplaced(channelID, channel) })
	}
}

// sweepReplaced detaches a view of a replaced page that no new view took over. The last view of a temporary terminal
// stays, because detaching it would end the terminal; it goes when a page attaches or the terminal closes.
func (b *terminalBridge) sweepReplaced(channelID string, channel *terminalBridgeChannel) {
	b.mu.Lock()
	current := b.ctx != nil && b.channels[channelID] == channel
	b.mu.Unlock()
	if !current {
		return
	}
	b.sessions.ResumeAbandonedChannel(channelID)
	if b.sessions.DetachAbandonedChannel(channelID) {
		b.Unbridge(channelID)
	}
}

// attached drops the views that replaced pages left on a terminal, after a view on channelID attached. When that view
// closed again meanwhile, a temporary terminal ends with the old ones.
func (b *terminalBridge) attached(tabID, channelID string) {
	b.mu.Lock()
	if view := b.channels[channelID]; view != nil && ipc.PageReplaced(view.stream) {
		b.mu.Unlock()
		return
	}
	var replaced []string
	for channelID, channel := range b.channels {
		if ipc.PageReplaced(channel.stream) {
			replaced = append(replaced, channelID)
		}
	}
	b.mu.Unlock()
	for _, channelID := range replaced {
		if b.sessions.ChannelTab(channelID) == tabID {
			_ = b.sessions.DetachChannel(channelID)
			b.Unbridge(channelID)
		}
	}
}

func (b *terminalBridge) Unbridge(channelID string) {
	b.mu.Lock()
	channel := b.channels[channelID]
	delete(b.channels, channelID)
	b.mu.Unlock()
	if channel != nil {
		channel.close()
	}
}

func (b *terminalBridge) run(ctx context.Context, channelID string, channel *terminalBridgeChannel) {
	defer b.wg.Done()
	defer func() {
		b.mu.Lock()
		if b.channels[channelID] == channel {
			delete(b.channels, channelID)
		}
		b.mu.Unlock()
		channel.close()
	}()
	for {
		frame, err := channel.receiver.Next(ctx)
		if err != nil {
			return
		}
		if frame.Kind == hub.FrameJSON {
			if jsonStream, ok := channel.stream.(ipc.JSONStream); ok {
				if err := jsonStream.SendJSON(ctx, frame.Data); err != nil && !errors.Is(err, ipc.ErrPageReplaced) {
					return
				}
			}
			_ = channel.receiver.Ack(frame.Sequence)
			continue
		}
		if frame.Kind != hub.FrameBinary {
			_ = channel.receiver.Ack(frame.Sequence)
			continue
		}
		if err := channel.stream.SendBinary(ctx, frame.Data); err != nil && !errors.Is(err, ipc.ErrPageReplaced) {
			return
		}
		_ = channel.receiver.Ack(frame.Sequence)
	}
}

func (b *terminalBridge) Shutdown(ctx context.Context) error {
	b.mu.Lock()
	cancel := b.cancel
	b.cancel = nil
	b.ctx = nil
	channels := make([]*terminalBridgeChannel, 0, len(b.channels))
	for _, channel := range b.channels {
		channels = append(channels, channel)
	}
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, channel := range channels {
		channel.close()
	}
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// watchPage registers fn for the replacement of the page. fn may run before this returns.
func (c *terminalBridgeChannel) watchPage(fn func()) {
	stop := ipc.OnPageReplaced(c.stream, fn)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopReplaced = stop
	if c.closed {
		stop()
	}
}

func (c *terminalBridgeChannel) close() {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		if c.sweep != nil {
			c.sweep.Stop()
		}
		if c.stopReplaced != nil {
			c.stopReplaced()
		}
		c.mu.Unlock()
		_ = c.receiver.Close()
		_ = c.stream.Close()
	})
}

var _ Component = (*terminalBridge)(nil)

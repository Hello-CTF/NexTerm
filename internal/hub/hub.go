package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrClosed         = errors.New("hub channel closed")
	ErrDetached       = errors.New("hub channel detached")
	ErrReplaced       = errors.New("hub channel receiver replaced")
	ErrHubClosed      = errors.New("hub closed")
	ErrInvalidChannel = msg.New("The channel ID cannot be empty")
	ErrInvalidJSON    = errors.New("hub JSON frame is invalid")
	ErrQueueFull      = errors.New("hub queue full")
)

type FrameKind uint8

const (
	FrameBinary FrameKind = iota + 1
	FrameJSON
)

type Frame struct {
	Sequence uint64
	Kind     FrameKind
	Data     []byte
}

const DefaultDrainTimeout = 30 * time.Second

type Options struct {
	QueueFrames    int
	QueueBytes     int
	DrainTimeout   time.Duration
	OnChannelClose func(channelID string, incarnation uint64, closeChannel func())
	OnBackpressure func(channelID string, queuedBytes int)
	OnDrain        func(channelID string, queuedBytes int)
}

type Hub struct {
	mu              sync.Mutex
	channels        map[string]*channel
	nextIncarnation uint64
	closed          bool
	options         Options
}

type Stats struct {
	LiveChannels    int
	PendingChannels int
	QueuedFrames    int
	QueuedBytes     int
}

func New(options Options) *Hub {
	if options.QueueFrames <= 0 {
		options.QueueFrames = 512
	}
	if options.QueueBytes <= 0 {
		options.QueueBytes = 16 << 20
	}
	if options.DrainTimeout <= 0 {
		options.DrainTimeout = DefaultDrainTimeout
	}
	return &Hub{channels: make(map[string]*channel), options: options}
}

func (h *Hub) SendBinary(ctx context.Context, channelID string, data []byte) error {
	return h.send(ctx, channelID, Frame{Kind: FrameBinary, Data: data})
}

func (h *Hub) SendJSON(ctx context.Context, channelID string, data json.RawMessage) error {
	if !json.Valid(data) {
		return ErrInvalidJSON
	}
	return h.send(ctx, channelID, Frame{Kind: FrameJSON, Data: data})
}

func (h *Hub) send(ctx context.Context, channelID string, frame Frame) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ch, err := h.channel(channelID)
	if err != nil {
		return err
	}
	frame.Data = append([]byte(nil), frame.Data...)
	return ch.send(ctx, frame)
}

func (h *Hub) Bind(channelID string) (*Receiver, error) {
	ch, err := h.channel(channelID)
	if err != nil {
		return nil, err
	}
	generation := ch.bind()
	if generation == 0 {
		return nil, ErrClosed
	}
	return &Receiver{hub: h, channelID: channelID, channel: ch, generation: generation}, nil
}

type Producer struct {
	hub          *Hub
	channelID    string
	channel      *channel
	generation   uint64
	forceOnce    sync.Once
	gracefulOnce sync.Once
}

func (h *Hub) Producer(channelID string, reserve ...func(uint64, bool) error) (*Producer, error) {
	ch, err := h.channel(channelID)
	if err != nil {
		return nil, err
	}
	ch.mu.Lock()
	if ch.closed || ch.draining {
		ch.mu.Unlock()
		return nil, ErrClosed
	}
	if len(reserve) > 0 && reserve[0] != nil {
		if err := reserve[0](ch.incarnation, ch.receiverClosed); err != nil {
			ch.mu.Unlock()
			return nil, err
		}
	}
	ch.producer++
	generation := ch.producer
	ch.signalLocked()
	ch.mu.Unlock()
	return &Producer{hub: h, channelID: channelID, channel: ch, generation: generation}, nil
}

func (p *Producer) SendBinary(ctx context.Context, data []byte) error {
	return p.send(ctx, Frame{Kind: FrameBinary, Data: data})
}

func (p *Producer) SendJSON(ctx context.Context, data json.RawMessage) error {
	if !json.Valid(data) {
		return ErrInvalidJSON
	}
	return p.send(ctx, Frame{Kind: FrameJSON, Data: data})
}

func (p *Producer) TrySendBinary(ctx context.Context, data []byte) error {
	return p.trySend(ctx, Frame{Kind: FrameBinary, Data: data})
}

func (p *Producer) TrySendJSON(ctx context.Context, data json.RawMessage) error {
	if !json.Valid(data) {
		return ErrInvalidJSON
	}
	return p.trySend(ctx, Frame{Kind: FrameJSON, Data: data})
}

func (p *Producer) trySend(ctx context.Context, frame Frame) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	frame.Data = append([]byte(nil), frame.Data...)
	c := p.channel
	c.mu.Lock()
	if c.closed || c.draining {
		c.mu.Unlock()
		return ErrClosed
	}
	if c.producer != p.generation {
		c.mu.Unlock()
		return ErrReplaced
	}
	if c.fullLocked(len(frame.Data)) {
		c.mu.Unlock()
		return ErrQueueFull
	}
	c.nextSeq++
	frame.Sequence = c.nextSeq
	c.queue = append(c.queue, frame)
	c.queuedBytes += len(frame.Data)
	c.signalLocked()
	c.mu.Unlock()
	return nil
}

func (p *Producer) send(ctx context.Context, frame Frame) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	frame.Data = append([]byte(nil), frame.Data...)
	return p.channel.sendProducer(ctx, frame, p.generation)
}

func (p *Producer) CloseGracefully() error {
	p.gracefulOnce.Do(func() {
		p.hub.mu.Lock()
		p.channel.mu.Lock()
		current := p.hub.channels[p.channelID] == p.channel && p.channel.producer == p.generation && !p.channel.closed
		if current {
			p.channel.draining = true
			if p.channel.pendingLocked() == 0 {
				delete(p.hub.channels, p.channelID)
				p.channel.closeLocked()
			} else {
				p.channel.drainTimer = time.AfterFunc(p.hub.options.DrainTimeout, func() { _ = p.Close() })
				p.channel.signalLocked()
			}
		}
		p.channel.mu.Unlock()
		p.hub.mu.Unlock()
	})
	return nil
}

func (p *Producer) Close() error {
	p.forceOnce.Do(func() {
		p.hub.mu.Lock()
		p.channel.mu.Lock()
		current := p.hub.channels[p.channelID] == p.channel && p.channel.producer == p.generation && !p.channel.closed
		if current {
			delete(p.hub.channels, p.channelID)
			p.channel.closeLocked()
		}
		p.channel.mu.Unlock()
		p.hub.mu.Unlock()
	})
	return nil
}

func (h *Hub) DiscardPending(channelID string) error {
	if channelID == "" {
		return ErrInvalidChannel
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ErrHubClosed
	}
	if ch := h.channels[channelID]; ch != nil {
		if ch.discardPending() {
			delete(h.channels, channelID)
		}
	}
	return nil
}

func (h *Hub) CloseChannel(channelID string) error {
	if channelID == "" {
		return ErrInvalidChannel
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHubClosed
	}
	ch := h.channels[channelID]
	delete(h.channels, channelID)
	h.mu.Unlock()
	if ch != nil {
		ch.close()
	}
	return nil
}

func (h *Hub) ChannelCloser(channelID string) (uint64, func()) {
	h.mu.Lock()
	ch := h.channels[channelID]
	h.mu.Unlock()
	var incarnation uint64
	if ch != nil {
		incarnation = ch.incarnation
	}
	return incarnation, h.channelCloser(channelID, ch)
}

func (h *Hub) channelCloser(channelID string, ch *channel) func() {
	return func() {
		h.mu.Lock()
		if ch == nil || h.channels[channelID] != ch {
			h.mu.Unlock()
			return
		}
		delete(h.channels, channelID)
		ch.close()
		h.mu.Unlock()
	}
}

func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	channels := h.channels
	h.channels = make(map[string]*channel)
	h.mu.Unlock()
	for _, ch := range channels {
		ch.close()
	}
	return nil
}

func (h *Hub) Stats() Stats {
	h.mu.Lock()
	channels := make([]*channel, 0, len(h.channels))
	for _, ch := range h.channels {
		channels = append(channels, ch)
	}
	h.mu.Unlock()
	var stats Stats
	for _, ch := range channels {
		isBound, frames, bytes := ch.stats()
		if isBound {
			stats.LiveChannels++
		} else if frames > 0 {
			stats.PendingChannels++
		}
		stats.QueuedFrames += frames
		stats.QueuedBytes += bytes
	}
	return stats
}

func (h *Hub) channel(channelID string) (*channel, error) {
	if channelID == "" {
		return nil, ErrInvalidChannel
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHubClosed
	}
	if ch := h.channels[channelID]; ch != nil {
		return ch, nil
	}
	ch := newChannel(channelID, h.options.QueueFrames, h.options.QueueBytes, h.options.OnBackpressure, h.options.OnDrain)
	h.nextIncarnation++
	ch.incarnation = h.nextIncarnation
	h.channels[channelID] = ch
	return ch, nil
}

func (h *Hub) detach(channelID string, ch *channel, generation uint64) bool {
	ch.mu.Lock()
	detached := ch.bound && ch.generation == generation
	if detached {
		ch.bound = false
		ch.receiverClosed = true
		ch.generation++
		ch.signalLocked()
	}
	ch.mu.Unlock()
	return detached
}

type Receiver struct {
	hub        *Hub
	channelID  string
	channel    *channel
	generation uint64
	closed     atomic.Bool
}

func (r *Receiver) Next(ctx context.Context) (Frame, error) {
	if r.closed.Load() {
		return Frame{}, ErrClosed
	}
	return r.channel.next(ctx, r.generation)
}

func (r *Receiver) Ack(sequence uint64) error {
	if drained := r.channel.ack(sequence); drained {
		r.hub.finalizeDrained(r.channelID, r.channel)
	}
	return nil
}

func (r *Receiver) Close() error {
	if !r.closed.CompareAndSwap(false, true) {
		return nil
	}
	if r.hub.detach(r.channelID, r.channel, r.generation) && r.hub.options.OnChannelClose != nil {
		r.hub.options.OnChannelClose(r.channelID, r.channel.incarnation, r.hub.channelCloser(r.channelID, r.channel))
	}
	return nil
}

func (h *Hub) finalizeDrained(channelID string, ch *channel) {
	h.mu.Lock()
	if h.channels[channelID] == ch {
		delete(h.channels, channelID)
	}
	h.mu.Unlock()
}

type channel struct {
	mu             sync.Mutex
	changed        chan struct{}
	id             string
	queue          []Frame
	head           int
	queuedBytes    int
	nextSeq        uint64
	inFlight       uint64
	incarnation    uint64
	generation     uint64
	producer       uint64
	bound          bool
	receiverClosed bool
	draining       bool
	drainTimer     *time.Timer
	closed         bool
	backpressured  bool
	maxFrames      int
	maxBytes       int
	onBackpressure func(string, int)
	onDrain        func(string, int)
}

func newChannel(id string, maxFrames, maxBytes int, onBackpressure func(string, int), onDrain func(string, int)) *channel {
	return &channel{changed: make(chan struct{}), id: id, maxFrames: maxFrames, maxBytes: maxBytes, onBackpressure: onBackpressure, onDrain: onDrain}
}

func (c *channel) send(ctx context.Context, frame Frame) error {
	return c.sendProducer(ctx, frame, 0)
}

func (c *channel) sendProducer(ctx context.Context, frame Frame, producer uint64) error {
	for {
		c.mu.Lock()
		if c.closed || c.draining {
			c.mu.Unlock()
			return ErrClosed
		}
		if producer != 0 && c.producer != producer {
			c.mu.Unlock()
			return ErrReplaced
		}
		if !c.fullLocked(len(frame.Data)) {
			c.nextSeq++
			frame.Sequence = c.nextSeq
			c.queue = append(c.queue, frame)
			c.queuedBytes += len(frame.Data)
			c.signalLocked()
			c.mu.Unlock()
			return nil
		}
		if !c.backpressured {
			c.backpressured = true
			if c.onBackpressure != nil {
				c.onBackpressure(c.id, c.queuedBytes)
			}
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (c *channel) next(ctx context.Context, generation uint64) (Frame, error) {
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return Frame{}, ErrClosed
		}
		if !c.bound || c.generation != generation {
			replaced := c.generation > generation && c.bound
			c.mu.Unlock()
			if replaced {
				return Frame{}, ErrReplaced
			}
			return Frame{}, ErrDetached
		}
		if c.head < len(c.queue) {
			frame := c.queue[c.head]
			c.inFlight = frame.Sequence
			c.mu.Unlock()
			return frame, nil
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return Frame{}, ctx.Err()
		case <-changed:
		}
	}
}

func (c *channel) ack(sequence uint64) bool {
	c.mu.Lock()
	if c.inFlight != sequence || c.head >= len(c.queue) || c.queue[c.head].Sequence != sequence {
		c.mu.Unlock()
		return false
	}
	frame := c.queue[c.head]
	c.queue[c.head] = Frame{}
	c.head++
	c.queuedBytes -= len(frame.Data)
	if c.head == len(c.queue) {
		c.queue = nil
		c.head = 0
	} else if c.head >= 64 && c.head*2 >= len(c.queue) {
		copy(c.queue, c.queue[c.head:])
		c.queue = c.queue[:len(c.queue)-c.head]
		c.head = 0
	}
	c.inFlight = 0
	drainCallback := c.onDrain
	queuedBytes := c.queuedBytes
	if c.backpressured && c.pendingLocked() <= c.maxFrames/4 && c.queuedBytes <= c.maxBytes/4 {
		c.backpressured = false
	} else {
		drainCallback = nil
	}
	if drainCallback != nil {
		drainCallback(c.id, queuedBytes)
	}
	drained := c.draining && c.pendingLocked() == 0
	if drained {
		c.closeLocked()
	} else {
		c.signalLocked()
	}
	c.mu.Unlock()
	return drained
}

func (c *channel) bind() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0
	}
	c.generation++
	c.bound = true
	c.receiverClosed = false
	c.signalLocked()
	return c.generation
}

func (c *channel) close() {
	c.mu.Lock()
	c.closeLocked()
	c.mu.Unlock()
}

func (c *channel) closeLocked() {
	if c.drainTimer != nil {
		c.drainTimer.Stop()
		c.drainTimer = nil
	}
	if !c.closed {
		c.closed = true
		c.bound = false
		c.generation++
		c.queue = nil
		c.head = 0
		c.queuedBytes = 0
		c.inFlight = 0
		if c.backpressured {
			c.backpressured = false
			if c.onDrain != nil {
				c.onDrain(c.id, 0)
			}
		}
		c.signalLocked()
	}
}

func (c *channel) discardPending() bool {
	c.mu.Lock()
	drainCallback := c.onDrain
	if !c.backpressured {
		drainCallback = nil
	}
	c.queue = nil
	c.head = 0
	c.queuedBytes = 0
	c.inFlight = 0
	c.backpressured = false
	if drainCallback != nil {
		drainCallback(c.id, 0)
	}
	finalized := c.draining
	if c.draining {
		c.closeLocked()
	} else {
		c.signalLocked()
	}
	c.mu.Unlock()
	return finalized
}

func (c *channel) stats() (bound bool, frames, bytes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bound, c.pendingLocked(), c.queuedBytes
}

func (c *channel) pendingLocked() int {
	return len(c.queue) - c.head
}

func (c *channel) fullLocked(incoming int) bool {
	count := c.pendingLocked()
	if count >= c.maxFrames {
		return true
	}
	return count > 0 && c.queuedBytes+incoming > c.maxBytes
}

func (c *channel) signalLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (f Frame) String() string {
	return fmt.Sprintf("frame%d(kind=%d,bytes=%d)", f.Sequence, f.Kind, len(f.Data))
}

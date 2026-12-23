package applog

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/Hello-CTF/NexTerm/internal/logmask"
)

type teeConfig struct {
	w       io.Writer
	masker  *logmask.Masker
	done    chan struct{}
	mu      sync.Mutex
	workers sync.WaitGroup
	closed  bool
}

func (c *teeConfig) addWorker() (<-chan struct{}, func(), bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return c.done, func() {}, false
	}
	c.workers.Add(1)
	var once sync.Once
	return c.done, func() { once.Do(c.workers.Done) }, true
}

func (c *teeConfig) stop() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.done)
	}
	c.mu.Unlock()
	c.workers.Wait()
}

type teeState struct{ cfg atomic.Pointer[teeConfig] }

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

type handlerOp struct {
	attrs []slog.Attr
	group string
}

// fanoutHandler writes to the primary handler according to its own level and, while a tee is attached, also
// to a Debug-level handler. Derived loggers created before the tee was attached still reach it because the
// tee handler is rebuilt lazily by replaying the recorded With/WithGroup operations.
type fanoutHandler struct {
	primary slog.Handler
	state   *teeState
	ops     []handlerOp

	mu       sync.Mutex
	cachedBy *teeConfig
	cached   slog.Handler
}

func newFanoutHandler(primary slog.Handler, state *teeState) *fanoutHandler {
	return &fanoutHandler{primary: primary, state: state}
}

func (h *fanoutHandler) debugWorker() (<-chan struct{}, func(), bool) {
	cfg := h.state.cfg.Load()
	if cfg == nil {
		return nil, func() {}, false
	}
	return cfg.addWorker()
}

func (h *fanoutHandler) tee() slog.Handler {
	cfg := h.state.cfg.Load()
	if cfg == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cachedBy == cfg {
		return h.cached
	}
	var next slog.Handler = slog.NewTextHandler(cfg.w, &slog.HandlerOptions{Level: slog.LevelDebug})
	if cfg.masker != nil {
		next = &maskHandler{next: next, masker: cfg.masker}
	}
	for _, op := range h.ops {
		if op.group != "" {
			next = next.WithGroup(op.group)
		} else {
			next = next.WithAttrs(op.attrs)
		}
	}
	h.cachedBy, h.cached = cfg, next
	return next
}

func (h *fanoutHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if h.primary.Enabled(ctx, level) {
		return true
	}
	return level >= slog.LevelDebug && h.state.cfg.Load() != nil
}

func (h *fanoutHandler) Handle(ctx context.Context, record slog.Record) error {
	var err error
	if h.primary.Enabled(ctx, record.Level) {
		err = h.primary.Handle(ctx, record.Clone())
	}
	if tee := h.tee(); tee != nil && tee.Enabled(ctx, record.Level) && debugRecordAllowed(record) {
		if teeErr := tee.Handle(ctx, record); err == nil {
			err = teeErr
		}
	}
	return err
}

func (h *fanoutHandler) derive(primary slog.Handler, op handlerOp) *fanoutHandler {
	ops := make([]handlerOp, len(h.ops), len(h.ops)+1)
	copy(ops, h.ops)
	return &fanoutHandler{primary: primary, state: h.state, ops: append(ops, op)}
}

func (h *fanoutHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.derive(h.primary.WithAttrs(attrs), handlerOp{attrs: attrs})
}

func (h *fanoutHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.derive(h.primary.WithGroup(name), handlerOp{group: name})
}

// debugRecordAllowed keeps request and response payloads out of the debug capture. Debug records that carry
// such attributes (for example a framework logging the arguments of every IPC call, which include typed
// keystrokes) are dropped; Info and above are never filtered.
func debugRecordAllowed(record slog.Record) bool {
	if record.Level > slog.LevelDebug {
		return true
	}
	allowed := true
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "args", "result", "data", "payload", "body":
			allowed = false
		}
		return allowed
	})
	return allowed
}

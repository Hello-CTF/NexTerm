package main

import (
	"context"
	"log/slog"
	"os"
	"sync"
)

// startupLog is the log of Wails, which starts before the log file in the data directory may be opened. It keeps the
// records until attach names the handler that takes them.
type startupLog struct {
	mu   sync.Mutex
	next slog.Handler
	held []func(slog.Handler)
}

func (l *startupLog) logger() *slog.Logger { return slog.New(startupLogHandler{log: l}) }

func (l *startupLog) attach(next slog.Handler) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next = next
	for _, replay := range l.held {
		replay(next)
	}
	l.held = nil
}

func (l *startupLog) handler() slog.Handler {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.next
}

// toStderr is the log of a start that fails before there is a log file.
func (l *startupLog) toStderr() *slog.Logger {
	handler := slog.NewTextHandler(os.Stderr, nil)
	l.attach(handler)
	return slog.New(handler)
}

type startupLogHandler struct {
	log    *startupLog
	derive []func(slog.Handler) slog.Handler
}

func (h startupLogHandler) derived(next slog.Handler) slog.Handler {
	for _, derive := range h.derive {
		next = derive(next)
	}
	return next
}

func (h startupLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if next := h.log.handler(); next != nil {
		return next.Enabled(ctx, level)
	}
	return level >= slog.LevelInfo
}

func (h startupLogHandler) Handle(ctx context.Context, record slog.Record) error {
	h.log.mu.Lock()
	next := h.log.next
	if next == nil {
		// Wails ends the process after an error it cannot recover from, so that one is not kept for later.
		if record.Level >= slog.LevelError {
			_ = slog.NewTextHandler(os.Stderr, nil).Handle(ctx, record)
		}
		record = record.Clone()
		h.log.held = append(h.log.held, func(next slog.Handler) {
			if next := h.derived(next); next.Enabled(ctx, record.Level) {
				_ = next.Handle(ctx, record)
			}
		})
	}
	h.log.mu.Unlock()
	if next == nil {
		return nil
	}
	return h.derived(next).Handle(ctx, record)
}

func (h startupLogHandler) with(derive func(slog.Handler) slog.Handler) slog.Handler {
	return startupLogHandler{log: h.log, derive: append(h.derive[:len(h.derive):len(h.derive)], derive)}
}

func (h startupLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return h.with(func(next slog.Handler) slog.Handler { return next.WithAttrs(attrs) })
}

func (h startupLogHandler) WithGroup(name string) slog.Handler {
	return h.with(func(next slog.Handler) slog.Handler { return next.WithGroup(name) })
}

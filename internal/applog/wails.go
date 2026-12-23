package applog

import (
	"context"
	"log/slog"
	"time"
)

// WailsLogger returns the logger handed to the Wails framework. Records at Info and above pass through. Its
// debug output carries the full arguments and results of every IPC call (including typed keystrokes), so it is
// never forwarded: while a debug capture is attached a short allow-list passes and everything else is dropped. The
// capture gets its call timeline from the IPC dispatcher, which serves every mode.
func (l *Logger) WailsLogger() *slog.Logger {
	if l == nil {
		return slog.Default()
	}
	active := func() bool { return l != nil && l.tee != nil && l.tee.cfg.Load() != nil }
	return slog.New(&wailsHandler{next: l.Logger.Handler(), active: active})
}

type wailsHandler struct {
	next   slog.Handler
	active func() bool
}

func (h *wailsHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if level >= slog.LevelInfo {
		return h.next.Enabled(ctx, level)
	}
	return h.active() && h.next.Enabled(ctx, level)
}

func (h *wailsHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Level >= slog.LevelInfo {
		return h.next.Handle(ctx, record)
	}
	switch record.Message {
	case "Asset Request:":
		return h.handleAsset(ctx, record)
	case "Registering bound method:", "Starting up service:",
		// A page that loads again loses all of its state, and Wails says so at debug level only.
		"reload called on WebviewWindow", "force reload called on WebviewWindow":
		return h.next.Handle(ctx, record)
	}
	return nil
}

func (h *wailsHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &wailsHandler{next: h.next.WithAttrs(attrs), active: h.active}
}

func (h *wailsHandler) WithGroup(name string) slog.Handler {
	return &wailsHandler{next: h.next.WithGroup(name), active: h.active}
}

func recordAttr(record slog.Record, key string) (slog.Value, bool) {
	var value slog.Value
	found := false
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			value, found = attr.Value.Resolve(), true
			return false
		}
		return true
	})
	return value, found
}

// handleAsset keeps only slow or failed asset-server requests; the rest is noise at about three lines per call.
func (h *wailsHandler) handleAsset(ctx context.Context, record slog.Record) error {
	keep := false
	path, _ := recordAttr(record, "path")
	if code, ok := recordAttr(record, "code"); ok && code.Kind() == slog.KindInt64 && code.Int64() >= 400 {
		keep = true
	}
	// A poll waits for data on purpose, and runtime calls are timed by the dispatcher.
	waits := path.Kind() == slog.KindString && (path.String() == "/wails/stream/poll" || path.String() == "/wails/runtime")
	if duration, ok := recordAttr(record, "duration"); ok && !waits && duration.Kind() == slog.KindDuration && duration.Duration() >= 50*time.Millisecond {
		keep = true
	}
	if !keep {
		return nil
	}
	return h.next.Handle(ctx, record)
}

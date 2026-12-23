package applog

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Hello-CTF/NexTerm/internal/logmask"
)

// maskHandler masks private values on the way to a debug tee. The ordinary log never passes through it.
type maskHandler struct {
	next   slog.Handler
	masker *logmask.Masker
}

func (h *maskHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *maskHandler) Handle(ctx context.Context, record slog.Record) error {
	return h.next.Handle(ctx, h.record(record))
}

// record never lets a failure in here reach the caller, nor an unmasked value the recording.
func (h *maskHandler) record(record slog.Record) (out slog.Record) {
	defer func() {
		if recover() != nil {
			out = slog.NewRecord(record.Time, record.Level, logmask.Failed, record.PC)
		}
	}()
	mask := h.masker.Message
	if fromLogPackage(record) {
		mask = h.masker.Text
	}
	out = slog.NewRecord(record.Time, record.Level, mask(record.Message), record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		out.AddAttrs(h.attr(attr))
		return true
	})
	return out
}

// fromLogPackage tells free text, which libraries write with the log package, from the fixed messages of a structured
// logger. slog passes the former on without the place of the call, and so does LibraryLog.
func fromLogPackage(record slog.Record) bool { return record.PC == 0 }

func (h *maskHandler) attr(attr slog.Attr) (out slog.Attr) {
	defer func() {
		if recover() != nil {
			out = slog.String(attr.Key, logmask.Failed)
		}
	}()
	value := attr.Value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		return slog.String(attr.Key, h.masker.Attr(attr.Key, value.String()))
	case slog.KindAny:
		return slog.String(attr.Key, h.masker.Attr(attr.Key, fmt.Sprint(value.Any())))
	case slog.KindGroup:
		return slog.Attr{Key: attr.Key, Value: slog.GroupValue(h.attrs(value.Group())...)}
	}
	return slog.Attr{Key: attr.Key, Value: value}
}

func (h *maskHandler) attrs(attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		out[i] = h.attr(attr)
	}
	return out
}

func (h *maskHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &maskHandler{next: h.next.WithAttrs(h.attrs(attrs)), masker: h.masker}
}

func (h *maskHandler) WithGroup(name string) slog.Handler {
	return &maskHandler{next: h.next.WithGroup(name), masker: h.masker}
}

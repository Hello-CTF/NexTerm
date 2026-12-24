package applog

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func BenchmarkRedactingHandler(b *testing.B) {
	long := strings.Repeat("2026-12-24 07:00:00 GET /api/items/7f3c9a?page=2 200 12ms from worker-3; ", 60)
	for _, bench := range []struct {
		name, message string
		attrs         []slog.Attr
	}{
		{"plain", "terminal session opened", []slog.Attr{slog.String("carrier", "ssh"), slog.Int("rows", 40)}},
		{"typical", "dial tcp 192.0.2.10:22: connect: connection refused", []slog.Attr{
			slog.String("asset", "01J9ZK3V7M8Q2W4X6Y8Z0A1B2C"), slog.String("path", "/var/lib/nexterm/sessions/output.raw"),
			slog.String("url", "https://nexterm.example.com/sync/v2/pull")}},
		{"long", long, nil},
	} {
		b.Run(bench.name, func(b *testing.B) {
			logger := slog.New(NewRedactingHandler(slog.NewTextHandler(io.Discard, nil)))
			b.ReportAllocs()
			for b.Loop() {
				logger.LogAttrs(context.Background(), slog.LevelInfo, bench.message, bench.attrs...)
			}
		})
	}
}

package applog

import (
	"context"
	"log"
	"log/slog"
	"strings"
	"time"
)

// LibraryLog returns a logger to hand to a library, such as http.Server.ErrorLog. Unlike slog.NewLogLogger it leaves
// out the place of the call, which marks the text as foreign: a recording then masks every known name in it.
func LibraryLog(logger *slog.Logger, level slog.Level) *log.Logger {
	return log.New(libraryWriter{handler: logger.Handler(), level: level}, "", 0)
}

type libraryWriter struct {
	handler slog.Handler
	level   slog.Level
}

func (w libraryWriter) Write(text []byte) (int, error) {
	ctx := context.Background()
	if !w.handler.Enabled(ctx, w.level) {
		return len(text), nil
	}
	return len(text), w.handler.Handle(ctx, slog.NewRecord(time.Now(), w.level, strings.TrimSuffix(string(text), "\n"), 0))
}

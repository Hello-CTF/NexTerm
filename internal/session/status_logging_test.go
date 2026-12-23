package session

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEveryStatusChangeIsLoggedForADebugRecording(t *testing.T) {
	out := &lockedBuffer{}
	manager := NewManager(Config{
		Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(),
		Logger: slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	t.Cleanup(func() { _ = manager.Close() })
	manager.emit(t.Context(), TopicSessionStatus, StatusEvent{SessionID: "s1", Status: StatusReconnecting, Attempt: 2, ErrorCode: "io", Error: "connection lost"})
	line := out.String()
	for _, want := range []string{"level=DEBUG", `msg="session status"`, "session=s1", "status=" + string(StatusReconnecting), "attempt=2", "err_code=io", `error="connection lost"`} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in %q", want, line)
		}
	}
}

func TestAQuietTerminalIsNotLogged(t *testing.T) {
	previous := pumpThroughputEvery
	pumpThroughputEvery = time.Millisecond
	t.Cleanup(func() { pumpThroughputEvery = previous })
	out := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var bytes, chunks atomic.Int64
	bytes.Store(10)
	chunks.Store(1)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	logPumpThroughput(ctx, logger, nil, "s1", "t1", &bytes, &chunks)
	if got := strings.Count(out.String(), "tab output throughput"); got != 1 {
		t.Fatalf("%d lines for one burst of output: %s", got, out.String())
	}
}

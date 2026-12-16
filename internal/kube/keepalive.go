package kube

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// keepaliveInterval is how often an open stream is pinged. Load balancers and proxies in front of an API server
// often drop a connection that has carried nothing for a minute or more; a ping keeps an idle stream alive and
// finds one that has gone away. Tests shorten it.
var keepaliveInterval atomic.Int64

// keepaliveTimeout is how long a ping waits for its pong.
var keepaliveTimeout atomic.Int64

func init() {
	keepaliveInterval.Store(int64(30 * time.Second))
	keepaliveTimeout.Store(int64(30 * time.Second))
}

// liveness tracks a stream's reader: a pong is only processed while the connection is being read, so a stream
// whose reader is held up by a slow consumer is not pinged, and is not judged by a ping that went unanswered.
type liveness struct {
	reading atomic.Bool
	frames  atomic.Uint64
}

// read wraps one read of the connection.
func (l *liveness) read(ctx context.Context, conn *websocket.Conn) (websocket.MessageType, []byte, error) {
	l.reading.Store(true)
	kind, frame, err := conn.Read(ctx)
	l.reading.Store(false)
	l.frames.Add(1)
	return kind, frame, err
}

// keepAlive pings conn while its reader waits for data, until ctx ends. When a ping gets no pong in time, nothing else arrived meanwhile and the reader is still waiting, the connection is gone: fail is
// called once and the caller closes the connection.
func keepAlive(ctx context.Context, conn *websocket.Conn, live *liveness, fail func(error)) {
	interval, timeout := time.Duration(keepaliveInterval.Load()), time.Duration(keepaliveTimeout.Load())
	if interval <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if !live.reading.Load() {
				continue
			}
			frames := live.frames.Load()
			pingCtx, cancel := context.WithTimeout(ctx, timeout)
			err := conn.Ping(pingCtx)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err != nil && live.reading.Load() && live.frames.Load() == frames {
				fail(err)
				return
			}
		}
	}()
}

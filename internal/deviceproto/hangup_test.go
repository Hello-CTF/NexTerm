package deviceproto

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// silentStream is a yamux stream whose peer takes the request, sends reply frames and then never answers or closes.
func silentStream(t *testing.T, reply ...FrameType) net.Conn {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	config := yamux.DefaultConfig()
	config.LogOutput = io.Discard
	client, err := yamux.Client(clientSide, config)
	if err != nil {
		t.Fatal(err)
	}
	server, err := yamux.Server(serverSide, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	go func() {
		stream, err := server.AcceptStream()
		if err != nil {
			return
		}
		if _, _, err := ReadFrame(stream); err != nil {
			return
		}
		for _, kind := range reply {
			_ = WriteFrame(stream, kind, nil)
		}
	}()
	stream, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func returnsSoon(t *testing.T, what string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s still waits for a peer that never answers", what)
	}
}

func TestCancelFreesARequestOnAMultiplexedStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	client := NewClient(silentStream(t))
	returnsSoon(t, "List", func() {
		if _, err := client.List(ctx, "/x"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("List = %v, want the context's end", err)
		}
	})
}

func TestWatchCloseReturnsWhenThePeerDoesNot(t *testing.T) {
	client := NewClient(silentStream(t, FrameOK))
	ended := make(chan error, 1)
	watch, err := client.Watch(t.Context(), nil, func(base.WatchEvent) {}, func(err error) { ended <- err })
	if err != nil {
		t.Fatal(err)
	}
	returnsSoon(t, "WatchStream.Close", func() { _ = watch.Close() })
	if err := <-ended; err != nil {
		t.Fatalf("a closed watch reported %v", err)
	}
}

func TestTimeoutCrossesTheWire(t *testing.T) {
	err := CodedError(ErrorCode(&base.NoAnswerError{Wait: time.Second}), "slow")
	var noAnswer *base.NoAnswerError
	if !errors.As(err, &noAnswer) || UnsupportedRequest(err) {
		t.Fatalf("CodedError = %v, want a NoAnswerError", err)
	}
}

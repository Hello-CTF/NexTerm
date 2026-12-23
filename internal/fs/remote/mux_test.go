package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

type exitedChannel struct {
	net.Conn
	stderr string
}

func (c exitedChannel) Stderr() io.Reader { return strings.NewReader(c.stderr) }

// A host helper that predates the file channel exits with a usage error; the
// mux reports what it printed.
func TestMuxReportsAChannelThatExitedBeforeThePreamble(t *testing.T) {
	mux := NewMux(func(context.Context) (net.Conn, error) {
		local, remote := net.Pipe()
		_ = remote.Close()
		return exitedChannel{Conn: local, stderr: "supervisor-helper: unknown option --files\n"}, nil
	})
	defer mux.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := mux.Open(ctx)
	if err == nil || !strings.Contains(err.Error(), "unknown option --files") {
		t.Fatalf("open = %v, want the helper's usage error", err)
	}
	if mux.Ready() {
		t.Fatal("mux reports ready after a failed channel")
	}
}

// The server ends, cancelling its operations, once the client closes the channel.
func TestServeStdioEndsWhenTheClientCloses(t *testing.T) {
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	served := make(chan error, 1)
	go func() { served <- ServeStdio(context.Background(), serverIn, serverOut) }()
	mux := NewMux(func(context.Context) (net.Conn, error) {
		return pipeConn{Reader: clientIn, Writer: clientOut, closers: []io.Closer{clientIn, clientOut}}, nil
	})
	files := NewFileSystem(Options{Dial: mux.Open})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	if _, err := files.List(ctx, dir); err != nil {
		t.Fatal(err)
	}
	watchDone := make(chan error, 1)
	handle, err := files.Watch(ctx, func(base.WatchEvent) {}, func(err error) { watchDone <- err })
	if err != nil {
		t.Fatal(err)
	}
	if err := handle.Set([]string{dir}); err != nil {
		t.Fatal(err)
	}
	_ = mux.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("server kept running after the client closed the channel")
	}
	select {
	case err := <-watchDone:
		if err == nil {
			t.Fatal("a watch cut off by the closed channel reported a clean end")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watch did not end with its channel")
	}
}

type pipeConn struct {
	io.Reader
	io.Writer
	closers []io.Closer
}

func (c pipeConn) Close() error {
	for _, closer := range c.closers {
		_ = closer.Close()
	}
	return nil
}
func (pipeConn) LocalAddr() net.Addr              { return &net.UnixAddr{} }
func (pipeConn) RemoteAddr() net.Addr             { return &net.UnixAddr{} }
func (pipeConn) SetDeadline(time.Time) error      { return nil }
func (pipeConn) SetReadDeadline(time.Time) error  { return nil }
func (pipeConn) SetWriteDeadline(time.Time) error { return nil }

func TestMuxKeepsConnectingForTheNextOperation(t *testing.T) {
	var dials atomic.Int32
	release := make(chan struct{})
	mux := NewMux(func(ctx context.Context) (net.Conn, error) {
		dials.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		client, server := net.Pipe()
		go func() { _ = ServeMux(context.Background(), server) }()
		return client, nil
	})
	defer mux.Close()
	impatient, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := mux.Open(impatient); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Open = %v, want the caller's deadline", err)
	}
	close(release)
	stream, err := mux.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Close()
	if dials.Load() != 1 {
		t.Fatalf("dialed %d times, want the first attempt to go on", dials.Load())
	}
}

func TestMuxCloseEndsAnAttemptToConnect(t *testing.T) {
	dialing, ended := make(chan struct{}), make(chan struct{})
	mux := NewMux(func(ctx context.Context) (net.Conn, error) {
		close(dialing)
		<-ctx.Done()
		close(ended)
		return nil, ctx.Err()
	})
	opened := make(chan error, 1)
	go func() {
		_, err := mux.Open(t.Context())
		opened <- err
	}()
	<-dialing
	_ = mux.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the attempt goes on after Close")
	}
	if err := <-opened; !errors.Is(err, errMuxClosed) {
		t.Fatalf("Open = %v, want the closed channel", err)
	}
}

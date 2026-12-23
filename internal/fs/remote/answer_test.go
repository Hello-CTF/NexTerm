package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/Hello-CTF/NexTerm/internal/deviceproto"
	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// muxFileSystem serves each operation stream with serve, over the multiplexed channel devices and helpers use.
func muxFileSystem(t *testing.T, serve func(net.Conn)) *FileSystem {
	t.Helper()
	client, serverSide := net.Pipe()
	go func() {
		if _, err := io.WriteString(serverSide, Preamble); err != nil {
			return
		}
		session, err := yamux.Server(serverSide, muxConfig())
		if err != nil {
			return
		}
		for {
			stream, err := session.AcceptStream()
			if err != nil {
				return
			}
			go serve(stream)
		}
	}()
	mux := NewMux(func(context.Context) (net.Conn, error) { return client, nil })
	t.Cleanup(func() { _ = mux.Close() })
	return NewFileSystem(Options{Dial: mux.Open})
}

func within(t *testing.T, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the request still waits for a host that never answers")
		return nil
	}
}

func TestLookupsGiveUpOnASilentHost(t *testing.T) {
	closed := make(chan error, 8)
	files := muxFileSystem(t, func(conn net.Conn) {
		if _, _, err := deviceproto.ReadFrame(conn); err != nil {
			closed <- nil
			return
		}
		// The host took the request and never answers; the client has to close the stream.
		_, err := conn.Read(make([]byte, 1))
		closed <- err
	})
	files.answerTimeout, files.firstChunkTimeout = 50*time.Millisecond, 50*time.Millisecond
	for name, request := range map[string]func() error{
		"list":  func() error { _, err := files.List(t.Context(), "/x"); return err },
		"roots": func() error { _, err := files.Roots(t.Context()); return err },
		"size":  func() error { _, err := files.Size(t.Context(), "/x"); return err },
		"mode":  func() error { _, err := files.FileMode(t.Context(), "/x"); return err },
	} {
		err := within(t, request)
		var noAnswer *base.NoAnswerError
		if !errors.As(err, &noAnswer) || noAnswer.Change {
			t.Fatalf("%s = %v, want a NoAnswerError for a lookup", name, err)
		}
		if err := within(t, func() error { return <-closed }); !errors.Is(err, io.EOF) {
			t.Fatalf("%s left its stream open: read = %v", name, err)
		}
	}
}

func TestLookupGivesUpOnADialThatNeverReturns(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	files := NewFileSystem(Options{Dial: func(context.Context) (net.Conn, error) {
		<-release
		return nil, net.ErrClosed
	}})
	files.connectTimeout = 50 * time.Millisecond
	err := within(t, func() error { _, err := files.List(t.Context(), "/x"); return err })
	var noAnswer *base.NoAnswerError
	if !errors.As(err, &noAnswer) {
		t.Fatalf("List = %v, want a NoAnswerError", err)
	}
}

// The client only counts on signs of progress from a server that showed it sends them.
func TestServerSignalsAtOnceThatItListsWithProgress(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	defer client.Close()
	go func() { _ = NewServer().ServeConn(t.Context(), server) }()
	if err := deviceproto.WriteMessage(client, deviceproto.FrameList, deviceproto.PathMsg{Path: dir}); err != nil {
		t.Fatal(err)
	}
	kind, payload, err := deviceproto.ReadFrame(client)
	var first deviceproto.ListChunk
	if err != nil || kind != deviceproto.FrameListed || deviceproto.UnmarshalPayload(payload, &first) != nil || len(first.Entries) != 0 {
		t.Fatalf("first answer = frame %d, %s, %v; want an empty chunk", kind, payload, err)
	}
	for names := 0; ; {
		kind, payload, err := deviceproto.ReadFrame(client)
		if err != nil {
			t.Fatal(err)
		}
		if kind == deviceproto.FrameEnd {
			if names != 1 {
				t.Fatalf("listed %d entries, want 1", names)
			}
			return
		}
		var chunk deviceproto.ListChunk
		if err := deviceproto.UnmarshalPayload(payload, &chunk); err != nil {
			t.Fatal(err)
		}
		names += len(chunk.Entries)
	}
}

// Another listing of the same directory is slow but advances; the one waiting for it must not look like a dead host.
func TestListingOverTheWireOutlastsTheReadItWaitsFor(t *testing.T) {
	interval := listSignInterval
	listSignInterval = 50 * time.Millisecond
	t.Cleanup(func() { listSignInterval = interval })
	dir := t.TempDir()
	for index := range 20 {
		if err := os.WriteFile(filepath.Join(dir, string(rune('a'+index))), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := muxFileSystem(t, func(conn net.Conn) { _ = NewServer().ServeConn(t.Context(), conn) })
	files.answerTimeout = 700 * time.Millisecond
	started, slow := make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		_, err := fslocal.New().ListProgress(t.Context(), dir, func() {
			once.Do(func() { close(started) })
			time.Sleep(100 * time.Millisecond)
		})
		slow <- err
	}()
	<-started
	if entries, err := files.List(t.Context(), dir); err != nil || len(entries) != 20 {
		t.Fatalf("List = %d entries, %v", len(entries), err)
	}
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
}

// A server that predates the signs of progress stays silent until it has read the whole directory.
func TestListingWaitsLongerForAServerThatShowsNoProgress(t *testing.T) {
	files := muxFileSystem(t, func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		if _, _, err := deviceproto.ReadFrame(conn); err != nil {
			return
		}
		time.Sleep(400 * time.Millisecond)
		_ = deviceproto.WriteMessage(conn, deviceproto.FrameListed, deviceproto.ListChunk{Entries: []base.FileEntry{{Name: "a"}}})
		_ = deviceproto.WriteFrame(conn, deviceproto.FrameEnd, nil)
	})
	files.answerTimeout = 100 * time.Millisecond
	if entries, err := files.List(t.Context(), "/x"); err != nil || len(entries) != 1 {
		t.Fatalf("List = %d entries, %v; want the one entry", len(entries), err)
	}
}

func TestLookupLeavesConnectingToItsOwnLimits(t *testing.T) {
	mux := NewMux(func(ctx context.Context) (net.Conn, error) {
		select {
		case <-time.After(400 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		client, server := net.Pipe()
		go func() { _ = ServeMux(context.Background(), server) }()
		return client, nil
	})
	defer mux.Close()
	files := NewFileSystem(Options{Dial: mux.Open})
	files.answerTimeout = 200 * time.Millisecond
	if _, err := files.Roots(t.Context()); err != nil {
		t.Fatalf("Roots over a slow connection = %v", err)
	}
}

// An empty chunk is the sign of a listing that still advances; it adds no entries.
func TestLongListingThatKeepsArrivingIsNotCutOff(t *testing.T) {
	const limit = 900 * time.Millisecond
	files := muxFileSystem(t, func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		if _, _, err := deviceproto.ReadFrame(conn); err != nil {
			return
		}
		for index := range 5 {
			time.Sleep(limit / 3)
			chunk := deviceproto.ListChunk{Entries: []base.FileEntry{}}
			if index == 4 {
				chunk.Entries = append(chunk.Entries, base.FileEntry{Name: "a"})
			}
			if err := deviceproto.WriteMessage(conn, deviceproto.FrameListed, chunk); err != nil {
				return
			}
		}
		_ = deviceproto.WriteFrame(conn, deviceproto.FrameEnd, nil)
	})
	files.answerTimeout = limit
	entries, err := files.List(t.Context(), "/x")
	if err != nil || len(entries) != 1 {
		t.Fatalf("List = %d entries, %v; want the one entry", len(entries), err)
	}
}

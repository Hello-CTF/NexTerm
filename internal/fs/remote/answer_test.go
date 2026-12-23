package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/Hello-CTF/NexTerm/internal/deviceproto"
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
	files.answerTimeout = 50 * time.Millisecond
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
	files.answerTimeout = 50 * time.Millisecond
	err := within(t, func() error { _, err := files.List(t.Context(), "/x"); return err })
	var noAnswer *base.NoAnswerError
	if !errors.As(err, &noAnswer) {
		t.Fatalf("List = %v, want a NoAnswerError", err)
	}
}

func TestServerSignalsAListingThatAdvances(t *testing.T) {
	interval := listSignInterval
	listSignInterval = 0
	t.Cleanup(func() { listSignInterval = interval })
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

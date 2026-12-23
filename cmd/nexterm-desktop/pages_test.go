package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/remotedesktop"
)

const (
	firstEpoch  = "aaaaaaaaaaaaaaaa"
	secondEpoch = "bbbbbbbbbbbbbbbb"
	thirdEpoch  = "cccccccccccccccc"
)

func openPageStream(t *testing.T, factory *desktopStreamFactory, epoch, name string) *desktopStream {
	t.Helper()
	stream, err := factory.OpenJSON(t.Context(), ipc.ChannelRef{ID: "page-" + epoch + "-client-" + name})
	if err != nil {
		t.Fatal(err)
	}
	return stream.(*desktopStream)
}

func TestPageStartEndsTheStreamsOfThePreviousPage(t *testing.T) {
	window := &recordingStreamWindow{}
	factory := newDesktopStreamFactory()
	defer factory.Close()
	factory.SetWindow(window)

	if start := factory.startPage(1, firstEpoch); !start.started || start.previous != "" {
		t.Fatalf("first page = %+v", start)
	}
	old := openPageStream(t, factory, firstEpoch, "c1")
	told := make(chan struct{}, 2)
	old.OnPageReplaced(func() { told <- struct{}{} })
	withdrawn := old.OnPageReplaced(func() { t.Error("a withdrawn callback ran") })
	withdrawn()

	if start := factory.startPage(1, secondEpoch); !start.started || start.previous != firstEpoch || start.streams != 1 {
		t.Fatalf("second page = %+v", start)
	}
	if len(told) != 1 {
		t.Fatalf("page replacement reported %d times before startPage returned, want once", len(told))
	}
	current := openPageStream(t, factory, secondEpoch, "c1")
	if err := old.SendJSON(t.Context(), json.RawMessage(`{"old":true}`)); !errors.Is(err, ipc.ErrPageReplaced) {
		t.Fatalf("send to the replaced page = %v, want ErrPageReplaced", err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := current.SendJSON(t.Context(), json.RawMessage(`{"new":true}`)); err != nil {
		t.Fatal(err)
	}
	if events := window.snapshot(); len(events) != 1 || !strings.Contains(events[0].Name, secondEpoch) {
		t.Fatalf("events = %+v, want only the new page's", events)
	}
	if !returnsWithin(time.Second, func() { <-old.dispatchExited }) {
		t.Fatal("the dispatcher of the replaced page still runs")
	}
}

func TestPageStartRefusesALateOpenOfThePreviousPage(t *testing.T) {
	factory := newDesktopStreamFactory()
	defer factory.Close()
	factory.SetWindow(&recordingStreamWindow{})
	factory.startPage(1, firstEpoch)
	factory.startPage(1, secondEpoch)
	if _, err := factory.OpenBinary(t.Context(), ipc.ChannelRef{ID: "page-" + firstEpoch + "-client-c9"}); !errors.Is(err, ipc.ErrPageReplaced) {
		t.Fatalf("late open = %v, want ErrPageReplaced", err)
	}
	openPageStream(t, factory, secondEpoch, "c1")
	if _, err := factory.OpenBinary(t.Context(), ipc.ChannelRef{ID: "no-page"}); err != nil {
		t.Fatalf("a channel of no page = %v", err)
	}
}

func TestRepeatedAndLatePageStartsChangeNothing(t *testing.T) {
	factory := newDesktopStreamFactory()
	defer factory.Close()
	factory.SetWindow(&recordingStreamWindow{})
	factory.startPage(1, firstEpoch)
	factory.startPage(1, secondEpoch)
	current := openPageStream(t, factory, secondEpoch, "c1")
	for _, epoch := range []string{secondEpoch, firstEpoch} {
		if start := factory.startPage(1, epoch); start.started {
			t.Fatalf("start of %s again = %+v, want ignored", epoch, start)
		}
	}
	if current.PageReplaced() {
		t.Fatal("a repeated or late page start ended the current page")
	}
}

func TestPageStartLeavesOtherWindowsAlone(t *testing.T) {
	factory := newDesktopStreamFactory()
	defer factory.Close()
	factory.SetWindow(&recordingStreamWindow{})
	factory.startPage(1, firstEpoch)
	factory.startPage(2, secondEpoch)
	other := openPageStream(t, factory, secondEpoch, "c1")
	factory.startPage(1, thirdEpoch)
	if other.PageReplaced() {
		t.Fatal("a reload of one window ended the streams of another")
	}
}

func TestOnPageReplacedAfterTheReplacementRunsAtOnce(t *testing.T) {
	factory := newDesktopStreamFactory()
	defer factory.Close()
	factory.SetWindow(&recordingStreamWindow{})
	factory.startPage(1, firstEpoch)
	old := openPageStream(t, factory, firstEpoch, "c1")
	factory.startPage(1, secondEpoch)
	ran := false
	old.OnPageReplaced(func() { ran = true })
	if !ran {
		t.Fatal("a stream that was still being set up at the replacement was never told")
	}
}

type blockingRemoteDesktop struct{ serving chan struct{} }

func (s *blockingRemoteDesktop) Serve(_ context.Context, conn remotedesktop.FrameConn, _ remotedesktop.Identity, _ string) error {
	close(s.serving)
	_, err := conn.ReadFrame()
	return err
}

func TestStartPageClosesRemoteDesktopsOfThePreviousPageAndLogsTheReason(t *testing.T) {
	var log bytes.Buffer
	factory := newDesktopStreamFactory()
	defer factory.Close()
	factory.SetWindow(&recordingStreamWindow{})
	service := &Service{streams: factory, logger: slog.New(slog.NewJSONHandler(&log, nil))}
	if err := service.StartPage(t.Context(), firstEpoch, ""); err != nil {
		t.Fatal(err)
	}
	serve := func(window uint) (*fakeStreamConn, chan struct{}) {
		conn, server, ended := newFakeStreamConn(1), &blockingRemoteDesktop{serving: make(chan struct{})}, make(chan struct{})
		t.Cleanup(func() { _ = conn.Close(); <-ended })
		go func() {
			defer close(ended)
			serveRemoteDesktopStream(server, conn, window, &service.relays)
		}()
		<-server.serving
		return conn, ended
	}
	// The test context carries no window, which counts as window 0.
	_, ended := serve(0)
	other, _ := serve(7)
	if err := service.StartPage(t.Context(), firstEpoch, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
		t.Fatal("a repeated page start closed the page's own remote desktop")
	default:
	}
	if err := service.StartPage(t.Context(), secondEpoch, "language"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the remote desktop of the previous page still runs")
	}
	if other.ctx.Err() != nil {
		t.Fatal("the remote desktop of another window was closed")
	}
	if err := service.StartPage(t.Context(), thirdEpoch, "free text"); err != nil {
		t.Fatal(err)
	}
	if err := service.StartPage(t.Context(), "bad epoch", ""); err == nil {
		t.Fatal("an invalid epoch was accepted")
	}

	var reasons []string
	for line := range strings.Lines(log.String()) {
		var entry struct {
			Msg, Epoch, Reason     string
			ReplacedRemoteDesktops int
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Epoch == secondEpoch && entry.ReplacedRemoteDesktops != 1 {
			t.Fatalf("log entry = %+v, want one replaced remote desktop", entry)
		}
		reasons = append(reasons, entry.Reason)
	}
	if got, want := strings.Join(reasons, "|"), "first page|language|not started by the interface"; got != want {
		t.Fatalf("logged reasons = %q, want %q", got, want)
	}
}

func TestPageRelaysCloseStreamsWithoutAWindow(t *testing.T) {
	var relays pageRelays
	own, unnamed, other := newFakeStreamConn(1), newFakeStreamConn(1), newFakeStreamConn(1)
	defer other.Close()
	relays.add(1, own)
	relays.add(0, unnamed)
	relays.add(2, other)
	if got := relays.closeWindow(1); got != 2 || own.ctx.Err() == nil || unnamed.ctx.Err() == nil || other.ctx.Err() != nil {
		t.Fatalf("closed %d streams, want the window's own and the unnamed one", got)
	}
}

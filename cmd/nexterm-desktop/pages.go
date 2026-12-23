package main

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// Every load of the app page has its own epoch (src/ipc/pageEpoch.ts): the page starts its channel ids with it and
// announces it before it opens the first channel. A reload does not close the channels of the previous load, so the
// announcement of the next one ends them.

const (
	channelPagePrefix = "page-"
	// An epoch is the load time of the page in microseconds, in base 36 at this width, and a random part.
	pageGenerationWidth = 11
	// replacedPageWait bounds how long the new page waits for the streams of the previous one to end.
	replacedPageWait = 2 * time.Second
)

var pageEpochPattern = regexp.MustCompile(`^[0-9a-z]{19}$`)

// channelPageEpoch returns the page epoch at the start of a channel id, or "" for a channel of no page.
func channelPageEpoch(channelID string) string {
	rest, ok := strings.CutPrefix(channelID, channelPagePrefix)
	if !ok {
		return ""
	}
	epoch, _, _ := strings.Cut(rest, "-")
	return epoch
}

// pageGeneration returns the part of an epoch that grows with each load of the page in a window; two of them compare
// as text.
func pageGeneration(epoch string) string {
	return epoch[:min(len(epoch), pageGenerationWidth)]
}

func pageLoadTime(epoch string) time.Time {
	micros, err := strconv.ParseInt(pageGeneration(epoch), 36, 64)
	if err != nil {
		return time.Now()
	}
	return time.UnixMicro(micros)
}

type pageStart struct {
	started  bool
	previous string
	streams  int
}

// notePage remembers the window a channel's page belongs to, so the next page ends it even when its own announcement
// failed.
func (f *desktopStreamFactory) notePage(window uint, channelID string) {
	epoch := channelPageEpoch(channelID)
	if epoch == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, known := f.epochs[epoch]; !known && !f.replaced[epoch] {
		f.epochs[epoch] = window
	}
}

// startPage makes epoch the page of a window and ends the streams of the window's older pages. It ignores the same
// epoch again, one that was replaced, and one older than the current page: that announcement was delayed, or the clock
// stepped back, and then the page works without an epoch, as pages did before there was one.
func (f *desktopStreamFactory) startPage(window uint, epoch string) pageStart {
	f.mu.Lock()
	previous := f.pages[window]
	if previous == epoch || f.replaced[epoch] || pageGeneration(epoch) < pageGeneration(previous) {
		f.mu.Unlock()
		return pageStart{}
	}
	older := func(other string) bool {
		owner, known := f.epochs[other]
		return other != "" && other != epoch && (!known || owner == window) &&
			(other == previous || pageGeneration(other) < pageGeneration(epoch))
	}
	var streams []*desktopStream
	for _, stream := range f.channels {
		if older(stream.epoch) {
			streams = append(streams, stream)
		}
	}
	for other := range f.epochs {
		if older(other) {
			f.replaced[other] = true
			delete(f.epochs, other)
		}
	}
	for _, stream := range streams {
		f.replaced[stream.epoch] = true
	}
	f.pages[window] = epoch
	f.epochs[epoch] = window
	f.mu.Unlock()

	var ending sync.WaitGroup
	for _, stream := range streams {
		for _, fn := range stream.replacePage() {
			ending.Go(fn)
		}
	}
	ended := make(chan struct{})
	go func() {
		ending.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(replacedPageWait):
	}
	return pageStart{started: true, previous: previous, streams: len(streams)}
}

func (s *desktopStream) replacePage() []func() {
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	s.pageReplaced.Store(true)
	fns := make([]func(), 0, len(s.onReplaced))
	for _, fn := range s.onReplaced {
		fns = append(fns, fn)
	}
	s.onReplaced = nil
	return fns
}

func (s *desktopStream) PageReplaced() bool { return s.pageReplaced.Load() }

func (s *desktopStream) OnPageReplaced(fn func()) func() {
	s.pageMu.Lock()
	if s.pageReplaced.Load() {
		s.pageMu.Unlock()
		fn()
		return func() {}
	}
	defer s.pageMu.Unlock()
	if s.onReplaced == nil {
		s.onReplaced = make(map[int]func())
	}
	id := s.nextReplaced
	s.nextReplaced++
	s.onReplaced[id] = fn
	return func() {
		s.pageMu.Lock()
		delete(s.onReplaced, id)
		s.pageMu.Unlock()
	}
}

// pageRelays holds the open remote desktop streams of each window. They carry no page epoch, so the time they opened
// tells whose they are: a page can open streams before its delayed announcement arrives.
type pageRelays struct {
	mu    sync.Mutex
	conns map[wailsStreamConn]pageRelay
}

type pageRelay struct {
	window uint
	opened time.Time
}

func (r *pageRelays) add(window uint, conn wailsStreamConn) (remove func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conns == nil {
		r.conns = make(map[wailsStreamConn]pageRelay)
	}
	r.conns[conn] = pageRelay{window: window, opened: time.Now()}
	return func() {
		r.mu.Lock()
		delete(r.conns, conn)
		r.mu.Unlock()
	}
}

// closeBefore closes the streams that a window opened before the page loaded, and those of no known window: Android
// names the window of a call but not that of a stream.
func (r *pageRelays) closeBefore(window uint, loaded time.Time) int {
	r.mu.Lock()
	var conns []wailsStreamConn
	for conn, relay := range r.conns {
		if (relay.window == window || relay.window == 0) && !relay.opened.After(loaded) {
			conns = append(conns, conn)
			delete(r.conns, conn)
		}
	}
	r.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
	return len(conns)
}

// pageReloadReasons are the reloads the interface itself starts (src/ipc/pageEpoch.ts).
var pageReloadReasons = map[string]bool{"language": true, "module load failed": true, "local erase": true}

// StartPage announces a new load of the app page before it opens a channel. reason names the reload the interface
// started, "" when it started none.
func (s *Service) StartPage(ctx context.Context, epoch, reason string) error {
	if s.erase.finished() {
		return nil
	}
	if !pageEpochPattern.MatchString(epoch) {
		return ipc.BadParam(errors.New("invalid page epoch"))
	}
	window := windowID(ctx.Value(application.WindowKey))
	start := s.streams.startPage(window, epoch)
	if !start.started {
		return nil
	}
	relays := s.relays.closeBefore(window, pageLoadTime(epoch))
	switch {
	case start.previous == "":
		reason = "first page"
	case !pageReloadReasons[reason]:
		reason = "not started by the interface"
	}
	if s.logger != nil {
		s.logger.Info("page started", "window", window, "epoch", epoch, "previous", start.previous, "reason", reason,
			"replacedStreams", start.streams, "replacedRemoteDesktops", relays)
	}
	return nil
}

func windowID(window any) uint {
	if window, ok := window.(application.Window); ok && window != nil {
		return window.ID()
	}
	return 0
}

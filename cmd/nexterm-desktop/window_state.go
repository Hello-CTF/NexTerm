package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	wailsevents "github.com/wailsapp/wails/v3/pkg/events"
)

const (
	windowStateFile     = "window-state.json"
	windowStateDebounce = 400 * time.Millisecond
)

// windowState is the last normal (non-maximised) window geometry plus whether the
// window was maximised, persisted next to the database.
type windowState struct {
	X         int  `json:"x"`
	Y         int  `json:"y"`
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	Maximised bool `json:"maximised"`
}

func loadWindowState(dataDir string) (windowState, bool) {
	raw, err := os.ReadFile(filepath.Join(dataDir, windowStateFile))
	if err != nil {
		return windowState{}, false
	}
	var state windowState
	if err := json.Unmarshal(raw, &state); err != nil || state.Width <= 0 || state.Height <= 0 {
		return windowState{}, false
	}
	return state, true
}

func saveWindowState(dataDir string, state windowState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, windowStateFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// applyWindowState overlays a saved state on the default options. The position is
// only reused when the window still overlaps a connected screen, so an unplugged
// monitor cannot leave it off-screen; the size is always reused, clamped to the minimum.
func applyWindowState(opts application.WebviewWindowOptions, state windowState, screens []application.Rect) application.WebviewWindowOptions {
	opts.Width = max(state.Width, opts.MinWidth)
	opts.Height = max(state.Height, opts.MinHeight)
	for _, screen := range screens {
		if overlaps(application.Rect{X: state.X, Y: state.Y, Width: opts.Width, Height: opts.Height}, screen) {
			opts.InitialPosition = application.WindowXY
			opts.X = state.X
			opts.Y = state.Y
			break
		}
	}
	if state.Maximised {
		opts.StartState = application.WindowStateMaximised
	}
	return opts
}

// overlaps requires a usable strip of the window (its top-left area) to be on screen.
func overlaps(win, screen application.Rect) bool {
	const margin = 80
	return win.X+win.Width > screen.X+margin && win.X < screen.X+screen.Width-margin &&
		win.Y >= screen.Y-margin && win.Y < screen.Y+screen.Height-margin
}

func screenBounds(app *application.App) []application.Rect {
	var rects []application.Rect
	for _, screen := range app.Screen.GetAll() {
		rects = append(rects, screen.Bounds)
	}
	return rects
}

// windowGeometry is the part of a Wails window the tracker reads.
type windowGeometry interface {
	IsMinimised() bool
	IsFullscreen() bool
	IsMaximised() bool
	Bounds() application.Rect
}

// windowStateTracker persists the window geometry shortly after the last move,
// resize or maximise change, and at once when the window closes or the
// application shuts down.
type windowStateTracker struct {
	window  windowGeometry
	dataDir string
	delay   time.Duration
	report  func(error)

	mu     sync.Mutex
	state  windowState
	timer  *time.Timer
	closed bool
}

func newWindowStateTracker(window windowGeometry, dataDir string, initial windowState, delay time.Duration, report func(error)) *windowStateTracker {
	return &windowStateTracker{window: window, dataDir: dataDir, delay: delay, report: report, state: initial}
}

// schedule restarts the debounce timer.
func (t *windowStateTracker) schedule() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	if t.timer != nil {
		t.timer.Stop()
	}
	t.timer = time.AfterFunc(t.delay, t.capture)
}

// capture reads the window without holding the lock: the getters run on the
// UI thread, which may itself be waiting for the lock in flush during shutdown.
func (t *windowStateTracker) capture() {
	if t.window.IsMinimised() || t.window.IsFullscreen() {
		return
	}
	maximised := t.window.IsMaximised()
	var bounds application.Rect
	if !maximised {
		// A destroyed window reports zero bounds; never let that replace a real size.
		if bounds = t.window.Bounds(); bounds.Width <= 0 || bounds.Height <= 0 {
			return
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	state := t.state
	state.Maximised = maximised
	if !maximised {
		state.X, state.Y, state.Width, state.Height = bounds.X, bounds.Y, bounds.Width, bounds.Height
	}
	if state.Width <= 0 || state.Height <= 0 {
		return
	}
	t.state = state
	if err := saveWindowState(t.dataDir, state); err != nil && t.report != nil {
		t.report(err)
	}
}

// flush cancels a pending debounced save and saves the current geometry now.
// A quit can end the process before the debounce fires, and Wails drops the
// window's closing event during application shutdown.
func (t *windowStateTracker) flush() {
	t.mu.Lock()
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	t.mu.Unlock()
	t.capture()
}

// shutdown flushes once and ignores later window events.
func (t *windowStateTracker) shutdown() {
	t.flush()
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
}

// trackWindowState wires the tracker to the window's events, its closing hook
// and the application's shutdown tasks.
func trackWindowState(app *application.App, window *application.WebviewWindow, dataDir string, initial windowState, report func(error)) {
	tracker := newWindowStateTracker(window, dataDir, initial, windowStateDebounce, report)
	for _, event := range []wailsevents.WindowEventType{
		wailsevents.Common.WindowDidMove,
		wailsevents.Common.WindowDidResize,
		wailsevents.Common.WindowMaximise,
		wailsevents.Common.WindowUnMaximise,
		wailsevents.Common.WindowRestore,
	} {
		window.OnWindowEvent(event, func(*application.WindowEvent) { tracker.schedule() })
	}
	window.RegisterHook(wailsevents.Common.WindowClosing, func(*application.WindowEvent) { tracker.flush() })
	app.OnShutdown(tracker.shutdown)
}

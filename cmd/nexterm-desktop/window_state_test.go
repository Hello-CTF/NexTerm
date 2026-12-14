package main

import (
	"sync"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestWindowStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if _, ok := loadWindowState(dir); ok {
		t.Fatal("empty dir must have no saved state")
	}
	want := windowState{X: 40, Y: 60, Width: 1200, Height: 800, Maximised: true}
	if err := saveWindowState(dir, want); err != nil {
		t.Fatal(err)
	}
	got, ok := loadWindowState(dir)
	if !ok || got != want {
		t.Fatalf("got %+v ok=%v, want %+v", got, ok, want)
	}
}

func TestApplyWindowState(t *testing.T) {
	base := application.WebviewWindowOptions{Width: 1480, Height: 920, MinWidth: 960, MinHeight: 600}
	screens := []application.Rect{{X: 0, Y: 0, Width: 1920, Height: 1080}}

	opts := applyWindowState(base, windowState{X: 100, Y: 50, Width: 1000, Height: 700}, screens)
	if opts.Width != 1000 || opts.Height != 700 || opts.InitialPosition != application.WindowXY || opts.X != 100 || opts.Y != 50 {
		t.Fatalf("visible state not restored: %+v", opts)
	}

	opts = applyWindowState(base, windowState{X: 5000, Y: 50, Width: 100, Height: 100, Maximised: true}, screens)
	if opts.InitialPosition == application.WindowXY {
		t.Fatal("off-screen position must not be reused")
	}
	if opts.Width != 960 || opts.Height != 600 {
		t.Fatalf("size must be clamped to minimum: %dx%d", opts.Width, opts.Height)
	}
	if opts.StartState != application.WindowStateMaximised {
		t.Fatal("maximised state not restored")
	}
}

type fakeWindow struct {
	mu                               sync.Mutex
	minimised, fullscreen, maximised bool
	bounds                           application.Rect
}

func (w *fakeWindow) set(f func(*fakeWindow)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f(w)
}

func (w *fakeWindow) IsMinimised() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.minimised
}

func (w *fakeWindow) IsFullscreen() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fullscreen
}

func (w *fakeWindow) IsMaximised() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.maximised
}

func (w *fakeWindow) Bounds() application.Rect {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.bounds
}

func savedState(t *testing.T, dir string) windowState {
	t.Helper()
	state, ok := loadWindowState(dir)
	if !ok {
		t.Fatal("no window state saved")
	}
	return state
}

func TestWindowStateShutdownSavesWithoutWaitingForDebounce(t *testing.T) {
	dir := t.TempDir()
	window := &fakeWindow{bounds: application.Rect{X: 10, Y: 20, Width: 1480, Height: 920}}
	tracker := newWindowStateTracker(window, dir, windowState{}, time.Hour, nil)

	window.set(func(w *fakeWindow) { w.bounds = application.Rect{X: 30, Y: 40, Width: 1100, Height: 700} })
	tracker.schedule()
	if _, ok := loadWindowState(dir); ok {
		t.Fatal("schedule must defer the save")
	}
	tracker.shutdown()
	if got, want := savedState(t, dir), (windowState{X: 30, Y: 40, Width: 1100, Height: 700}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// Once the app is shutting down, a destroyed window or late events change nothing.
	window.set(func(w *fakeWindow) { w.bounds = application.Rect{X: 0, Y: 0, Width: 800, Height: 600} })
	tracker.schedule()
	tracker.flush()
	if got := savedState(t, dir); got.Width != 1100 || got.Height != 700 {
		t.Fatalf("state changed after shutdown: %+v", got)
	}
}

func TestWindowStateDebouncedSave(t *testing.T) {
	dir := t.TempDir()
	window := &fakeWindow{bounds: application.Rect{X: 1, Y: 2, Width: 1000, Height: 650}}
	saved := make(chan struct{}, 1)
	tracker := newWindowStateTracker(window, dir, windowState{}, time.Millisecond, nil)
	tracker.report = func(err error) { t.Error(err) }
	go func() {
		for {
			if _, ok := loadWindowState(dir); ok {
				saved <- struct{}{}
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	tracker.schedule()
	select {
	case <-saved:
	case <-time.After(10 * time.Second):
		t.Fatal("debounced save did not happen")
	}
	if got, want := savedState(t, dir), (windowState{X: 1, Y: 2, Width: 1000, Height: 650}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestWindowStateIgnoresUnusableGeometry(t *testing.T) {
	dir := t.TempDir()
	initial := windowState{X: 5, Y: 6, Width: 1200, Height: 800}
	if err := saveWindowState(dir, initial); err != nil {
		t.Fatal(err)
	}
	window := &fakeWindow{minimised: true, bounds: application.Rect{X: -32000, Y: -32000, Width: 160, Height: 28}}
	tracker := newWindowStateTracker(window, dir, initial, time.Hour, nil)
	tracker.flush()
	window.set(func(w *fakeWindow) {
		w.minimised, w.fullscreen, w.bounds = false, true, application.Rect{Width: 2560, Height: 1440}
	})
	tracker.flush()
	// A destroyed window reports zero bounds.
	window.set(func(w *fakeWindow) { w.fullscreen, w.bounds = false, application.Rect{} })
	tracker.flush()
	if got := savedState(t, dir); got != initial {
		t.Fatalf("got %+v, want %+v", got, initial)
	}
}

func TestWindowStateMaximisedKeepsNormalBounds(t *testing.T) {
	dir := t.TempDir()
	window := &fakeWindow{bounds: application.Rect{X: 50, Y: 60, Width: 1100, Height: 700}}
	tracker := newWindowStateTracker(window, dir, windowState{}, time.Hour, nil)
	tracker.flush()
	window.set(func(w *fakeWindow) { w.maximised, w.bounds = true, application.Rect{Width: 1920, Height: 1040} })
	tracker.flush()
	if got, want := savedState(t, dir), (windowState{X: 50, Y: 60, Width: 1100, Height: 700, Maximised: true}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// Maximised before any normal geometry was seen: nothing usable to save.
	empty := t.TempDir()
	newWindowStateTracker(window, empty, windowState{}, time.Hour, nil).flush()
	if _, ok := loadWindowState(empty); ok {
		t.Fatal("a maximised window without a known normal size must not be saved")
	}
}

func TestWindowStateConcurrentScheduleAndShutdown(t *testing.T) {
	dir := t.TempDir()
	window := &fakeWindow{bounds: application.Rect{X: 7, Y: 8, Width: 1300, Height: 760}}
	tracker := newWindowStateTracker(window, dir, windowState{}, time.Microsecond, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				tracker.schedule()
			}
		})
	}
	wg.Go(tracker.shutdown)
	wg.Wait()
	if got, want := savedState(t, dir), (windowState{X: 7, Y: 8, Width: 1300, Height: 760}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

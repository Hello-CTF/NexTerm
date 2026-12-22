package main

import (
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/session"
)

// backgroundWork tells the platform when the process has connections worth keeping alive in the background: sessions
// that are connected or on their way, and remote desktop streams. Transfers and recordings run on a session, so they
// need no count of their own. set is called with changes only, never concurrently; the state starts as idle.
type backgroundWork struct {
	mu       sync.Mutex
	set      func(active bool)
	sessions func() []session.SessionInfo
	streams  int
	active   bool
}

func (w *backgroundWork) update() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	active := w.streams > 0
	if !active {
		for _, info := range w.sessions() {
			switch info.Status {
			case session.StatusConnecting, session.StatusConnected, session.StatusReconnecting:
				active = true
			}
		}
	}
	if active != w.active {
		w.active = active
		w.set(active)
	}
}

// stream counts one remote desktop stream until the returned function is called.
func (w *backgroundWork) stream() func() {
	if w == nil {
		return func() {}
	}
	add := func(n int) {
		w.mu.Lock()
		w.streams += n
		w.mu.Unlock()
		w.update()
	}
	add(1)
	return func() { add(-1) }
}

// newBackgroundWork returns nil where the system keeps background processes running, and without sessions.
func newBackgroundWork(sessions *session.Manager) *backgroundWork {
	set := platformBackgroundWork()
	if set == nil || sessions == nil {
		return nil
	}
	return &backgroundWork{set: set, sessions: sessions.ListSessions}
}

package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"
	wailsevents "github.com/wailsapp/wails/v3/pkg/events"

	"github.com/Hello-CTF/NexTerm/internal/session"
)

// backgroundGraceSeconds stays below the roughly 30 seconds iOS grants, so the task ends before the system expires it.
const backgroundGraceSeconds = 25

// backgroundGrace keeps the iOS app running for a short while after it leaves the screen, so a quick look at another
// app does not break live connections and their transfers. iOS suspends the app afterwards.
type backgroundGrace struct {
	begin func(seconds int)
	end   func()
	// active reports whether something would be interrupted.
	active func() bool
}

func (g backgroundGrace) register(on func(wailsevents.ApplicationEventType, func(*application.ApplicationEvent)) func()) {
	if g.begin == nil {
		return
	}
	on(wailsevents.IOS.ApplicationDidEnterBackground, func(*application.ApplicationEvent) {
		if g.active() {
			g.begin(backgroundGraceSeconds)
		}
	})
	on(wailsevents.IOS.ApplicationWillEnterForeground, func(*application.ApplicationEvent) { g.end() })
}

// hasLiveSession covers transfers too: they run over a session.
func hasLiveSession(sessions []session.SessionInfo) bool {
	for _, info := range sessions {
		switch info.Status {
		case session.StatusConnecting, session.StatusConnected, session.StatusReconnecting:
			return true
		}
	}
	return false
}

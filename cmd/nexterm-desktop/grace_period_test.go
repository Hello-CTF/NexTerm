package main

import (
	"slices"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
	wailsevents "github.com/wailsapp/wails/v3/pkg/events"

	"github.com/Hello-CTF/NexTerm/internal/session"
)

func TestBackgroundGraceOnlyCoversLiveSessions(t *testing.T) {
	handlers := map[wailsevents.ApplicationEventType]func(*application.ApplicationEvent){}
	on := func(event wailsevents.ApplicationEventType, handler func(*application.ApplicationEvent)) func() {
		handlers[event] = handler
		return func() {}
	}
	var calls []string
	var sessions []session.SessionInfo
	grace := backgroundGrace{
		begin: func(seconds int) {
			if seconds <= 0 || seconds >= 30 {
				t.Errorf("grace of %d seconds", seconds)
			}
			calls = append(calls, "begin")
		},
		end:    func() { calls = append(calls, "end") },
		active: func() bool { return hasLiveSession(sessions) },
	}
	grace.register(on)
	leave, back := handlers[wailsevents.IOS.ApplicationDidEnterBackground], handlers[wailsevents.IOS.ApplicationWillEnterForeground]

	sessions = []session.SessionInfo{{Status: session.StatusDisconnected}, {Status: session.StatusFailed}}
	leave(nil)
	if len(calls) != 0 {
		t.Fatalf("grace without a live session: %v", calls)
	}
	sessions = append(sessions, session.SessionInfo{Status: session.StatusConnected})
	leave(nil)
	back(nil)
	if !slices.Equal(calls, []string{"begin", "end"}) {
		t.Fatalf("calls = %v", calls)
	}
}

func TestBackgroundGraceIsOffWithoutAPlatformTask(t *testing.T) {
	backgroundGrace{}.register(func(wailsevents.ApplicationEventType, func(*application.ApplicationEvent)) func() {
		t.Fatal("subscribed to lifecycle events")
		return nil
	})
}

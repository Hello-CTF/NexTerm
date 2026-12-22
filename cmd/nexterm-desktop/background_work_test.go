package main

import (
	"slices"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/session"
)

func TestBackgroundWorkFollowsSessionsAndStreams(t *testing.T) {
	var infos []session.SessionInfo
	var reported []bool
	work := &backgroundWork{
		set:      func(active bool) { reported = append(reported, active) },
		sessions: func() []session.SessionInfo { return infos },
	}
	statuses := func(list ...session.Status) {
		infos = nil
		for _, status := range list {
			infos = append(infos, session.SessionInfo{Status: status})
		}
		work.update()
	}
	expect := func(step string, want ...bool) {
		t.Helper()
		if !slices.Equal(reported, want) {
			t.Fatalf("%s: reported %v, want %v", step, reported, want)
		}
	}

	statuses(session.StatusDisconnected, session.StatusFailed)
	expect("ended sessions only")
	statuses(session.StatusConnecting)
	statuses(session.StatusConnected)
	statuses(session.StatusReconnecting)
	expect("a session on its way, connected and reconnecting", true)
	done := work.stream()
	statuses(session.StatusDisconnected)
	expect("a remote desktop stream outlives the session", true)
	done()
	expect("nothing left", true, false)

	var none *backgroundWork
	none.update()
	none.stream()()
}

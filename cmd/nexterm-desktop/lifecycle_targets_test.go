package main

import (
	"slices"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

type recordingTarget struct{ states []bool }

func (r *recordingTarget) SetBackground(background bool) { r.states = append(r.states, background) }

func TestLifecycleReachesEveryTarget(t *testing.T) {
	first, second := &recordingTarget{}, &recordingTarget{}
	targets := lifecycleTargets{first, second}
	targets.SetBackground(true)
	targets.SetBackground(false)
	for _, target := range []*recordingTarget{first, second} {
		if !slices.Equal(target.states, []bool{true, false}) {
			t.Fatalf("states = %v", target.states)
		}
	}
	mobileLifecycleTargets(production.ProductionServices{}).SetBackground(true)

	sessions := session.NewManager(session.Config{})
	t.Cleanup(func() { _ = sessions.Close() })
	withSessions := mobileLifecycleTargets(production.ProductionServices{Sessions: sessions})
	if len(withSessions) != 2 {
		t.Fatalf("mobileLifecycleTargets with Sessions = %d targets, want 2", len(withSessions))
	}
	withSessions.SetBackground(true)
	withSessions.SetBackground(false)
}

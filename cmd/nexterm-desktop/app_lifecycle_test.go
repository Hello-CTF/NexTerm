package main

import (
	"slices"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
	wailsevents "github.com/wailsapp/wails/v3/pkg/events"
)

type recordedBackground struct{ states []bool }

func (r *recordedBackground) SetBackground(background bool) { r.states = append(r.states, background) }

type fakeLifecycleEvents struct {
	system map[wailsevents.ApplicationEventType]func(*application.ApplicationEvent)
	custom map[string]func(*application.CustomEvent)
}

func (f *fakeLifecycleEvents) OnApplicationEvent(event wailsevents.ApplicationEventType, handler func(*application.ApplicationEvent)) func() {
	f.system[event] = handler
	return func() {}
}

func (f *fakeLifecycleEvents) On(name string, handler func(*application.CustomEvent)) func() {
	f.custom[name] = handler
	return func() {}
}

func TestMobileLifecycleForwardsBackground(t *testing.T) {
	events := &fakeLifecycleEvents{
		system: map[wailsevents.ApplicationEventType]func(*application.ApplicationEvent){},
		custom: map[string]func(*application.CustomEvent){},
	}
	target := &recordedBackground{}
	registerMobileLifecycle(events, target)
	events.system[wailsevents.IOS.ApplicationDidEnterBackground](nil)
	events.system[wailsevents.IOS.ApplicationWillEnterForeground](nil)
	if want := []bool{true, false}; !slices.Equal(target.states, want) {
		t.Fatalf("iOS background states = %v, want %v", target.states, want)
	}

	target.states = nil
	android := func(data any) { events.custom[androidBackgroundEvent](&application.CustomEvent{Data: data}) }
	state := func(sequence float64, background bool) map[string]any {
		return map[string]any{"sequence": sequence, "background": background}
	}
	android(state(1, false))
	// The return to the foreground (3) overtakes the move to the background (2).
	android(state(3, false))
	android(state(2, true))
	android(state(4, true))
	android(nil)
	android(map[string]any{"sequence": 5.0})
	if want := []bool{false, false, true}; !slices.Equal(target.states, want) {
		t.Fatalf("Android background states = %v, want %v", target.states, want)
	}
	registerMobileLifecycle(events, nil)
}

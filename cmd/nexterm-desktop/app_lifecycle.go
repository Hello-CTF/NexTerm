package main

import (
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	wailsevents "github.com/wailsapp/wails/v3/pkg/events"
)

// backgroundTarget is what reacts to the app moving between foreground and background; the device path manager
// closes direct legs in the background (their streams resume on the relay) and probes again in the foreground.
type backgroundTarget interface {
	SetBackground(background bool)
}

// androidBackgroundEvent is {sequence, background}, sent by WailsBridge.java. Only a stopped activity is in the
// background: a paused one is still visible behind a file or photo picker, the biometric prompt, a permission dialog
// or another window in split screen, where closing the direct legs would only cost a reconnect.
const androidBackgroundEvent = "common:background"

type lifecycleEvents interface {
	OnApplicationEvent(wailsevents.ApplicationEventType, func(*application.ApplicationEvent)) func()
	On(string, func(*application.CustomEvent)) func()
}

// registerMobileLifecycle forwards the iOS and Android transitions to target. Desktop platforms never emit them.
// Wails runs each event handler in its own goroutine, so a quick switch can arrive reversed; the Android host numbers
// its events and an older one is dropped. The iOS events carry no order.
func registerMobileLifecycle(events lifecycleEvents, target backgroundTarget) {
	if target == nil {
		return
	}
	events.OnApplicationEvent(wailsevents.IOS.ApplicationDidEnterBackground, func(*application.ApplicationEvent) { target.SetBackground(true) })
	events.OnApplicationEvent(wailsevents.IOS.ApplicationWillEnterForeground, func(*application.ApplicationEvent) { target.SetBackground(false) })

	var mu sync.Mutex
	var last float64
	events.On(androidBackgroundEvent, func(event *application.CustomEvent) {
		data, _ := event.Data.(map[string]any)
		sequence, numbered := data["sequence"].(float64)
		background, stated := data["background"].(bool)
		if !numbered || !stated {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if sequence <= last {
			return
		}
		last = sequence
		target.SetBackground(background)
	})
}

//go:build android

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// The Android host runs its foreground service (WailsForegroundService) while work is active and the app is in the
// background. The notification text belongs to the host, which knows the system language.
func platformBackgroundWork() func(active bool) {
	return func(active bool) {
		if active {
			application.Android.StartForegroundService("{}")
		} else {
			application.Android.StopForegroundService()
		}
	}
}

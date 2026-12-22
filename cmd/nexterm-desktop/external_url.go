package main

import "github.com/wailsapp/wails/v3/pkg/application"

// nativeURLOpener opens links through the iOS app API, because the browser call of Wails starts a program there. It is
// nil elsewhere: the frontend opens links itself.
func nativeURLOpener(goos string) func(string) {
	if goos != "ios" {
		return nil
	}
	return application.Mobile.OpenURL
}

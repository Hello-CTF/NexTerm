//go:build ios

package main

import "C"

import "strings"

// nextermOpenURL receives a link that opened the app or arrived while it runs (build/ios/main.m). The Wails app may
// not exist yet; nativeLinks keeps the link until it does.
//
//export nextermOpenURL
func nextermOpenURL(url *C.char) {
	if link := C.GoString(url); strings.HasPrefix(link, deepLinkScheme) {
		nativeLinks.deliver(link)
	}
}

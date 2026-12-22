//go:build !ios

package main

// Android keeps connections with a foreground service, and a computer does not suspend the app.
func platformGrace() (begin func(int), end func()) { return nil, nil }

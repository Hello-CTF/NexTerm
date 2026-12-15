//go:build android || ios

package main

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"time"
)

const notificationMinInterval time.Duration = 0

// Mobile builds have no system notification bridge yet: the Wails service
// only stubs iOS and has no Android implementation.
func newNotificationBackend() (notificationBackend, string) {
	return nil, msg.T("System notifications are not supported on mobile yet")
}

//go:build !android

package main

import (
	"path/filepath"
	"testing"
)

func TestNotificationsAreUnavailableWithoutASessionBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing"))
	backend, _ := newNotificationBackend()
	if status := newDesktopNotifier(backend, "", 0, nil).Status(t.Context()); status.Available || status.Reason == "" {
		t.Fatalf("status without a session bus = %+v", status)
	}
}

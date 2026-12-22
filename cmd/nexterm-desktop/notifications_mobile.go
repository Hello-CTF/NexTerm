//go:build android || ios

package main

import (
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// The bridges cannot take a notification back, so repeats about one tab are limited instead.
const notificationMinInterval = 30 * time.Second

func newNotificationBackend() (notificationBackend, string) {
	return &bridgeNotifications{
		post:           postMobileNotification,
		reportsRefusal: mobileNotificationReportsRefusal,
		timeout:        notificationBridgeTimeout,
		subscribe: func(received func(map[string]any)) func() {
			return application.Get().Event.On(notificationBridgeEvent, func(event *application.CustomEvent) {
				if data, ok := event.Data.(map[string]any); ok {
					received(data)
				}
			})
		},
	}, ""
}

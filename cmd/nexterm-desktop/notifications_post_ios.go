//go:build ios

package main

import "github.com/wailsapp/wails/v3/pkg/application"

const mobileNotificationReportsRefusal = true

func postMobileNotification(payload string) { application.IOS.PostNotification(payload) }

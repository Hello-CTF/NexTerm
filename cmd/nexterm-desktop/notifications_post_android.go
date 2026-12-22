//go:build android

package main

import "github.com/wailsapp/wails/v3/pkg/application"

const mobileNotificationReportsRefusal = false

func postMobileNotification(payload string) { application.Android.Notify(payload) }

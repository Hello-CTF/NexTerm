//go:build ios

package main

import "github.com/wailsapp/wails/v3/pkg/application"

func platformGrace() (begin func(int), end func()) {
	return application.IOS.BeginBackgroundTask, application.IOS.EndBackgroundTask
}

//go:build windows

package main

import (
	"context"
	"log/slog"
	"time"

	production "github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// setupTray shows the NexTerm icon in the notification area and optionally
// keeps the app running after the window is closed.
func setupTray(app *application.App, window *application.WebviewWindow, icon []byte, database *store.Store, logger *slog.Logger) {
	tray := app.SystemTray.New()
	if len(icon) > 0 {
		tray.SetIcon(icon)
	}
	tray.SetTooltip("NexTerm")

	text := systemNativeText()
	menu := application.NewMenu()
	menu.Add(text.TrayOpen).OnClick(func(_ *application.Context) {
		showWindow(window)
	})
	menu.AddSeparator()
	menu.Add(text.TrayQuit).OnClick(func(_ *application.Context) {
		app.Quit()
	})
	tray.SetMenu(menu)

	tray.OnClick(func() {
		if window.IsVisible() {
			window.Hide()
		} else {
			showWindow(window)
		}
	})

	// Hooks run synchronously before Wails' own close listeners, so cancelling
	// here skips the built-in destroy; the event arrives on a separate goroutine,
	// so this bounded lookup cannot stall the UI thread. A quit closes the window
	// without this event.
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		enabled, err := production.DesktopCloseToTray(ctx, database)
		if err != nil {
			logger.Warn("close-to-tray setting unreadable; allowing close", "error", err)
			return
		}
		if !enabled {
			return
		}
		window.Hide()
		event.Cancel()
	})
}

// showWindow brings a hidden or minimized window back; shared by the tray
// menu/click and the second-instance and deep-link callbacks in main.go.
func showWindow(window *application.WebviewWindow) {
	window.Show()
	if window.IsMinimised() {
		window.UnMinimise()
	}
	window.Focus()
}

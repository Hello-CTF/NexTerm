package main

import (
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// startupErrorHTML points at logFile, the log file being written, or at terminal output when it is "".
func startupErrorHTML(paths platform.Paths, logFile string, startupErr error, text nativeText) string {
	var b strings.Builder
	b.WriteString(`<!doctype html>
<html lang="` + html.EscapeString(text.Lang) + `">
<head>
<meta charset="UTF-8">
<title>` + html.EscapeString(text.StartupTitle) + `</title>
<style>
body { font-family: system-ui, sans-serif; margin: 0; padding: 32px; background: #f6f7f9; color: #1c1e21; }
main { max-width: 640px; margin: 0 auto; background: #fff; border: 1px solid #e0e3e8; border-radius: 8px; padding: 24px 28px; }
h1 { font-size: 18px; margin: 0 0 12px; }
h2 { font-size: 14px; margin: 20px 0 6px; color: #555; }
pre { white-space: pre-wrap; word-break: break-all; background: #f0f1f4; border-radius: 6px; padding: 10px 12px; font-size: 13px; margin: 0; }
code { font-size: 13px; }
ol { margin: 6px 0 0; padding-left: 20px; }
li { margin: 4px 0; }
.note { color: #555; font-size: 13px; margin-top: 20px; }
</style>
</head>
<body>
<main>
<h1>` + html.EscapeString(text.StartupTitle) + `</h1>
<p>` + html.EscapeString(text.StartupLead) + `</p>
<h2>` + html.EscapeString(text.StartupError) + `</h2>
<pre>`)
	message := startupErr.Error()
	if errors.Is(startupErr, errDataDirInUse) {
		message = text.StartupInUse
	}
	b.WriteString(html.EscapeString(message))
	b.WriteString(`</pre>
<h2>` + html.EscapeString(text.StartupDataDir) + `</h2>
<pre>`)
	b.WriteString(html.EscapeString(paths.DataDir))
	b.WriteString(`</pre>
<h2>` + html.EscapeString(text.StartupNext) + `</h2>
<ol>
<li>` + html.EscapeString(text.StartupRetry) + `</li>
<li>`)
	if logFile == "" {
		b.WriteString(html.EscapeString(text.StartupLogsConsole))
	} else {
		logs := html.EscapeString(text.StartupLogs)
		b.WriteString(strings.Replace(logs, "%s", "<code>"+html.EscapeString(logFile)+"</code>", 1))
	}
	b.WriteString(`</li>
</ol>
<p class="note">` + html.EscapeString(text.StartupNote) + `</p>
</main>
</body>
</html>`)
	return b.String()
}

// desktopFront is what a later launch or the web view meets: the window on screen, and the page of a failed start.
type desktopFront struct {
	window    atomic.Pointer[application.WebviewWindow]
	errorPage atomic.Pointer[string]
}

func (f *desktopFront) show() {
	if window := f.window.Load(); window != nil {
		showWindow(window)
	}
}

// guard serves the page of a failed start in place of the app.
func (f *desktopFront) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := f.errorPage.Load()
		if page == nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, *page)
	})
}

// showStartupError uses the application that run has created already, or creates one when it failed before that.
func showStartupError(front *desktopFront, paths platform.Paths, logFile string, startupErr error, logger *slog.Logger, brandIcon []byte) int {
	logger.Error("startup failed", "error", startupErr)
	options := application.Options{
		Name:        "NexTerm",
		Description: "NexTerm startup error",
		Logger:      logger,
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		Linux: application.LinuxOptions{ApplicationID: desktopAppID},
	}
	applyAppIcon(&options, brandIcon)
	text := systemNativeText()
	page := startupErrorHTML(paths, logFile, startupErr, text)
	if runtime.GOOS == "android" {
		// The Android WebView loads the app address itself and ignores window HTML.
		front.errorPage.Store(&page)
		options.Assets.Handler = front.guard(http.NotFoundHandler())
	}
	app := application.New(options)
	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  text.StartupTitle,
		HTML:   page,
		Width:  720,
		Height: 560,
	})
	front.window.Store(window)
	setWindowIconWhenReady(window, brandIcon, logger)
	window.Show()
	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop: show startup error window:", err)
	}
	return 1
}

//go:debug tracebacklabels=0
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	core "github.com/Hello-CTF/NexTerm/internal/app"
	production "github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/pprof"
	"github.com/Hello-CTF/NexTerm/internal/shellenv"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/update"
	"github.com/Hello-CTF/NexTerm/internal/version"
	"github.com/wailsapp/wails/v3/pkg/application"
	wailsevents "github.com/wailsapp/wails/v3/pkg/events"
)

// desktopAppID is the product identifier from wails.json. On Linux it is also
// the GTK application id and program name, so the Wayland app_id and the X11
// WM_CLASS match the packaged <desktopAppID>.desktop entry and its icon.
const desktopAppID = "com.nexterm.desktop"

func main() {
	os.Exit(run(os.Args[1:]))
}

// failBeforeWindow ends a start that failed before the app window could exist. A desktop launch reports it on stderr;
// Android has already put a WebView on screen, which would stay blank without a page.
func failBeforeWindow(paths platform.Paths, err error) int {
	if runtime.GOOS == "android" {
		return showStartupError(paths, "", err, slog.New(slog.NewTextHandler(os.Stderr, nil)), nil)
	}
	return 1
}

func run(args []string) int {
	if len(args) > 0 && args[0] == supervisor.HelperCommand {
		return supervisor.RunHelperCLI(args[1:])
	}
	platform.KeepUserHome()
	args, launchLink := extractDeepLink(args)
	args, toastActivation := stripToastActivationArgs(args)
	args, restartWaitPID, err := stripRestartWaitPID(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return 2
	}
	invocation, err := core.ParseCLI(args, core.CommandDesktop, os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return 2
	}
	if invocation.Help {
		fmt.Fprint(os.Stdout, core.Usage("nexterm-desktop", core.CommandDesktop))
		return 0
	}
	if invocation.Version {
		fmt.Fprintln(os.Stdout, version.Version)
		return 0
	}
	if invocation.Command != core.CommandDesktop {
		fmt.Fprintln(os.Stderr, "nexterm-desktop: use the nexterm-server binary for", applog.RedactText(string(invocation.Command)))
		return 2
	}

	// Wait before opening the data directory, logs and the single-instance lock,
	// all still held by the instance that relaunched us after an update.
	previousExited := restartWaitPID <= 0 || waitForProcessExit(restartWaitPID, restartWaitTimeout)
	paths, err := platform.DesktopPaths(invocation.DataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return failBeforeWindow(paths, err)
	}
	eraseRequester, err := finishPendingErase(paths.DataDir, invocation.DataDir, restartWaitPID, previousExited)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return showStartupError(paths, "", err, slog.New(slog.NewTextHandler(os.Stderr, nil)), desktopBrandIcon(invocation.WebRoot))
	}
	if err := paths.Prepare(); err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return failBeforeWindow(paths, err)
	}
	// A GUI launch has no place to show a startup error, so invalid values fall back to defaults with a warning.
	logOptions, logEnvErr := applog.ParseEnv(os.Getenv)
	logger, logErr := applog.NewLoggerWithOptions(paths, os.Stderr, logOptions)
	if logEnvErr != nil {
		logger.Warn("ignoring invalid logging environment; using defaults for those values", "error", logEnvErr)
	}
	if logErr != nil {
		logger.Warn("file logging is unavailable; using console only", "error", logErr)
	}
	defer func() {
		if err := logger.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-desktop: close log:", applog.RedactText(err.Error()))
		}
	}()
	previousLogger := slog.Default()
	slog.SetDefault(logger.Logger)
	defer slog.SetDefault(previousLogger)
	if !previousExited {
		logger.Warn("previous instance is still running after restart wait", "pid", restartWaitPID, "timeout", restartWaitTimeout)
	}
	if capture := diagcapture.StartIfRequested(context.Background(), paths, logger, diagcapture.Info{Mode: "desktop", Args: args}, invocation.DebugCapture); capture != nil {
		defer capture.StopWithin(captureStopTimeout)
	}
	assets, err := newDesktopAssets(invocation.WebRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return failBeforeWindow(paths, err)
	}
	brandIcon := desktopBrandIcon(invocation.WebRoot)
	streams := newDesktopStreamFactory()
	var window *application.WebviewWindow
	var wailsApp *application.App
	var liveWork atomic.Pointer[backgroundWork]
	events := ipc.EmitterFunc(func(ctx context.Context, event ipc.Event) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if wailsApp == nil {
			return ipc.ErrEventsUnavailable
		}
		wailsApp.Event.Emit(string(event.Event), event.Payload)
		if work := liveWork.Load(); work != nil && event.Event == ipc.TopicSessionStatus {
			go work.update()
		}
		diagcapture.RecordEvent(string(event.Event), diagcapture.PayloadSize(event.Payload))
		return nil
	})
	notificationBackend, notificationsUnsupported := newNotificationBackend()
	notifier := newDesktopNotifier(notificationBackend, notificationsUnsupported, notificationMinInterval, func(click notificationClick) {
		if window != nil {
			showWindow(window)
		}
		if wailsApp != nil {
			wailsApp.Event.Emit(notificationClickEvent, click)
		}
	})
	// Kubeconfig exec plugins and local terminals use the login-shell environment; resolve it while the app starts
	// so the first connection does not wait for a slow shell profile.
	if runtime.GOOS != "android" && runtime.GOOS != "ios" {
		shellenv.Default().Start()
	}
	erase := newMobileErase(paths.DataDir, logger.Close)
	production, err := production.NewProduction(context.Background(), production.ProductionConfig{
		Config: core.Config{
			Logger:  logger.Logger,
			Events:  events,
			Streams: streams,
		},
		DataDir:              paths.DataDir,
		Desktop:              true,
		MCPEndpoint:          mcpEndpoint(),
		LocalHelper:          true,
		SharedHelperStateDir: sharedHelperStateDir(invocation.DataDir, logger.Logger),
		RestartFunc: func(_ context.Context, target string) error {
			if err := update.StartDetached(target, restartArgs(args, os.Getpid())); err != nil {
				return err
			}
			wailsApp.Quit()
			return nil
		},
		ScreenInsets: func(context.Context) (production.ScreenInsets, error) {
			return screenInsets(currentScreen(window)), nil
		},
		SystemNotifier:   notifier,
		OpenExternalURL:  nativeURLOpener(runtime.GOOS),
		FinishLocalErase: erase.finisher(),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return showStartupError(paths, logger.FilePath(), err, logger.Logger, brandIcon)
	}
	service := &Service{app: production.Application, streams: streams, erase: erase, logger: logger.Logger}
	assets = erase.guard(assets, service.ServiceShutdown)
	appOptions := application.Options{
		Name:        "NexTerm",
		Description: "NexTerm desktop client",
		Logger:      logger.WailsLogger(),
		ErrorHandler: func(err error) {
			logger.Error("Wails error", "error", err)
		},
		WarningHandler: func(message string) {
			logger.Warn("Wails warning", "message", message)
		},
		Services: []application.Service{
			application.NewService(service),
		},
		Assets: application.AssetOptions{Handler: assets, Middleware: service.tunnel.middleware(runtimeRequestGuard)},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		Linux: application.LinuxOptions{ApplicationID: desktopAppID},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: desktopAppID,
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				if window != nil {
					showWindow(window)
				}
				if url := findDeepLink(data.Args); url != "" {
					service.links.deliver(url)
				}
			},
		},
	}
	applyAppIcon(&appOptions, brandIcon)
	wailsApp = application.New(appOptions)
	if eraseRequester > 0 {
		// Returning from New means that the instance that asked for the erase gave up its lock: it is shutting down, and
		// no app may run on the data directory before the erase. Start again once that instance has ended; it may have
		// been closed by hand, without a relaunch of its own.
		logger.Info("starting again after the erase of local data", "pid", eraseRequester)
		executable, err := os.Executable()
		if err == nil {
			err = update.StartDetached(executable, restartArgs(args, eraseRequester))
		}
		if err != nil {
			logger.Error("start again after the erase of local data", "error", err)
			return 1
		}
		return 0
	}
	liveWork.Store(newBackgroundWork(production.Services.Sessions))
	if production.Services.RemoteDesktop != nil {
		registerRemoteDesktopStream(wailsApp, production.Services.RemoteDesktop, liveWork.Load(), &service.relays)
	}
	registerMobileLifecycle(wailsApp.Event, mobileLifecycleTargets(production.Services))
	pprofServer, err := pprof.Start(logger.Logger, invocation.PprofAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", applog.RedactText(err.Error()))
		return 1
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = pprofServer.Close(shutdownCtx)
	}()
	service.links.onEmit(func(url string) {
		wailsApp.Event.Emit(deepLinkEvent, url)
	})
	nativeLinks.forwardTo(&service.links)
	graceBegin, graceEnd := platformGrace()
	backgroundGrace{begin: graceBegin, end: graceEnd, active: func() bool {
		return production.Services.Sessions != nil && hasLiveSession(production.Services.Sessions.ListSessions())
	}}.register(wailsApp.Event.OnApplicationEvent)
	wailsApp.Event.OnApplicationEvent(wailsevents.Common.ApplicationLaunchedWithUrl, func(event *application.ApplicationEvent) {
		url := event.Context().URL()
		if !strings.HasPrefix(url, deepLinkScheme) {
			return
		}
		if window != nil {
			showWindow(window)
		}
		service.links.deliver(url)
	})
	windowOptions := application.WebviewWindowOptions{
		Title:          "NexTerm",
		URL:            "/",
		Width:          1480,
		Height:         920,
		MinWidth:       960,
		MinHeight:      600,
		Frameless:      true,
		EnableFileDrop: true,
	}
	savedWindow, hasSavedWindow := loadWindowState(paths.DataDir)
	if hasSavedWindow {
		windowOptions = applyWindowState(windowOptions, savedWindow, screenBounds(wailsApp))
	}
	window = wailsApp.Window.NewWithOptions(windowOptions)
	trackWindowState(wailsApp, window, paths.DataDir, savedWindow, func(err error) {
		logger.Warn("window state not saved", "error", err)
	})
	setWindowIconWhenReady(window, brandIcon, logger.Logger)
	window.OnWindowEvent(wailsevents.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		emitFilesDropped(wailsApp, event)
	})
	// macOS only; WebKit loads the page again by itself. Windows logs this through Wails.
	window.OnWindowEvent(wailsevents.Mac.WebViewWebContentProcessDidTerminate, func(*application.WindowEvent) {
		logger.Warn("the web view process ended; the page is loaded again")
	})
	streams.SetWindow(window)
	setupTray(wailsApp, window, brandIcon, production.Services.Store, logger.Logger)
	if launchLink != "" {
		service.links.deliver(launchLink)
	}
	if toastActivation {
		// Started by a click on a toast: register the activator at once so
		// the click reaches the frontend.
		go notifier.Status(context.Background())
	}
	defer func() {
		if err := notifier.Shutdown(); err != nil {
			logger.Warn("notification service shutdown", "error", err)
		}
	}()
	window.Show()
	if err := wailsApp.Run(); err != nil {
		logger.Error("desktop stopped", "error", err)
		return 1
	}
	return 0
}

// sharedHelperStateDir returns the helper directory shared with the NexTerm
// agent of this OS user, or "" when the data directory was chosen explicitly
// (flag or NEXTERM_DATA_DIR), which keeps the helper isolated in that directory.
func sharedHelperStateDir(dataDirOverride string, logger *slog.Logger) string {
	if dataDirOverride != "" {
		return ""
	}
	dir, err := platform.DefaultSharedHelperStateDir()
	if err != nil {
		if !errors.Is(err, platform.ErrNoSharedHelperDir) {
			logger.Warn("shared helper directory unavailable; the local helper stays in the data directory", "error", err)
		}
		return ""
	}
	return dir
}

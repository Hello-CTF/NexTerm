package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"time"

	core "github.com/Hello-CTF/NexTerm/internal/app"
	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type Service struct {
	erase   *mobileErase
	app     *core.Application
	streams *desktopStreamFactory
	links   deepLinkRelay
	tunnel  streamTunnel
	relays  pageRelays
	logger  *slog.Logger
}

func (s *Service) ServiceName() string {
	return "NexTerm"
}

func (s *Service) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	if s.app == nil {
		return nil // The window of a failed start.
	}
	return s.app.Start(ctx)
}

// serviceShutdownTimeout is the component deadline, not a hard cap: components that ignore the context still get a
// grace period after it. Wails runs ServiceShutdown on the main UI thread, so a stuck stream dispatch cannot be
// waited out; streams are closed first so nothing else dispatches.
// Remaining limits: a dispatch goroutine abandoned by Close lives until the window closes; a component that
// ignores its context still waits for the deadline plus grace. The real fix is running Shutdown off the UI thread.
const serviceShutdownTimeout = 5 * time.Second

// captureStopTimeout bounds the last files of a diagnostic recording; the checkpoint of the last minute stays otherwise.
const captureStopTimeout = 3 * time.Second

func (s *Service) ServiceShutdown() error {
	if s.app == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), serviceShutdownTimeout)
	defer cancel()
	streamsErr := s.streams.Close()
	appErr := s.app.Shutdown(ctx)
	// macOS, iOS and Android end the process without returning from Run, so deferred calls in main never run there.
	if capture := diagcapture.Active(); capture != nil {
		capture.StopWithin(captureStopTimeout)
	}
	return errors.Join(appErr, streamsErr)
}

func (s *Service) Call(ctx context.Context, request ipc.Request) ipc.Response {
	if s.erase.finished() {
		return ipc.Response{Error: erasedError()}
	}
	if request.Channel.ID != "" {
		s.streams.notePage(windowID(ctx.Value(application.WindowKey)), request.Channel.ID)
	}
	clientID := request.ClientID
	if clientID == "" {
		clientID = "desktop"
	}
	return s.app.Dispatcher.Dispatch(ctx, request, s.app.Environment(clientID))
}

// StreamRequest serves one request of the Wails stream transport for a page whose own requests cannot carry it, which is
// the case on Android only.
func (s *Service) StreamRequest(ctx context.Context, request StreamRequest) StreamResponse {
	if runtime.GOOS != "android" {
		return StreamResponse{Status: http.StatusNotFound}
	}
	if s.erase.finished() {
		return StreamResponse{Status: http.StatusGone}
	}
	return s.tunnel.serve(ctx, request)
}

func (s *Service) ConsumeDeepLinks() []string {
	return s.links.consume()
}

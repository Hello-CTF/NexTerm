//go:build darwin || linux

package production

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/docker"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/logtail"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// pageTestStream is a desktop stream whose page the test can replace.
type pageTestStream struct {
	*bridgeTestStream
	pageMu   sync.Mutex
	replaced bool
	fns      []func()
}

func (s *pageTestStream) SendBinary(ctx context.Context, data []byte) error {
	if s.PageReplaced() {
		return ipc.ErrPageReplaced
	}
	return s.bridgeTestStream.SendBinary(ctx, data)
}

func (s *pageTestStream) SendJSON(context.Context, json.RawMessage) error {
	if s.PageReplaced() {
		return ipc.ErrPageReplaced
	}
	return nil
}

func (s *pageTestStream) PageReplaced() bool {
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	return s.replaced
}

func (s *pageTestStream) OnPageReplaced(fn func()) func() {
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	s.fns = append(s.fns, fn)
	return func() {}
}

func (s *pageTestStream) replacePage() {
	s.pageMu.Lock()
	s.replaced = true
	fns := s.fns
	s.fns = nil
	s.pageMu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

type pageTestFactory struct {
	mu      sync.Mutex
	streams map[string]*pageTestStream
}

func (f *pageTestFactory) open(channel ipc.ChannelRef) *pageTestStream {
	stream := &pageTestStream{bridgeTestStream: newBridgeTestStream(channel.ID)}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.streams == nil {
		f.streams = make(map[string]*pageTestStream)
	}
	f.streams[channel.ID] = stream
	return stream
}

func (f *pageTestFactory) at(channelID string) *pageTestStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streams[channelID]
}

func (f *pageTestFactory) factory() ipc.StreamFactory {
	return ipc.StreamFactoryFuncs{
		Binary: func(_ context.Context, channel ipc.ChannelRef) (ipc.BinaryStream, error) { return f.open(channel), nil },
		JSON:   func(_ context.Context, channel ipc.ChannelRef) (ipc.JSONStream, error) { return f.open(channel), nil },
	}
}

func newPageTestProduction(t *testing.T, kind string, grace time.Duration) (*Production, *pageTestFactory, session.SessionInfo, *transcriptFeedTransport) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var transport *transcriptFeedTransport
	manager := session.NewManager(session.Config{
		Logger: logger, OpenAccess: true,
		Connector: session.ConnectorFunc(func(_ context.Context, asset session.Asset, generation uint64) (base.Transport, error) {
			transport = newTranscriptFeedTransport(asset.Kind, generation)
			return transport, nil
		}),
	})
	database, err := store.OpenInMemory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	factory := &pageTestFactory{}
	production, err := NewProductionWithServices(Config{Logger: logger, Streams: factory.factory()}, ProductionServices{Store: database, Sessions: manager})
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	production.Services.channelBridge.replacedGrace = grace
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = production.Shutdown(context.Background()) })
	connected, err := manager.Connect(t.Context(), session.Asset{ID: "page-asset", Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return production, factory, connected.Info(), transport
}

func attachPageTestTab(t *testing.T, production *Production, tabID, channelID string) {
	t.Helper()
	requireAttachedTabID(t, dispatchDurableTest(t, production, "terminal_attach_tab", `{"tabId":"`+tabID+`"}`, channelID, "client-a"))
}

func openPageTestTab(t *testing.T, production *Production, sessionID, channelID string) *session.Tab {
	t.Helper()
	tabID := requireAttachedTabID(t, dispatchDurableTest(t, production, "terminal_attach",
		`{"sessionId":"`+sessionID+`","cols":80,"rows":24,"durable":false}`, channelID, "client-a"))
	tab, err := production.Services.Sessions.Tab(tabID)
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

func bridgedChannels(production *Production) int {
	bridge := production.Services.channelBridge
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	return len(bridge.channels)
}

func TestPageReloadLeavesOneSubscriberAndOneCopyOfTheOutput(t *testing.T) {
	for _, kind := range []string{session.KindSSH, session.KindLocal} {
		t.Run(kind, func(t *testing.T) {
			production, factory, connected, transport := newPageTestProduction(t, kind, time.Hour)
			tab := openPageTestTab(t, production, connected.ID, "old")
			old := factory.at("old")
			if err := transport.channel.send([]byte("before-reload")); err != nil {
				t.Fatal(err)
			}
			waitForProductionOutput(t, old.bridgeTestStream, "before-reload")

			old.replacePage()
			if err := transport.channel.send([]byte("between-pages")); err != nil {
				t.Fatal(err)
			}
			waitDesktopRecovery(t, "output without a page in the terminal", func() bool {
				return tab.ScreenSeq() == uint64(len("before-reload")+len("between-pages"))
			})
			attachPageTestTab(t, production, tab.ID, "new")
			current := factory.at("new")
			if got := tab.Info().Subscribers; got != 1 {
				t.Fatalf("subscribers after the reload = %d, want 1", got)
			}
			if got := bridgedChannels(production); got != 1 {
				t.Fatalf("bridged channels after the reload = %d, want 1", got)
			}
			waitForStreamClose(t, old.bridgeTestStream)
			if err := transport.channel.send([]byte("after-reload")); err != nil {
				t.Fatal(err)
			}
			waitForProductionOutput(t, current.bridgeTestStream, "after-reload")
			for _, text := range []string{"before-reload", "between-pages", "after-reload"} {
				if got := bytes.Count(current.output(), []byte(text)); got != 1 {
					t.Fatalf("new page got %q %d times, want once: %q", text, got, current.output())
				}
			}
			if bytes.Contains(old.output(), []byte("after-reload")) || bytes.Contains(old.output(), []byte("between-pages")) {
				t.Fatalf("the replaced page still got output: %q", old.output())
			}
		})
	}
}

func TestPageReloadKeepsOtherViewsOfTheTerminal(t *testing.T) {
	production, factory, connected, _ := newPageTestProduction(t, session.KindSSH, time.Hour)
	tab := openPageTestTab(t, production, connected.ID, "old")
	factory.at("old").replacePage()
	attachPageTestTab(t, production, tab.ID, "new-1")
	attachPageTestTab(t, production, tab.ID, "new-2")
	if got := tab.Info().Subscribers; got != 2 {
		t.Fatalf("subscribers = %d, want both views of the new page", got)
	}
}

func TestSweepDetachesViewsThatNoNewPageTookOver(t *testing.T) {
	production, factory, connected, _ := newPageTestProduction(t, session.KindSSH, 10*time.Millisecond)
	tab := openPageTestTab(t, production, connected.ID, "old")
	factory.at("old").replacePage()
	waitDesktopRecovery(t, "the sweep", func() bool { return tab.Info().Subscribers == 0 && bridgedChannels(production) == 0 })
	if _, err := production.Services.Sessions.Tab(tab.ID); err != nil {
		t.Fatalf("the sweep ended the terminal: %v", err)
	}
	attachPageTestTab(t, production, tab.ID, "new")
}

func TestTemporaryTerminalSurvivesReloadsAndSweeps(t *testing.T) {
	production, factory, connected, transport := newPageTestProduction(t, session.KindLocal, time.Hour)
	bridge := production.Services.channelBridge
	tab := openPageTestTab(t, production, connected.ID, "old")
	if !tab.Info().Ephemeral {
		t.Fatal("the terminal is not temporary")
	}
	sweep := func(channelID string) {
		bridge.mu.Lock()
		channel := bridge.channels[channelID]
		bridge.mu.Unlock()
		if channel == nil {
			t.Fatalf("channel %s is not bridged", channelID)
		}
		bridge.sweepReplaced(channelID, channel)
	}
	factory.at("old").replacePage()
	sweep("old")
	// Far more output than any queue holds: without a page it must neither stall the program nor end the terminal.
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	const chunks = 160
	for range chunks {
		if err := transport.channel.send(chunk); err != nil {
			t.Fatal(err)
		}
	}
	waitDesktopRecovery(t, "the output of a terminal without a page", func() bool { return tab.ScreenSeq() == chunks*uint64(len(chunk)) })
	if _, err := production.Services.Sessions.Tab(tab.ID); err != nil {
		t.Fatalf("the temporary terminal is gone: %v", err)
	}
	attachPageTestTab(t, production, tab.ID, "new")
	if got := tab.Info().Subscribers; got != 1 {
		t.Fatalf("subscribers after the reload = %d, want 1", got)
	}
	// It still ends the usual way when its view closes.
	requireProductionNull(t, dispatchDurableTest(t, production, "terminal_detach", `{"tabId":"`+tab.ID+`","channelId":"new"}`, "", "client-a"))
	if _, err := production.Services.Sessions.Tab(tab.ID); !errors.Is(err, session.ErrTabNotFound) {
		t.Fatalf("temporary terminal after its last view = %v, want gone", err)
	}
}

func TestPageReloadResumesAPausedTemporaryTerminal(t *testing.T) {
	production, factory, connected, transport := newPageTestProduction(t, session.KindLocal, time.Hour)
	response := dispatchDurableTest(t, production, "terminal_attach", `{"sessionId":"`+connected.ID+`","cols":80,"rows":24}`, "old", "client-a")
	var attached attachedTabDTO
	requireStoreTestResponse(t, response, &attached)
	manager := production.Services.Sessions
	tab, err := manager.Tab(attached.TabID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.PauseChannelFor(t.Context(), tab.ID, "old", "client-a", attached.AttachmentID, 0); err != nil {
		t.Fatal(err)
	}
	factory.at("old").replacePage()
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	const chunks = 160
	for range chunks {
		if err := transport.channel.send(chunk); err != nil {
			t.Fatal(err)
		}
	}
	waitDesktopRecovery(t, "the output of a terminal paused by the replaced page", func() bool { return tab.ScreenSeq() == chunks*uint64(len(chunk)) })
}

func TestPageReloadDetachesAnIdleDockerExec(t *testing.T) {
	factory := &pageTestFactory{}
	execSession := newFakeStreamExecSession()
	production, err := NewProduction(t.Context(), ProductionConfig{
		Config:  Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Streams: factory.factory()},
		DataDir: t.TempDir(), Desktop: true,
		Docker: docker.NewService(docker.StaticBackends{
			SDKBackend: fakeExecDockerBackend{session: execSession}, CommandBackend: fakeExecDockerBackend{session: execSession},
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = production.Shutdown(context.Background()) })
	connected := connectLocalTerminalTest(t, production)
	var streamID string
	requireStoreTestResponse(t, dispatchDurableTest(t, production, "docker_exec_attach",
		`{"args":{"sessionId":"`+connected.ID+`","containerId":"container-1","cols":80,"rows":24}}`, "old", "client-a"), &streamID)

	factory.at("old").replacePage()
	attachPageTestTab(t, production, streamID, "new")
	waitForStreamClose(t, factory.at("old").bridgeTestStream)
	execSession.emit("after-reload\n")
	waitForProductionOutput(t, factory.at("new").bridgeTestStream, "after-reload")
}

type replacedFrameSink struct{ err error }

func (s replacedFrameSink) Send(context.Context, []byte) error { return s.err }

func TestRedeployOutputOfAReplacedPageDoesNotFail(t *testing.T) {
	if err := (unattendedSink{replacedFrameSink{ipc.ErrPageReplaced}}).Send(t.Context(), nil); err != nil {
		t.Fatalf("send = %v, want the output dropped", err)
	}
	if err := (unattendedSink{replacedFrameSink{io.ErrClosedPipe}}).Send(t.Context(), nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("send = %v, want other failures kept", err)
	}
}

func TestPageReloadClosesASharedHostTerminal(t *testing.T) {
	manager, _, conn, _ := newHostShareTestProxy(t)
	factory := &pageTestFactory{}
	call := &ipc.Call{Channel: ipc.ChannelRef{ID: "old"}, Streams: factory.factory()}
	second := newHostShareTestConn()
	manager.dial = func(context.Context, string) (hostShareConn, error) { return second, nil }
	if err := manager.Open(t.Context(), call, "device-1", "old"); err != nil {
		t.Fatal(err)
	}
	factory.at("old").replacePage()
	waitHostShareClosed(t, second.closed, "the connection of the replaced page")
	select {
	case <-conn.closed:
		t.Fatal("the shared terminal of another channel was closed")
	default:
	}
}

func TestPageReloadEndsAQuietLogTail(t *testing.T) {
	resolving, released := make(chan struct{}), make(chan struct{})
	tails := &logTailIPCService{tails: logtail.New(logtail.Config{Resolver: logtail.ResolverFunc(func(ctx context.Context, _ string) (logtail.Target, error) {
		close(resolving)
		<-ctx.Done()
		close(released)
		return logtail.Target{}, ctx.Err()
	})})}
	t.Cleanup(func() { _ = tails.Shutdown(context.Background()) })
	dispatcher := ipc.NewDispatcher()
	if err := tails.register(dispatcher); err != nil {
		t.Fatal(err)
	}
	factory := &pageTestFactory{}
	response := dispatcher.Dispatch(t.Context(), ipc.Request{
		Command: "log_tail_start", Channel: ipc.ChannelRef{ID: "old"},
		Args: json.RawMessage(`{"runId":"run-1","sources":[{"sourceId":"a","sessionId":"s","kind":"file","value":"/var/log/x"}]}`),
	}, ipc.Environment{Streams: factory.factory()})
	if !response.OK {
		t.Fatalf("log_tail_start = %+v", response.Error)
	}
	<-resolving
	factory.at("old").replacePage()
	select {
	case <-released:
	case <-time.After(3 * time.Second):
		t.Fatal("the log tail of the replaced page still runs")
	}
}

func TestTemporaryTerminalEndsWhenItsNewViewClosesDuringTheAttach(t *testing.T) {
	production, factory, connected, _ := newPageTestProduction(t, session.KindLocal, time.Hour)
	tab := openPageTestTab(t, production, connected.ID, "old")
	manager, bridge := production.Services.Sessions, production.Services.channelBridge
	attach := func(channelID string) {
		if err := bridge.Bridge(channelID); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.AttachTabFor(t.Context(), tab.ID, session.AttachOptions{ClientID: "client-a", ChannelID: channelID, ReplayBytes: -1}); err != nil {
			t.Fatal(err)
		}
	}
	factory.at("old").replacePage()

	// A view whose own page is replaced meanwhile must not end the terminal.
	attach("middle")
	factory.at("middle").replacePage()
	bridge.attached(tab.ID, "middle")
	if _, err := manager.Tab(tab.ID); err != nil {
		t.Fatalf("a second reload ended the temporary terminal: %v", err)
	}

	attach("new")
	if err := manager.DetachChannel("new"); err != nil {
		t.Fatal(err)
	}
	bridge.attached(tab.ID, "new")
	if _, err := manager.Tab(tab.ID); !errors.Is(err, session.ErrTabNotFound) {
		t.Fatalf("temporary terminal without a view = %v, want gone", err)
	}
}

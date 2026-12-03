//go:build darwin || linux

package production

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

const previewDeviceUser = "user-preview-device"

// newPreviewDeviceServer builds a server-mode Production (accounts required, no desktop) whose device connector dials
// the rig's real supervisor, as the server's fleet bridge would reach the device helper.
func newPreviewDeviceServer(t *testing.T, connector *DeviceConnectorConfig) *Production {
	t.Helper()
	production, err := NewProduction(t.Context(), ProductionConfig{
		Config:  Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Streams: ipc.StreamFactoryFuncs{Binary: (&bridgeTestFactory{}).open}},
		DataDir: durableTestDataDir(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = production.Shutdown(context.Background()) })
	production.Services.SetDeviceConnector(connector)
	return production
}

// openPreviewDeviceDesktopTab opens a durable terminal on the rig's device from a desktop Production, the sharer's side.
func openPreviewDeviceDesktopTab(t *testing.T, desktop *Production, factory *bridgeTestFactory) (string, *bridgeTestStream) {
	t.Helper()
	var connected sessionInfoDTO
	requireStoreTestResponse(t, dispatchDurableTest(t, desktop, "session_connect_device", `{"args":{"deviceId":"dev-1","name":"build-box"}}`, "", "client-a"), &connected)
	channelID := "desktop-device-channel"
	tabID := requireAttachedTabID(t, dispatchDurableTest(t, desktop, "terminal_attach", `{"sessionId":"`+connected.ID+`","cols":80,"rows":24}`, channelID, "client-a"))
	return tabID, factory.at(channelID, 0)
}

// awaitBridgeOutput waits for text on a desktop stream within a bound generous enough for the race detector.
func awaitBridgeOutput(t *testing.T, stream *bridgeTestStream, text string) {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		stream.mu.Lock()
		if bytes.Contains(bytes.Join(stream.frames, nil), []byte(text)) {
			stream.mu.Unlock()
			return
		}
		changed := stream.changed
		stream.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			t.Fatalf("stream %s output = %q, want %q", stream.id, stream.output(), text)
		}
	}
}

// awaitHubOutput reads a spectator channel until its accumulated binary output contains text.
func awaitHubOutput(t *testing.T, receiver *hub.Receiver, text string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var output []byte
	for !bytes.Contains(output, []byte(text)) {
		frame, err := receiver.Next(ctx)
		if err != nil {
			t.Fatalf("viewer output = %q, want %q: %v", output, text, err)
		}
		_ = receiver.Ack(frame.Sequence)
		if frame.Kind == hub.FrameBinary {
			output = append(output, frame.Data...)
		}
	}
}

func listDeviceTerminals(t *testing.T, rig *deviceIPCTestRig) []supervisor.Info {
	t.Helper()
	client := supervisor.NewRemoteClient(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", rig.endpoint)
	}, rig.digest)
	infos, err := client.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return infos
}

// TestDeviceTerminalHoldOutlivesTheSharersDesktop is the device preview path end to end against a real device
// supervisor: the sharer's desktop opens a durable device terminal; the server holds the same terminal through
// DeviceTerminalHolder (recovering it detached, since the server never had it open); the desktop shuts down
// completely; a preview viewer of the server-held tab still sees new output and its guest input reaches the shell.
// Faked: the device bridge dial (a unix socket straight to the supervisor), the fleet authorize hook, and the HTTP
// layer (the viewer attaches to the server's session manager directly).
func TestDeviceTerminalHoldOutlivesTheSharersDesktop(t *testing.T) {
	rig := newDeviceIPCTestRig(t)
	factory := &bridgeTestFactory{}
	desktop := newTerminalTestProduction(t, durableTestDataDir(t), factory, nil)
	desktop.Services.SetDeviceConnector(rig.connector(&sync.Map{}))
	authorized := &sync.Map{}
	server := newPreviewDeviceServer(t, rig.connector(authorized))

	tabID, desktopStream := openPreviewDeviceDesktopTab(t, desktop, factory)
	writeDurableTestCommand(t, desktop, tabID, "desktop-before-hold", "client-a")
	awaitBridgeOutput(t, desktopStream, "desktop-before-hold")

	// The server bounds each attach with a deadline and cancels it once the attach returns (ensureDeviceHold); the
	// held tab must not depend on that context.
	holdCtx, cancelHold := context.WithTimeout(t.Context(), 30*time.Second)
	holder := NewDeviceTerminalHolder(server.Services.Sessions)
	release, err := holder.HoldDeviceTerminal(holdCtx, previewDeviceUser, "dev-1", "build-box", tabID)
	cancelHold()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := authorized.Load(previewDeviceUser + ":dev-1"); !ok {
		t.Fatal("holding the terminal did not authorize the account's device connect")
	}
	if !server.Services.Sessions.DurableHeld(tabID) {
		t.Fatal("server does not hold the durable tab")
	}
	if owner, err := server.Services.Sessions.TabOwner(tabID); err != nil || owner != previewDeviceUser {
		t.Fatalf("held tab owner = %q, %v; want %s", owner, err, previewDeviceUser)
	}

	if err := desktop.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	infos := listDeviceTerminals(t, rig)
	if len(infos) != 1 || infos[0].ID != tabID || infos[0].Dead {
		t.Fatalf("device terminals after the desktop closed = %+v, want the shared terminal alive", infos)
	}

	sessions := server.Services.Sessions
	if _, err := sessions.AttachSpectator(t.Context(), tabID, session.SpectateOptions{
		ClientID: "preview-link-viewer", ChannelID: "preview-viewer-channel", ViewerID: "viewer",
	}); err != nil {
		t.Fatal(err)
	}
	receiver, err := sessions.Hub().Bind("preview-viewer-channel")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receiver.Close() })

	// The marker is assembled by the shell, so its echoed command line never matches it.
	if err := sessions.WriteGuest(t.Context(), tabID, "preview-link-viewer", []byte("printf 'guest-%s\\n' after-desktop\r"), time.Minute); err != nil {
		t.Fatal(err)
	}
	awaitHubOutput(t, receiver, "guest-after-desktop")
	if tab, err := sessions.Tab(tabID); err != nil || tab.Info().GuestControl != "preview-link-viewer" {
		t.Fatalf("guest control lookup = %v; want the viewer in control", err)
	}

	// The viewer leaving does not drop the held tab; releasing the last hold drops only the server's record.
	if err := sessions.DetachChannel("preview-viewer-channel"); err != nil {
		t.Fatal(err)
	}
	if !sessions.DurableHeld(tabID) {
		t.Fatal("hold lost when the last viewer left")
	}
	release()
	if _, err := sessions.Tab(tabID); !errors.Is(err, session.ErrTabNotFound) {
		t.Fatalf("server tab after the last release = %v, want ErrTabNotFound", err)
	}
	infos = listDeviceTerminals(t, rig)
	if len(infos) != 1 || infos[0].ID != tabID || infos[0].Dead {
		t.Fatalf("device terminals after release = %+v, want the terminal still running", infos)
	}
}

// TestDeviceTerminalHoldOfAnOpenTabOnlyUnpins pins that a hold of a terminal a browser of the same account already has
// open on the server shares that tab, and its release only unpins it: the browser's tab stays.
func TestDeviceTerminalHoldOfAnOpenTabOnlyUnpins(t *testing.T) {
	rig := newDeviceIPCTestRig(t)
	server := newPreviewDeviceServer(t, rig.connector(&sync.Map{}))
	ctx := ipc.WithUserID(t.Context(), previewDeviceUser)
	connected, err := server.Services.Sessions.ConnectFor(ctx, session.Asset{
		ID: "device/dev-1", Name: "build-box", Kind: session.KindDevice,
		Options: map[string]any{"deviceId": "dev-1", "userId": previewDeviceUser},
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := server.Services.Sessions.OpenTab(ctx, session.OpenTabOptions{
		SessionID: connected.ID, ClientID: "browser", ChannelID: "browser-channel", Cols: 80, Rows: 24,
		Durable: &session.DurableTabOptions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Durable {
		t.Fatalf("browser tab = %+v, want durable", info)
	}

	release, err := NewDeviceTerminalHolder(server.Services.Sessions).HoldDeviceTerminal(t.Context(), previewDeviceUser, "dev-1", "", info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tabs := server.Services.Sessions.ListTabs(); len(tabs) != 1 || tabs[0].SessionID != connected.ID {
		t.Fatalf("server tabs = %+v, want the browser's tab only", tabs)
	}
	if err := server.Services.Sessions.DetachChannel("browser-channel"); err != nil {
		t.Fatal(err)
	}
	release()
	if _, err := server.Services.Sessions.Tab(info.ID); err != nil {
		t.Fatalf("release of a hold on the browser's tab dropped it: %v", err)
	}
}

// TestDeviceTerminalHoldRefusesAnotherAccountsTab pins that the holder never pins a terminal another account has open.
func TestDeviceTerminalHoldRefusesAnotherAccountsTab(t *testing.T) {
	rig := newDeviceIPCTestRig(t)
	server := newPreviewDeviceServer(t, rig.connector(&sync.Map{}))
	ctx := ipc.WithUserID(t.Context(), "someone-else")
	connected, err := server.Services.Sessions.ConnectFor(ctx, session.Asset{
		ID: "device/dev-1", Kind: session.KindDevice, Options: map[string]any{"deviceId": "dev-1", "userId": "someone-else"},
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := server.Services.Sessions.OpenTab(ctx, session.OpenTabOptions{
		SessionID: connected.ID, ClientID: "browser", ChannelID: "other-channel", Cols: 80, Rows: 24,
		Durable: &session.DurableTabOptions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewDeviceTerminalHolder(server.Services.Sessions).HoldDeviceTerminal(t.Context(), previewDeviceUser, "dev-1", "", info.ID)
	if err == nil {
		t.Fatal("holder pinned another account's terminal")
	}
	if server.Services.Sessions.DurableHeld(info.ID) {
		t.Fatal("another account's terminal is held")
	}
}

// TestDeviceTerminalHoldHonorsTheCallerDeadline pins that an unreachable device fails the hold by the caller's
// deadline: the server bounds each attach (deviceHoldTimeout) while it serializes attaches of one terminal.
func TestDeviceTerminalHoldHonorsTheCallerDeadline(t *testing.T) {
	rig := newDeviceIPCTestRig(t)
	connector := rig.connector(&sync.Map{})
	connector.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	server := newPreviewDeviceServer(t, connector)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := NewDeviceTerminalHolder(server.Services.Sessions).HoldDeviceTerminal(ctx, previewDeviceUser, "dev-1", "", strings.Repeat("a", 32))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("hold of an unreachable device succeeded")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("hold of an unreachable device ignored the caller's deadline")
	}
}

package production

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	p2pclient "github.com/Hello-CTF/NexTerm/internal/p2p/client"
	"github.com/Hello-CTF/NexTerm/internal/p2p/selector"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func dispatchDevicePath(t *testing.T, dispatcher *ipc.Dispatcher, command string, args any, out any) *ipc.Error {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	response := dispatcher.Dispatch(context.Background(), ipc.Request{Command: command, Args: encoded}, ipc.Environment{})
	if !response.OK {
		return response.Error
	}
	if out != nil {
		if err := json.Unmarshal(response.Data, out); err != nil {
			t.Fatal(err)
		}
	}
	return nil
}

// The mode lives in the device's kind=device asset row: set merges it into the row the asset tree uses (keeping
// its group and deviceId), or creates an ungrouped row; get reads it back; a bad mode is refused.
func TestDeviceConnectionModeStorage(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	group, err := database.GroupCreate(ctx, store.GroupInput{Name: "racks"})
	if err != nil {
		t.Fatal(err)
	}
	grouped, err := database.AssetCreate(ctx, store.AssetInput{Kind: store.AssetKindDevice, Name: "box", GroupID: &group.ID, OptionsJSON: `{"deviceId":"dev-1"}`})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := ipc.NewDispatcher()
	if err := registerDevicePathCommands(dispatcher, &devicePathService{modes: deviceModeStore{store: database}}); err != nil {
		t.Fatal(err)
	}
	var mode deviceModeDTO
	if err := dispatchDevicePath(t, dispatcher, "fleet_device_connection_mode_get", map[string]string{"deviceId": "dev-1"}, &mode); err != nil || mode.Mode != "auto" {
		t.Fatalf("default mode = %+v %v", mode, err)
	}
	for _, want := range []string{"relay", "direct", "auto"} {
		if err := dispatchDevicePath(t, dispatcher, "fleet_device_connection_mode_set", map[string]string{"deviceId": "dev-1", "mode": want}, &mode); err != nil || mode.Mode != want {
			t.Fatalf("set %s = %+v %v", want, mode, err)
		}
		if err := dispatchDevicePath(t, dispatcher, "fleet_device_connection_mode_get", map[string]string{"deviceId": "dev-1"}, &mode); err != nil || mode.Mode != want {
			t.Fatalf("get after set %s = %+v %v", want, mode, err)
		}
	}
	row, err := database.AssetGet(ctx, grouped.ID)
	if err != nil {
		t.Fatal(err)
	}
	var options map[string]any
	_ = json.Unmarshal([]byte(row.OptionsJSON), &options)
	if row.GroupID == nil || *row.GroupID != group.ID || options["deviceId"] != "dev-1" || options[deviceConnectionModeOption] != "auto" {
		t.Fatalf("device row after set = group %v options %v", row.GroupID, options)
	}

	if err := dispatchDevicePath(t, dispatcher, "fleet_device_connection_mode_set", map[string]string{"deviceId": "dev-2", "mode": "relay"}, &mode); err != nil {
		t.Fatal(err)
	}
	rows, err := database.AssetList(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	created := 0
	for _, candidate := range rows {
		var parsed map[string]any
		_ = json.Unmarshal([]byte(candidate.OptionsJSON), &parsed)
		if candidate.Kind == store.AssetKindDevice && parsed["deviceId"] == "dev-2" {
			created++
			if candidate.GroupID != nil || parsed[deviceConnectionModeOption] != "relay" {
				t.Fatalf("created row = %+v", candidate)
			}
		}
	}
	if created != 1 {
		t.Fatalf("rows created for dev-2 = %d", created)
	}

	for _, bad := range []map[string]string{{"deviceId": "dev-1", "mode": "fast"}, {"deviceId": "", "mode": "relay"}} {
		if err := dispatchDevicePath(t, dispatcher, "fleet_device_connection_mode_set", bad, nil); err == nil || err.Code != ipc.CodeBadParam {
			t.Fatalf("set %v = %v, want bad_param", bad, err)
		}
	}
}

// Without a path manager (the browser-mode server) every device reports the relay with browser_or_share.
func TestDevicePathStatusWithoutManager(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	dispatcher := ipc.NewDispatcher()
	if err := registerDevicePathCommands(dispatcher, &devicePathService{modes: deviceModeStore{store: database}}); err != nil {
		t.Fatal(err)
	}
	var status p2pclient.DevicePathStatus
	if err := dispatchDevicePath(t, dispatcher, "fleet_device_path_status", map[string]string{"deviceId": "dev-1"}, &status); err != nil {
		t.Fatal(err)
	}
	if status.Path != p2pclient.PathRelay || status.Reason != p2pclient.ReasonBrowserOrShare || status.Mode != "auto" || status.DeviceID != "dev-1" {
		t.Fatalf("status = %+v", status)
	}
	var diag p2pclient.DeviceP2PDiagnostics
	if err := dispatchDevicePath(t, dispatcher, "fleet_device_p2p_diagnostics", map[string]string{"deviceId": "dev-1"}, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Status != status || diag.RecentSwitches == nil {
		t.Fatalf("diagnostics = %+v", diag)
	}
}

// A desktop assembled through NewProduction keeps its path manager: status and diagnostics come from the
// manager rather than browser_or_share, and setting a mode notifies a live device loop.
func TestDesktopProductionDevicePathsComposed(t *testing.T) {
	pathEvents := make(chan p2pclient.DevicePathStatus, 16)
	emitter := ipc.EmitterFunc(func(_ context.Context, event ipc.Event) error {
		if event.Event == ipc.TopicDevicePath {
			if status, ok := event.Payload.(p2pclient.DevicePathStatus); ok {
				pathEvents <- status
			}
		}
		return nil
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	production, err := NewProduction(t.Context(), ProductionConfig{
		Config: Config{Logger: logger, Events: emitter}, DataDir: t.TempDir(), Desktop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if production.Services.DevicePaths == nil {
		t.Fatal("desktop production lost its DevicePaths manager")
	}
	deviceConfig := production.Services.sshConnector.device.Load()
	if deviceConfig == nil || deviceConfig.Dial == nil {
		t.Fatal("desktop SSH connector is missing its device bridge dialer")
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = production.Shutdown(context.Background())
		}
	})

	ctx := context.Background()
	var status p2pclient.DevicePathStatus
	if err := dispatchDevicePath(t, production.Dispatcher, "fleet_device_path_status", map[string]string{"deviceId": "dev-1"}, &status); err != nil {
		t.Fatal(err)
	}
	if status.Path != p2pclient.PathRelay || status.Reason == p2pclient.ReasonBrowserOrShare || status.Mode != "auto" {
		t.Fatalf("desktop status = %+v, want manager status rather than browser_or_share", status)
	}
	var diag p2pclient.DeviceP2PDiagnostics
	if err := dispatchDevicePath(t, production.Dispatcher, "fleet_device_p2p_diagnostics", map[string]string{"deviceId": "dev-1"}, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Status.Reason == p2pclient.ReasonBrowserOrShare || diag.RecentSwitches == nil {
		t.Fatalf("desktop diagnostics = %+v", diag)
	}

	// An unlinked dial fails, but still registers the device with the manager so ModeChanged reaches its loop.
	if _, err := production.Services.DevicePaths.Dial(ctx, "dev-1", "terminal"); err == nil {
		t.Fatal("unlinked dial unexpectedly succeeded")
	}
	var mode deviceModeDTO
	if err := dispatchDevicePath(t, production.Dispatcher, "fleet_device_connection_mode_set", map[string]string{"deviceId": "dev-1", "mode": "relay"}, &mode); err != nil || mode.Mode != "relay" {
		t.Fatalf("set relay = %+v %v", mode, err)
	}
	deadline := time.After(5 * time.Second)
wait:
	for {
		select {
		case got := <-pathEvents:
			if got.DeviceID == "dev-1" && got.Path == p2pclient.PathRelay && got.Mode == "relay" && got.Reason == p2pclient.ReasonModeRelay {
				break wait
			}
		case <-deadline:
			t.Fatal("manager was not notified of the mode change")
		}
	}

	if err := dispatchDevicePath(t, production.Dispatcher, "fleet_device_path_status", map[string]string{"deviceId": "dev-1"}, &status); err != nil {
		t.Fatal(err)
	}
	if status.Mode != "relay" || status.Reason != p2pclient.ReasonModeRelay {
		t.Fatalf("status after mode change = %+v", status)
	}
	if err := production.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if _, err := production.Services.DevicePaths.Dial(ctx, "dev-2", "terminal"); err == nil {
		t.Fatal("manager kept accepting dials after shutdown")
	}
}

// A server assembly has no path manager and keeps reporting browser_or_share.
func TestServerProductionDevicePathsRelayOnly(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	production, err := NewProduction(t.Context(), ProductionConfig{
		Config: Config{Logger: logger}, DataDir: t.TempDir(), Desktop: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if production.Services.DevicePaths != nil {
		t.Fatal("server production must not own a DevicePaths manager")
	}
	var status p2pclient.DevicePathStatus
	if err := dispatchDevicePath(t, production.Dispatcher, "fleet_device_path_status", map[string]string{"deviceId": "dev-1"}, &status); err != nil {
		t.Fatal(err)
	}
	if status.Path != p2pclient.PathRelay || status.Reason != p2pclient.ReasonBrowserOrShare {
		t.Fatalf("server status = %+v", status)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = production.Shutdown(context.Background()) })
}

// Cached modes skip the store scan until the TTL passes (so external asset edits and sync applies converge),
// SetMode publishes its write at once, and entries never cross owners.
func TestDeviceModeStoreCache(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	row, err := database.AssetCreate(ctx, store.AssetInput{Kind: store.AssetKindDevice, Name: "box", OptionsJSON: `{"deviceId":"dev-1","p2pMode":"relay"}`})
	if err != nil {
		t.Fatal(err)
	}
	modes := newDeviceModeStore(database)
	var mu sync.Mutex
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	modes.cache.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	if got, err := modes.Mode(ctx, "dev-1"); err != nil || got != selector.ModeRelay {
		t.Fatalf("initial mode = %q %v", got, err)
	}
	direct := `{"deviceId":"dev-1","p2pMode":"direct"}`
	if _, err := database.AssetUpdate(ctx, row.ID, store.AssetPatch{OptionsJSON: &direct}); err != nil {
		t.Fatal(err)
	}
	if got, err := modes.Mode(ctx, "dev-1"); err != nil || got != selector.ModeRelay {
		t.Fatalf("mode within TTL after external edit = %q %v, want cached relay", got, err)
	}
	advance(deviceModeCacheTTL + time.Millisecond)
	if got, err := modes.Mode(ctx, "dev-1"); err != nil || got != selector.ModeDirect {
		t.Fatalf("mode after TTL = %q %v, want refreshed direct", got, err)
	}
	if err := modes.SetMode(ctx, "dev-1", "", selector.ModeRelay); err != nil {
		t.Fatal(err)
	}
	if got, err := modes.Mode(ctx, "dev-1"); err != nil || got != selector.ModeRelay {
		t.Fatalf("mode right after SetMode = %q %v, want relay", got, err)
	}
	if err := database.AssetDelete(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	advance(deviceModeCacheTTL + time.Millisecond)
	if got, err := modes.Mode(ctx, "dev-1"); err != nil || got != selector.ModeAuto {
		t.Fatalf("mode after delete and TTL = %q %v, want auto", got, err)
	}

	ctxA := ipc.WithUserID(ctx, "user-a")
	ctxB := ipc.WithUserID(ctx, "user-b")
	if err := modes.SetMode(ctxA, "dev-shared", "", selector.ModeRelay); err != nil {
		t.Fatal(err)
	}
	if err := modes.SetMode(ctxB, "dev-shared", "", selector.ModeDirect); err != nil {
		t.Fatal(err)
	}
	if got, err := modes.Mode(ctxA, "dev-shared"); err != nil || got != selector.ModeRelay {
		t.Fatalf("user-a mode = %q %v", got, err)
	}
	if got, err := modes.Mode(ctxB, "dev-shared"); err != nil || got != selector.ModeDirect {
		t.Fatalf("user-b mode = %q %v", got, err)
	}
}

func TestDeviceModeStoreConcurrent(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	modes := newDeviceModeStore(database)
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for step := 0; step < 20; step++ {
				deviceID := fmt.Sprintf("dev-%d-%d", worker, step%3)
				want := selector.ModeRelay
				if (worker+step)%2 == 0 {
					want = selector.ModeDirect
				}
				if err := modes.SetMode(ctx, deviceID, "", want); err != nil {
					t.Error(err)
					return
				}
				got, err := modes.Mode(ctx, deviceID)
				if err != nil || got != want {
					t.Errorf("Mode(%s) = %q %v, want %q", deviceID, got, err, want)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
}

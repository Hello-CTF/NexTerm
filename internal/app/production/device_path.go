package production

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fleet/agent"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	p2pclient "github.com/Hello-CTF/NexTerm/internal/p2p/client"
	"github.com/Hello-CTF/NexTerm/internal/p2p/selector"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// The connection mode of a device lives in the options of its kind=device asset row (the row that also records
// the device's group), under deviceConnectionModeOption, so it syncs with the other asset options. The path
// manager reads it through a short-TTL cache rather than a session snapshot, so local edits and sync applies
// take effect without reconnecting.
const deviceConnectionModeOption = "p2pMode"

// devicePathNetworkPoll is how often the local addresses are compared to notice a network change, which resets
// the direct-connection retry backoff.
const devicePathNetworkPoll = 15 * time.Second

// deviceModeCacheTTL bounds how long a cached mode can lag behind an asset edit or sync apply made outside SetMode.
const deviceModeCacheTTL = 3 * time.Second

// deviceModeCacheMaxEntries triggers an opportunistic sweep of expired entries.
const deviceModeCacheMaxEntries = 256

type deviceModeCacheKey struct {
	owner    string
	deviceID string
}

type deviceModeCacheEntry struct {
	mode      selector.Mode
	expiresAt time.Time
}

// deviceModeCache keeps per-device mode lookups off the store's full kind=device scan on every P2P ping.
type deviceModeCache struct {
	mu      sync.Mutex
	now     func() time.Time
	ttl     time.Duration
	entries map[deviceModeCacheKey]deviceModeCacheEntry
}

func newDeviceModeCache() *deviceModeCache {
	return &deviceModeCache{now: time.Now, ttl: deviceModeCacheTTL, entries: make(map[deviceModeCacheKey]deviceModeCacheEntry)}
}

func (c *deviceModeCache) clock() func() time.Time {
	if c.now != nil {
		return c.now
	}
	return time.Now
}

func (c *deviceModeCache) get(owner, deviceID string) (selector.Mode, bool) {
	if c == nil {
		return "", false
	}
	key := deviceModeCacheKey{owner: owner, deviceID: deviceID}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return "", false
	}
	if c.ttl <= 0 || !c.clock()().Before(entry.expiresAt) {
		delete(c.entries, key)
		return "", false
	}
	return entry.mode, true
}

func (c *deviceModeCache) put(owner, deviceID string, mode selector.Mode) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[deviceModeCacheKey]deviceModeCacheEntry)
	}
	now := c.clock()()
	if len(c.entries) >= deviceModeCacheMaxEntries {
		for key, entry := range c.entries {
			if !now.Before(entry.expiresAt) {
				delete(c.entries, key)
			}
		}
	}
	c.entries[deviceModeCacheKey{owner: owner, deviceID: deviceID}] = deviceModeCacheEntry{mode: mode, expiresAt: now.Add(c.ttl)}
}

// deviceModeStore reads and writes the stored connection mode of devices.
type deviceModeStore struct {
	store *store.Store
	cache *deviceModeCache
}

func newDeviceModeStore(database *store.Store) deviceModeStore {
	return deviceModeStore{store: database, cache: newDeviceModeCache()}
}

// row returns the kind=device asset row of deviceID the asset tree uses (the oldest live one), or nil.
func (s deviceModeStore) row(ctx context.Context, deviceID string) (*store.AssetRow, map[string]any, error) {
	rows, err := s.store.AssetListKind(ctx, store.AssetKindDevice)
	if err != nil {
		return nil, nil, err
	}
	var found *store.AssetRow
	var options map[string]any
	for index := range rows {
		row := &rows[index]
		if row.Kind != store.AssetKindDevice {
			continue
		}
		parsed := map[string]any{}
		if row.OptionsJSON != "" {
			if err := json.Unmarshal([]byte(row.OptionsJSON), &parsed); err != nil {
				continue
			}
		}
		if id, _ := parsed["deviceId"].(string); id != deviceID {
			continue
		}
		if found == nil || row.CreatedAt < found.CreatedAt {
			found, options = row, parsed
		}
	}
	return found, options, nil
}

// Mode is the stored mode; auto when none is stored.
func (s deviceModeStore) Mode(ctx context.Context, deviceID string) (selector.Mode, error) {
	owner := ipc.OwnerID(ctx)
	if mode, ok := s.cache.get(owner, deviceID); ok {
		return mode, nil
	}
	_, options, err := s.row(ctx, deviceID)
	if err != nil {
		return selector.ModeAuto, err
	}
	text, _ := options[deviceConnectionModeOption].(string)
	mode := selector.ParseMode(text)
	s.cache.put(owner, deviceID, mode)
	return mode, nil
}

// SetMode stores mode, merging it into the existing row's options or creating an ungrouped row.
func (s deviceModeStore) SetMode(ctx context.Context, deviceID, name string, mode selector.Mode) error {
	row, options, err := s.row(ctx, deviceID)
	if err != nil {
		return err
	}
	if row == nil {
		if name == "" {
			name = deviceID
		}
		encoded, err := json.Marshal(map[string]any{"deviceId": deviceID, deviceConnectionModeOption: string(mode)})
		if err != nil {
			return err
		}
		if _, err := s.store.AssetCreate(ctx, store.AssetInput{Kind: store.AssetKindDevice, Name: name, OptionsJSON: string(encoded)}); err != nil {
			return err
		}
		s.cache.put(ipc.OwnerID(ctx), deviceID, mode)
		return nil
	}
	if options == nil {
		options = map[string]any{}
	}
	options[deviceConnectionModeOption] = string(mode)
	encoded, err := json.Marshal(options)
	if err != nil {
		return err
	}
	text := string(encoded)
	if _, err := s.store.AssetUpdate(ctx, row.ID, store.AssetPatch{OptionsJSON: &text}); err != nil {
		return err
	}
	s.cache.put(ipc.OwnerID(ctx), deviceID, mode)
	return nil
}

// devicePathBackend gives the path manager the linked server and the stored modes.
type devicePathBackend struct {
	remote *syncservice.RemoteProxy
	modes  deviceModeStore
}

func (b devicePathBackend) DialRelay(ctx context.Context, deviceID, purpose string, resume bool) (net.Conn, bool, error) {
	return b.remote.DialDeviceBridgeCarrier(ctx, deviceID, purpose, resume)
}

func (b devicePathBackend) DialSignal(ctx context.Context, deviceID string) (net.Conn, error) {
	return b.remote.DialDeviceSignal(ctx, deviceID)
}

func (b devicePathBackend) Config(ctx context.Context) (*agent.P2PConfig, error) {
	return b.remote.P2PConfig(ctx)
}

func (b devicePathBackend) Grant(ctx context.Context, deviceID string, clientPub ed25519.PublicKey) (*p2pclient.Grant, error) {
	return b.remote.P2PGrant(ctx, deviceID, clientPub)
}

func (b devicePathBackend) DeviceKeyState(ctx context.Context, deviceID string) (string, error) {
	return b.remote.DeviceP2PKeyState(ctx, deviceID)
}

func (b devicePathBackend) Mode(ctx context.Context, deviceID string) (selector.Mode, error) {
	return b.modes.Mode(ctx, deviceID)
}

func (b devicePathBackend) Endpoint(ctx context.Context) (p2pclient.Endpoint, error) {
	return b.remote.P2PEndpoint(ctx)
}

// newDevicePathManager builds the desktop and mobile path manager; status changes go out on fleet://device-path.
func newDevicePathManager(remote *syncservice.RemoteProxy, modes deviceModeStore, events ipc.Emitter, logger *slog.Logger) *p2pclient.Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return p2pclient.New(devicePathBackend{remote: remote, modes: modes}, p2pclient.Options{
		Logger: logger.With("component", "device-path"),
		Emit: func(status p2pclient.DevicePathStatus) {
			if events != nil {
				_ = ipc.Emit(context.Background(), events, ipc.TopicDevicePath, status)
			}
		},
	})
}

type deviceModeRequest struct {
	DeviceID string `json:"deviceId"`
	Mode     string `json:"mode"`
}

type deviceModeDTO struct {
	Mode string `json:"mode"`
}

type devicePathRequest struct {
	DeviceID string `json:"deviceId"`
}

// devicePathService answers the connection-mode and path IPC. Without a manager (the browser-mode server, where
// the server process is the bridge client) every device reports the relay with reason browser_or_share.
type devicePathService struct {
	manager *p2pclient.Manager
	modes   deviceModeStore
	// deviceName names a new device row; nil leaves the device id.
	deviceName func(ctx context.Context, deviceID string) string
}

func (s *devicePathService) relayOnly(ctx context.Context, deviceID string) p2pclient.DevicePathStatus {
	mode, _ := s.modes.Mode(ctx, deviceID)
	return p2pclient.DevicePathStatus{DeviceID: deviceID, Mode: string(mode), Path: p2pclient.PathRelay, Reason: p2pclient.ReasonBrowserOrShare}
}

func (s *devicePathService) status(ctx context.Context, deviceID string) p2pclient.DevicePathStatus {
	if s.manager == nil {
		return s.relayOnly(ctx, deviceID)
	}
	return s.manager.Status(ctx, deviceID)
}

func (s *devicePathService) diagnostics(ctx context.Context, deviceID string) p2pclient.DeviceP2PDiagnostics {
	if s.manager == nil {
		status := s.relayOnly(ctx, deviceID)
		return p2pclient.DeviceP2PDiagnostics{Status: status, LocalNAT: "unknown", RemoteNAT: "unknown", RecentSwitches: []p2pclient.PathSwitch{}, Policy: p2pclient.P2PPolicy{Mode: status.Mode}}
	}
	return s.manager.Diagnostics(ctx, deviceID)
}

func validDeviceMode(text string) (selector.Mode, bool) {
	switch selector.Mode(text) {
	case selector.ModeAuto, selector.ModeRelay, selector.ModeDirect:
		return selector.Mode(text), true
	}
	return "", false
}

func registerDevicePathCommands(dispatcher *ipc.Dispatcher, service *devicePathService) error {
	requireDevice := func(deviceID string) error {
		if strings.TrimSpace(deviceID) == "" {
			return ipc.BadParam(msg.New("deviceId cannot be empty"))
		}
		return nil
	}
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "fleet_device_connection_mode_get", func(ctx context.Context, _ *ipc.Call, input devicePathRequest) (deviceModeDTO, error) {
				if err := requireDevice(input.DeviceID); err != nil {
					return deviceModeDTO{}, err
				}
				mode, err := service.modes.Mode(ctx, input.DeviceID)
				return deviceModeDTO{Mode: string(mode)}, err
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fleet_device_connection_mode_set", func(ctx context.Context, _ *ipc.Call, input deviceModeRequest) (deviceModeDTO, error) {
				if err := requireDevice(input.DeviceID); err != nil {
					return deviceModeDTO{}, err
				}
				mode, ok := validDeviceMode(input.Mode)
				if !ok {
					return deviceModeDTO{}, ipc.BadParam(msg.New("The connection mode must be auto, relay or direct"))
				}
				name := ""
				if service.deviceName != nil {
					name = service.deviceName(ctx, input.DeviceID)
				}
				if err := service.modes.SetMode(ctx, input.DeviceID, name, mode); err != nil {
					return deviceModeDTO{}, err
				}
				if service.manager != nil {
					service.manager.ModeChanged(input.DeviceID)
				}
				return deviceModeDTO{Mode: string(mode)}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fleet_device_path_status", func(ctx context.Context, _ *ipc.Call, input devicePathRequest) (p2pclient.DevicePathStatus, error) {
				if err := requireDevice(input.DeviceID); err != nil {
					return p2pclient.DevicePathStatus{}, err
				}
				return service.status(ctx, input.DeviceID), nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "fleet_device_p2p_diagnostics", func(ctx context.Context, _ *ipc.Call, input devicePathRequest) (p2pclient.DeviceP2PDiagnostics, error) {
				if err := requireDevice(input.DeviceID); err != nil {
					return p2pclient.DeviceP2PDiagnostics{}, err
				}
				return service.diagnostics(ctx, input.DeviceID), nil
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

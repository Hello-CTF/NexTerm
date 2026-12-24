package guard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const PermissionSettingKey = "ai.permission"

const DevicePermissionSettingKey = "ai.device_permission"

// Sentinel validation errors for device permission modes; IPC layers classify
// them with errors.Is instead of matching error text.
var (
	ErrDeviceModeInvalid        = msg.New("Permission mode must be one of read_only/read_write/silent/full_access/unattended")
	ErrDeviceModeDeviceRequired = msg.New("The device permission mode is missing the device ID")
)

func PermissionSettingKeyForUser(ctx context.Context) string {
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return PermissionSettingKey + ".user." + userID
	}
	return PermissionSettingKey
}

func DevicePermissionSettingKeyForUser(ctx context.Context) string {
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return DevicePermissionSettingKey + ".user." + userID
	}
	return DevicePermissionSettingKey
}

// DeviceModeClockSettingKeyForUser names the per-device revision map that
// accompanies the device mode map: {deviceID: lastChangedMS}. Sync uses it as
// each mode's LWW clock, so changing one device's mode never lets a stale value
// of another device win. Absent entries fall back to the mode map's revision.
func DeviceModeClockSettingKeyForUser(ctx context.Context) string {
	return DevicePermissionSettingKeyForUser(ctx) + ".clocks"
}

type Settings interface {
	SettingGet(context.Context, string) (string, bool, error)
	SettingSet(context.Context, string, string) error
}

type TargetValidator func(context.Context, string) error
type MutationValidator func(context.Context) error

// EnvironmentResolver resolves the environment name of a target asset from
// server-side state; it is the only source of environment evidence for the
// production classification, never client claims.
type EnvironmentResolver func(context.Context, string) (string, error)

type options struct {
	shared                 bool
	targetValidator        TargetValidator
	mutationValidator      MutationValidator
	environmentResolver    EnvironmentResolver
	revalidationAfterState func()
}

type Option func(*options)

func WithShared(shared bool) Option {
	return func(options *options) { options.shared = shared }
}

func WithTargetValidator(validator TargetValidator) Option {
	return func(options *options) { options.targetValidator = validator }
}

func WithMutationValidator(validator MutationValidator) Option {
	return func(options *options) { options.mutationValidator = validator }
}

func WithEnvironmentResolver(resolver EnvironmentResolver) Option {
	return func(options *options) { options.environmentResolver = resolver }
}

// WithRevalidationAfterState registers a hook after loading the current authorization state.
func WithRevalidationAfterState(hook func()) Option {
	return func(options *options) { options.revalidationAfterState = hook }
}

type permissionState struct {
	config Config
	modes  map[string]Mode
}

type Manager struct {
	settings        Settings
	shared          bool
	targetValidator TargetValidator
	mu              sync.RWMutex
	states          map[string]*permissionState
}

func NewManager(ctx context.Context, settings Settings, opts ...Option) (*Manager, error) {
	configuration := options{shared: true}
	for _, apply := range opts {
		apply(&configuration)
	}
	manager := &Manager{settings: settings, shared: configuration.shared, targetValidator: configuration.targetValidator, states: map[string]*permissionState{}}
	if _, err := owner.ID(ctx, manager.shared); err == nil {
		if err := manager.Reload(ctx); err != nil {
			return nil, err
		}
	}
	return manager, nil
}

// GeneralConfig is what applies to hosts without a mode of their own. An account whose settings were deleted from the
// server starts with read-only when they were stricter than the default, see package restricted. If it had rules of its
// own, what they could have matched is refused, also after settings without any rule arrived from an app. If a host had a
// stricter mode, read-only counts instead of any general setting that arrives.
func GeneralConfig(ctx context.Context, settings interface {
	SettingGet(context.Context, string) (string, bool, error)
}) (Config, error) {
	config := Config{Mode: ReadWrite, DangerRules: []string{}}
	raw, found, err := settings.SettingGet(ctx, PermissionSettingKeyForUser(ctx))
	if err != nil {
		return Config{}, err
	}
	if found {
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &config); err != nil {
				return Config{}, err
			}
		}
		config = config.Normalized()
	}
	mark, marked, err := restricted.In(ctx, settings, restricted.Permission)
	if err != nil {
		return Config{}, err
	}
	if marked {
		rules, host, _ := restricted.Parts(mark)
		config.rulesLost = rules
		if host || !found {
			config.Mode = ReadOnly
		}
	}
	return config, nil
}

// Restriction returns the mark that has to replace the stored general setting and the stored modes of the hosts, or ""
// if they let the assistant do at least what it may without any settings. A host counts when its mode is stricter than
// the default or than the general one. What cannot be read counts as the strictest.
func Restriction(general, modes string) string {
	config := Config{Mode: ReadWrite}
	rules, host := false, false
	if general != "" {
		if json.Unmarshal([]byte(general), &config) != nil {
			// Nobody knows the mode, so every host that did not allow everything may have been stricter.
			config, rules = Config{Mode: FullAccess}, true
		}
		config = config.Normalized()
		rules = rules || len(config.DangerRules) > 0
	}
	if modes != "" {
		var hosts map[string]Mode
		host = json.Unmarshal([]byte(modes), &hosts) != nil
		for _, mode := range hosts {
			host = host || ReadWrite.LooserThan(mode) || config.Mode.LooserThan(mode)
		}
	}
	if !rules && !host && !ReadWrite.LooserThan(config.Mode) {
		return ""
	}
	return restricted.Of(rules, host)
}

func loadPermission(ctx context.Context, settings Settings) (permissionState, error) {
	result := permissionState{modes: make(map[string]Mode)}
	var err error
	if result.config, err = GeneralConfig(ctx, settings); err != nil {
		return permissionState{}, err
	}
	raw, found, err := settings.SettingGet(ctx, DevicePermissionSettingKeyForUser(ctx))
	if err != nil {
		return permissionState{}, err
	}
	if found && raw != "" {
		if err := json.Unmarshal([]byte(raw), &result.modes); err != nil {
			return permissionState{}, err
		}
		for deviceID, mode := range result.modes {
			if !mode.Valid() {
				delete(result.modes, deviceID)
			}
		}
	}
	return result, nil
}

func (m *Manager) stateFor(ctx context.Context) (*permissionState, error) {
	ownerID, err := owner.ID(ctx, m.shared)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateForLocked(ctx, ownerID)
}

func (m *Manager) stateForLocked(ctx context.Context, ownerID string) (*permissionState, error) {
	if entry, ok := m.states[ownerID]; ok {
		return entry, nil
	}
	entry, err := loadPermission(ctx, m.settings)
	if err != nil {
		return nil, err
	}
	m.states[ownerID] = &entry
	return &entry, nil
}

func (m *Manager) Snapshot(ctx context.Context) (Config, error) {
	entry, err := m.stateFor(ctx)
	if err != nil {
		return Config{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return entry.config.Normalized(), nil
}

func (m *Manager) Reload(ctx context.Context) error {
	ownerID, err := owner.ID(ctx, m.shared)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, err := loadPermission(ctx, m.settings)
	if err != nil {
		delete(m.states, ownerID)
		return err
	}
	m.states[ownerID] = &entry
	return nil
}

func (m *Manager) Get(ctx context.Context) (Config, error) {
	return m.Snapshot(ctx)
}

func (m *Manager) Set(ctx context.Context, config Config) error {
	ownerID, err := owner.ID(ctx, m.shared)
	if err != nil {
		return err
	}
	config = config.Normalized()
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, err := m.stateForLocked(ctx, ownerID)
	if err != nil {
		return err
	}
	if config.rulesLost, err = m.saveGeneral(ctx, config); err != nil {
		return err
	}
	entry.config = config
	return nil
}

// saveGeneral stores the general setting, and with it ends the restriction of an account whose settings were deleted. It
// reports whether the block rules still count as lost.
//
// While the mode of a host is lost, the interface shows read-only and sends it along with a new block rule, so read-only
// is no choice of the user: the stored mode stays, and only the lost rules end. Without a stored mode read-only is
// stored, because any other one could loosen the apps it is sent to.
func (m *Manager) saveGeneral(ctx context.Context, config Config) (rulesLost bool, err error) {
	key := PermissionSettingKeyForUser(ctx)
	mark, marked, err := restricted.In(ctx, m.settings, restricted.Permission)
	if err != nil {
		return false, err
	}
	rules, host, known := restricted.Parts(mark)
	keep := marked && host && config.Mode == ReadOnly
	if keep {
		raw, _, err := m.settings.SettingGet(ctx, key)
		if err != nil {
			return false, err
		}
		if raw != "" {
			var stored Config
			if err := json.Unmarshal([]byte(raw), &stored); err != nil {
				return false, err
			}
			config.Mode = stored.Normalized().Mode
		}
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return false, err
	}
	value := string(encoded)
	if !marked || keep && (!rules || !known) {
		// A mark of a later version stays as it is.
		return keep && rules, m.settings.SettingSet(ctx, key, value)
	}
	userID, _ := ipc.UserIDFromContext(ctx)
	markKey := restricted.Key(restricted.Permission, userID)
	if keep {
		replacer, ok := m.settings.(interface {
			SettingSetAndReplace(ctx context.Context, key, value, existing, replacement string) error
		})
		if !ok {
			return false, errors.New("the settings store cannot change a restriction")
		}
		return false, replacer.SettingSetAndReplace(ctx, key, value, markKey, restricted.Of(false, host))
	}
	batch, ok := m.settings.(interface {
		SettingSetManyDelete(context.Context, map[string]string, ...string) error
	})
	if !ok {
		return false, errors.New("the settings store cannot end a restriction")
	}
	return false, batch.SettingSetManyDelete(ctx, map[string]string{key: value}, markKey)
}

// Valid reports whether the mode is one this build understands.
func (m Mode) Valid() bool {
	return m == ReadOnly || m == ReadWrite || m == Silent || m == FullAccess || m == Unattended
}

// modeRanks orders the modes by what they let the assistant do without the user. Nothing lifts a denial of read-only, while
// a rule can lift one of an unattended run.
var modeRanks = map[Mode]int{ReadOnly: 0, Unattended: 1, ReadWrite: 2, Silent: 3, FullAccess: 4}

// LooserThan reports whether m lets the assistant do more than other. An unknown mode counts as the default one.
func (m Mode) LooserThan(other Mode) bool {
	return modeRanks[Config{Mode: m}.Normalized().Mode] > modeRanks[Config{Mode: other}.Normalized().Mode]
}

func (m *Manager) DeviceMode(ctx context.Context, deviceID string) (Mode, bool, error) {
	entry, err := m.stateFor(ctx)
	if err != nil {
		return "", false, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	mode, ok := entry.modes[deviceID]
	return mode, ok, nil
}

// WithDeviceMode applies the per-device mode override, but never relaxes an
// unattended run. Only the context marker identifies such a run; a globally
// configured Unattended mode without the marker is still overridden by the device mode.
func (m *Manager) WithDeviceMode(ctx context.Context, config Config, deviceID string) (Config, error) {
	if deviceID == "" {
		return config, nil
	}
	mode, ok, err := m.DeviceMode(ctx, deviceID)
	if err != nil {
		return Config{}, err
	}
	if ok {
		if m.targetValidator != nil {
			if err := m.targetValidator(ctx, deviceID); err != nil {
				return Config{}, err
			}
		}
		if UnattendedFrom(ctx) {
			config.Mode = Unattended
		} else {
			config.Mode = mode
		}
	}
	return config, nil
}

func (m *Manager) SetDeviceMode(ctx context.Context, deviceID string, mode Mode) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return ErrDeviceModeDeviceRequired
	}
	if mode != "" && !mode.Valid() {
		return ErrDeviceModeInvalid
	}
	ownerID, err := owner.ID(ctx, m.shared)
	if err != nil {
		return err
	}
	if mode != "" && m.targetValidator != nil {
		if err := m.targetValidator(ctx, deviceID); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, err := m.stateForLocked(ctx, ownerID)
	if err != nil {
		return err
	}
	_, existed := entry.modes[deviceID]
	next := make(map[string]Mode, len(entry.modes)+1)
	for id, value := range entry.modes {
		next[id] = value
	}
	if mode == "" {
		if !existed {
			return nil
		}
		delete(next, deviceID)
	} else {
		next[deviceID] = mode
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return err
	}
	clocks, changedAt, err := m.nextDeviceModeClocks(ctx, deviceID, existed, mode == "")
	if err != nil {
		return err
	}
	values := map[string]string{
		DevicePermissionSettingKeyForUser(ctx): string(encoded),
		DeviceModeClockSettingKeyForUser(ctx):  clocks,
	}
	if err := writeSettings(ctx, m.settings, values); err != nil {
		return err
	}
	entry.modes = next
	if mode == "" {
		if err := recordAIGrantTombstone(ctx, m.settings, AIGrantSyncModePrefix+deviceID, changedAt); err != nil {
			return err
		}
	}
	return nil
}

// nextDeviceModeClocks returns the encoded clock map after deviceID's mode was
// changed (or removed) now, and when the mode it had was set. Unreadable clock
// data is rebuilt rather than blocking a permission change.
func (m *Manager) nextDeviceModeClocks(ctx context.Context, deviceID string, existed, removed bool) (string, int64, error) {
	clocks := map[string]int64{}
	raw, found, err := m.settings.SettingGet(ctx, DeviceModeClockSettingKeyForUser(ctx))
	if err != nil {
		return "", 0, err
	}
	if found && raw != "" && json.Unmarshal([]byte(raw), &clocks) != nil || clocks == nil {
		clocks = map[string]int64{}
	}
	previous := clocks[deviceID]
	if reader, ok := m.settings.(settingClock); ok && existed && previous <= 0 {
		// Sync dates a mode without a clock of its own by the row.
		if previous, _, err = reader.SettingUpdatedAt(ctx, DevicePermissionSettingKeyForUser(ctx)); err != nil {
			return "", 0, err
		}
	}
	if removed {
		delete(clocks, deviceID)
	} else if clocks[deviceID], err = nextGrantTime(ctx, m.settings, AIGrantSyncModePrefix+deviceID, ids.NowMS(), previous); err != nil {
		return "", 0, err
	}
	encoded, err := json.Marshal(clocks)
	return string(encoded), previous, err
}

// settingClock is implemented by the store: reads when a row was last written.
type settingClock interface {
	SettingUpdatedAt(ctx context.Context, key string) (int64, bool, error)
}

type settingsBatchWriter interface {
	SettingSetMany(context.Context, map[string]string) error
}

// writeSettings stores values atomically when the backend can, else one by one.
func writeSettings(ctx context.Context, settings Settings, values map[string]string) error {
	if batch, ok := settings.(settingsBatchWriter); ok {
		return batch.SettingSetMany(ctx, values)
	}
	for key, value := range values {
		if err := settings.SettingSet(ctx, key, value); err != nil {
			return err
		}
	}
	return nil
}

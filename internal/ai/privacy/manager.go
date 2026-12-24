package privacy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ai/privacy/inference"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type Settings interface {
	SettingGet(context.Context, string) (string, bool, error)
	SettingSet(context.Context, string, string) error
}

type Engine interface {
	Detector
	Close() error
}
type EngineLoader func(context.Context, string, Installation) (Engine, error)

// maxCachedEngines bounds resident compiled models; each holds hundreds of MiB.
const maxCachedEngines = 2

type cachedEngine struct {
	engine Engine
	used   uint64
}

type Config struct {
	Enabled   bool      `json:"enabled"`
	Precision Precision `json:"precision"`
	Revision  string    `json:"revision"`
	Version   string    `json:"version"`
}

type savedConfig struct {
	Config
	Seed string `json:"seed,omitempty"`
	// restricted: the filter is on only because the settings of the account were deleted from the server while it was on.
	restricted bool
}

type DownloadState struct {
	Running   bool             `json:"running"`
	Precision Precision        `json:"precision"`
	Progress  DownloadProgress `json:"progress"`
	// Error is a fixed summary; Detail carries the raw cause as secondary text.
	Error    string `json:"error,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Canceled bool   `json:"canceled,omitempty"`
	// Completed names the release installed by the last finished download.
	Completed *ModelRelease `json:"completed,omitempty"`
}

// SelectionStatus reports the configured model's health without hashing it.
type SelectionStatus struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
}

type Status struct {
	Config    Config         `json:"config"`
	Installed []Installation `json:"installed"`
	Download  DownloadState  `json:"download"`
	Latest    *ModelRelease  `json:"latest,omitempty"`
	// LatestSizes is the download size of Latest's FP32 files, when known.
	LatestSizes map[Precision]int64 `json:"latestSizes,omitempty"`
	// NewerIncompatible is a newer release that needs a newer NexTerm to load.
	NewerIncompatible *ModelRelease    `json:"newerIncompatible,omitempty"`
	Selection         *SelectionStatus `json:"selection,omitempty"`
	DiskUsage         int64            `json:"diskUsage"`
	// CanManage is false for server accounts that may not download or delete
	// the instance-wide model files.
	CanManage bool `json:"canManage"`
}

type Manager struct {
	settings          Settings
	protector         store.SecretProtector
	root              string
	shared            bool
	catalog           *Catalog
	load              EngineLoader
	mu                sync.Mutex
	downloads         map[string]DownloadState
	cancels           map[string]context.CancelFunc
	latest            *ModelRelease
	latestSizes       map[Precision]int64
	newerIncompatible *ModelRelease
	closed            bool
	stopped           atomic.Bool
	workers           sync.WaitGroup
	// engineSlot serializes engine use; waiting on it honors the caller's
	// context. Never acquire mu while holding the slot.
	engineSlot chan struct{}
	// engines caches loaded engines by model directory so accounts selecting
	// different models do not reload on every alternation; guarded by the slot.
	engines   map[string]*cachedEngine
	engineUse uint64
	// failureMu guards failures and verified.
	failureMu sync.Mutex
	failures  map[string]string
	// verified remembers the file fingerprint of each directory whose hashes
	// last matched, so reloading an unchanged model skips full hashing.
	verified     map[string]string
	lifetime     context.Context
	stop         context.CancelFunc
	shutdownOnce sync.Once
	shutdownDone chan struct{}
	shutdownErr  error
}

func NewManager(settings Settings, root string, shared bool, load EngineLoader) *Manager {
	lifetime, stop := context.WithCancel(context.Background())
	m := &Manager{
		lifetime: lifetime, stop: stop, shutdownDone: make(chan struct{}),
		settings: settings, root: root, shared: shared, catalog: NewCatalog(), load: load,
		downloads: map[string]DownloadState{}, cancels: map[string]context.CancelFunc{},
		engineSlot: make(chan struct{}, 1), engines: map[string]*cachedEngine{}, failures: map[string]string{}, verified: map[string]string{},
	}
	if source, ok := settings.(interface{ SecretProtector() store.SecretProtector }); ok {
		m.protector = source.SecretProtector()
	}
	return m
}

const userConfigPrefix = "user.ai.privacy."

func configKey(id string) string {
	if id == "" {
		return "ai.privacy"
	}
	return userConfigPrefix + id
}
func (m *Manager) read(ctx context.Context, id string) (savedConfig, error) {
	state := savedConfig{Config: Config{Precision: FP32}}
	raw, found, err := m.settings.SettingGet(ctx, configKey(id))
	if err != nil {
		return state, err
	}
	if !found {
		_, state.restricted, err = restricted.For(ctx, m.settings, restricted.Privacy, id)
		state.Enabled = state.restricted
		return state, err
	}
	if err = json.Unmarshal([]byte(raw), &state); err != nil {
		return state, userError(msg.T("AI privacy settings are corrupted; reconfigure them"))
	}
	if retiredPrecision(state.Precision) {
		// An INT8 or FP16 selection from before 1.4.6 keeps its enabled switch,
		// so requests stay blocked, but no model until an FP32 one is chosen.
		state.Config = Config{Enabled: state.Enabled, Precision: FP32}
	}
	if !state.Precision.Valid() {
		return state, userError(msg.T("The AI privacy model precision is invalid"))
	}
	if state.Revision != "" && !revisionPattern.MatchString(state.Revision) {
		return state, userError(msg.T("The AI privacy model version is invalid"))
	}
	return state, nil
}
func (m *Manager) save(ctx context.Context, id string, state savedConfig) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return m.settings.SettingSet(ctx, configKey(id), string(data))
}
func (m *Manager) modelDir(config Config) string {
	return filepath.Join(m.root, config.Revision+"-"+string(config.Precision))
}

// canManage limits instance-wide model files to the desktop user, an open
// deployment, or a server superadmin.
func (m *Manager) canManage(ctx context.Context) bool {
	if m.shared || owner.OpenAccess(ctx) {
		return true
	}
	role, ok := ipc.RoleFromContext(ctx)
	return ok && role == "superadmin"
}
func (m *Manager) authorizeManage(ctx context.Context) error {
	if !m.canManage(ctx) {
		return ipc.NewError(ipc.CodeForbidden, msg.T("Only super administrators can download, delete or check the local privacy model"))
	}
	return nil
}

// safeMessage returns UI-safe text for an error; other diagnostics are hidden.
func safeMessage(err error, fallback string) string {
	var safe *UserError
	switch {
	case errors.As(err, &safe):
		return safe.Message
	case errors.Is(err, inference.ErrUnsupportedPrecision):
		return inference.ErrUnsupportedPrecision.Error()
	default:
		return fallback
	}
}

// clearNoticeLocked drops a finished download's result once the owner acts again.
func (m *Manager) clearNoticeLocked(id string) {
	if state, ok := m.downloads[id]; ok && !state.Running {
		delete(m.downloads, id)
	}
}

func (m *Manager) Status(ctx context.Context) (Status, error) {
	id, err := owner.ID(ctx, m.shared)
	if err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	state, err := m.read(ctx, id)
	if err != nil {
		m.mu.Unlock()
		return Status{}, err
	}
	status := Status{Config: state.Config, Installed: []Installation{}, Download: m.downloads[id], CanManage: m.canManage(ctx)}
	if m.latest != nil {
		latest := *m.latest
		status.Latest = &latest
		if len(m.latestSizes) > 0 {
			status.LatestSizes = make(map[Precision]int64, len(m.latestSizes))
			for precision, size := range m.latestSizes {
				status.LatestSizes[precision] = size
			}
		}
	}
	if m.newerIncompatible != nil {
		newer := *m.newerIncompatible
		status.NewerIncompatible = &newer
	}
	m.mu.Unlock()
	if state.Enabled && state.Revision == "" {
		// A retired INT8 or FP16 selection, or settings that were deleted from the server.
		status.Selection = &SelectionStatus{Error: inference.ErrUnsupportedPrecision.Error()}
		if state.restricted {
			status.Selection.Error = msg.T("no model is chosen. Your settings were deleted from this server while masking was on")
		}
	} else if state.Revision != "" {
		directory := m.modelDir(state.Config)
		selection := SelectionStatus{Available: true}
		if _, err := checkInstallation(directory, state.Config); err != nil {
			selection = SelectionStatus{Error: safeMessage(err, msg.T("The local privacy model is unavailable"))}
		} else if failure := m.failure(directory); failure != "" {
			selection = SelectionStatus{Error: failure}
		}
		status.Selection = &selection
	}
	entries, err := os.ReadDir(m.root)
	if errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return Status{}, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		installation, err := ReadInstallation(filepath.Join(m.root, entry.Name()))
		if err != nil {
			continue
		}
		if entry.Name() != installation.Revision+"-"+string(installation.Precision) {
			continue
		}
		status.Installed = append(status.Installed, installation)
		status.DiskUsage += installation.Size()
	}
	sort.Slice(status.Installed, func(i, j int) bool {
		return status.Installed[i].Revision+string(status.Installed[i].Precision) < status.Installed[j].Revision+string(status.Installed[j].Precision)
	})
	return status, nil
}

// CheckUpdates resolves the newest supported release and its FP32 download
// size so the UI can show it before anything is downloaded.
func (m *Manager) CheckUpdates(ctx context.Context) (ModelRelease, error) {
	id, err := owner.ID(ctx, m.shared)
	if err != nil {
		return ModelRelease{}, err
	}
	if err := m.authorizeManage(ctx); err != nil {
		return ModelRelease{}, err
	}
	m.mu.Lock()
	m.clearNoticeLocked(id)
	m.mu.Unlock()
	resolution, err := m.catalog.Resolve(ctx)
	release := resolution.Release
	if err != nil {
		return release, err
	}
	manifest, err := m.catalog.Manifest(ctx, release, FP32)
	if err != nil {
		return release, err
	}
	sizes := map[Precision]int64{FP32: manifest.Size()}
	m.mu.Lock()
	m.latest = &release
	m.latestSizes = sizes
	m.newerIncompatible = resolution.NewerIncompatible
	m.mu.Unlock()
	return release, nil
}

// Configure validates and loads the engine without holding mu, so status
// reads and requests continue meanwhile, then saves only if no other change
// landed in between.
func (m *Manager) Configure(ctx context.Context, enabled bool, precision Precision, revision string) (Status, error) {
	id, err := owner.ID(ctx, m.shared)
	if err != nil {
		return Status{}, err
	}
	if !precision.Valid() || (revision != "" && !revisionPattern.MatchString(revision)) {
		return Status{}, userError(msg.T("Invalid privacy model selection"))
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Status{}, userError(msg.T("The privacy service is closed"))
	}
	m.clearNoticeLocked(id)
	state, err := m.read(ctx, id)
	m.mu.Unlock()
	if err != nil {
		return Status{}, err
	}
	next := Config{Enabled: enabled, Precision: precision, Revision: revision}
	if !enabled && revision == state.Revision && precision == state.Precision {
		next.Version = state.Version
	} else if revision != "" {
		installation, err := checkInstallation(m.modelDir(next), next)
		if err != nil {
			return Status{}, err
		}
		next.Version = installation.Version
	}
	if enabled {
		if revision == "" {
			return Status{}, userError(msg.T("Download and select a local privacy model first"))
		}
		if err := m.preverify(ctx, next); err != nil {
			return Status{}, err
		}
		if err := m.validateEngine(ctx, next); err != nil {
			return Status{}, err
		}
	}
	m.mu.Lock()
	err = func() error {
		if m.closed {
			return userError(msg.T("The privacy service is closed"))
		}
		current, err := m.read(ctx, id)
		if err != nil {
			return err
		}
		if current.Config != state.Config {
			return userError(msg.T("The privacy settings were changed by another operation. Refresh and try again."))
		}
		if enabled {
			if _, err := m.seed(ctx, &current); err != nil {
				return err
			}
		}
		current.Config = next
		return m.save(ctx, id, current)
	}()
	m.mu.Unlock()
	if err != nil {
		return Status{}, err
	}
	return m.Status(ctx)
}

func (m *Manager) seed(ctx context.Context, state *savedConfig) ([32]byte, error) {
	var seed [32]byte
	if m.protector == nil {
		return seed, userError(msg.T("The credential protection service is unavailable"))
	}
	if state.Seed == "" {
		if _, err := rand.Read(seed[:]); err != nil {
			return seed, err
		}
		encrypted, err := m.protector.EncryptSecret(ctx, hex.EncodeToString(seed[:]))
		if err != nil {
			return [32]byte{}, err
		}
		state.Seed = encrypted
		return seed, nil
	}
	value, err := m.protector.DecryptSecret(ctx, state.Seed)
	if err != nil {
		return seed, err
	}
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != len(seed) {
		return seed, userError(msg.T("The privacy session key is invalid"))
	}
	copy(seed[:], decoded)
	return seed, nil
}

func (m *Manager) Exchange(ctx context.Context) (*Exchange, error) {
	id, err := owner.ID(ctx, m.shared)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, userError(msg.T("The privacy service is closed"))
	}
	state, err := m.read(ctx, id)
	if err != nil || (!state.Enabled && !ForceEnabled(ctx)) {
		m.mu.Unlock()
		return nil, err
	}
	if !state.Enabled && state.Revision == "" {
		// A profile forces redaction on, but no local model was ever chosen: block rather than send unredacted.
		m.mu.Unlock()
		return nil, userError(msg.T("This model profile forces AI redaction on, but no local privacy model is chosen; the request was not sent"))
	}
	if state.Revision == "" {
		// See Status: block until an FP32 model is chosen.
		m.mu.Unlock()
		if state.restricted {
			return nil, userError(msg.T("AI data masking is on without a model, because your settings were deleted from this server while it was on. Choose a model or turn masking off in the AI settings; the request was not sent"))
		}
		return nil, userError(inference.ErrUnsupportedPrecision.Error())
	}
	previous := state.Seed
	seed, err := m.seed(ctx, &state)
	if err == nil && state.Seed != previous {
		err = m.save(ctx, id, state)
	}
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	detector := managedDetector{manager: m, config: state.Config}
	conversation := ConversationID(ctx)
	if conversation == "" {
		return NewExchange(detector)
	}
	return NewScopedExchange(detector, deriveScopeKey(seed, id, conversation))
}

type managedDetector struct {
	manager *Manager
	config  Config
}

func (d managedDetector) Detect(ctx context.Context, text string) ([]Span, error) {
	m := d.manager
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(m.lifetime, cancel)
	defer stop()
	if err := m.acquireEngine(ctx); err != nil {
		return nil, err
	}
	defer m.releaseEngine()
	engine, err := m.ensureEngine(ctx, d.config)
	if err != nil {
		return nil, modelFailure(ctx, err)
	}
	spans, err := detectChunked(ctx, engine.Detect, text)
	if err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, inference.ErrTokenLimit) {
		// The native engine may be in an undefined state; the next request reloads it.
		_ = m.dropEngine(m.modelDir(d.config))
		return nil, modelError{err}
	}
	return spans, err
}

// detectChunked runs detect and, when the text exceeds the engine's token
// limit, splits it near the middle (preferring a line or word boundary) and
// detects the halves separately, so one oversized tool result cannot make
// every later turn of a conversation fail closed. Offsets are rebased to text.
func detectChunked(ctx context.Context, detect func(context.Context, string) ([]Span, error), text string) ([]Span, error) {
	spans, err := detect(ctx, text)
	if !errors.Is(err, inference.ErrTokenLimit) || len(text) < 2 {
		return spans, err
	}
	cut := splitPoint(text)
	left, err := detectChunked(ctx, detect, text[:cut])
	if err != nil {
		return nil, err
	}
	right, err := detectChunked(ctx, detect, text[cut:])
	if err != nil {
		return nil, err
	}
	for i := range right {
		right[i].Start += cut
		right[i].End += cut
	}
	return append(left, right...), nil
}

// splitPoint returns a rune-aligned index in (0, len(text)) near the middle,
// moved to just after the closest newline or space within a quarter of the
// text when one exists.
func splitPoint(text string) int {
	mid := len(text) / 2
	window := len(text) / 4
	for d := 0; d <= window; d++ {
		for _, i := range [2]int{mid - d, mid + d} {
			if i > 0 && i < len(text) && (text[i-1] == '\n' || text[i-1] == ' ') {
				return i
			}
		}
	}
	for mid > 1 && !utf8.RuneStart(text[mid]) {
		mid--
	}
	return max(mid, 1)
}

// modelError marks a failure of the local model or its runtime, as opposed to
// settings, credentials or cancellation; its text is the cause's.
type modelError struct{ err error }

func (e modelError) Error() string { return e.err.Error() }
func (e modelError) Unwrap() error { return e.err }

// IsModelError reports whether err came from loading or running the local model.
func IsModelError(err error) bool {
	var target modelError
	return errors.As(err, &target)
}

func modelFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return modelError{err}
}

func (m *Manager) acquireEngine(ctx context.Context) error {
	select {
	case m.engineSlot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (m *Manager) releaseEngine() { <-m.engineSlot }

// dropEngine closes directory's cached engine; the caller holds the engine slot.
func (m *Manager) dropEngine(directory string) error {
	cached := m.engines[directory]
	if cached == nil {
		return nil
	}
	delete(m.engines, directory)
	return cached.engine.Close()
}

// evictEngines closes least recently used engines until one more fits; the
// caller holds the engine slot.
func (m *Manager) evictEngines() {
	for len(m.engines) >= maxCachedEngines {
		oldest := ""
		for directory, cached := range m.engines {
			if oldest == "" || cached.used < m.engines[oldest].used {
				oldest = directory
			}
		}
		_ = m.dropEngine(oldest)
	}
}

// releaseDirectory closes the cached engine that uses directory and forgets
// its verification, so its files can be replaced or removed.
func (m *Manager) releaseDirectory(ctx context.Context, directory string) error {
	if err := m.acquireEngine(ctx); err != nil {
		return err
	}
	defer m.releaseEngine()
	_ = m.dropEngine(directory)
	m.setFailure(directory, "")
	m.setVerified(directory, "")
	return nil
}

func (m *Manager) verifiedFingerprint(directory string) string {
	m.failureMu.Lock()
	defer m.failureMu.Unlock()
	return m.verified[directory]
}
func (m *Manager) setVerified(directory, fingerprint string) {
	m.failureMu.Lock()
	defer m.failureMu.Unlock()
	if fingerprint == "" {
		delete(m.verified, directory)
	} else {
		m.verified[directory] = fingerprint
	}
}

// installationFingerprint summarizes the size and modification time of every
// file a load reads, so any replacement or rewrite forces a full verification.
func installationFingerprint(directory string, installation Installation) (string, error) {
	var fingerprint strings.Builder
	for _, name := range append([]string{"installation.json"}, requiredModelFiles(installation.Precision)...) {
		info, err := os.Stat(filepath.Join(directory, name))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&fingerprint, "%s:%d:%d;", name, info.Size(), info.ModTime().UnixNano())
	}
	return fingerprint.String(), nil
}

func (m *Manager) failure(directory string) string {
	m.failureMu.Lock()
	defer m.failureMu.Unlock()
	return m.failures[directory]
}
func (m *Manager) setFailure(directory, message string) {
	m.failureMu.Lock()
	defer m.failureMu.Unlock()
	if message == "" {
		delete(m.failures, directory)
	} else {
		m.failures[directory] = message
	}
}

// preverify hashes config's model files before the engine slot is taken, so a
// slow full verification (for example by a non-admin Configure) never blocks
// detection requests. loadEngine then finds the matching fingerprint and skips
// hashing; any rewrite in between changes the fingerprint and is re-verified
// under the slot. Failures are left for loadEngine to report.
func (m *Manager) preverify(ctx context.Context, config Config) error {
	directory := m.modelDir(config)
	installation, err := ReadInstallation(directory)
	if err != nil || installation.Revision != config.Revision || installation.Precision != config.Precision {
		return nil
	}
	fingerprint, err := installationFingerprint(directory, installation)
	if err != nil || fingerprint == m.verifiedFingerprint(directory) {
		return nil
	}
	if err := VerifyInstallation(ctx, directory, installation); err != nil {
		return ctx.Err()
	}
	m.setVerified(directory, fingerprint)
	return nil
}

func (m *Manager) validateEngine(ctx context.Context, config Config) error {
	if err := m.acquireEngine(ctx); err != nil {
		return err
	}
	defer m.releaseEngine()
	_, err := m.ensureEngine(ctx, config)
	return err
}

// ensureEngine returns config's engine, loading it if needed; the caller holds
// the engine slot. A failure other than cancellation is remembered for Status
// until a load succeeds.
func (m *Manager) ensureEngine(ctx context.Context, config Config) (Engine, error) {
	if m.stopped.Load() {
		return nil, userError(msg.T("The privacy service is closed"))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if config.Revision == "" {
		return nil, userError(msg.T("The local privacy model has not been downloaded yet"))
	}
	directory := m.modelDir(config)
	m.engineUse++
	if cached := m.engines[directory]; cached != nil {
		cached.used = m.engineUse
		return cached.engine, nil
	}
	engine, err := m.loadEngine(ctx, directory, config)
	if err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
		m.setFailure(directory, safeMessage(err, msg.T("Failed to load the local privacy model")))
	} else if err == nil {
		m.setFailure(directory, "")
	}
	return engine, err
}
func (m *Manager) loadEngine(ctx context.Context, directory string, config Config) (Engine, error) {
	if m.load == nil {
		return nil, userError(msg.T("The local privacy engine is unavailable"))
	}
	installation, err := ReadInstallation(directory)
	if errors.Is(err, os.ErrNotExist) {
		err = userError(msg.T("The local privacy model files are missing. Download the model again."))
	}
	if err != nil {
		return nil, err
	}
	if installation.Revision != config.Revision || installation.Precision != config.Precision {
		return nil, userError(msg.T("The privacy model manifest does not match"))
	}
	// The fingerprint is taken before hashing: a rewrite during verification
	// changes it, so the next load verifies again.
	fingerprint, fingerprintErr := installationFingerprint(directory, installation)
	if fingerprintErr != nil || fingerprint != m.verifiedFingerprint(directory) {
		m.setVerified(directory, "")
		if err := VerifyInstallation(ctx, directory, installation); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, userError(msg.T("The local privacy model files are missing. Download the model again."))
			}
			return nil, err
		}
		if fingerprintErr == nil {
			m.setVerified(directory, fingerprint)
		}
	}
	m.evictEngines()
	engine, err := m.load(ctx, directory, installation)
	if err != nil {
		return nil, err
	}
	m.engines[directory] = &cachedEngine{engine: engine, used: m.engineUse}
	return engine, nil
}

func (m *Manager) StartDownload(ctx context.Context, precision Precision) (Status, error) {
	id, err := owner.ID(ctx, m.shared)
	if err != nil {
		return Status{}, err
	}
	if err := m.authorizeManage(ctx); err != nil {
		return Status{}, err
	}
	if !precision.Valid() {
		return Status{}, userError(msg.T("Invalid model precision"))
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Status{}, userError(msg.T("The privacy service is closed"))
	}
	// Public weights are shared, but progress and cancellation belong to the initiator.
	if len(m.cancels) > 0 {
		m.mu.Unlock()
		return Status{}, userError(msg.T("A privacy model download task is already in progress on this instance; try again later"))
	}
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.cancels[id] = cancel
	m.downloads[id] = DownloadState{Running: true, Precision: precision}
	m.workers.Add(1)
	m.mu.Unlock()
	go m.download(jobCtx, id, precision)
	return m.Status(ctx)
}
func (m *Manager) download(ctx context.Context, id string, precision Precision) {
	defer m.workers.Done()
	var installed ModelRelease
	err := func() error {
		resolution, err := m.catalog.Resolve(ctx)
		if err != nil {
			return err
		}
		release := resolution.Release
		installation, err := m.catalog.Manifest(ctx, release, precision)
		if err != nil {
			return err
		}
		m.mu.Lock()
		if m.latest == nil || m.latest.Revision != release.Revision {
			m.latestSizes = map[Precision]int64{}
		}
		m.latest = &release
		m.newerIncompatible = resolution.NewerIncompatible
		m.latestSizes[precision] = installation.Size()
		m.mu.Unlock()
		_, err = m.catalog.Download(ctx, m.root, installation, func(progress DownloadProgress) {
			m.mu.Lock()
			state := m.downloads[id]
			state.Progress = progress
			m.downloads[id] = state
			m.mu.Unlock()
		}, func(directory string) error { return m.releaseDirectory(ctx, directory) })
		if err != nil {
			return err
		}
		if err := ipc.CheckAccountSession(ctx); err != nil {
			return err
		}
		installed = release
		return nil
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.downloads[id]
	state.Running = false
	switch {
	case err == nil:
		state.Completed = &installed
		// Select the first model so it can be enabled, but never enable it.
		if current, readErr := m.read(ctx, id); readErr == nil && current.Revision == "" && !current.Enabled {
			current.Config = Config{Precision: precision, Revision: installed.Revision, Version: installed.Version}
			_ = m.save(ctx, id, current)
		}
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		state.Error, state.Canceled = msg.T("Download canceled"), true
	default:
		state.Error, state.Detail = describeDownloadError(err)
	}
	m.downloads[id] = state
	if cancel := m.cancels[id]; cancel != nil {
		cancel()
	}
	delete(m.cancels, id)
}
func (m *Manager) CancelDownload(ctx context.Context) error {
	id, err := owner.ID(ctx, m.shared)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cancel := m.cancels[id]; cancel != nil {
		cancel()
	}
	return nil
}

// Remove deletes an installed model. The selection that protection currently
// uses cannot be removed while enabled; a disabled selection is cleared.
func (m *Manager) Remove(ctx context.Context, revision string, precision Precision) (Status, error) {
	id, err := owner.ID(ctx, m.shared)
	if err != nil {
		return Status{}, err
	}
	if err := m.authorizeManage(ctx); err != nil {
		return Status{}, err
	}
	if !precision.Valid() || !revisionPattern.MatchString(revision) {
		return Status{}, userError(msg.T("Invalid privacy model selection"))
	}
	target := Config{Precision: precision, Revision: revision}
	directory := m.modelDir(target)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Status{}, userError(msg.T("The privacy service is closed"))
	}
	m.clearNoticeLocked(id)
	state, err := m.read(ctx, id)
	m.mu.Unlock()
	if err != nil {
		return Status{}, err
	}
	if state.Enabled && state.Revision == revision && state.Precision == precision {
		return Status{}, userError(msg.T("This model is being used for data masking. Turn off masking or switch to another model before deleting it."))
	}
	if !m.shared {
		users, err := m.enabledAccounts(ctx, target)
		if err != nil {
			return Status{}, err
		}
		if users > 0 {
			return Status{}, userError(msg.Sprintf("%d accounts are using this model for data masking. Ask them to turn off masking or switch to another model before deleting it.", users))
		}
	}
	if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) {
		return Status{}, userError(msg.T("The model does not exist or has been deleted"))
	} else if err != nil {
		return Status{}, err
	}
	if err := m.releaseDirectory(ctx, directory); err != nil {
		return Status{}, err
	}
	if err := os.RemoveAll(directory); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	if current, err := m.read(ctx, id); err == nil && !current.Enabled && current.Revision == revision && current.Precision == precision {
		current.Revision, current.Version = "", ""
		err = m.save(ctx, id, current)
		if err != nil {
			m.mu.Unlock()
			return Status{}, err
		}
	}
	m.mu.Unlock()
	return m.Status(ctx)
}

// enabledAccounts counts server accounts whose enabled protection uses target.
func (m *Manager) enabledAccounts(ctx context.Context, target Config) (int, error) {
	lister, ok := m.settings.(interface {
		SettingListPrefix(context.Context, string) (map[string]string, error)
	})
	if !ok {
		return 0, nil
	}
	values, err := lister.SettingListPrefix(ctx, userConfigPrefix)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, raw := range values {
		var state Config
		if json.Unmarshal([]byte(raw), &state) == nil && state.Enabled && state.Revision == target.Revision && state.Precision == target.Precision {
			count++
		}
	}
	return count, nil
}

// Start removes leftovers of interrupted downloads and, when the shared
// configuration is enabled, loads its engine in the background so the first
// request does not pay for hashing and loading.
func (m *Manager) Start(ctx context.Context) error {
	_ = sweepStaleDirectories(m.root)
	if !m.shared {
		return nil
	}
	state, err := m.read(ctx, "")
	if err != nil || !state.Enabled || state.Revision == "" {
		return nil
	}
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		if err := m.acquireEngine(m.lifetime); err != nil {
			return
		}
		defer m.releaseEngine()
		_, _ = m.ensureEngine(m.lifetime, state.Config)
	}()
	return nil
}
func (m *Manager) Shutdown(ctx context.Context) error {
	m.shutdownOnce.Do(func() {
		m.stopped.Store(true)
		m.stop()
		go func() {
			defer close(m.shutdownDone)
			m.mu.Lock()
			m.closed = true
			for _, cancel := range m.cancels {
				cancel()
			}
			m.mu.Unlock()
			m.workers.Wait()
			m.engineSlot <- struct{}{}
			defer m.releaseEngine()
			var failures []error
			for directory := range m.engines {
				failures = append(failures, m.dropEngine(directory))
			}
			m.shutdownErr = errors.Join(failures...)
		}()
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.shutdownDone:
		return m.shutdownErr
	}
}

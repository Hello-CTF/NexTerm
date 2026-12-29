package sync

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"log/slog"
	"slices"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/netproxy"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

const (
	settingLink                 = "sync.link"
	settingLinkSession          = "sync.link.session"
	settingLinkDevice           = "sync.link.device"
	defaultBackgroundSyncPeriod = time.Minute
	syncRoundCompleteTopic      = "sync://round-complete"
)

type Option func(*Service)

// WithMetadata retains the app version and desktop flag; the v2 protocol no longer exposes version or origin markers to the peer.
func WithMetadata(appVersion string, desktop bool) Option {
	return func(s *Service) {
		s.appVersion = appVersion
		s.desktop = desktop
	}
}

func WithGatewayAuthKey(key string) Option {
	return func(s *Service) {
		s.gatewayAuthKey = key
	}
}

func WithEvents(events ipc.Emitter) Option {
	return func(s *Service) {
		s.events = events
	}
}

func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// WithDeviceInstall names the installation fingerprint kept outside the
// database, the same one the cron scheduler uses, so both agree on the device ID.
func WithDeviceInstall(install string) Option {
	return func(s *Service) {
		s.deviceInstall = install
	}
}

func WithProfilesReload(reload func(context.Context) error) Option {
	return func(s *Service) {
		s.profilesReload = reload
	}
}

func WithPermissionsReload(reload func(context.Context) error) Option {
	return func(s *Service) {
		s.permissionsReload = reload
	}
}

func WithGrantsReload(reload func(context.Context) error) Option {
	return func(s *Service) {
		s.grantsReload = reload
	}
}

type Service struct {
	store             *store.Store
	vault             *vault.Vault
	engine            *Engine
	appVersion        string
	desktop           bool
	gatewayAuthKey    string
	events            ipc.Emitter
	logger            *slog.Logger
	profilesReload    func(context.Context) error
	permissionsReload func(context.Context) error
	grantsReload      func(context.Context) error
	stateRulesChanged func(context.Context)
	deviceInstall     string
	syncPeriod        time.Duration
	// linkChanged is called after the saved sync link was written.
	linkChanged atomic.Pointer[func()]

	// settingsMu guards the read-modify-write of the saved link secret and is
	// held only briefly: never across network I/O or while acquiring
	// engine.opMu. Operations that use the link remotely (sync rounds, probes,
	// link writes, Compare, repair) hold engine.opMu instead and read the link
	// after acquiring it, so a link write cannot interleave with them.
	settingsMu  stdsync.Mutex
	lifecycleMu stdsync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	wakeCh      chan struct{}
	// userRound is set when the user asked for the next round.
	userRound atomic.Bool
	stopping  bool

	// changes, stopWatching and background follow local writes and the app's lifecycle; round and remoteWait are
	// the requests a resume can end (resume.go).
	changes      localChanges
	stopWatching func()
	background   backgroundState
	round        interruptible
	remoteWait   interruptible
	resumeGrace  time.Duration

	workspaceOnce stdsync.Once
	workspace     *workspaceServer

	// hooksMu serializes the reload hooks run after a sync round.
	hooksMu stdsync.Mutex

	// devicesCache holds a short-TTL single-flight cache for RemoteProxy.ListDevices.
	devicesCache remoteDevicesCache

	roundMu       stdsync.RWMutex
	roundStatus   syncRoundStatus
	cronConfirmed cronConfirmation
	// cronAdoptMu makes recording, confirming and ending adoptions one step each. It is taken after engine.opMu.
	cronAdoptMu    stdsync.Mutex
	blockedNoticed bool

	// pairMu guards the device flows of an encrypted account (e2ee_pairing.go, e2ee_devices.go). It is taken after
	// engine.opMu; see e2ee_steps.go.
	pairMu stdsync.Mutex
	// stepGate ends the steps that hold pairMu without engine.opMu.
	stepGate stepGate
	// leftJoins are typed-key joins that were dropped although their entry had gone to the server, oldest first; pairMu
	// guards them.
	leftJoins []leftJoin
	pairing   *e2eePairing
	keyJoin   *e2eeKeyJoin
	newKey    *e2eeNewKey
	// enabling is a new account key before the user confirmed it (e2ee_enable.go), also under pairMu.
	enabling *e2eeEnabling
	// disabling is the data key of an account about to become ordinary (e2ee_disable.go), also under pairMu.
	disabling   *e2eeDisabling
	switching   e2eeSwitchRun
	workspacing workspaceRun
}

// syncRoundStatus is the in-memory state of the most recent Service.Sync round, shaped after store.RetentionStatus.
type syncRoundStatus struct {
	LastAttemptAt time.Time `json:"lastAttemptAt"`
	LastSuccessAt time.Time `json:"lastSuccessAt"`
	LastError     string    `json:"lastError,omitempty"`
	Warnings      []string  `json:"warnings,omitempty"`
	Paused        bool      `json:"paused"`
	VaultLocked   bool      `json:"vaultLocked"`
}

func (s *Service) GatewayAuthKey() string { return s.gatewayAuthKey }

func (s *Service) SetPermissionsReload(reload func(context.Context) error) {
	s.permissionsReload = reload
}

func (s *Service) SetGrantsReload(reload func(context.Context) error) {
	s.grantsReload = reload
}

// SetLinkChanged registers a callback run after every write of the saved sync
// link, such as a switch to another account. It must not block.
func (s *Service) SetLinkChanged(changed func()) {
	s.linkChanged.Store(&changed)
}

func (s *Service) notifyLinkChanged() {
	s.devicesCache.invalidate()
	if changed := s.linkChanged.Load(); changed != nil && *changed != nil {
		(*changed)()
	}
}

// SetStateRulesChanged sets the hook run after a sync changed the caller's
// state rules, so the rules reach the owner's helpers on this device.
func (s *Service) SetStateRulesChanged(changed func(context.Context)) {
	s.stateRulesChanged = changed
}

// SetSkills routes synced AI skill overrides through the manager that serves
// them, keeping its per-owner cache current.
func (s *Service) SetSkills(manager *skills.Manager) {
	s.engine.setSkills(manager)
}

// afterKindsChanged runs the hooks of kinds a sync changed locally.
func (s *Service) afterKindsChanged(ctx context.Context, changed map[string]bool) {
	if changed[KindStateRule] && s.stateRulesChanged != nil {
		s.stateRulesChanged(ctx)
	}
}

func New(db *store.Store, credentialVault *vault.Vault, options ...Option) *Service {
	s := &Service{store: db, vault: credentialVault, syncPeriod: defaultBackgroundSyncPeriod, wakeCh: make(chan struct{}, 1)}
	for _, option := range options {
		option(s)
	}
	s.engine = NewEngine(db, credentialVault, s.logger)
	s.engine.savedPassword = savedPassword{held: s.savedPasswordHeld, note: s.noteSavedPassword, now: time.Now}
	s.engine.aiShared, s.engine.native = s.desktop, s.desktop
	s.engine.deviceInstall = s.deviceInstall
	s.changes.delay, s.resumeGrace = localChangeDelay, defaultResumeGrace
	if db != nil {
		if s.desktop {
			db.SetLinkedUser(s.SyncUserID)
		}
		s.watchLocalChanges()
	}
	if credentialVault != nil {
		// Wake a background sync round immediately after the vault unlocks: a vault locked at startup no longer waits for the next period.
		credentialVault.AddUnlockListener(s.wake)
	}
	return s
}

func (s *Service) Start(ctx context.Context) error {
	if !s.desktop {
		return nil
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.stopping {
		return msg.New("The sync service is shutting down")
	}
	if s.cancel != nil {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.done = make(chan struct{})
	done := s.done
	go func() {
		defer close(done)
		ticker := time.NewTicker(s.syncPeriod)
		defer ticker.Stop()
		s.probeSavedLink(runCtx)
		watching := make(chan struct{})
		go func() {
			defer close(watching)
			s.watchRemote(runCtx)
		}()
		defer func() { <-watching }()
		for {
			s.syncBackground(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-s.wakeCh:
			case <-ticker.C:
			}
		}
	}()
	return nil
}

const (
	remoteWaitIdleRetry  = 15 * time.Second
	remoteWaitMaxBackoff = time.Minute
)

// watchRemote long-polls the server so a push from another device starts a
// sync round within moments rather than on the next polling period.
func (s *Service) watchRemote(ctx context.Context) {
	ctx = vault.WithBackground(ctx)
	// handled is the newest position this loop already reacted to; it follows
	// the session whenever a round moves it, so this device's own pushes do
	// not trigger another round, and a failed round is not re-triggered for
	// the same position.
	handled, seenPosition := "", ""
	backoff := time.Second
	for ctx.Err() == nil {
		waitCtx, done := s.remoteWait.begin(ctx)
		session, position, ok, err := s.engine.remoteWaitTarget(waitCtx)
		if err != nil || !ok {
			_ = sleepContext(waitCtx, remoteWaitIdleRetry)
			done()
			continue
		}
		if position != seenPosition {
			seenPosition, handled = position, position
		}
		current, changed, err := session.wait(waitCtx, handled)
		if err != nil && !interrupted(waitCtx) {
			_ = sleepContext(waitCtx, backoff)
			backoff = min(backoff*2, remoteWaitMaxBackoff)
		}
		resumed := interrupted(waitCtx)
		done()
		if resumed {
			backoff = time.Second
		}
		if err != nil {
			continue
		}
		backoff = time.Second
		if changed && current != handled {
			handled = current
			s.wake()
		}
	}
}

func (s *Service) syncBackground(ctx context.Context) {
	ctx = vault.WithBackground(ctx)
	if s.userRound.Swap(false) {
		ctx = context.WithValue(ctx, userRoundKey{}, true)
	}
	link, err := s.LinkGet(ctx)
	if err != nil {
		var appErr *ipc.Error
		if errors.As(err, &appErr) && (appErr.Code == ipc.CodeVaultLocked || appErr.Code == ipc.CodeVaultNotInit) {
			s.roundMu.RLock()
			wasBlocked := s.blockedNoticed
			hadAttempt := !s.roundStatus.LastAttemptAt.IsZero()
			s.roundMu.RUnlock()
			s.noteSyncBlocked(appErr)
			// Do not emit a startup event for a vault that has never been readable. Once an active sync pauses,
			// notify listeners once so they can refresh the paused state without treating it as a failed round.
			if hadAttempt && !wasBlocked {
				_ = ipc.Emit(ctx, s.events, syncRoundCompleteTopic, struct{}{})
			}
			return
		}
		s.engine.logger.Warn("background sync link read failed", "error", err)
		return
	}
	s.clearSyncBlocked()
	if !link.IsConfigured() {
		return
	}
	wasLoggedIn := s.engine.hasSession()
	roundCtx, done := s.round.begin(ctx)
	_, syncErr := s.Sync(roundCtx)
	resumed := interrupted(roundCtx)
	done()
	if syncErr != nil && resumed {
		return
	}
	if syncErr != nil && ctx.Err() == nil {
		if paused, _ := vaultPauseState(syncErr); !paused {
			s.engine.logger.Warn("background sync failed", "error", syncErr)
		}
	}
	_ = ipc.Emit(ctx, s.events, syncRoundCompleteTopic, struct{}{})
	// Broadcast status when a background round establishes a new session (unlock wake/failure recovery), so an open settings page auto-refreshes to logged-in.
	if !wasLoggedIn && s.engine.hasSession() {
		_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(ctx)})
	}
}

func vaultPauseState(err error) (paused, locked bool) {
	var appErr *ipc.Error
	if !errors.As(err, &appErr) {
		return false, false
	}
	switch appErr.Code {
	case ipc.CodeVaultLocked:
		return true, true
	case ipc.CodeVaultNotInit:
		return true, false
	default:
		return false, false
	}
}

// noteSyncBlocked records a background sync pause caused by a locked/uninitialized vault: it writes the round status so Status is visible
// (previously a silent skip with no way for the user to know sync stalled), and logs only one Warn per contiguous pause period; after unlock recovery,
// roundStatus.LastError is cleared by the next successful round's defer.
func (s *Service) noteSyncBlocked(err error) {
	_, locked := vaultPauseState(err)
	s.roundMu.Lock()
	s.roundStatus.LastAttemptAt = time.Now()
	s.roundStatus.LastError = err.Error()
	s.roundStatus.Warnings = nil
	s.roundStatus.Paused = true
	s.roundStatus.VaultLocked = locked
	noticed := s.blockedNoticed
	s.blockedNoticed = true
	s.roundMu.Unlock()
	if !noticed {
		s.engine.logger.Warn("background sync paused: credential vault locked or not initialized", "error", err)
	}
}

// clearSyncBlocked resets the pause latch once the link is readable (vault available): entering the paused state again logs anew.
func (s *Service) clearSyncBlocked() {
	s.roundMu.Lock()
	s.blockedNoticed = false
	if s.roundStatus.Paused {
		s.roundStatus.LastError = ""
	}
	s.roundStatus.Paused = false
	s.roundStatus.VaultLocked = false
	s.roundMu.Unlock()
}

// probeSavedLink runs one connection probe against the saved link at startup: a valid persisted session (saved by the last process) restores
// without login (no re-login, no DEK envelope unwrap, no MFA challenge for MFA accounts); a missing/invalid persisted session falls back to the
// same password probe path as LinkSet: connected establishes the session and refreshes VerifiedAt; mfa_required/reset_required cannot complete
// automatically and are recorded in LastError to guide an interactive re-login; probe failures only record LastError and do not block startup.
// When unconfigured or the vault is unavailable (locked/uninitialized), it silently skips and leaves over to the background loop and unlock wake.
func (s *Service) probeSavedLink(ctx context.Context) {
	ctx = vault.WithBackground(ctx)
	link, err := s.LinkGet(ctx)
	if err != nil {
		var appErr *ipc.Error
		if errors.As(err, &appErr) && (appErr.Code == ipc.CodeVaultLocked || appErr.Code == ipc.CodeVaultNotInit) {
			return
		}
		s.engine.logger.Warn("startup link probe read failed", "error", err)
		return
	}
	if !link.IsConfigured() {
		return
	}
	if s.probeSavedLinkLocked(ctx) {
		_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(ctx)})
	}
}

// probeSavedLinkLocked runs the probe under engine.opMu, which also serializes
// restoreSession against link writes; it reports whether a probe ran.
func (s *Service) probeSavedLinkLocked(ctx context.Context) bool {
	s.engine.opMu.Lock()
	defer s.engine.opMu.Unlock()
	secret, err := s.readLinkSecret(ctx)
	if err != nil || !s.linkView(secret).IsConfigured() {
		return false
	}
	if restored, barred := s.probePersistedSession(ctx, secret); restored {
		s.recordProbe(ctx, secret, barred)
		return true
	}
	if held := s.engine.savedPasswordHeld(ctx, remoteConfigFromSecret(secret)); held != nil {
		s.recordProbe(ctx, secret, held)
		return true
	}
	connect, err := s.engine.connectLocked(ctx, remoteConfigFromSecret(secret), nil, nil)
	if err != nil {
		s.recordProbe(ctx, secret, err)
	} else {
		switch connect.State {
		case LinkConnectConnected:
			s.recordSignIn(ctx, secret)
		case LinkConnectMFARequired:
			s.recordProbe(ctx, secret, errReloginMFA)
		case LinkConnectResetRequired:
			s.recordProbe(ctx, secret, errReloginReset)
		}
	}
	return true
}

// probePersistedSession prefers restoring the account session from the persisted session: a passing me() check restores without login.
// When the envelope does not match the current link identity (link reconfigured) or the server has revoked the session (401), it clears the envelope and falls back
// to password re-login; other failures such as network errors keep the envelope and also fall back to password re-login.
// barred is why a restored session must not be used; signing in again would not change that.
func (s *Service) probePersistedSession(ctx context.Context, secret linkSecret) (restored bool, barred error) {
	persisted, found := s.engine.loadPersistedSession(ctx)
	if !found {
		return false, nil
	}
	if persisted.URL != secret.URL || persisted.Username != secret.Username {
		s.engine.clearPersistedSession(ctx)
		return false, nil
	}
	if _, err := s.engine.restoreSession(ctx, remoteConfigFromSecret(secret), persisted); err != nil {
		if e2eeStateOf(err) != "" {
			return true, err
		}
		if errors.Is(err, errSessionExpired) {
			s.engine.clearPersistedSession(ctx)
		}
		return false, nil
	}
	return true, nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.stopLocalChanges()
	s.lifecycleMu.Lock()
	s.stopping = true
	cancel := s.cancel
	done := s.done
	s.lifecycleMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := lockContext(ctx, &s.engine.opMu); err != nil {
		return err
	}
	defer s.engine.opMu.Unlock()
	s.engine.sessionMu.Lock()
	defer s.engine.sessionMu.Unlock()
	if s.engine.session != nil {
		s.engine.session.wipe()
		s.engine.session = nil
	}
	s.engine.relay.Reset()
	s.lifecycleMu.Lock()
	s.cancel = nil
	s.done = nil
	s.lifecycleMu.Unlock()
	return nil
}

// ObjectHandler exposes the server-side blind-store entry, mounted by the server after the session middleware.
// It carries the service emitter so a successful push wakes the pusher's other sessions without a poll round.
func (s *Service) ObjectHandler() *ObjectHandler {
	handler := NewObjectHandler(s.store.GORM(), s.engine.logger)
	handler.events = s.events
	// Every handler of this service shares it: one of them is told about the files, resumes deletions and serves.
	s.workspaceOnce.Do(func() {
		s.workspace = newWorkspaceServer(handler.e2ee, s.engine)
		s.workspace.forget = s.reloadAccount
	})
	handler.workspace = s.workspace
	return handler
}

// reloadAccount reads the settings of an account again that the managers of this program keep in memory.
func (s *Service) reloadAccount(ctx context.Context, userID string) {
	ctx = ipc.WithUserID(ctx, userID)
	reloads := []func(context.Context) error{s.profilesReload, s.permissionsReload, s.grantsReload}
	s.engine.skillsMu.Lock()
	manager := s.engine.skills
	s.engine.skillsMu.Unlock()
	if manager != nil {
		reloads = append(reloads, manager.Reload)
	}
	for _, reload := range reloads {
		if reload == nil {
			continue
		}
		if err := reload(ctx); err != nil {
			s.engine.logger.Warn("read the settings of an account again", "user", userID, "error", err)
		}
	}
}

type Link struct {
	URL         string    `json:"url"`
	Username    string    `json:"username"`
	Insecure    bool      `json:"insecure"`
	Proxy       LinkProxy `json:"proxy"`
	HasPassword bool      `json:"hasPassword"`
	VerifiedAt  int64     `json:"verifiedAt"`
	LastError   string    `json:"lastError"`

	refused bool // see linkSecret.Refused
}

// LinkProxy is the manual proxy of the account connection without its password. An empty Type means none:
// the connection then follows the proxy environment variables.
type LinkProxy struct {
	Type        string `json:"type"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	HasPassword bool   `json:"hasPassword"`
}

// LinkProxyPatch replaces the manual proxy. A nil Password keeps the saved one, so the form need not echo it back.
type LinkProxyPatch struct {
	Type     string  `json:"type"`
	Host     string  `json:"host"`
	Port     int     `json:"port"`
	Username string  `json:"username"`
	Password *string `json:"password"`
}

func (l Link) IsConfigured() bool {
	return l.URL != "" && l.Username != "" && l.HasPassword
}

type LinkPatch struct {
	URL      *string         `json:"url"`
	Username *string         `json:"username"`
	Password *string         `json:"password"`
	Insecure *bool           `json:"insecure"`
	Proxy    *LinkProxyPatch `json:"proxy"`
}

type linkSecret struct {
	URL        string          `json:"url"`
	Username   string          `json:"username"`
	Password   string          `json:"password"`
	Insecure   bool            `json:"insecure"`
	Proxy      netproxy.Manual `json:"proxy,omitzero"`
	VerifiedAt int64           `json:"verifiedAt"`
	LastError  string          `json:"lastError"`
	// RefusedAt is when the server first refused exactly this password since it last accepted it, in milliseconds. Refused
	// is set by a second refusal at least refusedPasswordWait later. Nothing signs in by itself then.
	RefusedAt int64 `json:"refusedAt,omitempty"`
	Refused   bool  `json:"refused,omitempty"`
}

// linkURLWithScheme completes an address typed without a scheme as HTTPS; plain HTTP has to be chosen explicitly.
func linkURLWithScheme(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "://") {
		return raw
	}
	return "https://" + strings.TrimLeft(raw, "/")
}

func (s *Service) LinkGet(ctx context.Context) (Link, error) {
	value, found, err := s.store.SettingGet(ctx, settingLink)
	if err != nil {
		return Link{}, err
	}
	if !found || strings.TrimSpace(value) == "" {
		return Link{}, nil
	}
	plaintext, err := s.revealSettingSecret(ctx, value)
	if err != nil {
		return Link{}, err
	}
	var secret linkSecret
	if err := json.Unmarshal([]byte(plaintext), &secret); err != nil {
		return Link{}, ipc.WrapError(ipc.CodeInternal, msg.T("The sync link settings are corrupted"), err)
	}
	return s.linkView(secret), nil
}

// LinkSet saves the link and signs in with it. A new password for the saved account is checked first: until the server has
// accepted it, and the second factor, the saved link and its session stay as they are, and the result carries the error.
// Another account or server, a new route to it and a removed password take effect at once.
func (s *Service) LinkSet(ctx context.Context, patch LinkPatch) (LinkResult, error) {
	return s.linkSet(ctx, patch, false)
}

// linkSet is LinkSet. passwordKnown says that the server has the new password already, so that it is saved in any case.
func (s *Service) linkSet(ctx context.Context, patch LinkPatch, passwordKnown bool) (LinkResult, error) {
	// opMu keeps the save, the session reset and the probe atomic against sync
	// rounds and other link writes, which also run under opMu.
	s.engine.opMu.Lock()
	notifyStatus := false
	defer func() {
		s.engine.opMu.Unlock()
		if notifyStatus {
			_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(ctx)})
		}
	}()
	if initialized, _ := s.vaultStatus(); !initialized {
		return LinkResult{}, ipc.NewError(ipc.CodeVaultNotInit, msg.T("The credential vault has not been initialized, so the sync link settings cannot be saved securely; complete credential protection setup first"))
	}
	previous, err := s.savedLink(ctx)
	if err != nil {
		return LinkResult{}, err
	}
	secret, err := patch.apply(previous)
	if err != nil {
		return LinkResult{}, err
	}
	held := s.heldSession(ctx, secret)
	// A code that is still asked for belongs to the sign-in this one replaces.
	s.engine.clearPending(remoteConfigKey(remoteConfigFromSecret(secret)))
	if !passwordKnown && newPassword(previous, secret) {
		result, saved, err := s.changePassword(ctx, &linkChange{patch: patch, link: secret}, previous, held)
		notifyStatus = saved
		return result, err
	}
	if secret, previous, err = s.writeLinkPatch(ctx, patch); err != nil {
		return LinkResult{}, err
	}
	if !sameLinkTarget(secret, previous) {
		// The new link is already saved. A failed login must not leave the old
		// account or old password's cookie available to desktop commands.
		s.engine.resetSessionLocked()
		s.engine.clearPersistedSession(ctx)
		if secret.URL != previous.URL || secret.Username != previous.Username {
			s.engine.clearDevice(ctx)
			s.engine.forgetAccount(ctx)
			s.endFlows()
		}
		if secret.URL != previous.URL || secret.Username != previous.Username || secret.Password == "" {
			s.dropCronAdoptions(ctx)
		}
	}
	notifyStatus = true
	s.wake()
	result := LinkResult{Link: s.linkView(secret)}
	if !result.Link.IsConfigured() {
		return result, nil
	}
	// Saving is not rolled back on probe failure (same "save first, verify second" semantics as before): failure only records LastError,
	// success splits into connected/mfa_required/reset_required, with VerifiedAt refreshed on connected.
	connect, err := s.engine.connectLocked(ctx, remoteConfigFromSecret(secret), nil, nil)
	if err != nil {
		s.recordProbe(ctx, secret, err)
		return s.refreshLinkResult(ctx, result), nil
	}
	result.applyConnect(connect)
	if connect.State == LinkConnectConnected {
		s.engine.endReplaced(ctx, held)
		s.recordSignIn(ctx, secret)
		return s.refreshLinkResult(ctx, result), nil
	}
	s.engine.holdUntilLogin(secret, held)
	return result, nil
}

// newPassword reports whether next is a complete saved link with another password.
func newPassword(previous, next linkSecret) bool {
	return previous.URL != "" && previous.Username != "" && previous.Password != "" && next.Password != "" &&
		next.URL == previous.URL && next.Username == previous.Username && next.Password != previous.Password
}

// changePassword is LinkSet for a new password of the saved account. saved reports whether the link was replaced.
func (s *Service) changePassword(ctx context.Context, change *linkChange, previous linkSecret, held *heldSession) (result LinkResult, saved bool, err error) {
	connect, err := s.engine.connectLocked(ctx, remoteConfigFromSecret(change.link), change, func() error {
		err := s.saveLinkChange(ctx, change.patch)
		saved = err == nil
		return err
	})
	if !saved {
		result.Link = s.linkView(previous)
		if err != nil {
			result.LastError = err.Error()
			return result, false, nil
		}
		result.applyConnect(connect)
		s.engine.holdUntilLogin(change.link, held)
		return result, false, nil
	}
	s.engine.endReplaced(ctx, held)
	s.recordSignIn(ctx, change.link)
	s.wake()
	result.Link = s.linkView(change.link)
	result.applyConnect(connect)
	return s.refreshLinkResult(ctx, result), true, nil
}

// saveLinkChange saves an accepted change. The session saved for the next start belongs to the old password.
func (s *Service) saveLinkChange(ctx context.Context, patch LinkPatch) error {
	if _, _, err := s.writeLinkPatch(ctx, patch); err != nil {
		return err
	}
	s.engine.clearPersistedSession(ctx)
	return nil
}

// apply returns secret with the fields of the patch. The user saves the link, so its password may be tried again.
func (patch LinkPatch) apply(secret linkSecret) (linkSecret, error) {
	previous := secret
	secret.Refused = false
	if patch.URL != nil {
		secret.URL = linkURLWithScheme(*patch.URL)
	}
	if patch.Username != nil {
		secret.Username = strings.TrimSpace(*patch.Username)
	}
	if patch.Password != nil {
		secret.Password = *patch.Password
	}
	if patch.Insecure != nil {
		secret.Insecure = *patch.Insecure
	}
	if patch.Proxy != nil {
		proxy := netproxy.Manual{Type: patch.Proxy.Type, Host: patch.Proxy.Host, Port: patch.Proxy.Port, Username: patch.Proxy.Username, Password: secret.Proxy.Password}
		if patch.Proxy.Password != nil {
			proxy.Password = *patch.Proxy.Password
		} else if strings.TrimSpace(proxy.Username) == "" || strings.EqualFold(strings.TrimSpace(proxy.Type), netproxy.TypeSOCKS4) {
			// A kept password needs a username and a proxy that takes one (SOCKS4 does not): otherwise it is
			// dropped, and only an entered one is rejected.
			proxy.Password = ""
		}
		normalized, err := proxy.Normalize()
		if err != nil {
			return linkSecret{}, ipc.WrapError(ipc.CodeBadParam, err.Error(), err)
		}
		secret.Proxy = normalized
	}
	if secret.URL != previous.URL || secret.Username != previous.Username {
		secret.VerifiedAt, secret.RefusedAt = 0, 0 // nothing is known about this account
	} else if secret.Password != previous.Password {
		secret.RefusedAt = 0
	}
	return secret, nil
}

// savedLink reads the link a patch applies to. A stored value that is not an envelope counts as none.
func (s *Service) savedLink(ctx context.Context) (linkSecret, error) {
	secret := linkSecret{}
	value, found, err := s.store.SettingGet(ctx, settingLink)
	if err != nil || !found || !strings.HasPrefix(strings.TrimSpace(value), store.SecretEnvelopePrefix) {
		return secret, err
	}
	plaintext, err := s.revealSettingSecret(ctx, value)
	if err != nil {
		return secret, err
	}
	if err := json.Unmarshal([]byte(plaintext), &secret); err != nil {
		return linkSecret{}, ipc.WrapError(ipc.CodeInternal, msg.T("The sync link settings are corrupted"), err)
	}
	return secret, nil
}

// writeLinkPatch applies patch to the saved link under settingsMu and returns
// the saved secret and the one it replaced.
func (s *Service) writeLinkPatch(ctx context.Context, patch LinkPatch) (linkSecret, linkSecret, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	previous, err := s.savedLink(ctx)
	if err != nil {
		return linkSecret{}, linkSecret{}, err
	}
	secret, err := patch.apply(previous)
	if err != nil {
		return linkSecret{}, linkSecret{}, err
	}
	if err := s.saveLinkSecret(ctx, secret); err != nil {
		return linkSecret{}, linkSecret{}, err
	}
	return secret, previous, nil
}

func (s *Service) refreshLinkResult(ctx context.Context, result LinkResult) LinkResult {
	link, err := s.LinkGet(ctx)
	if err != nil {
		return result
	}
	result.Link = link
	return result
}

// LinkResult is the return of link write operations and login onboarding: the Link view plus the connection tri-state,
// with the MFA/forced-password-change branches carrying the ticket or one-time recovery key needed to finish onboarding.
type LinkResult struct {
	Link
	Connect      string `json:"connect"`
	MFATicket    string `json:"mfaTicket,omitempty"`
	MFAExpiresAt int64  `json:"mfaExpiresAt,omitempty"`
	RecoveryKey  string `json:"recoveryKey,omitempty"`
}

func (r *LinkResult) applyConnect(connect LinkConnectResult) {
	r.Connect = connect.State
	r.MFATicket = connect.MFATicket
	r.MFAExpiresAt = connect.MFAExpiresAt
	r.RecoveryKey = connect.RecoveryKey
}

func remoteConfigFromSecret(secret linkSecret) RemoteConfig {
	return RemoteConfig{URL: secret.URL, Username: secret.Username, Password: secret.Password, Insecure: secret.Insecure, Proxy: secret.Proxy}
}

// LinkMFA submits a TOTP code to complete two-step login onboarding; the ticket is issued by the previous LinkSet's mfa_required return.
func (s *Service) LinkMFA(ctx context.Context, code string) (LinkResult, error) {
	s.engine.opMu.Lock()
	notifyStatus := false
	defer func() {
		s.engine.opMu.Unlock()
		if notifyStatus {
			_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(ctx)})
		}
	}()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return LinkResult{}, err
	}
	if strings.TrimSpace(code) == "" {
		return LinkResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("The verification code cannot be empty"))
	}
	var accept func() error
	if change := s.engine.pendingChange(secret); change != nil {
		secret = change.link
		accept = func() error { return s.saveLinkChange(ctx, change.patch) }
	}
	held := s.heldSession(ctx, secret)
	if pending := s.engine.takePending(remoteConfigKey(remoteConfigFromSecret(secret))); pending != nil && held == nil {
		held = pending.held
	}
	connect, err := s.engine.completeMFALocked(ctx, remoteConfigFromSecret(secret), strings.TrimSpace(code), accept)
	if err != nil {
		return LinkResult{}, err
	}
	s.engine.endReplaced(ctx, held)
	s.recordSignIn(ctx, secret)
	s.wake()
	notifyStatus = true
	result := LinkResult{Link: s.linkView(secret)}
	result.applyConnect(connect)
	return s.refreshLinkResult(ctx, result), nil
}

// LinkResetPassword submits a new password to complete forced-password-change onboarding; on success the saved link password is updated to the new password.
func (s *Service) LinkResetPassword(ctx context.Context, newPassword string) (LinkResult, error) {
	s.engine.opMu.Lock()
	notifyStatus := false
	defer func() {
		s.engine.opMu.Unlock()
		if notifyStatus {
			_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(ctx)})
		}
	}()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return LinkResult{}, err
	}
	if newPassword == "" {
		return LinkResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("The new password cannot be empty"))
	}
	patch := LinkPatch{}
	if change := s.engine.pendingChange(secret); change != nil {
		secret, patch = change.link, change.patch
	}
	connect, err := s.engine.completeResetPasswordLocked(ctx, remoteConfigFromSecret(secret), newPassword)
	if err != nil {
		return LinkResult{}, err
	}
	patch.Password = &newPassword
	if secret, _, err = s.writeLinkPatch(ctx, patch); err != nil {
		return LinkResult{}, err
	}
	s.recordProbe(ctx, secret, nil)
	s.wake()
	notifyStatus = true
	result := LinkResult{Link: s.linkView(secret)}
	result.applyConnect(connect)
	return result, nil
}

func (s *Service) wake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *Service) linkView(secret linkSecret) Link {
	return Link{
		URL: strings.TrimSpace(secret.URL), Username: strings.TrimSpace(secret.Username),
		Insecure: secret.Insecure, Proxy: linkProxyView(secret.Proxy), HasPassword: secret.Password != "",
		VerifiedAt: secret.VerifiedAt, LastError: secret.LastError, refused: secret.Refused,
	}
}

func linkProxyView(proxy netproxy.Manual) LinkProxy {
	return LinkProxy{Type: proxy.Type, Host: proxy.Host, Port: proxy.Port, Username: proxy.Username, HasPassword: proxy.Password != ""}
}

func sameLinkTarget(a, b linkSecret) bool {
	return a.URL == b.URL && a.Username == b.Username && a.Password == b.Password && a.Insecure == b.Insecure && a.Proxy == b.Proxy
}

// saveLinkSecret writes secret and notifies the link listeners; the caller holds settingsMu.
func (s *Service) saveLinkSecret(ctx context.Context, secret linkSecret) error {
	return s.saveLinkSecretNotify(ctx, secret, true)
}

func (s *Service) saveLinkSecretNotify(ctx context.Context, secret linkSecret, notify bool) error {
	encoded, err := json.Marshal(secret)
	if err != nil {
		return ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the sync link settings"), err)
	}
	protected, err := s.protectSettingSecret(ctx, string(encoded))
	if err != nil {
		return err
	}
	if err := s.store.SettingSet(ctx, settingLink, protected); err != nil {
		return err
	}
	if notify {
		s.notifyLinkChanged()
	}
	return nil
}

// recordSignIn is recordProbe after a complete sign-in. LastError then names the state of an encrypted account that does
// not let the new session sync yet.
func (s *Service) recordSignIn(ctx context.Context, target linkSecret) {
	s.engine.sessionMu.Lock()
	session := s.engine.session
	s.engine.sessionMu.Unlock()
	var state error
	if session != nil {
		state = session.blocked()
	}
	s.recordProbe(ctx, target, state)
}

// SetSignInClockForTest replaces the clock of the automatic sign-in. It exists for tests only.
func (s *Service) SetSignInClockForTest(now func() time.Time) {
	s.engine.opMu.Lock()
	defer s.engine.opMu.Unlock()
	s.engine.savedPassword.now = now
}

// savedPasswordHeld is savedPassword.held; the caller holds opMu.
func (s *Service) savedPasswordHeld(ctx context.Context, config RemoteConfig) error {
	secret, err := s.readLinkSecret(ctx)
	switch {
	case err != nil || !secret.names(config):
		return nil // nothing is known about this password
	case secret.Refused:
		return savedPasswordRefused(errWrongPassword)
	case secret.RefusedAt != 0 && !s.refusedLongAgo(secret) && !askedByUser(ctx):
		return savedPasswordDoubted()
	}
	return nil
}

func (s *Service) refusedLongAgo(secret linkSecret) bool {
	passed := s.engine.savedPassword.now().Sub(time.UnixMilli(secret.RefusedAt))
	return passed < 0 || passed >= refusedPasswordWait // a clock that was set back does not hold anything up
}

// noteSavedPassword is savedPassword.note; the caller holds opMu.
func (s *Service) noteSavedPassword(ctx context.Context, config RemoteConfig, accepted bool) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	secret, err := s.linkSecret(ctx)
	if err == nil {
		refused, at := secret.Refused, secret.RefusedAt
		now := s.engine.savedPassword.now().UnixMilli()
		switch {
		case !secret.names(config):
			return
		case accepted:
			secret.Refused, secret.RefusedAt = false, 0
		case secret.RefusedAt == 0 || now < secret.RefusedAt:
			secret.RefusedAt = now
		case s.refusedLongAgo(secret):
			secret.Refused = true
		}
		if secret.Refused == refused && secret.RefusedAt == at {
			return
		}
		err = s.saveLinkSecretNotify(ctx, secret, false)
	}
	if err != nil {
		s.engine.logger.Warn("answer about the saved password not recorded", "error", err)
	}
}

// names reports whether config signs in to the same account with the same password.
func (l linkSecret) names(config RemoteConfig) bool {
	return l.URL == config.URL && l.Username == config.Username && l.Password == config.Password
}

// recordProbe records the outcome of a probe or round obtained with target on
// the saved link. It is skipped when the saved link names another account, so
// an outcome never lands on a link it was not obtained for.
func (s *Service) recordProbe(ctx context.Context, target linkSecret, probeErr error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	secret := linkSecret{}
	value, found, err := s.store.SettingGet(ctx, settingLink)
	if err != nil || !found || strings.TrimSpace(value) == "" {
		return
	}
	plaintext, err := s.revealSettingSecret(ctx, value)
	if err != nil {
		return
	}
	if err := json.Unmarshal([]byte(plaintext), &secret); err != nil {
		return
	}
	if secret.URL != target.URL || secret.Username != target.Username {
		return
	}
	previous := secret
	if probeErr != nil {
		secret.LastError = probeErr.Error()
	} else {
		secret.VerifiedAt = ids.NowMS()
		secret.LastError = ""
	}
	// A probe only records its outcome; the link itself is unchanged, so
	// listeners such as the exposure reconcile are not woken.
	if err := s.saveLinkSecretNotify(ctx, secret, !sameLinkTarget(previous, secret)); err != nil {
		s.engine.logger.Warn("sync probe result not recorded", "error", err)
	}
}

// LinkProxy returns the manual proxy of the saved link with its password, for other connections to the
// linked server.
func (s *Service) LinkProxy(ctx context.Context) (netproxy.Manual, error) {
	secret, err := s.linkSecret(ctx)
	if err != nil {
		return netproxy.Manual{}, err
	}
	return secret.Proxy, nil
}

// readLinkSecret reads the saved link secret under settingsMu.
func (s *Service) readLinkSecret(ctx context.Context) (linkSecret, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.linkSecret(ctx)
}

func (s *Service) linkSecret(ctx context.Context) (linkSecret, error) {
	secret := linkSecret{}
	value, found, err := s.store.SettingGet(ctx, settingLink)
	if err != nil {
		return secret, err
	}
	if !found || strings.TrimSpace(value) == "" {
		return secret, ipc.NewError(ipc.CodeBadParam, msg.T("The sync link is not configured"))
	}
	plaintext, err := s.revealSettingSecret(ctx, value)
	if err != nil {
		return secret, err
	}
	if err := json.Unmarshal([]byte(plaintext), &secret); err != nil {
		return secret, ipc.WrapError(ipc.CodeInternal, msg.T("The sync link settings are corrupted"), err)
	}
	return secret, nil
}

func syncReportChanged(report SyncReport) bool {
	return report.Applied > 0 || report.Pushed > 0
}

// Sync runs one full sync round (reconcile -> pull and merge -> push) with the saved link.
func (s *Service) Sync(ctx context.Context) (report SyncReport, returnErr error) {
	started := time.Now()
	s.roundMu.Lock()
	s.roundStatus.LastAttemptAt = started
	s.roundStatus.Warnings = nil
	s.roundStatus.Paused = false
	s.roundStatus.VaultLocked = false
	s.roundMu.Unlock()
	defer func() {
		s.roundMu.Lock()
		defer s.roundMu.Unlock()
		if returnErr != nil && interrupted(ctx) {
			return
		}
		s.roundStatus.Warnings = append([]string(nil), report.Warnings...)
		if returnErr != nil {
			s.roundStatus.LastError = returnErr.Error()
			s.roundStatus.Paused, s.roundStatus.VaultLocked = vaultPauseState(returnErr)
			return
		}
		s.roundStatus.LastSuccessAt = time.Now()
		s.roundStatus.LastError = ""
		s.roundStatus.Paused = false
		s.roundStatus.VaultLocked = false
		s.blockedNoticed = false
	}()
	report, syncErr := s.syncRound(ctx)
	if syncErr == nil {
		s.settleCronAdoptions(ctx, started, report)
	}
	s.reloadAfterSync(ctx, report)
	return report, syncErr
}

// reloadAfterSync runs the hooks for what a round changed locally. They only reload local state, so they run after
// engine.opMu is released. What the round stored is there even when the round itself was cancelled or replaced, so the
// reload must not be cut short.
func (s *Service) reloadAfterSync(ctx context.Context, report SyncReport) {
	reload := context.WithoutCancel(ctx)
	s.hooksMu.Lock()
	defer s.hooksMu.Unlock()
	s.afterKindsChanged(reload, report.changedKinds)
	if syncReportChanged(report) {
		if s.profilesReload != nil {
			if err := s.profilesReload(reload); err != nil {
				s.engine.logger.Warn("reload synced AI profiles failed", "error", err)
			}
		}
		if s.permissionsReload != nil {
			if err := s.permissionsReload(reload); err != nil {
				s.engine.logger.Warn("reload synced AI permission failed", "error", err)
			}
		}
		if s.grantsReload != nil {
			if err := s.grantsReload(reload); err != nil {
				s.engine.logger.Warn("reload synced AI grants failed", "error", err)
			}
		}
		_ = ipc.Emit(reload, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(reload), Applied: true})
	}
}

// syncRound runs the engine round under engine.opMu with the link read after
// acquiring it, and records the outcome on that link before releasing it.
func (s *Service) syncRound(ctx context.Context) (SyncReport, error) {
	s.engine.opMu.Lock()
	defer s.engine.opMu.Unlock()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return SyncReport{}, err
	}
	if secret.URL == "" || secret.Username == "" || secret.Password == "" {
		return SyncReport{}, ipc.NewError(ipc.CodeBadParam, msg.T("A sync link requires the URL, username and passphrase to be configured together"))
	}
	report, syncErr := s.engine.syncLocked(applyingRemote(ctx), remoteConfigFromSecret(secret))
	if syncErr == nil || !interrupted(ctx) {
		s.recordProbe(ctx, secret, syncErr)
	}
	return report, syncErr
}

// lockContext acquires mu or returns ctx's error once ctx is done, without
// leaving a goroutine behind that could take mu later.
func lockContext(ctx context.Context, mu *stdsync.Mutex) error {
	if mu.TryLock() {
		return nil
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if mu.TryLock() {
				return nil
			}
		}
	}
}

type Status struct {
	Configured    bool      `json:"configured"`
	LoggedIn      bool      `json:"loggedIn"`
	Username      string    `json:"username,omitempty"`
	UserID        string    `json:"userId,omitempty"`
	Head          string    `json:"head,omitempty"`
	Seq           int64     `json:"seq"`
	VerifiedAt    int64     `json:"verifiedAt"`
	LastError     string    `json:"lastError"`
	LastAttemptAt time.Time `json:"lastAttemptAt"`
	LastSuccessAt time.Time `json:"lastSuccessAt"`
	Warnings      []string  `json:"warnings,omitempty"`
	Paused        bool      `json:"paused"`
	VaultLocked   bool      `json:"vaultLocked"`
	// SignInAgain is set when the server refused the saved password: nothing signs in until the user does.
	SignInAgain bool `json:"signInAgain,omitempty"`
	// Ignored counts the account's objects this device skips because their sync switch is off here, by switch.
	Ignored map[string]int `json:"ignored,omitempty"`
	// Encryption is set for an account this device knows as end-to-end encrypted.
	Encryption E2EEState `json:"encryption,omitempty"`
	// EncryptionEnding is set while a device is turning encryption off: the server refuses changes until that is finished, or
	// cancelled on any device with E2EEDisableCancel.
	EncryptionEnding bool `json:"encryptionEnding,omitempty"`
	// EncryptionElsewhere are the other addresses of an account whose keys this device holds but does not use for the linked
	// one, which has the same account id. E2EERejoin tries the keys; E2EEForgetEverywhere removes them.
	EncryptionElsewhere []E2EEAddress `json:"encryptionElsewhere,omitempty"`
	// EncryptionServer describes the server while Encryption is E2EEStateRestored, once a round of this process saw it.
	EncryptionServer *E2EEServerState `json:"encryptionServer,omitempty"`
	// EncryptionMembers changes with the verified list of member devices: when one joins or is removed, or the account key
	// is replaced. It is empty before this process has verified the list, and it says nothing else.
	EncryptionMembers string `json:"encryptionMembers,omitempty"`
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	link, linkErr := s.LinkGet(ctx)
	status := Status{}
	if linkErr != nil {
		paused, locked := vaultPauseState(linkErr)
		if !paused {
			return Status{}, linkErr
		}
		status.Paused = true
		status.VaultLocked = locked
		// The encrypted link cannot be decoded while locked, but its presence is still readable.
		// This lets the status bar distinguish a configured paused sync from local-only mode.
		if raw, found, err := s.store.SettingGet(ctx, settingLink); err == nil {
			status.Configured = found && strings.TrimSpace(raw) != ""
		}
	} else {
		status.Configured = link.IsConfigured()
		status.Username = link.Username
		status.VerifiedAt = link.VerifiedAt
		status.LastError = link.LastError
	}
	s.roundMu.RLock()
	status.LastAttemptAt = s.roundStatus.LastAttemptAt
	status.LastSuccessAt = s.roundStatus.LastSuccessAt
	status.Warnings = append([]string(nil), s.roundStatus.Warnings...)
	if s.roundStatus.LastError != "" {
		status.LastError = s.roundStatus.LastError
	}
	if s.roundStatus.Paused {
		status.Paused = true
		status.VaultLocked = s.roundStatus.VaultLocked
	}
	s.roundMu.RUnlock()
	if status.Paused {
		return status, nil
	}
	s.engine.sessionMu.Lock()
	session := s.engine.session
	s.engine.sessionMu.Unlock()
	if session != nil && link.IsConfigured() && session.key == link.URL+"\x00"+link.Username {
		status.LoggedIn = true
		status.UserID = session.userID
		cursor, err := s.engine.loadCursor(ctx, session.userID)
		if err == nil {
			status.Head = cursor.Head
			status.Seq = cursor.Seq
			status.Ignored = cursor.Ignored
		}
	}
	status.SignInAgain = link.refused && !status.LoggedIn
	if link.IsConfigured() {
		for _, kept := range s.engine.keptHostModes(ctx) {
			if !slices.Contains(status.Warnings, kept) {
				status.Warnings = append(status.Warnings, kept)
			}
		}
		status.Encryption = s.engine.encryptionState(ctx, link, session)
		if records, err := s.engine.loadE2EERecords(ctx); err == nil && status.UserID != "" {
			status.EncryptionElsewhere = records.keptElsewhere(e2eeLink(RemoteConfig{URL: link.URL, Username: link.Username}), status.UserID)
		}
		if session != nil {
			if a, ok := session.accountProtocol.(*encryptedAccount); ok {
				if status.Encryption == E2EEStateRestored {
					status.EncryptionServer = a.restoredState()
				}
				status.EncryptionMembers = a.knownMembers()
				status.EncryptionEnding = status.LoggedIn && (status.Encryption == "" || status.Encryption == E2EEStateActive) && a.changesEnd()
			}
		}
	}
	return status, nil
}

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/terminal"
	"github.com/Hello-CTF/NexTerm/internal/terminal/shellintegr"
	"github.com/Hello-CTF/NexTerm/internal/terminalgrid"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// durableUnrecoverableBanner tells the user why a durable tab ended at reconnect
// instead of silently attaching to an unverified helper session.
var durableUnrecoverableBanner = []byte(msg.T("\r\n\x1b[31m[NexTerm] Cannot recover this persistent terminal: no running instance was recorded for it\x1b[0m\r\n"))
var durableHelperRestartedBanner = []byte(msg.T("\r\n\x1b[31m[NexTerm] Persistent terminal ended: the persistent terminal helper restarted since the last attach\x1b[0m\r\n"))
var replayClear = []byte("\x1b[2J\x1b[3J\x1b[H")

var sshFallbackNotice = msg.T("The persistent terminal is unavailable and was switched to a temporary SSH terminal; this terminal cannot be restored after it is closed or disconnected")

type subscriber struct {
	client string
	// answers is set for an interactive client whose terminal emulator
	// answers queries; preview spectators do not.
	answers  bool
	producer *hub.Producer
	co       *outCoalescer
	paused   bool
	// attachmentId is the unique incarnation of this attachment, established
	// at attach time and bound to the ACK and the floor high-water, so a late
	// report from a previous incarnation of the same channel is rejected.
	attachmentId uint64
	// flushedOffset is the absolute stream offset (recovery-ring coordinates)
	// of the next byte to flush to this subscriber. It advances with every
	// fanout enqueue, so a saturated client's refused suffix is
	// [acceptedOffset, flushedOffset) regardless of paused coalescer buffers.
	flushedOffset int64
	// episodeFloor is the absolute stream offset this subscriber has accepted,
	// reported while its refusal episode is unresolved; the recovery ring
	// retains everything at or after it. -1 when no episode is open.
	episodeFloor int64
	// floorHighWater is the highest floor ever reported for this subscriber.
	// It persists across episodes so a late stale ACK after a resume cannot
	// reopen an old floor, and it resets to -1 on a fresh attach.
	floorHighWater int64
	// episodeGen is the generation of the subscriber's current refusal
	// episode. It advances only when a report opens the floor from closed, so
	// a resume carrying an older generation is provably stale: the episode it
	// belongs to is no longer current, and clearing the floor or unpausing on
	// its behalf would evict a live episode's retained suffix.
	episodeGen uint64
	// spectator marks a read-only preview channel; it never keeps a tab from
	// counting as detached.
	spectator bool
	// inputPassive is the input-owner state last announced to this answering
	// subscriber (input_owner.go); a new attachment starts active.
	inputPassive bool
	// viewer is set on a preview-link viewer's spectator channel: its
	// identity and the frames last announced to it (preview_viewers.go).
	viewer *previewViewerState
}

const streamAnchorType = "nexterm.stream-anchor"

// streamAnchor is the first frame of an attach output stream (hub JSON frame), telling the client this segment's sequence
// anchor: streamSeq is the ring absolute sequence number of the first non-control byte, controlBytes is the number of
// control bytes at the stream head that do not count toward the sequence (clear-screen escape); expired means the client
// anchor was not adopted and this attach fell back to a full clear-screen replay. The client computes the consumed
// sequence as streamSeq + max(0, bytes received - controlBytes) and brings it back via AttachOptions.FromSeq/FromEpoch on reconnect.
// classes lists the output-class spans (by stream sequence) of the bytes this stream will deliver: replay spans render
// without side effects, answered spans without automatic query replies; later spans arrive as stream-class frames ahead
// of their bytes. A full clear-screen replay is one replay span.
// attachmentId is the incarnation this frame was sent for: the client adopts it as its current attachment identity, so
// the ordered stream itself carries the incarnation even when the attach RPC response has not arrived yet.
type streamAnchor struct {
	Type         string      `json:"type"`
	Epoch        string      `json:"epoch"`
	StreamSeq    uint64      `json:"streamSeq"`
	ControlBytes int         `json:"controlBytes,omitempty"`
	Expired      bool        `json:"expired,omitempty"`
	AttachmentID uint64      `json:"attachmentId,omitempty"`
	Classes      []classSpan `json:"classes,omitempty"`
	// HistoryFrom (durable tabs) is the helper offset of the first helper
	// output byte at or after streamSeq: recorded output before it is read
	// with ReadDurableHistoryFor to show this view's earlier history.
	HistoryFrom *uint64 `json:"historyFrom,omitempty"`
	// InputPassive tells the view it is not the device that last typed into
	// the tab, so it must not write live clipboard requests (input_owner.go).
	InputPassive bool `json:"inputPassive,omitempty"`
}

type Tab struct {
	ID        string
	SessionID string

	// incarnation is the unique identity of this tab's creation: it is
	// assigned once at registration and never reused, so a removed and
	// recreated tab is distinguishable from the original even when their
	// versions coincide.
	incarnation uint64

	session    *Session
	terminal   TerminalState
	fanout     *terminal.Fanout
	durable    base.DurableAttachment
	ephemeral  bool
	retainable bool
	// regularRemote marks an SSH tab on a plain PTY or a Telnet tab: it ends with its connection, so it can never run
	// in the background.
	regularRemote bool
	shell         Shell
	// detectShell, set while an SSH tab's shell is unknown, asks the connection again: the file browser's probe of the
	// host may have learned its default shell after the tab opened.
	detectShell func() Shell

	mu           sync.Mutex
	cols         uint32
	rows         uint32
	gridRevision uint64
	grid         *terminalgrid.Model
	retire       chan struct{}
	channel      *channelHandle
	generation   uint64
	eventVersion uint64
	encoding     string
	subscribers  map[string]subscriber
	retained     bool
	retainedBy   string
	// Multi-client input state; see input_clients.go. lastInputClient is
	// the client whose input was last written to the shell, written only by
	// noteInputClientLocked (input_owner.go). inputOrder ranks the attached
	// clients by their latest input (inputSeq numbers inputs); sizeOwner is
	// the client whose size the PTY follows and sizeOwnerInput its latest
	// input; sizeOwned reports that the tab had a size owner, so a new one
	// must claim the grid back from observer mode.
	lastInputClient string
	inputSeq        uint64
	inputOrder      map[string]uint64
	sizeOwner       string
	sizeOwnerInput  time.Time
	sizeOwned       bool
	// Preview guest control (guest_control.go): guestControl is the guest
	// holding input control and guestLeaseUntil when its lease ends without
	// further input, after which another guest may take control.
	// ownerInputAt is the latest owner input that was not an automatic
	// reply; guests wait guestOwnerHold after it. guestBlockedUntil is when
	// guests may type again after the owner took control back.
	guestControl      string
	guestLeaseUntil   time.Time
	ownerInputAt      time.Time
	guestBlockedUntil time.Time
	// viewerSeq numbers preview viewers for their default names; kicked
	// holds the clients the owner removed, until the preview server asks
	// (ViewerKicked). viewerSyncPending coalesces viewer frame syncs.
	viewerSeq         int
	kicked            map[string]struct{}
	viewerSyncPending atomic.Bool
	// relayViewers are the viewers of a preview link relayed from this
	// desktop tab through a server shell (relay_viewers.go), keyed by client.
	// relayControl marks a server shell whose feeder arbitrates control
	// itself: its viewers get only resize frames from this manager.
	relayViewers map[string]*relayViewer
	relayControl bool
	// holds counts holders pinning a durable tab with no client attached; mirror is the preview state of the
	// server-held tab serving this tab's preview link (durable_hold.go).
	holds       int
	mirror      *mirroredPreview
	hidden      bool
	exited      bool
	closed      bool
	destroying  bool
	title       string
	titleCustom bool
	// titleChangedAt is the client-supplied time (Unix ms) of the last explicit
	// title decision (a rename or a clear); zero when unknown.
	titleChangedAt int64
	cancelPump     context.CancelFunc
	cwdTracker     *shellintegr.Tracker
	cwd            string
	// recoveredWindowTitle is the program window title the helper reported
	// when this tab was recovered; it stands in for the OSC title until the
	// terminal reports one, since the replayed tail may not contain it.
	recoveredWindowTitle string
	commandTrack         *shellintegr.CommandTracker
	commandState         shellintegr.CommandState
	pendingCmd           *pendingCommand
	durableFed           int64
	durableSeqs          durableSeqMap
	durableIdentity      base.DurableIdentity
	// durableLost marks a durable tab whose helper session reconnect could
	// not resume. It stays exited: a later reconnect must not replace it with
	// a plain PTY, because durable tabs never fall back to volatile shells.
	durableLost bool
	// exitConfirmed marks an exit the host reported (exit status, exited
	// result, clean end of the stream), as opposed to a tab left exited by
	// mere local evidence. Only a confirmed exit may kill the host process
	// when the tab is closed without an explicit mode.
	exitConfirmed bool
	// runtimeEpisode uniquely identifies the tab's current runtime episode
	// for roster evidence: minted once at registration for tabs with no
	// durable daemon identity and never reused, so remove/recreate and
	// manager restarts cannot alias two episodes. Durable tabs leave it
	// empty and report the daemon-assigned durableIdentity.Incarnation.
	runtimeEpisode   string
	metadataRevision uint64
	renameAttempts   map[string]*durableRenameAttempt
	streamEpoch      string
	outputWake       chan struct{}
	recovery         *recoveryRing
	// winrm is the line editor and PowerShell session of a WinRM tab, which
	// has no channel; set before the tab is published.
	winrm *winRMConsole

	// transcriptSkip is the rest of a recovered durable tab's replay, which is
	// history and never recorded again.
	transcriptSkip int64
	recording      tabRecording

	// History of a durable tab, in the helper's absolute offsets.
	// historyPrelude restores the modes in effect where the replay starts and
	// is rendered when the pump starts; pendingGap is output the helper
	// dropped before this process streamed it, reported to the transcript when
	// the pump starts. historyFrom, historyBase and historyTruncated are
	// reported in control events.
	historyPrelude   []byte
	pendingGap       int64
	pendingBanner    bool
	historyFrom      uint64
	historyBase      uint64
	historyTruncated bool

	// A recovered durable tab replays its recent history through the pump
	// before live output. replayUntil is the helper offset where that replay
	// ends; output before it is rendered without raising events (no query
	// replies, unread marks or command records).
	replayUntil int64
	// classes records how each output range was fed, by stream sequence.
	classes outputClasses

	ctx       context.Context
	cancel    context.CancelFunc
	responses *responseQueue
	feedGate  chan struct{}
	// writeGate serializes tab writes (capacity 1, empty = held by nobody).
	// Unlike a plain mutex it lets a queued writer give up early when its
	// context ends or the tab closes.
	writeGate chan struct{}
	// inputQueue holds Write calls waiting for the gate; whichever caller
	// holds the gate sends all of them as one channel write.
	inputMu      sync.Mutex
	inputQueue   []*queuedInput
	visibilityMu sync.Mutex
	lifecycleMu  sync.Mutex
	closeMu      sync.Mutex
	closeRetry   bool

	// createdAt and detachedAt back TabInfo.CreatedAt and DetachedAt; guarded by mu.
	createdAt  time.Time
	detachedAt time.Time
	// detaches counts subscribers removed by dropSubscriberLocked, so a rolled-back
	// attach can tell whether another subscriber left while it was registered.
	detaches uint64
	// reopened marks a durable tab recovered from a helper session this app run did not create.
	reopened bool
}

// acquireWrite takes the tab's write gate, giving up early when the caller's
// context ends or the tab closes; the returned release function must be
// called to free the gate for the next writer.
func (t *Tab) acquireWrite(ctx context.Context) (func(), error) {
	select {
	case t.writeGate <- struct{}{}:
		return func() { <-t.writeGate }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-t.ctx.Done():
		return nil, ErrTabClosed
	}
}

func (t *Tab) Info() TabInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.infoLocked()
}

func (t *Tab) listInfo() TabInfo {
	t.mu.Lock()
	info := t.infoLocked()
	info.LastOutputMSAgo = terminalLastOutputMSAgo(t.terminal)
	if info.DetachedAt != 0 {
		info.DetachedMSAgo = max(time.Since(t.detachedAt).Milliseconds(), 0)
	}
	durable := t.durable
	t.mu.Unlock()
	info.State = durableAttentionState(durable)
	return info
}

func (t *Tab) infoLocked() TabInfo {
	if t.shell == ShellUnknown && t.detectShell != nil {
		if detected := t.detectShell(); detected != ShellUnknown {
			t.shell, t.detectShell = detected, nil
		}
	}
	viewers := make(map[string]struct{})
	for _, subscriber := range t.subscribers {
		viewers[subscriber.client] = struct{}{}
	}
	return TabInfo{
		ID: t.ID, SessionID: t.SessionID, Cols: t.cols, Rows: t.rows, GridRevision: t.gridRevision,
		SizeOwner: t.sizeOwner, GuestControl: t.guestControlLocked(), Subscribers: len(t.subscribers), Viewers: len(viewers),
		Exited: t.exited, Retainable: t.retainable || !t.ephemeral && !t.regularRemote, Ephemeral: t.ephemeral, Durable: t.durable != nil, Cwd: t.cwd, Encoding: t.encoding,
		Title: t.title, TitleCustom: t.titleCustom, WindowTitle: t.dynamicTitle(), TitleChangedAt: t.titleChangedAt, Shell: t.shell, LastOutputAt: terminalLastOutputAt(t.terminal),
		CreatedAt: unixMilliOrZero(t.createdAt), DetachedAt: t.detachedAtLocked(), DetachedSinceOpen: t.detachedSinceOpenLocked(),
	}
}

func terminalLastOutputAt(state TerminalState) int64 {
	if core, ok := state.(interface{ LastOutputAt() int64 }); ok {
		return core.LastOutputAt()
	}
	return 0
}

func terminalLastOutputMSAgo(state TerminalState) int64 {
	if core, ok := state.(interface{ LastOutputAgo() time.Duration }); ok {
		return core.LastOutputAgo().Milliseconds()
	}
	return 0
}

func (t *Tab) controlEventLocked() ControlEvent {
	queue := recordingControlOrderForTab(t)
	queue.mu.Lock()
	queue.orderHeld.Store(true)
	info := t.infoLocked()
	t.eventVersion++
	t.persistVersionFloorLocked()
	event := ControlEvent{
		TabID: t.ID, Cols: info.Cols, Rows: info.Rows, GridRevision: info.GridRevision,
		SizeOwner: info.SizeOwner, GuestControl: info.GuestControl, PreviewViewers: t.previewViewersLocked(),
		GuestBlockedUntil: t.guestBlockedUntilLocked(), Subscribers: info.Subscribers,
		Viewers: info.Viewers, Exited: info.Exited, ExitConfirmed: t.exitConfirmed, DurableLost: t.durableLost, Version: t.eventVersion, Cwd: t.cwd, Durable: info.Durable,
		Title: t.title, TitleCustom: t.titleCustom, TitleChangedAt: t.titleChangedAt,
		HistoryFrom: t.historyFrom, HistoryBase: t.historyBase, HistoryTruncated: t.historyTruncated,
	}
	queue.pending[event.Version] = recordingControlEvent{event: event, closed: t.closed}
	queue.orderHeld.Store(false)
	queue.mu.Unlock()
	return event
}

func (t *Tab) exitEventLocked(exitCode *int) ExitEvent {
	t.eventVersion++
	t.persistVersionFloorLocked()
	return ExitEvent{TabID: t.ID, ExitCode: exitCode, Version: t.eventVersion}
}

func (t *Tab) persistVersionFloorLocked() {
	store, ok := t.durable.(durableVersionFloor)
	if !ok {
		return
	}
	_ = store.PersistDurableVersions(t.eventVersion, t.gridRevision)
}

func (m *Manager) OpenTab(ctx context.Context, options OpenTabOptions) (TabInfo, error) {
	if !validSize(options.Cols, options.Rows) {
		return TabInfo{}, ErrInvalidSize
	}
	if options.ChannelID == "" && !options.Detached {
		return TabInfo{}, hub.ErrInvalidChannel
	}
	if options.ChannelID != "" && options.Detached {
		return TabInfo{}, ErrInvalidOptions
	}
	if m.terminals == nil {
		return TabInfo{}, ErrUnsupported
	}
	if options.Durable != nil {
		if options.Ephemeral || options.Durable.Recover && options.TabID == "" {
			return TabInfo{}, ErrInvalidOptions
		}
	}
	tabID := options.TabID
	if tabID == "" {
		tabID = ids.New()
	}

	m.mu.Lock()
	session := m.sessions[options.SessionID]
	if session == nil {
		m.mu.Unlock()
		return TabInfo{}, ErrSessionNotFound
	}
	if options.TabID != "" && m.tabs[tabID] != nil {
		m.mu.Unlock()
		return TabInfo{}, ErrTabExists
	}
	session.mu.Lock()
	if m.closed || session.closed {
		session.mu.Unlock()
		m.mu.Unlock()
		return TabInfo{}, ErrSessionClosed
	}
	if !sessionOwnerAllowed(session, userIDFromContext(ctx)) {
		session.mu.Unlock()
		m.mu.Unlock()
		return TabInfo{}, ErrForbidden
	}
	if session.status != StatusConnected || session.transport == nil {
		session.mu.Unlock()
		m.mu.Unlock()
		return TabInfo{}, ErrDisconnected
	}
	// Remote shells are a pushed feed with no backend channel; opening a tab here would attach to nothing.
	if session.Asset().Kind == KindRemote {
		session.mu.Unlock()
		m.mu.Unlock()
		return TabInfo{}, ErrUnsupported
	}
	generation := session.generation
	transport := session.transport
	// Asset() carries the configuration a reconnect reloaded; the asset field keeps the one the session opened with.
	asset := session.Asset()
	kind := asset.Kind
	encoding := asset.Encoding
	startupCommand := asset.StartupCommand
	environment := asset.Env
	if options.Durable != nil {
		session.durableOpening++
		defer func() {
			session.mu.Lock()
			session.durableOpening--
			session.mu.Unlock()
		}()
	}
	session.mu.Unlock()
	m.mu.Unlock()
	if options.Retainable && (kind != KindLocal || !options.Ephemeral || options.Durable != nil) {
		return TabInfo{}, ErrInvalidOptions
	}
	openStart := time.Now()
	var provider base.DurableProvider
	var fallbackCause error
	if options.Durable != nil {
		var err error
		switch {
		case kind == KindSSH && options.durableCachedOnly:
			provider = session.cachedDurableProvider(transport, generation)
			if provider == nil {
				return TabInfo{}, msg.Errorf("%w: the session reconnected; the persistent terminal component needs to be prepared again", ErrDurableUnavailable)
			}
		case kind == KindSSH && options.DurableFallback && !options.Durable.Recover:
			provider, err = m.automaticDurableProvider(ctx, session, transport, generation)
		case kind == KindLocal && options.durableCachedOnly:
			provider, err = m.localDurableProvider(ctx, 0, false)
		case kind == KindLocal:
			// Only an existing terminal may live in a helper that takes no new ones.
			provider, err = m.durableProviderFor(ctx, session, transport, kind, generation, options.Durable.Recover)
		default:
			provider, err = m.durableProviderFor(ctx, session, transport, kind, generation, !options.DurableFallback)
		}
		if err == nil && kind == KindSSH && options.DurableFallback && !options.Durable.Recover {
			err = session.cachedDurableCreateFailure(transport, generation)
		}
		if err != nil {
			if !durableFallbackAllowed(ctx, kind, options, transport, err) {
				return TabInfo{}, err
			}
			fallbackCause = err
			options = regularFallbackOptions(kind, options)
		}
		if fallbackCause != nil {
			m.logger.Debug("open tab: durable provider unavailable, using regular PTY",
				"session", session.ID, "tab", tabID, "cause", fallbackCause.Error(), "elapsed_ms", time.Since(openStart).Milliseconds())
		} else {
			m.logger.Debug("open tab: durable provider ready",
				"session", session.ID, "tab", tabID, "recover", options.Durable.Recover, "elapsed_ms", time.Since(openStart).Milliseconds())
		}
	}
	if err := validateEncoding(encoding); err != nil {
		return TabInfo{}, err
	}

	cols, rows := options.Cols, options.Rows
	var channel *channelHandle
	var durableAttachment base.DurableAttachment
	destroyOnFailure := options.Durable != nil && !options.Durable.Recover
	var terminal TerminalState
	cleanup := func() error {
		var killErr error
		if destroyOnFailure && durableAttachment != nil {
			killErr = m.killDurable(durableAttachment)
		}
		if channel != nil {
			_ = channel.Close()
		}
		if terminal != nil {
			terminal.Close()
		}
		return killErr
	}
	var err error
	if options.Durable != nil {
		var opened base.DurableAttachment
		if options.Durable.Recover {
			opened, err = attachRecoveredDurable(ctx, provider, tabID, options.Durable.Identity)
		} else {
			env := make([]string, 0, len(environment)+len(options.Durable.Env))
			for key, value := range environment {
				env = append(env, key+"="+value)
			}
			sort.Strings(env)
			env = append(durableTerminalEnv(options.Term), env...)
			command, dir := options.Durable.Command, options.Durable.Dir
			if launch, ok := transport.Transport.(localLaunchSource); ok && kind == KindLocal && len(command) == 0 {
				var localEnv []string
				command, dir, localEnv = launch.DurableLaunch()
				env = append(localEnv, env...)
			}
			env = append(env, options.Durable.Env...)
			opened, err = provider.Create(ctx, base.DurableCreateOptions{
				ID: tabID, Command: command, Dir: dir, Env: env,
				Cols: options.Cols, Rows: options.Rows, HistoryLimit: m.durableHistoryLimit(ctx),
			})
		}
		if opened != nil {
			durableAttachment = opened
			channel = newChannelHandle(opened)
		}
		if err != nil {
			cleanupErr := cleanup()
			if cleanupErr == nil && opened == nil && durableFallbackAllowed(ctx, kind, options, transport, err) {
				m.logger.Debug("open tab: durable create failed, retrying with regular PTY",
					"session", session.ID, "tab", tabID, "cause", err.Error(), "elapsed_ms", time.Since(openStart).Milliseconds())
				fallback, fallbackErr := m.OpenTab(ctx, regularFallbackOptions(kind, options))
				if fallbackErr != nil {
					return TabInfo{}, fallbackErr
				}
				if kind == KindLocal {
					fallback.FallbackNotice = m.localFallbackNoticeFor(session, options.Detached, err)
					return fallback, nil
				}
				session.cacheDurableCreateFailure(transport, generation, err)
				if options.Detached {
					fallback.FallbackNotice = sshFallbackNotice
				} else if session.claimDurableFallbackNotice(generation) {
					m.logger.Warn("SSH durable terminal unavailable; using regular PTY", "session", session.ID, "error", err)
					fallback.FallbackNotice = sshFallbackNotice
				}
				return fallback, nil
			}
			return TabInfo{}, errors.Join(err, cleanupErr)
		}
		if channel == nil {
			return TabInfo{}, errors.Join(errors.New("durable provider returned a nil attachment"), cleanup())
		}
		if !options.Durable.Recover {
			session.clearDurableCreateFailure(transport, generation)
		}
		if kind == KindLocal {
			session.clearLocalFallbackNotice()
		}
		if options.Durable.Recover {
			if grid, ok := durableAttachment.(durableGridSource); ok {
				if actualCols, actualRows, ok := grid.DurableGrid(); ok && validSize(actualCols, actualRows) {
					cols, rows = actualCols, actualRows
				}
			}
		}
	} else if ptyBacked(kind) {
		ptyTransport, ok := transport.Transport.(base.PTYTransport)
		if !ok {
			return TabInfo{}, errors.Join(ErrUnsupported, cleanup())
		}
		term := options.Term
		if term == "" {
			term = "xterm-256color"
		}
		ptyStart := time.Now()
		opened, err := ptyTransport.OpenPTY(ctx, base.PTYOptions{
			Cols: options.Cols, Rows: options.Rows, Term: term, ExpectedGeneration: transport.Generation(),
		})
		m.logger.Debug("open tab: OpenPTY returned",
			"session", session.ID, "tab", tabID, "ok", err == nil, "pty_ms", time.Since(ptyStart).Milliseconds(), "elapsed_ms", time.Since(openStart).Milliseconds())
		if opened != nil {
			channel = newChannelHandle(opened)
		}
		if err != nil {
			return TabInfo{}, errors.Join(err, cleanup())
		}
		if channel == nil {
			return TabInfo{}, errors.Join(errors.New("transport returned a nil PTY"), cleanup())
		}
	}

	var durableIdentity base.DurableIdentity
	var metadataRevision uint64
	if options.Durable != nil {
		metadataRevision = options.Durable.MetadataRevision
		if options.Durable.Identity != nil {
			durableIdentity = *options.Durable.Identity
		} else {
			durableIdentity, _ = durableAttachmentIdentity(durableAttachment)
		}
	}
	terminal, err = m.terminals.NewTerminal(TerminalConfig{
		TabID: tabID, SessionID: session.ID, Cols: cols, Rows: rows, Encoding: encoding,
	})
	if err != nil {
		return TabInfo{}, errors.Join(err, cleanup())
	}
	m.logger.Debug("open tab: terminal created",
		"session", session.ID, "tab", tabID, "cols", cols, "rows", rows, "elapsed_ms", time.Since(openStart).Milliseconds())

	tabCtx, cancel := context.WithCancel(m.ctx)
	shell := ShellUnknown
	var detectShell func() Shell
	switch kind {
	case KindLocal:
		if local, ok := transport.Transport.(interface{ Shell() string }); ok {
			classified := Shell(local.Shell())
			switch classified {
			case ShellPowerShell, ShellCmd, ShellPOSIX:
				shell = classified
			}
		}
	case KindSSH:
		// The SSH form writes no shell option; only what a probe of the host learned counts.
		if detector, ok := transport.Transport.(remoteShellDetector); ok {
			detectShell = func() Shell { return ClassifyShellProgram(detector.DetectedShell()) }
			shell = detectShell()
		}
	}
	if shell != ShellUnknown {
		detectShell = nil
	}
	tab := &Tab{
		ID: tabID, SessionID: session.ID, session: session, terminal: terminal, fanout: m.newOutputFanout(),
		ephemeral: options.Ephemeral, retainable: options.Retainable, regularRemote: (kind == KindSSH || kind == KindTelnet) && options.Durable == nil, cols: cols, rows: rows, encoding: canonicalEncoding(encoding),
		channel: channel, durable: durableAttachment, generation: generation, subscribers: make(map[string]subscriber),
		exited: options.Durable != nil && options.Durable.Recover && options.Durable.RecoveredExited,
		shell:  shell, detectShell: detectShell,
		ctx: tabCtx, cancel: cancel, responses: newResponseQueue(generation), feedGate: make(chan struct{}, 1),
		writeGate:  make(chan struct{}, 1),
		cwdTracker: shellintegr.NewTracker(), commandTrack: shellintegr.NewCommandTracker(),
		durableIdentity: durableIdentity, metadataRevision: metadataRevision,
		streamEpoch: ids.New(), outputWake: make(chan struct{}),
		createdAt: openStart, detachedAt: openStart, reopened: options.Durable != nil && options.Durable.Recover,
	}
	if options.Durable == nil {
		tab.runtimeEpisode = ids.New()
	}
	if kind == KindWinRM {
		tab.winrm = newWinRMConsole(m, tab)
	}
	if options.Ephemeral {
		tab.recovery = newRecoveryRing(recoveryRingBytes)
	}
	if options.Durable != nil && options.Durable.Recover {
		if replay, ok := durableReplayOf(durableAttachment); ok {
			tab.durableFed = int64(replay.ReplayFrom)
			tab.historyPrelude = replay.Prelude
			tab.historyFrom = replay.ReplayFrom
			tab.historyBase = replay.HistoryBase
			tab.historyTruncated = replay.HistoryBase > 0
			if replay.HistoryNext > replay.ReplayFrom {
				tab.replayUntil = int64(replay.HistoryNext)
			}
			// The replay is output from before this attach: it is never
			// recorded, a recording starts with the screen instead.
			tab.transcriptSkip = int64(replay.HistoryNext - replay.ReplayFrom)
		}
		if store, ok := durableAttachment.(durableVersionFloor); ok {
			if eventVersion, gridRevision, err := store.DurableVersions(); err == nil {
				tab.eventVersion = eventVersion
				tab.gridRevision = gridRevision
			}
		}
		if options.Durable.Recover {
			// The helper's last OSC 7 directory and window title describe the
			// running program until the replay or new output reports its own.
			tab.cwd = options.Durable.Cwd
			tab.recoveredWindowTitle = options.Durable.WindowTitle
			// The helper's descriptor title is canonical.
			tab.title = options.Durable.Title
			// Only a real custom title latches the precedence over the OSC
			// dynamic title; the default empty canonical title must not
			// lock the OSC title out for the tab's lifetime.
			tab.titleCustom = options.Durable.Title != ""
			if at := options.Durable.TitleChangedAt; at > 0 {
				// The helper recorded when the title was decided (a rename or a
				// clear), so later and earlier client decisions order against it.
				tab.titleChangedAt = clampTitleDecisionTime(at, time.Now())
			} else if tab.titleCustom {
				// An older helper records no decision time: stamp the moment
				// this backend first observes the title, never zero, so a
				// stale timestamped client decision cannot overwrite it.
				tab.titleChangedAt = time.Now().UnixMilli()
			}
			if !tab.titleCustom {
				tab.title = tab.dynamicTitle()
			}
		}
	}
	tab.feedGate <- struct{}{}
	if err := m.initGrid(tab, channel, generation); err != nil {
		cancel()
		return TabInfo{}, errors.Join(err, cleanup())
	}
	terminal.SetResponseHandler(tab.responses.enqueue)

	m.mu.Lock()
	session.mu.Lock()
	current := !m.closed && !session.closed && m.sessions[session.ID] == session && session.status == StatusConnected && session.generation == generation && session.transport == transport && m.tabs[tab.ID] == nil
	if current {
		m.nextTabIncarnation++
		tab.incarnation = m.nextTabIncarnation
		m.tabs[tab.ID] = tab
		session.tabs[tab.ID] = tab
		session.idleSince = time.Time{}
	}
	session.mu.Unlock()
	m.mu.Unlock()
	if !current {
		cancel()
		cleanupErr := cleanup()
		if options.TabID != "" {
			m.mu.Lock()
			exists := m.tabs[tab.ID] != nil
			m.mu.Unlock()
			if exists {
				return TabInfo{}, errors.Join(ErrTabExists, cleanupErr)
			}
		}
		return TabInfo{}, errors.Join(ErrStaleGeneration, cleanupErr)
	}
	if !m.startResponses(tab) {
		return TabInfo{}, errors.Join(ErrSessionClosed, m.closeTab(tab, destroyOnFailure))
	}

	var info TabInfo
	if options.Detached {
		tab.mu.Lock()
		info = tab.infoLocked()
		event := tab.controlEventLocked()
		tab.mu.Unlock()
		m.emit(ctx, TopicTerminalControl, event)
	} else {
		info, err = m.attach(ctx, tab, AttachOptions{ClientID: options.ClientID, ChannelID: options.ChannelID}, false)
		if err != nil {
			return TabInfo{}, errors.Join(err, m.closeTab(tab, destroyOnFailure))
		}
	}
	m.transcriptResize(ctx, tab, cols, rows)
	if kind == KindWinRM {
		if err := m.feed(ctx, tab, generation, winRMBanner); err != nil {
			return TabInfo{}, errors.Join(err, m.closeTab(tab, destroyOnFailure))
		}
		tab.winrm.start()
	} else if !m.startPump(tab, channel, generation) {
		return TabInfo{}, errors.Join(ErrSessionClosed, m.closeTab(tab, destroyOnFailure))
	}
	if (options.Durable == nil || !options.Durable.Recover) && startupCommand != "" && startupCommandSupported(kind) {
		_ = writeChannelContext(ctx, channel, []byte(startupCommand+"\n"))
	}
	if fallbackCause != nil && kind == KindLocal {
		info.FallbackNotice = m.localFallbackNoticeFor(session, options.Detached, fallbackCause)
	} else if fallbackCause != nil {
		if options.Detached {
			info.FallbackNotice = sshFallbackNotice
		} else if session.claimDurableFallbackNotice(generation) {
			m.logger.Warn("SSH durable terminal unavailable; using regular PTY", "session", session.ID, "error", fallbackCause)
			info.FallbackNotice = sshFallbackNotice
		}
	}
	return info, nil
}

// CreateTabOptions describes a detached terminal tab opened on behalf of a
// client that is not (yet) attached, such as an AI-created terminal.
type CreateTabOptions struct {
	SessionID string
	Cols      uint32
	Rows      uint32
	Title     string
	// Command is an optional startup command written to the new shell; only
	// kinds with createTabCommandSupported accept it, others reject the call.
	Command string
	// RequireDurable makes the call return a durable tab or an error wrapping
	// ErrDurableUnavailable; it never falls back to a regular terminal and does
	// not wait for the helper (use WaitDurable first when it may still deploy).
	RequireDurable bool
	// ForceRegular opens a regular terminal even when the asset or account would
	// use a durable one (ssh and local; device terminals are always durable).
	// It cannot be combined with RequireDurable.
	ForceRegular bool
}

func (m *Manager) CreateTab(ctx context.Context, options CreateTabOptions) (TabInfo, error) {
	session, err := m.Session(options.SessionID)
	if err != nil {
		return TabInfo{}, err
	}
	kind := session.Asset().Kind
	if options.ForceRegular && options.RequireDurable {
		return TabInfo{}, fmt.Errorf("%w: ForceRegular and RequireDurable are mutually exclusive", ErrUnsupported)
	}
	// Remote shells have no backend channel; creating a tab there would panic in OpenTab. Other kinds
	// (local/ssh/docker/device/winrm) all support detached creation.
	if kind == KindRemote {
		if options.RequireDurable {
			return TabInfo{}, fmt.Errorf("%w: %w", ErrDurableUnavailable, ErrUnsupported)
		}
		return TabInfo{}, ErrUnsupported
	}
	if options.Command != "" && !createTabCommandSupported(kind) {
		return TabInfo{}, ErrUnsupported
	}
	var title string
	if options.Title != "" {
		title, err = normalizeTabTitle(options.Title)
		if err != nil {
			return TabInfo{}, err
		}
	}
	cols, rows := options.Cols, options.Rows
	if cols == 0 || rows == 0 {
		cols, rows = 80, 24
	}
	open := OpenTabOptions{
		SessionID: options.SessionID, Cols: cols, Rows: rows,
		Ephemeral: kind == KindLocal, Detached: true,
	}
	mode, err := m.terminalModeFor(ctx, session)
	if err != nil {
		return TabInfo{}, err
	}
	if options.RequireDurable {
		readiness, err := m.PrepareDurable(ctx, options.SessionID)
		if err != nil {
			return TabInfo{}, err
		}
		if readiness.State != DurableReady {
			return TabInfo{}, durableUnavailableError(readiness)
		}
		open.Ephemeral = false
		open.Durable = &DurableTabOptions{}
		open.DurableFallback = false
		open.durableCachedOnly = kind == KindSSH || kind == KindLocal
	} else if kind == KindDevice || kind == KindSSH && mode != TerminalModeRegular && !options.ForceRegular {
		open.Durable = &DurableTabOptions{}
		open.DurableFallback = kind == KindSSH
	}
	if !options.RequireDurable && !options.ForceRegular && kind == KindLocal && mode != TerminalModeRegular && m.localDurableEnabled() {
		open.Ephemeral = false
		open.Durable = &DurableTabOptions{}
		open.DurableFallback = true
	}
	session.mu.Lock()
	openGeneration := session.generation
	session.mu.Unlock()
	info, err := m.OpenTab(ctx, open)
	if err != nil {
		if options.RequireDurable && (sshHelperUnavailable(err) || localHelperUnavailable(err)) {
			return TabInfo{}, fmt.Errorf("%w: %s", ErrDurableUnavailable, durableReadinessReason(err))
		}
		return TabInfo{}, err
	}
	fallbackNotice := info.FallbackNotice
	if title != "" {
		info, err = m.RenameTab(ctx, info.ID, title)
		if err != nil {
			return TabInfo{}, errors.Join(err, m.CloseTab(info.ID))
		}
	}
	if options.Command != "" {
		tab, err := m.Tab(info.ID)
		if err != nil {
			return TabInfo{}, err
		}
		tab.mu.Lock()
		channel := tab.channel
		exited := tab.exited
		tab.mu.Unlock()
		if exited || channel == nil {
			return TabInfo{}, errors.Join(ErrTabClosed, m.CloseTab(info.ID))
		}
		if err := writeChannelContext(ctx, channel, []byte(options.Command+"\n")); err != nil {
			return TabInfo{}, errors.Join(err, m.CloseTab(info.ID))
		}
	}
	info.FallbackNotice = ""
	if kind == KindLocal {
		// Every regular local terminal an agent creates reports why.
		info.FallbackNotice = fallbackNotice
	} else if fallbackNotice != "" && session.claimDurableFallbackNotice(openGeneration) {
		m.logger.Warn("SSH durable terminal unavailable; using regular PTY", "session", session.ID)
		info.FallbackNotice = fallbackNotice
	}
	return info, nil
}

// RenameTab sets the custom title of a terminal tab and emits a control event
// so every attached client refreshes. Durable tabs persist the title and
// restore it on recovery; other tabs keep it in memory for their lifetime.
// A blank title clears the custom title and returns the tab to the OSC
// dynamic title.
func (m *Manager) RenameTab(ctx context.Context, tabID, title string) (TabInfo, error) {
	return m.RenameTabAt(ctx, tabID, title, 0)
}

// RenameTabAt is RenameTab with the client's decision time (Unix ms), which
// clients use to order title decisions across devices; zero means now.
//
// Decision times are wall-clock Unix milliseconds from the deciding client,
// so ordering across devices is best effort and as good as their clocks. A
// time more than maxTitleClockSkew ahead of this backend is clamped, so a
// skewed or hostile client cannot pin a title against every later decision.
func (m *Manager) RenameTabAt(ctx context.Context, tabID, title string, at int64) (TabInfo, error) {
	at = clampTitleDecisionTime(at, time.Now())
	clear := blankTabTitle(title)
	if clear {
		title = ""
	} else {
		normalized, err := normalizeTabTitle(title)
		if err != nil {
			return TabInfo{}, err
		}
		title = normalized
	}
	tab, err := m.Tab(tabID)
	if err != nil {
		return TabInfo{}, err
	}
	tab.lifecycleMu.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			tab.lifecycleMu.Unlock()
		}
	}()
	tab.session.mu.Lock()
	allowed := sessionOwnerAllowed(tab.session, userIDFromContext(ctx))
	transport := tab.session.transport
	generation := tab.session.generation
	kind := tab.session.asset.Kind
	status := tab.session.status
	tab.session.mu.Unlock()
	if !allowed {
		return TabInfo{}, ErrForbidden
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return TabInfo{}, ErrTabClosed
	}
	durable := tab.durable != nil
	tab.mu.Unlock()
	if durable && status != StatusConnected {
		return TabInfo{}, ErrDisconnected
	}
	if durable {
		provider, err := m.durableProviderFor(ctx, tab.session, transport, kind, generation, kind == KindLocal)
		if err != nil {
			return TabInfo{}, err
		}
		unlocked = true
		tab.lifecycleMu.Unlock()
		info, err := m.renameCanonicalTab(ctx, tab, provider, title, at)
		if err != nil || info.TitleCustom {
			return info, err
		}
		return m.restoreDynamicTitle(ctx, tab, info), nil
	}
	tab.mu.Lock()
	if clear {
		tab.titleCustom = false
		// Read under the lock after unlatching, so an OSC title the feed
		// reported meanwhile is not lost.
		tab.title = tab.dynamicTitle()
	} else {
		tab.title = title
		tab.titleCustom = true
	}
	tab.titleChangedAt = at
	event := tab.controlEventLocked()
	info := tab.infoLocked()
	tab.mu.Unlock()
	m.emit(ctx, TopicTerminalControl, event)
	return info, nil
}

// maxTitleClockSkew bounds how far a client decision time may run ahead of
// this backend's clock.
const maxTitleClockSkew = 5 * time.Minute

func clampTitleDecisionTime(at int64, now time.Time) int64 {
	nowMS := now.UnixMilli()
	if at <= 0 {
		return nowMS
	}
	return min(at, nowMS+maxTitleClockSkew.Milliseconds())
}

// dynamicTitle reads the OSC 0/2 title the terminal state last reported, or
// the helper's window title a recovered tab started with until the terminal
// reports its own. The terminal state lock is a leaf lock, so it may be read
// under tab.mu, which callers must hold.
func (t *Tab) dynamicTitle() string {
	if source, ok := t.terminal.(interface{ Title() string }); ok {
		if title := source.Title(); title != "" {
			t.recoveredWindowTitle = ""
			return title
		}
	}
	return t.recoveredWindowTitle
}

// restoreDynamicTitle shows the current OSC dynamic title again after a
// canonical rename cleared the custom title.
func (m *Manager) restoreDynamicTitle(ctx context.Context, tab *Tab, info TabInfo) TabInfo {
	tab.mu.Lock()
	dynamic := tab.dynamicTitle()
	if tab.titleCustom || tab.closed || tab.title == dynamic {
		tab.mu.Unlock()
		return info
	}
	tab.title = dynamic
	event := tab.controlEventLocked()
	info = tab.infoLocked()
	tab.mu.Unlock()
	m.emit(ctx, TopicTerminalControl, event)
	return info
}

func (m *Manager) AttachTab(ctx context.Context, tabID string, options AttachOptions) (TabInfo, error) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return TabInfo{}, err
	}
	tab.session.mu.Lock()
	allowed := sessionOwnerAllowed(tab.session, userIDFromContext(ctx))
	tab.session.mu.Unlock()
	if !allowed {
		return TabInfo{}, ErrForbidden
	}
	return m.attach(ctx, tab, options, true)
}

func (m *Manager) attach(ctx context.Context, tab *Tab, options AttachOptions, clear bool) (TabInfo, error) {
	if options.ChannelID == "" {
		return TabInfo{}, hub.ErrInvalidChannel
	}
	if options.ReplayBytes < 0 {
		options.ReplayBytes = m.defaultReplay
	}
	attachCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(tab.ctx, cancel)
	defer func() {
		stop()
		cancel()
	}()
	if err := tab.lockFeed(attachCtx); err != nil {
		return TabInfo{}, err
	}
	defer tab.unlockFeed()
	m.mu.Lock()
	occupied := m.channelTabs[options.ChannelID] != "" && m.channelTabs[options.ChannelID] != tab.ID
	m.mu.Unlock()
	if occupied {
		return TabInfo{}, errors.New("channel already attached to another tab")
	}

	var incarnation uint64
	reserved := false
	producer, err := m.bus.Producer(options.ChannelID, func(token uint64, receiverClosed bool) error {
		incarnation = token
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.closed || m.tabs[tab.ID] != tab {
			return ErrTabClosed
		}
		if owner := m.channelTabs[options.ChannelID]; owner != "" && owner != tab.ID {
			return errors.New("channel already attached to another tab")
		}
		if receiverClosed {
			tab.mu.Lock()
			reject := tab.ephemeral && !tab.retainable
			tab.mu.Unlock()
			if reject {
				return hub.ErrDetached
			}
		}
		m.channelTabs[options.ChannelID] = tab.ID
		m.channelIncarnations[options.ChannelID] = token
		reserved = true
		return nil
	})
	if err != nil {
		if reserved {
			m.releaseChannelReservation(tab.ID, options.ChannelID, incarnation)
		}
		return TabInfo{}, err
	}
	tab.mu.Lock()
	old, replaced := tab.subscribers[options.ChannelID]
	if replaced {
		tab.dropSubscriberLocked(options.ChannelID)
		tab.syncRecoveryFloorLocked()
		tab.releaseDetachedInputLocked()
	}
	tab.mu.Unlock()
	if replaced {
		if tab.fanout != nil {
			tab.fanout.Detach(options.ChannelID)
		}
		old.co.teardown()
		_ = old.producer.Close()
	}
	attached := false
	registered := false
	var registeredDetaches uint64
	var co *outCoalescer
	// Recording starts or resumes with this client under the feed gate, so
	// the screen it starts with precedes any later output.
	defer func() {
		if attached {
			m.recordingWatched(ctx, tab)
		}
	}()
	defer func() {
		if !attached {
			if registered {
				// The attach failed after the incarnation was registered but
				// before it committed: roll the subscriber back so the channel
				// never keeps a half-attached incarnation. The identity guard
				// leaves a newer attachment in place.
				m.mu.Lock()
				tab.mu.Lock()
				if current, ok := tab.subscribers[options.ChannelID]; ok && current.co == co {
					// A rolled-back attach never counted as attached: the
					// detach time it hid stays, unless another subscriber
					// left meanwhile and this one only kept the tab from
					// counting as detached.
					delete(tab.subscribers, options.ChannelID)
					if !tab.hasInteractiveSubscriberLocked() && tab.detaches != registeredDetaches {
						tab.detachedAt = time.Now()
					}
					tab.syncRecoveryFloorLocked()
					tab.releaseDetachedInputLocked()
				}
				tab.mu.Unlock()
				m.mu.Unlock()
				co.teardown()
			}
			_ = producer.Close()
			m.releaseChannelReservation(tab.ID, options.ChannelID, incarnation)
		}
	}()
	if err := m.bus.DiscardPending(options.ChannelID); err != nil {
		return TabInfo{}, err
	}

	// Register the subscriber before the anchor and replay are sent: the
	// anchor carries the new incarnation, and the client's first ACK must
	// land on a live subscriber even when it arrives ahead of the attach
	// response. Live output cannot interleave with the replay — the feed gate
	// is held for the whole attach — and the fanout wiring and the input
	// state still commit only after the sends succeed.
	m.mu.Lock()
	if m.closed || m.tabs[tab.ID] != tab || m.channelTabs[options.ChannelID] != tab.ID || m.channelIncarnations[options.ChannelID] != incarnation {
		m.mu.Unlock()
		return TabInfo{}, hub.ErrDetached
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		m.mu.Unlock()
		return TabInfo{}, ErrTabClosed
	}
	client := clientID(options.ClientID)
	co = newOutCoalescer(func() { m.flushSubscriberOutput(tab.ID, options.ChannelID) })
	flushedOffset := int64(0)
	if tab.recovery != nil {
		flushedOffset = tab.recovery.currentOffset()
	}
	m.nextAttachmentId++
	attachmentId := m.nextAttachmentId
	tab.subscribers[options.ChannelID] = subscriber{
		client: client, answers: true, producer: producer, co: co, attachmentId: attachmentId, flushedOffset: flushedOffset, episodeFloor: -1, floorHighWater: -1,
	}
	registeredDetaches = tab.detaches
	tab.mu.Unlock()
	m.mu.Unlock()
	registered = true

	anchor, control, replay := m.planAttachReplay(tab, options, clear)
	if anchor != nil {
		anchor.AttachmentID = attachmentId
		tab.mu.Lock()
		anchor.InputPassive = tab.anchorInputPassiveLocked(options.ChannelID)
		tab.mu.Unlock()
		// A full clear-screen replay redraws history: all replay. An adopted
		// resume delivers output this view missed, classified as it was fed.
		// The feed gate is held, so the classes match the bytes sent.
		end := anchor.StreamSeq + uint64(len(replay))
		if options.FromSeq > 0 && !anchor.Expired {
			tab.mu.Lock()
			anchor.Classes = tab.classes.within(anchor.StreamSeq, end, client)
			tab.mu.Unlock()
		} else if len(replay) > 0 {
			anchor.Classes = []classSpan{{From: anchor.StreamSeq, To: end, Kind: classReplay}}
		}
		frame, _ := json.Marshal(anchor)
		if err := producer.SendJSON(attachCtx, frame); err != nil {
			return TabInfo{}, err
		}
	}
	if len(control) > 0 {
		if err := producer.SendBinary(attachCtx, control); err != nil {
			return TabInfo{}, err
		}
	}
	for len(replay) > 0 {
		size := min(len(replay), 64<<10)
		if err := producer.SendBinary(attachCtx, replay[:size]); err != nil {
			return TabInfo{}, err
		}
		replay = replay[size:]
	}

	m.mu.Lock()
	if m.closed || m.tabs[tab.ID] != tab || m.channelTabs[options.ChannelID] != tab.ID || m.channelIncarnations[options.ChannelID] != incarnation {
		m.mu.Unlock()
		return TabInfo{}, hub.ErrDetached
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		m.mu.Unlock()
		return TabInfo{}, ErrTabClosed
	}
	tab.noteAttachLocked(client, m.now())
	m.attachSubscriberOutput(tab, options.ChannelID, incarnation, producer, co)
	info := tab.infoLocked()
	info.AttachmentID = attachmentId
	event := tab.controlEventLocked()
	tab.mu.Unlock()
	m.mu.Unlock()
	attached = true
	// The anchor carried this view's state; other views may change with it
	// (the input owner came back). The feed gate is still held.
	m.syncInputOwnerFeedLocked(tab)
	m.emit(attachCtx, TopicTerminalControl, event)
	return info, nil
}

// planAttachReplay computes the output stream to send for one attach: when the client anchor (FromSeq +
// FromEpoch) is adoptable, it resumes from that offset without clear-screen control bytes; when the anchor is
// missing, the epoch mismatches, it has rolled out of the ring, or the gap exceeds the ReplayBytes limit, it falls
// back to the existing clear-screen + full replay and marks the anchor expired. Terminals without sequence tracking have a nil anchor and no anchor frame is sent.
func (m *Manager) planAttachReplay(tab *Tab, options AttachOptions, clear bool) (*streamAnchor, []byte, []byte) {
	core, ok := tab.terminal.(interface {
		ReplayFrom(uint64, int) ([]byte, uint64, bool)
		LatestSeq() uint64
	})
	if !ok {
		var replay []byte
		if options.ReplayBytes > 0 {
			replay = tab.terminal.Dump(options.ReplayBytes)
		}
		if clear {
			return nil, replayClear, replay
		}
		return nil, nil, replay
	}
	anchor := &streamAnchor{Type: streamAnchorType, Epoch: tab.streamEpoch}
	if options.FromSeq > 0 {
		anchor.Expired = true
		if options.FromEpoch == anchor.Epoch {
			data, start, clamped := core.ReplayFrom(options.FromSeq, 0)
			gap := core.LatestSeq() - start
			if !clamped && (options.ReplayBytes == 0 || gap <= uint64(options.ReplayBytes)) {
				anchor.Expired = false
				anchor.StreamSeq = start
				return anchor, nil, data
			}
		}
	}
	var replay []byte
	if options.ReplayBytes > 0 {
		replay = tab.terminal.Dump(options.ReplayBytes)
	}
	anchor.StreamSeq = core.LatestSeq() - uint64(len(replay))
	anchor.HistoryFrom = tab.durableHistoryFrom(anchor.StreamSeq)
	if clear {
		control := replayClear
		if anchor.StreamSeq > 0 {
			if prelude := partialReplayModePrelude(tab.terminal); len(prelude) > 0 {
				control = append(append([]byte(nil), replayClear...), prelude...)
			}
		}
		anchor.ControlBytes = len(control)
		return anchor, control, replay
	}
	return anchor, nil, replay
}

// partialReplayModePrelude builds a minimal DEC mode prelude for a mid-stream
// attach whose replay dump starts past byte 0, so a late joiner enters
// alternate screen and input modes that were enabled before the dump window.
func partialReplayModePrelude(term any) []byte {
	stateful, ok := term.(interface{ State() terminal.State })
	if !ok {
		return nil
	}
	state := stateful.State()
	var out []byte
	if state.AltScreen {
		out = append(out, "\x1b[?1049h"...)
	}
	if state.ApplicationCursor {
		out = append(out, "\x1b[?1h"...)
	}
	if state.BracketedPaste {
		out = append(out, "\x1b[?2004h"...)
	}
	if !state.CursorVisible {
		out = append(out, "\x1b[?25l"...)
	}
	return out
}

func (m *Manager) releaseChannelReservation(tabID, channelID string, incarnation uint64) {
	m.mu.Lock()
	if m.channelTabs[channelID] == tabID && m.channelIncarnations[channelID] == incarnation {
		delete(m.channelTabs, channelID)
		delete(m.channelIncarnations, channelID)
	}
	m.mu.Unlock()
}

func (t *Tab) lockFeed(ctx context.Context) error {
	select {
	case <-t.feedGate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-t.ctx.Done():
		return ErrTabClosed
	}
}

func (t *Tab) unlockFeed() {
	t.feedGate <- struct{}{}
}

// ScreenSeq returns the tab's monotonic output sequence: the total bytes ever
// pushed into the scrollback ring. Pair it with Manager.OutputSince to read
// only output produced after an anchor. It returns 0 for terminals without a
// sequence-tracked ring.
func (t *Tab) ScreenSeq() uint64 {
	core, ok := t.terminal.(interface{ LatestSeq() uint64 })
	if !ok {
		return 0
	}
	return core.LatestSeq()
}

func (m *Manager) captureChannelCloser(channelID string) (uint64, func()) {
	m.hooks.channelCloseBeforeCapture(channelID)
	incarnation, closeChannel := m.bus.ChannelCloser(channelID)
	m.hooks.channelCloseAfterCapture(channelID)
	return incarnation, closeChannel
}

func (m *Manager) DetachChannel(channelID string) error {
	incarnation, closeChannel := m.captureChannelCloser(channelID)
	m.mu.Lock()
	_, cleanup := m.detachChannelLocked(channelID, incarnation, closeChannel)
	m.mu.Unlock()
	cleanup()
	return nil
}

// detachChannelLocked removes the channel registration under m.mu and returns the cleanup action to run after unlocking
// (fanout stop, producer close, event emission, ephemeral tab reaping); shared by DetachChannel, onChannelClose, and kickSlowConsumer,
// keeping the recheck and the removal atomic. closeChannel is captured before m.mu to keep Manager and Hub locks acyclic.
// When expected is supplied, only that exact attachment may be removed; a late worker callback must not detach its replacement.
func (m *Manager) detachChannelLocked(channelID string, incarnation uint64, closeChannel func(), expected ...*outCoalescer) (string, func()) {
	tabID := m.channelTabs[channelID]
	if tabID == "" || m.channelIncarnations[channelID] != incarnation {
		return "", closeChannel
	}
	tab := m.tabs[tabID]
	if tab == nil {
		delete(m.channelTabs, channelID)
		delete(m.channelIncarnations, channelID)
		return "", closeChannel
	}
	tab.mu.Lock()
	subscriber, attached := tab.subscribers[channelID]
	if len(expected) > 0 && (!attached || subscriber.co != expected[0]) {
		tab.mu.Unlock()
		return "", func() {}
	}
	delete(m.channelTabs, channelID)
	delete(m.channelIncarnations, channelID)
	tab.dropSubscriberLocked(channelID)
	tab.syncRecoveryFloorLocked()
	throttleRecovered, throttleVersion := m.clearThrottleChannelLocked(tab.ID, channelID)
	tab.releaseDetachedInputLocked()
	ownerStale := tab.inputOwnerStaleLocked()
	event := tab.controlEventLocked()
	empty := len(tab.subscribers) == 0
	ephemeral := tab.ephemeral
	generation := tab.generation
	tabID = tab.ID
	tab.signalOutputWakeLocked()
	tab.mu.Unlock()
	return tabID, func() {
		m.recordingLeft(tab)
		if attached {
			if tab.fanout != nil {
				tab.fanout.Detach(channelID)
			}
			subscriber.co.teardown()
			_ = subscriber.producer.Close()
		} else {
			closeChannel()
		}
		m.emit(context.Background(), TopicTerminalControl, event)
		if throttleRecovered {
			m.emit(context.Background(), TopicTerminalThrottled, ThrottleEvent{TabID: tabID, ChannelID: channelID, Recovered: true, Version: throttleVersion})
		}
		if ownerStale {
			// The input owner left: the remaining views become active. The
			// cleanup may run where the feed gate is held, so announce from
			// a goroutine.
			m.startGoroutine(func() { m.syncInputOwner(context.Background(), tab) })
		}
		if attached && empty && ephemeral {
			_ = m.reapEphemeralTab(tab, generation)
		}
	}
}

func (m *Manager) DetachClient(tabID, client string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	return m.detachMatching(tab, func(subscriberClient string) bool {
		return subscriberClient == clientID(client)
	}, false, "")
}

func (m *Manager) DetachAll(tabID string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	return m.detachMatching(tab, func(string) bool { return true }, false, "")
}

func (m *Manager) BackgroundTab(ctx context.Context, tabID, client string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	tab.session.mu.Lock()
	allowed := sessionOwnerAllowed(tab.session, userIDFromContext(ctx))
	tab.session.mu.Unlock()
	if !allowed {
		return ErrForbidden
	}
	client = clientID(client)
	if err := m.detachMatching(tab, func(subscriberClient string) bool {
		return subscriberClient == client
	}, true, client); err != nil {
		return err
	}
	return m.releaseUnreachableDurable(tab)
}

// releaseUnwatchedDurables applies releaseUnreachableDurable to every tab of a
// session that stopped reconnecting, so records of terminals left in the
// background do not outlive the connection.
func (m *Manager) releaseUnwatchedDurables(session *Session) {
	session.mu.Lock()
	tabs := make([]*Tab, 0, len(session.tabs))
	for _, tab := range session.tabs {
		tabs = append(tabs, tab)
	}
	session.mu.Unlock()
	for _, tab := range tabs {
		if err := m.releaseUnreachableDurable(tab); err != nil {
			m.logger.Warn("release background durable record", "tab", tab.ID, "error", err)
		}
	}
}

// releaseUnreachableDurable drops the local record of a durable tab nobody
// watches once its session has stopped reconnecting. The process keeps
// running on the host; a later connection is a new session that lists and
// recovers it, which a stale record under the same ID would block. A session
// that is still reconnecting keeps the record so the reconnect re-attaches it.
func (m *Manager) releaseUnreachableDurable(tab *Tab) error {
	tab.session.mu.Lock()
	status := tab.session.status
	tab.session.mu.Unlock()
	if status != StatusFailed && status != StatusDisconnected {
		return nil
	}
	tab.mu.Lock()
	release := tab.durable != nil && !tab.keptLocked()
	tab.mu.Unlock()
	if !release {
		return nil
	}
	return m.closeTab(tab, false)
}

func (m *Manager) detachMatching(tab *Tab, match func(string) bool, background bool, backgroundClient string) error {
	m.mu.Lock()
	if m.tabs[tab.ID] != tab || background && m.closed {
		m.mu.Unlock()
		return ErrTabClosed
	}
	tab.mu.Lock()
	if background && tab.ephemeral {
		if !tab.retainable {
			tab.mu.Unlock()
			m.mu.Unlock()
			return ErrUnsupported
		}
		if tab.closed || tab.destroying || tab.exited || tab.channel == nil {
			tab.mu.Unlock()
			m.mu.Unlock()
			return ErrTabClosed
		}
	}
	if background && tab.retainable {
		matched := 0
		for _, subscriber := range tab.subscribers {
			if match(subscriber.client) {
				matched++
			}
		}
		if matched == 0 {
			if tab.retained && tab.retainedBy == backgroundClient {
				tab.mu.Unlock()
				m.mu.Unlock()
				return nil
			}
			tab.mu.Unlock()
			m.mu.Unlock()
			return ErrDisconnected
		}
		tab.retained = true
		tab.retainedBy = backgroundClient
	}
	type detachedOutput struct {
		channelID  string
		subscriber subscriber
	}
	detached := make([]detachedOutput, 0)
	throttleRecovered := false
	var throttleVersion uint64
	var throttleChannel string
	for channel, subscriber := range tab.subscribers {
		if match(subscriber.client) {
			detached = append(detached, detachedOutput{channelID: channel, subscriber: subscriber})
			tab.dropSubscriberLocked(channel)
			delete(m.channelTabs, channel)
			delete(m.channelIncarnations, channel)
			if recovered, version := m.clearThrottleChannelLocked(tab.ID, channel); recovered {
				throttleRecovered = true
				throttleVersion = version
				throttleChannel = channel
			}
		}
	}
	tab.syncRecoveryFloorLocked()
	tab.releaseDetachedInputLocked()
	ownerStale := tab.inputOwnerStaleLocked()
	event := tab.controlEventLocked()
	empty := len(tab.subscribers) == 0
	ephemeral := tab.ephemeral
	generation := tab.generation
	tab.mu.Unlock()
	m.mu.Unlock()
	for _, detached := range detached {
		if tab.fanout != nil {
			tab.fanout.Detach(detached.channelID)
		}
		detached.subscriber.co.teardown()
		_ = detached.subscriber.producer.Close()
	}
	if ownerStale {
		m.syncInputOwner(context.Background(), tab)
	}
	if len(detached) > 0 {
		m.emit(context.Background(), TopicTerminalControl, event)
	}
	if throttleRecovered {
		m.emit(context.Background(), TopicTerminalThrottled, ThrottleEvent{TabID: tab.ID, ChannelID: throttleChannel, Recovered: true, Version: throttleVersion})
	}
	if len(detached) > 0 {
		m.recordingLeft(tab)
	}
	if !background && len(detached) > 0 && empty && ephemeral {
		return m.reapEphemeralTab(tab, generation)
	}
	return nil
}

func (m *Manager) reapEphemeralTab(tab *Tab, generation uint64) error {
	tab.lifecycleMu.Lock()
	defer tab.lifecycleMu.Unlock()

	m.mu.Lock()
	session := tab.session
	session.mu.Lock()
	tab.mu.Lock()
	current := m.tabs[tab.ID] == tab && session.tabs[tab.ID] == tab && !session.closed &&
		tab.generation == generation && session.generation == generation && tab.ephemeral && !tab.retained &&
		!tab.closed && (!tab.destroying || tab.closeRetry) && len(tab.subscribers) == 0
	if current {
		tab.destroying = true
	}
	tab.mu.Unlock()
	session.mu.Unlock()
	m.mu.Unlock()
	m.hooks.ephemeralReapAfterCurrent()
	if !current {
		return nil
	}
	if err := m.closeTabResources(tab, false); err != nil {
		return err
	}

	m.mu.Lock()
	session.mu.Lock()
	tab.mu.Lock()
	if m.tabs[tab.ID] == tab && session.tabs[tab.ID] == tab {
		delete(m.tabs, tab.ID)
		m.forgetAttention(tab)
		delete(session.tabs, tab.ID)
		delete(m.throttleVersions, tab.ID)
		delete(m.throttleChannels, tab.ID)
		if len(session.tabs) == 0 {
			session.idleSince = m.now()
		}
	}
	tab.mu.Unlock()
	session.mu.Unlock()
	m.mu.Unlock()
	return nil
}

// streamAckType is the reserved control-frame type for the client's
// accepted-offset ACK on the ordered write path. It is intercepted by the
// write handler and never reaches the PTY.
const streamAckType = "nexterm.stream-ack"

// parseStreamAck reports whether data is a stream-ack control frame and, if
// so, the absolute stream offset the client has accepted. The check is a
// cheap prefix match first, so ordinary input never pays for a JSON parse.
func parseStreamAck(data []byte) (int64, bool) {
	prefix := `{"type":"` + streamAckType + `","offset":`
	if !bytes.HasPrefix(data, []byte(prefix)) {
		return 0, false
	}
	var frame struct {
		Offset int64 `json:"offset"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		return 0, false
	}
	return frame.Offset, true
}

// StreamAckFor applies the client's accepted-offset ACK to the retention
// floor of one of its channels. The channel must be attached to the tab, its
// attached client must match the caller, and the report's attachmentId must
// match the channel's current incarnation — a late report from a previous
// incarnation of the same channel is rejected, never reopening the floor or
// suppressing a new lower-but-real offset. The offset must be non-negative
// and is clamped to the channel's flushed offset, and the floor only
// advances. The lookup, the client/incarnation/offset checks, and the floor
// write are atomic in one critical section for the same attachment.
func (m *Manager) StreamAckFor(ctx context.Context, tabID, channelID, client string, attachmentID uint64, acceptedBytes int64) error {
	tab, err := m.TabFor(ctx, tabID)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	defer tab.mu.Unlock()
	subscriber, ok := tab.subscribers[channelID]
	if !ok {
		return ErrTabNotFound
	}
	if subscriber.client != clientID(client) {
		return ErrForbidden
	}
	if subscriber.attachmentId != attachmentID {
		return ErrForbidden
	}
	if acceptedBytes < 0 {
		return ErrInvalidOptions
	}
	if acceptedBytes > subscriber.flushedOffset {
		acceptedBytes = subscriber.flushedOffset
	}
	tab.setEpisodeFloorLocked(channelID, acceptedBytes)
	return nil
}

// queuedInput is one Write call waiting to be sent; done receives the result
// of the channel write that carried its bytes.
type queuedInput struct {
	client string
	data   []byte
	done   chan error
}

// Write sends terminal input. Each channel write may wait for the host to
// acknowledge it (supervisor streams answer every frame), so writes that queue
// up behind one in flight are sent together as one ordered batch instead of
// one round trip each. A caller whose context ends before its bytes are taken
// sends nothing; once taken, the batch is sent under the gate holder's context.
func (m *Manager) Write(ctx context.Context, tabID, client string, data []byte) error {
	m.notifyUserInput(tabID)
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	input := &queuedInput{client: client, data: data, done: make(chan error, 1)}
	tab.inputMu.Lock()
	tab.inputQueue = append(tab.inputQueue, input)
	tab.inputMu.Unlock()
	select {
	case err := <-input.done:
		return err
	case tab.writeGate <- struct{}{}:
	case <-ctx.Done():
		return tab.withdrawInput(input, context.Cause(ctx))
	case <-tab.ctx.Done():
		return tab.withdrawInput(input, ErrTabClosed)
	}
	defer func() { <-tab.writeGate }()
	tab.inputMu.Lock()
	batch := tab.inputQueue
	tab.inputQueue = nil
	tab.inputMu.Unlock()
	if len(batch) > 0 {
		m.writeInputBatch(ctx, tab, batch)
	}
	return <-input.done
}

// withdrawInput removes a still-queued input and returns cause; input that a
// gate holder already took is part of a batch, so its result is returned.
func (t *Tab) withdrawInput(input *queuedInput, cause error) error {
	t.inputMu.Lock()
	index := slices.Index(t.inputQueue, input)
	if index >= 0 {
		t.inputQueue = slices.Delete(t.inputQueue, index, index+1)
	}
	t.inputMu.Unlock()
	if index >= 0 {
		return cause
	}
	return <-input.done
}

// writeInputBatch sends the queued inputs of every client as one channel
// write and reports the result to each of them. Each input counts as its
// client's latest input (input_clients.go). The caller holds the tab's
// write gate.
func (m *Manager) writeInputBatch(ctx context.Context, tab *Tab, batch []*queuedInput) {
	finish := func(inputs []*queuedInput, err error) {
		for _, input := range inputs {
			input.done <- err
		}
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		finish(batch, ErrTabClosed)
		return
	}
	console := tab.winrm
	if !ptyBacked(tab.session.asset.Kind) && console == nil {
		tab.mu.Unlock()
		finish(batch, ErrUnsupported)
		return
	}
	accepted := make([]*queuedInput, 0, len(batch))
	size := 0
	for _, input := range batch {
		if tab.spectatorOnlyLocked(clientID(input.client)) {
			// A read-only watcher never writes, whatever path it tries.
			input.done <- ErrForbidden
			continue
		}
		accepted = append(accepted, input)
		size += len(input.data)
	}
	channel := tab.channel
	generation := tab.generation
	exited := tab.exited
	echoing := make([]*outCoalescer, 0, len(tab.subscribers))
	for _, subscriber := range tab.subscribers {
		echoing = append(echoing, subscriber.co)
	}
	tab.mu.Unlock()
	if len(accepted) == 0 {
		return
	}
	// Keystrokes end bulk coalescing so their echo is not held for the wide window.
	for _, co := range echoing {
		co.noteInput()
	}
	tab.session.mu.Lock()
	connected := tab.session.status == StatusConnected && tab.session.generation == generation
	tab.session.mu.Unlock()
	if !connected {
		finish(accepted, ErrDisconnected)
		return
	}
	if exited {
		finish(accepted, ErrTabClosed)
		return
	}
	if channel == nil && console == nil {
		// The tab is still current; its channel is being re-established.
		finish(accepted, ErrDisconnected)
		return
	}
	if err := ctx.Err(); err != nil {
		finish(accepted, err)
		return
	}
	// Announce the new input owner before the shell sees the input, so the
	// output it causes follows the announcement; the input also ranks its
	// client for answering and the PTY size (input_clients.go).
	tab.mu.Lock()
	ownerChanged, controlChanged, ownerTyped := false, false, false
	now := m.now()
	for _, input := range accepted {
		reply := isTerminalReply(input.data)
		ownerTyped = ownerTyped || !reply
		ownerChanged = tab.noteInputClientLocked(input.client) || ownerChanged
		controlChanged = tab.noteInputLocked(clientID(input.client), now, reply) || controlChanged
	}
	var control ControlEvent
	if controlChanged {
		control = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if controlChanged {
		m.emit(context.Background(), TopicTerminalControl, control)
	}
	if ownerTyped {
		m.notifyOwnerInput(tab.ID)
	}
	if ownerChanged {
		m.syncInputOwner(ctx, tab)
	}
	data := accepted[0].data
	if len(accepted) > 1 {
		data = make([]byte, 0, size)
		for _, input := range accepted {
			data = append(data, input.data...)
		}
	}
	if console != nil {
		console.input(data)
		m.noteInput(tab, data)
		finish(accepted, nil)
		return
	}
	if err := writeChannelInput(ctx, channel, data); err != nil {
		finish(accepted, err)
		return
	}
	m.noteInput(tab, data)
	finish(accepted, nil)
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return err
		}
		if written <= 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}

func validateEncoding(encoding string) error {
	if encoding == "" {
		return nil
	}
	_, err := terminal.ParseEncoding(encoding)
	return err
}

func (m *Manager) Resize(ctx context.Context, tabID, client string, cols, rows uint32) error {
	if !validSize(cols, rows) {
		return ErrInvalidSize
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	size := terminalgrid.Grid{Cols: int(cols), Rows: int(rows)}
	client = clientID(client)
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return ErrTabClosed
	}
	if tab.sizeOwner != client {
		// The PTY follows the size owner; a follower's view renders the PTY
		// size and sends its own once its input makes it the owner.
		tab.mu.Unlock()
		return nil
	}
	channel := tab.channel
	generation := tab.generation
	exited := tab.exited
	grid := tab.grid
	tab.mu.Unlock()
	tab.session.mu.Lock()
	connected := tab.session.status == StatusConnected && tab.session.generation == generation
	tab.session.mu.Unlock()
	if !connected {
		return ErrDisconnected
	}
	if ptyBacked(tab.session.asset.Kind) && exited {
		return ErrTabClosed
	}
	if ptyBacked(tab.session.asset.Kind) && channel == nil {
		return ErrDisconnected
	}
	if grid == nil {
		return ErrUnsupported
	}

	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return ErrTabClosed
	}
	if tab.sizeOwner != client {
		tab.mu.Unlock()
		return nil
	}
	if tab.generation != generation || tab.channel != channel {
		tab.mu.Unlock()
		return ErrDisconnected
	}
	revision, err := grid.SetDesired(size)
	tab.mu.Unlock()
	if err != nil {
		return mapGridError(err)
	}
	if err := mapGridError(grid.Wait(ctx, revision)); errors.Is(err, ErrStaleGeneration) {
		// Hidden, taken over or reconnected meanwhile: the grid keeps the
		// wanted size and applies it when it is due.
		return nil
	} else if err != nil {
		return err
	}
	m.transcriptResize(ctx, tab, cols, rows)
	return nil
}

func (m *Manager) ExecLine(ctx context.Context, tabID, client, command string) (base.ExecResult, error) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return base.ExecResult{}, err
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return base.ExecResult{}, ErrTabClosed
	}
	if tab.session.asset.Kind != KindWinRM {
		tab.mu.Unlock()
		return base.ExecResult{}, ErrUnsupported
	}
	ownerChanged := tab.noteInputClientLocked(client)
	controlChanged := tab.noteInputLocked(clientID(client), m.now(), false)
	var control ControlEvent
	if controlChanged {
		control = tab.controlEventLocked()
	}
	generation := tab.generation
	tab.mu.Unlock()
	if controlChanged {
		m.emit(context.Background(), TopicTerminalControl, control)
	}
	if ownerChanged {
		m.syncInputOwner(ctx, tab)
	}
	tab.session.mu.Lock()
	if tab.session.status != StatusConnected || tab.session.transport == nil || tab.session.generation != generation {
		tab.session.mu.Unlock()
		return base.ExecResult{}, ErrDisconnected
	}
	tab.session.mu.Unlock()
	if tab.winrm == nil {
		return base.ExecResult{}, ErrUnsupported
	}
	// The command runs like a typed line, in the tab's PowerShell (or line
	// mode), after any command already running there.
	return tab.winrm.exec(ctx, command)
}

// CloseTab closes a tab. A durable tab ends its host process too, except one
// left exited without any exit evidence from the host: its process may well
// still run, so it is only released (detached) and a later session recovers
// it. KillTab always ends the host process.
func (m *Manager) CloseTab(id string) error {
	m.mu.Lock()
	tab := m.tabs[id]
	m.mu.Unlock()
	if tab != nil {
		tab.mu.Lock()
		unconfirmed := tab.durable != nil && tab.exited && !tab.exitConfirmed && !tab.durableLost
		tab.mu.Unlock()
		if unconfirmed {
			return m.closeTab(tab, false)
		}
	}
	return m.closeTab(tab, true)
}

// ReleaseDurableTabFor drops this backend's record of a durable tab without
// ending its host process, which stays listed in the background and can be
// recovered later.
func (m *Manager) ReleaseDurableTabFor(ctx context.Context, id string) error {
	tab, err := m.TabFor(ctx, id)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	durableTab := tab.durable != nil
	tab.mu.Unlock()
	if !durableTab {
		return ErrUnsupported
	}
	return m.closeTab(tab, false)
}

// KillTab closes a tab and ends its durable host process.
func (m *Manager) KillTab(id string) error {
	m.mu.Lock()
	tab := m.tabs[id]
	m.mu.Unlock()
	return m.closeTab(tab, true)
}

// killDurable ends a durable process within durableKillTimeout. A kill that runs out of time is reported as an
// unreachable helper: the request may still reach the host, but the caller must not treat the process as ended.
func (m *Manager) killDurable(attachment base.DurableAttachment) error {
	ctx, cancel := context.WithTimeout(context.Background(), m.durableKillTimeout)
	defer cancel()
	err := attachment.Kill(ctx)
	if err != nil && ctx.Err() != nil && !errors.Is(err, durable.ErrUnavailable) {
		return fmt.Errorf("%w: ending the process did not finish within %s: %v", durable.ErrUnavailable, m.durableKillTimeout, err)
	}
	return err
}

func (m *Manager) closeTab(tab *Tab, destroyDurable bool) error {
	if tab == nil {
		return nil
	}
	id := tab.ID
	tab.lifecycleMu.Lock()
	defer tab.lifecycleMu.Unlock()

	m.mu.Lock()
	if m.tabs[id] != tab {
		m.mu.Unlock()
		return nil
	}
	if destroyDurable && tab.durable != nil {
		tab.mu.Lock()
		tab.destroying = true
		tab.mu.Unlock()
		m.mu.Unlock()
		// A different client may have already ended the durable process. The
		// remote not-found result means there is nothing left to kill, so the
		// local attachment can still be closed normally.
		if err := m.killDurable(tab.durable); err != nil && !errors.Is(err, durable.ErrNotFound) {
			tab.mu.Lock()
			tab.destroying = false
			tab.mu.Unlock()
			return err
		}
	} else {
		m.mu.Unlock()
		if err := m.closeTabResources(tab, false); err != nil {
			return err
		}
	}

	m.mu.Lock()
	if m.tabs[id] == tab {
		session := tab.session
		session.mu.Lock()
		delete(m.tabs, id)
		m.forgetAttention(tab)
		delete(session.tabs, id)
		delete(m.throttleVersions, id)
		delete(m.throttleChannels, id)
		if len(session.tabs) == 0 {
			session.idleSince = m.now()
		}
		session.mu.Unlock()
	}
	m.mu.Unlock()
	// The tab is unregistered, so a failed channel close can never be
	// retried: finish the teardown regardless (a durable process is already
	// killed here) instead of leaking the pump and subscribers.
	if err := m.closeTabResources(tab, true); err != nil {
		m.logger.Warn("close terminal channel after removing the tab", "tab", id, "error", err)
	}
	if tab.durable != nil {
		m.retryWaitingHelperUpdate(tab.session)
	}
	return nil
}

func (m *Manager) closeTabResources(tab *Tab, bestEffortChannel bool, afterClose ...func()) error {
	m.recordingStop(tab)
	tab.closeMu.Lock()
	defer tab.closeMu.Unlock()
	tab.mu.Lock()
	if tab.closed {
		tab.mu.Unlock()
		if len(afterClose) > 0 && afterClose[0] != nil {
			afterClose[0]()
		}
		return nil
	}
	tab.destroying = true
	channel := tab.channel
	tab.mu.Unlock()
	var channelErr error
	if channel != nil {
		if err := channel.Close(); err != nil {
			tab.mu.Lock()
			tab.closeRetry = !bestEffortChannel
			tab.mu.Unlock()
			if !bestEffortChannel {
				return err
			}
			// A reaping session teardown (cancelled context, closed
			// transport) already killed the channel, so the close error
			// cannot succeed on retry and must not block the
			// goroutine-releasing teardown below; it is reported once the
			// teardown completes.
			channelErr = err
		}
	}

	tab.mu.Lock()
	tab.closeRetry = false
	tab.closed = true
	tab.exited = true
	tab.setGenerationLocked(tab.generation + 1)
	if tab.cancelPump != nil {
		tab.cancelPump()
	}
	tab.channel = nil
	subscribers := tab.subscribers
	tab.subscribers = make(map[string]subscriber)
	tab.resetInputLocked()
	if tab.grid != nil {
		tab.grid.Close()
		close(tab.retire)
	}
	tab.mu.Unlock()
	if len(afterClose) > 0 && afterClose[0] != nil {
		afterClose[0]()
	}
	tab.responses.close()
	tab.cancel()
	if tab.winrm != nil {
		// Deletes the tab's remote shell, bounded by the shell close timeout.
		tab.winrm.close()
	}

	m.mu.Lock()
	for channelID := range subscribers {
		delete(m.channelTabs, channelID)
		delete(m.channelIncarnations, channelID)
	}
	m.mu.Unlock()
	if tab.fanout != nil {
		tab.fanout.DetachAll()
	}
	for _, subscriber := range subscribers {
		subscriber.co.teardown()
		_ = subscriber.producer.Close()
	}
	<-tab.feedGate
	m.flushPendingCommand(tab)
	tab.terminal.Close()
	tab.feedGate <- struct{}{}
	tab.mu.Lock()
	event := tab.controlEventLocked()
	tab.mu.Unlock()
	m.emit(context.Background(), TopicTerminalControl, event)
	return channelErr
}

func (m *Manager) attachSubscriberOutput(tab *Tab, channelID string, incarnation uint64, producer *hub.Producer, expected *outCoalescer) {
	if tab.fanout == nil {
		tab.fanout = m.newOutputFanout()
	}
	tab.fanout.AttachWithOptions(channelID, terminal.SinkFuncs{
		Binary: producer.SendBinary,
		JSON: func(ctx context.Context, data []byte) error {
			return producer.SendJSON(ctx, data)
		},
	}, terminal.FanoutSubscriberOptions{
		OnDisconnect: func(stats terminal.FanoutSubscriberStats, cause error) {
			expected.teardown()
			m.startGoroutine(func() {
				m.disconnectSubscriberOutput(tab, channelID, incarnation, expected, stats, cause)
			})
		},
	})
}

func (m *Manager) disconnectSubscriberOutput(tab *Tab, channelID string, incarnation uint64, expected *outCoalescer, stats terminal.FanoutSubscriberStats, cause error) {
	currentIncarnation, closeChannel := m.captureChannelCloser(channelID)
	if currentIncarnation != incarnation {
		return
	}
	m.mu.Lock()
	if m.channelTabs[channelID] != tab.ID || m.channelIncarnations[channelID] != incarnation {
		m.mu.Unlock()
		return
	}
	detachedTabID, cleanup := m.detachChannelLocked(channelID, incarnation, closeChannel, expected)
	var resync ThrottleEvent
	overrun := detachedTabID != "" && errors.Is(cause, terminal.ErrFanoutQueueFull)
	if overrun {
		resync = m.resyncEventLocked(detachedTabID, channelID)
	}
	m.mu.Unlock()
	if detachedTabID == "" {
		return
	}
	if overrun {
		m.emit(context.Background(), TopicTerminalThrottled, resync)
	}
	m.logger.Warn("terminal subscriber disconnected for replay",
		"tab", tab.ID, "channel", channelID,
		"lagFrames", stats.LagFrames, "lagBytes", stats.LagBytes,
		"droppedFrames", stats.DroppedFrames, "droppedBytes", stats.DroppedBytes,
		"gaps", stats.Gaps, "error", cause,
	)
	cleanup()
}

func (m *Manager) feed(ctx context.Context, tab *Tab, generation uint64, data []byte) error {
	return m.feedWith(ctx, tab, generation, data, feedOptions{transcript: true})
}

// feedDisplay renders data without recording it in the transcript: replay
// preludes and notices that are not session output.
func (m *Manager) feedDisplay(ctx context.Context, tab *Tab, generation uint64, data []byte) error {
	return m.feedWith(ctx, tab, generation, data, feedOptions{})
}

// feedOptions selects how feedWith treats data.
type feedOptions struct {
	// transcript records the data in the session transcript.
	transcript bool
	// replay marks history replayed by a recovered durable tab: it renders
	// and reaches subscribers like any output but raises no events.
	replay bool
	// helper marks durable helper output that starts at helperOffset; its
	// stream positions are mapped to helper offsets for earlier history.
	helper       bool
	helperOffset uint64
}

// feedWith renders data and fans it out. Replayed data raises no events — no
// automatic query replies to the shell, no unread mark and no command records.
func (m *Manager) feedWith(ctx context.Context, tab *Tab, generation uint64, data []byte, options feedOptions) error {
	replay, transcript := options.replay, options.transcript
	if len(data) == 0 {
		return nil
	}
	feedCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(tab.ctx, cancel)
	defer func() {
		stop()
		cancel()
	}()
	if err := tab.lockFeed(feedCtx); err != nil {
		return err
	}
	defer tab.unlockFeed()
	// The feed gate is held: nothing else feeds the ring, so its sequence is
	// where this data starts.
	core, sequenced := tab.terminal.(interface{ LatestSeq() uint64 })
	var from uint64
	if sequenced {
		from = core.LatestSeq()
	}
	tab.mu.Lock()
	if tab.closed || tab.generation != generation {
		tab.mu.Unlock()
		return ErrStaleGeneration
	}
	// The answering client's terminal emulator answers queries itself and
	// every other client is told the range is answered; the headless screen
	// answers only while no client answers, so programs never wait forever.
	// Attach holds the feed gate, so no client can appear between this
	// decision and the parse; a detach racing it leaves the range live for
	// that client, so it answers it if it resumes.
	answerer := tab.answererLocked()
	clientAnswers := answerer != ""
	kind := ""
	switch {
	case replay:
		kind = classReplay
	case !clientAnswers:
		kind = classAnswered
	}
	// classFrame goes to every answering subscriber, answeredFrame to the
	// subscribers of other clients while a client answers live output.
	var classFrame, answeredFrame []byte
	if sequenced && options.helper {
		// Recorded before the bytes reach the ring, so an attach that
		// already sees them can map its stream start to a helper offset.
		tab.durableSeqs.record(from, options.helperOffset, uint64(len(data)))
	}
	if sequenced {
		to := from + uint64(len(data))
		tab.classes.add(from, to, kind, answerer)
		if to > classRetention {
			tab.classes.trim(to - classRetention)
		}
		if kind != "" {
			classFrame, _ = json.Marshal(streamClassFrame{Type: streamClassType, classSpan: classSpan{From: from, To: to, Kind: kind}})
		} else {
			answeredFrame, _ = json.Marshal(streamClassFrame{Type: streamClassType, classSpan: classSpan{From: from, To: to, Kind: classAnswered}})
		}
	}
	cwdBefore := tab.cwd
	tab.mu.Unlock()
	// The screen is fed up to each command start before its reports are
	// observed, so the command line is read as it stood when the command
	// started, not after output that arrived in the same chunk.
	feed := func(part []byte) {
		if source, ok := tab.terminal.(interface {
			FeedWith([]byte, terminal.FeedOptions)
		}); ok {
			source.FeedWith(part, terminal.FeedOptions{Replay: replay, Unanswered: clientAnswers})
		} else {
			tab.terminal.Feed(part)
		}
	}
	cwd, start := cwdBefore, 0
	for _, end := range append(tab.commandTrack.StartBoundaries(data), len(data)) {
		if end <= start {
			continue
		}
		feed(data[start:end])
		cwd = m.observeCommand(tab, data[start:end], replay, cwd)
		start = end
	}
	if transcript {
		m.transcriptOutput(feedCtx, tab, data)
	}
	if _, changed := tab.observeCWD(data, generation); changed {
		tab.mu.Lock()
		event := tab.controlEventLocked()
		tab.mu.Unlock()
		m.emit(feedCtx, TopicTerminalControl, event)
	}
	// The OSC 0/2 dynamic title tracks the application-reported window title
	// until the user sets a custom one: a custom title (RenameTab or a
	// durable-restored title) takes precedence and later OSC reports never
	// override it.
	if _, ok := tab.terminal.(interface{ Title() string }); ok {
		tab.mu.Lock()
		dynamic := tab.dynamicTitle()
		var titleEvent ControlEvent
		titleChanged := false
		if !tab.titleCustom && !tab.closed && dynamic != tab.title {
			tab.title = dynamic
			titleEvent = tab.controlEventLocked()
			titleChanged = true
		}
		tab.mu.Unlock()
		if titleChanged {
			m.emit(withCoalescibleControl(feedCtx), TopicTerminalControl, titleEvent)
		}
	}
	type outputTarget struct {
		channelID  string
		subscriber subscriber
	}
	tab.mu.Lock()
	if tab.fanout == nil {
		tab.fanout = m.newOutputFanout()
	}
	fanout := tab.fanout
	recovery := tab.recovery
	subscribers := make([]outputTarget, 0, len(tab.subscribers))
	for channelID, subscriber := range tab.subscribers {
		subscribers = append(subscribers, outputTarget{channelID: channelID, subscriber: subscriber})
	}
	tab.mu.Unlock()
	if recovery != nil {
		recovery.add(data)
	}
	for _, target := range subscribers {
		// The class frame is keyed by stream sequence, so it only has to
		// precede the bytes, which the coalescer sends later on the same
		// ordered fanout queue.
		if target.subscriber.answers {
			switch {
			case classFrame != nil:
				fanout.SendJSONTo(target.channelID, classFrame)
			case answeredFrame != nil && target.subscriber.client != answerer:
				fanout.SendJSONTo(target.channelID, answeredFrame)
			}
		}
		if target.subscriber.paused {
			target.subscriber.co.addPaused(data)
			continue
		}
		batch, sendNow := target.subscriber.co.add(data)
		if !sendNow {
			continue
		}
		fanout.SendTo(target.channelID, batch)
		m.noteChannelFlushed(tab, target.channelID, int64(len(batch)))
	}
	return nil
}

// flushSubscriberOutput is the flush when a coalescing window fires: like feed, it takes the buffered batch and enqueues it under feedGate,
// preserving relative order with live output and replay frames without waiting for the subscriber's send.
func (m *Manager) flushSubscriberOutput(tabID, channelID string) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return
	}
	if err := tab.lockFeed(context.Background()); err != nil {
		return
	}
	defer tab.unlockFeed()
	tab.mu.Lock()
	subscriber, ok := tab.subscribers[channelID]
	fanout := tab.fanout
	tab.mu.Unlock()
	if !ok || subscriber.paused || fanout == nil {
		return
	}
	batch := subscriber.co.take()
	if len(batch) == 0 {
		return
	}
	fanout.SendTo(channelID, batch)
	m.noteChannelFlushed(tab, channelID, int64(len(batch)))
}

func (m *Manager) startPump(tab *Tab, channel *channelHandle, generation uint64) bool {
	tab.mu.Lock()
	if tab.closed || tab.generation != generation || tab.channel != channel {
		tab.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(tab.session.ctx)
	tab.cancelPump = cancel
	tab.mu.Unlock()
	started := m.startGoroutine(func() {
		defer cancel()
		m.runPump(ctx, tab, channel, generation)
	})
	if !started {
		tab.mu.Lock()
		tab.cancelPump = nil
		tab.mu.Unlock()
		cancel()
	}
	return started
}

// pumpThroughputEvery is the cadence of the capture-only output throughput line.
var pumpThroughputEvery = 10 * time.Second

// logPumpThroughput logs byte and chunk deltas for one tab (counts only, never content) while debug logging stays enabled.
func logPumpThroughput(
	ctx context.Context,
	logger *slog.Logger,
	debugDone <-chan struct{},
	sessionID, tabID string,
	bytes, chunks *atomic.Int64,
) {
	ticker := time.NewTicker(pumpThroughputEvery)
	defer ticker.Stop()
	var lastBytes, lastChunks int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-debugDone:
			return
		case <-ticker.C:
			if !logger.Enabled(ctx, slog.LevelDebug) {
				return
			}
			b, c := bytes.Load(), chunks.Load()
			if c == lastChunks {
				continue // a quiet terminal; the next line covers the time since the last one
			}
			logger.Debug("tab output throughput", "session", sessionID, "tab", tabID,
				"bytes", b-lastBytes, "chunks", c-lastChunks, "interval_ms", pumpThroughputEvery.Milliseconds())
			lastBytes, lastChunks = b, c
		}
	}
}

func (m *Manager) runPump(ctx context.Context, tab *Tab, channel *channelHandle, generation uint64) {
	defer channel.Close()
	buffer := make([]byte, 64<<10)
	var readErr error
	// Debug-only first-output diagnostics: byte counts only, never terminal content.
	pumpStart := time.Now()
	var pumpBytes, pumpChunks atomic.Int64
	firstOutputLogged := false
	debugDone, debugWorkerDone, _ := applog.RegisterDebugWorker(m.logger)
	if m.logger.Enabled(ctx, slog.LevelDebug) {
		m.logger.Debug("tab output pump started", "session", tab.SessionID, "tab", tab.ID)
		for _, after := range []time.Duration{time.Second, 5 * time.Second} {
			timer := time.AfterFunc(after, func() {
				m.logger.Debug("tab output pump progress", "session", tab.SessionID, "tab", tab.ID,
					"bytes", pumpBytes.Load(), "elapsed_ms", after.Milliseconds())
			})
			defer timer.Stop()
		}
		go func() {
			defer debugWorkerDone()
			logPumpThroughput(ctx, m.logger, debugDone, tab.SessionID, tab.ID, &pumpBytes, &pumpChunks)
		}()
	} else {
		debugWorkerDone()
	}
	replay, _ := channel.Channel.(base.DurableReplayReporter)
	m.startDurableReplay(ctx, tab, generation)
	m.watchAttention(ctx, tab, generation)
	m.watchRemoteSize(ctx, tab, generation)
	m.watchRemoteMetadata(ctx, tab, generation)
	for {
		// A paused subscriber with a full coalescer stalls the PTY read:
		// output backpressure reaches the shell instead of growing memory.
		if stalled, wake := tab.outputStalled(); stalled {
			select {
			case <-wake:
				continue
			case <-ctx.Done():
				readErr = ctx.Err()
			}
			if readErr != nil {
				break
			}
			continue
		}
		count, err := channel.Read(buffer)
		if count > 0 {
			pumpBytes.Add(int64(count))
			pumpChunks.Add(1)
			if !firstOutputLogged {
				firstOutputLogged = true
				m.logger.Debug("tab first output", "session", tab.SessionID, "tab", tab.ID,
					"bytes", count, "elapsed_ms", time.Since(pumpStart).Milliseconds())
			}
			chunk := append([]byte(nil), buffer[:count]...)
			var feedErr error
			if replay != nil {
				feedErr = m.feedDurable(ctx, tab, generation, chunk, int64(replay.DurableOffset()))
			} else {
				feedErr = m.feedWith(ctx, tab, generation, chunk, tab.helperFeedOptions())
				if feedErr == nil {
					tab.addDurableFed(int64(count))
				}
			}
			if feedErr != nil && ctx.Err() != nil {
				readErr = feedErr
				break
			}
		}
		if err != nil {
			readErr = err
			break
		}
		if count == 0 {
			select {
			case <-ctx.Done():
				readErr = ctx.Err()
			default:
			}
			if readErr != nil {
				break
			}
		}
	}
	var waitErr error
	if ctx.Err() == nil {
		waitErr = channel.Wait(ctx)
	}
	exitCode, hasExitCode := base.ExitCode(waitErr)
	if !hasExitCode {
		exitCode, hasExitCode = base.ExitCode(readErr)
	}

	transportFailure := errors.Is(readErr, base.ErrDisconnected) || errors.Is(waitErr, base.ErrDisconnected)
	tab.mu.Lock()
	durableTab := tab.durable != nil
	tab.mu.Unlock()
	// A durable terminal's process lives on the host and outlasts any
	// connection, so only positive evidence that it ended (an exit status, an
	// exited result from the helper, or a clean end of both the output and the
	// wait) marks the tab exited. Every other read or wait failure (a context
	// that ended, a reset, an unexpected EOF) is the transport failing.
	durableFault := false
	if durableTab && !hasExitCode {
		exitedEvidence := errors.Is(readErr, durable.ErrExited) || errors.Is(waitErr, durable.ErrExited) ||
			errors.Is(readErr, supervisor.ErrExited) || errors.Is(waitErr, supervisor.ErrExited)
		cleanEnd := (readErr == nil || errors.Is(readErr, io.EOF)) && waitErr == nil
		durableFault = !exitedEvidence && !cleanEnd
	}
	tab.session.mu.Lock()
	transport := tab.session.transport
	kind := tab.session.asset.Kind
	tab.session.mu.Unlock()
	// A PTY channel can end without an exit status because the connection
	// died; the channel's EOF may arrive before the transport reports itself
	// dead, so ask the connection once before calling it an exit.
	if !durableTab && !transportFailure && !hasExitCode && errors.Is(waitErr, base.ErrExitStatusMissing) &&
		reconnectable(kind) && transport != nil && ctx.Err() == nil {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, pingErr := transport.Ping(pingCtx)
		cancel()
		if pingErr != nil && ctx.Err() == nil {
			transportFailure = true
		}
	}
	tab.session.mu.Lock()
	transport = tab.session.transport
	sessionClosed := tab.session.closed
	transportFailure = transportFailure || transport != nil && !transport.IsAlive()
	current := tab.session.status == StatusConnected && tab.session.generation == generation && reconnectable(tab.session.asset.Kind)
	shouldReconnect := current && (transportFailure && !hasExitCode || durableFault)
	tab.session.mu.Unlock()
	// A reaped session's transport close wakes the tab's pump before the
	// teardown marks the tab destroying; such an exit is part of the
	// teardown, not a terminal event, and must not reach subscribers.
	if sessionClosed {
		return
	}

	tab.mu.Lock()
	currentTab := !tab.closed && !tab.destroying && tab.generation == generation
	tab.mu.Unlock()
	if !currentTab {
		return
	}
	if shouldReconnect {
		if durableFault {
			m.logger.Info("persistent terminal stream ended without an exit; reconnecting the session",
				"session", tab.session.ID, "tab", tab.ID, "readError", readErr, "waitError", waitErr)
			if err := m.startReconnectImmediate(tab.session.ID, generation); err != nil &&
				!errors.Is(err, ErrStaleGeneration) && !errors.Is(err, ErrSessionClosed) {
				m.logger.Warn("durable terminal stream failed and reconnect could not start; closing the transport",
					"session", tab.session.ID, "tab", tab.ID, "error", err)
				if transport != nil {
					_ = transport.Close()
				}
			}
		} else {
			_ = m.startReconnect(tab.session.ID, generation)
		}
		return
	}
	if durableFault && reconnectable(kind) {
		// The session is already reconnecting or failed: it re-attaches the
		// live terminal, so the tab is neither exited nor released here.
		return
	}

	var code *int
	if hasExitCode {
		code = &exitCode
	}
	tab.mu.Lock()
	current = !tab.closed && !tab.destroying && tab.generation == generation
	var exitEvent ExitEvent
	var control ControlEvent
	durableEnded := false
	if current {
		tab.exited = true
		tab.exitConfirmed = hasExitCode || durableTab && !durableFault
		durableEnded = durableTab && tab.exitConfirmed
		if tab.channel == channel {
			if tab.channel != nil {
				tab.channel.abandon()
			}
			tab.channel = nil
		}
		if tab.grid != nil {
			_ = tab.grid.Reattach(nil)
		}
		exitEvent = tab.exitEventLocked(code)
		control = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if !current {
		return
	}
	// Re-check under the session lock: a reap that began after the first
	// check still must not let the teardown exit escape as a terminal event.
	tab.session.mu.Lock()
	sessionClosed = tab.session.closed
	tab.session.mu.Unlock()
	if sessionClosed {
		return
	}
	m.emit(context.Background(), TopicTerminalExit, exitEvent)
	m.emit(context.Background(), TopicTerminalControl, control)
	if durableEnded {
		m.retryWaitingHelperUpdate(tab.session)
	}
}

func (m *Manager) OpenTabFor(ctx context.Context, options OpenTabOptions) (TabInfo, error) {
	if _, err := m.SessionFor(ctx, options.SessionID); err != nil {
		return TabInfo{}, err
	}
	return m.OpenTab(ctx, options)
}

func (m *Manager) CreateTabFor(ctx context.Context, options CreateTabOptions) (TabInfo, error) {
	if _, err := m.SessionFor(ctx, options.SessionID); err != nil {
		return TabInfo{}, err
	}
	return m.CreateTab(ctx, options)
}

func (m *Manager) AttachTabFor(ctx context.Context, tabID string, options AttachOptions) (TabInfo, error) {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return TabInfo{}, err
	}
	return m.AttachTab(ctx, tabID, options)
}

func (m *Manager) RenameTabFor(ctx context.Context, tabID, title string) (TabInfo, error) {
	return m.RenameTabForAt(ctx, tabID, title, 0)
}

func (m *Manager) RenameTabForAt(ctx context.Context, tabID, title string, at int64) (TabInfo, error) {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return TabInfo{}, err
	}
	return m.RenameTabAt(ctx, tabID, title, at)
}

func (m *Manager) DetachChannelFor(ctx context.Context, channelID string) error {
	m.mu.Lock()
	tabID := m.channelTabs[channelID]
	m.mu.Unlock()
	if tabID == "" {
		if userIDFromContext(ctx) != "" {
			return ErrTabNotFound
		}
		if !m.requestOpenAccess(ctx) {
			return ErrForbidden
		}
		return m.DetachChannel(channelID)
	}
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.DetachChannel(channelID)
}

func (m *Manager) DetachClientFor(ctx context.Context, tabID, client string) error {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.DetachClient(tabID, client)
}

func (m *Manager) DetachAllFor(ctx context.Context, tabID string) error {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.DetachAll(tabID)
}

func (m *Manager) WriteFor(ctx context.Context, tabID, client string, data []byte) error {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.Write(ctx, tabID, client, data)
}

func (m *Manager) ResizeFor(ctx context.Context, tabID, client string, cols, rows uint32) error {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.Resize(ctx, tabID, client, cols, rows)
}

func (m *Manager) ExecLineFor(ctx context.Context, tabID, client, command string) (base.ExecResult, error) {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return base.ExecResult{}, err
	}
	return m.ExecLine(ctx, tabID, client, command)
}

func (m *Manager) KillTabFor(ctx context.Context, id string) error {
	if _, err := m.TabFor(ctx, id); err != nil {
		return err
	}
	return m.KillTab(id)
}

func (m *Manager) CloseTabFor(ctx context.Context, id string) error {
	if _, err := m.TabFor(ctx, id); err != nil {
		return err
	}
	return m.CloseTab(id)
}

func (m *Manager) GridSnapshotFor(ctx context.Context, tabID string) (terminalgrid.Snapshot, error) {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return terminalgrid.Snapshot{}, err
	}
	return m.GridSnapshot(tabID)
}

func (m *Manager) FlushResizeFor(ctx context.Context, tabID, client string) error {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.FlushResize(ctx, tabID, client)
}

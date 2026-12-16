package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/db"
	"github.com/Hello-CTF/NexTerm/internal/execbatch"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/outcome"
	"github.com/Hello-CTF/NexTerm/internal/terminal"
	"github.com/Hello-CTF/NexTerm/internal/terminal/shellintegr"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const (
	MaxOutputBytes = 120 << 10
	MaxOutputLines = 400
	MaxDiffBytes   = 1 << 20
	MaxPreviewSize = 512 << 10
)

var (
	ErrReadRequired         = msg.New("Before writing, you must first read the target successfully with read_file; for a new file, first confirm with read_file that it does not exist")
	ErrFileChanged          = msg.New("The file changed after it was read or confirmed; read it again and regenerate the diff")
	ErrInvalidToolCall      = msg.New("The tool arguments are invalid")
	ErrCrossScope           = msg.New("The terminal target is outside the scope of the current AI session. You can read and write the current tab, unmarked handles from terminal_list, and terminals created by terminal_create in this turn. For terminals of other connections, the user must reference them with @ in the input box, and after that they can only be read with read_screen/wait_for.")
	ErrTerminalInputChanged = msg.New("The terminal input changed after confirmation. Evaluate again.")
	ErrQuestionRequired     = msg.New("A user answer is required")
	ErrDockerUnavailable    = msg.New("The Docker service is not configured")
	// ErrTerminalGone marks a handle whose tab no longer exists; the absence
	// was verified against the live tab set, so the terminal is gone rather
	// than merely unreachable.
	ErrTerminalGone = msg.New("The terminal tab for this handle no longer exists")
	// ErrTerminalReplaced marks a handle whose tab ID now belongs to a
	// different session: the exact identity the handle was issued for no
	// longer matches, so the handle must not be resolved to the new tab.
	ErrTerminalReplaced = msg.New("The terminal tab for this handle has been replaced (session identity mismatch)")
	// ErrUserInputPending marks a write refused because the terminal input
	// buffer changed after the job last observed it: new user input is
	// present and must be looked at (read_screen) or explicitly forced
	// through, never silently overwritten.
	ErrUserInputPending = msg.New("The terminal has new input since it was last viewed (possibly typed by the user). Run read_screen first, confirm, and then send, or use force=true to send anyway.")
	// ErrTakeoverActive marks a chat-agent write refused because a terminal
	// takeover currently owns the tab.
	ErrTakeoverActive = msg.New("This terminal is under takeover, so the AI chat cannot write to it at the same time; wait for the takeover to end or use another terminal")
	// ErrNoLiveSession marks the resolver verdict that an asset has no live
	// session right now — the only condition under which terminal_create
	// may establish a new connection on explicit opt-in. Forbidden,
	// unsupported, and transient resolver failures never trigger connect.
	ErrNoLiveSession = msg.New("The asset has no active session right now")
	// ErrAssetIdentityUnverifiable marks the resolver verdict that the
	// target's immutable asset identity genuinely cannot be evidenced — for
	// example a device or inline session with no config fingerprint source.
	// The registry keeps the visibly unverifiable path for that operation
	// (the result marks the identity as unverifiable and the outcome binds
	// no identity) instead of failing it, the same contract as a registry
	// without a configured identity resolver.
	ErrAssetIdentityUnverifiable = msg.New("The asset identity cannot be verified")
	// ErrAssetIdentityChanged marks a resolved asset identity that no
	// longer matches the session's bound identity at execution time: the
	// asset was replaced, reconfigured, or revoked between resolution and
	// execution, so the mutation fails closed instead of landing on the
	// wrong asset or attributing the old result to it.
	ErrAssetIdentityChanged = msg.New("The asset identity changed between resolution and execution")
)

// ScopeKindConsole marks the global assistant (the AI console): it is bound to
// no host, so every terminal or host tool call must name its target explicitly.
const ScopeKindConsole = "console"

type Scope struct {
	// Kind is empty for the host-bound assistant and ScopeKindConsole for the
	// global one. A console scope carries no session, tab, connection or asset.
	Kind      string `json:"kind,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	TabID     string `json:"tabId,omitempty"`
	ConnID    string `json:"connId,omitempty"`
	AssetID   string `json:"assetId,omitempty"`
}

// Console reports whether the scope is the global console scope. Console
// behavior always branches on this, never on an empty SessionID, because empty
// host-bound scopes exist and must not gain console abilities.
func (s Scope) Console() bool { return s.Kind == ScopeKindConsole }

// Validate rejects unknown kinds and a console scope that also names a target.
func (s Scope) Validate() error {
	switch s.Kind {
	case "":
		return nil
	case ScopeKindConsole:
		if s.SessionID != "" || s.TabID != "" || s.ConnID != "" || s.AssetID != "" {
			return msg.New("An AI console scope cannot bind a session, tab, connection or asset at the same time")
		}
		return nil
	default:
		return msg.Errorf("Unknown AI scope type %q", s.Kind)
	}
}

type Schema struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// TargetBinding identifies the exact execution target used for admission and
// outcome replay. Empty asset fields remain explicit unknown evidence.
type TargetBinding struct {
	Kind           string
	SessionID      string
	TabID          string
	RuntimeEpisode string
	ConnID         string
	Asset          AssetIdentity
}

type Call struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Args   json.RawMessage `json:"args"`
	Reason string          `json:"reason,omitempty"`

	AuthorizationID         string                             `json:"authorizationId,omitempty"`
	Authorization           *guard.AuthorizationBinding        `json:"-"`
	Target                  *TargetBinding                     `json:"-"`
	OneTimeConfirmation     bool                               `json:"-"`
	OriginID                string                             `json:"-"`
	ProductionConfirmations []execbatch.ProductionConfirmation `json:"-"`
	// AssetIdentities carries the immutable asset identities resolved before
	// execution for asset-targeted mutations: the outcome key binds to them,
	// and the tool re-validates them at execution time. Empty when identity
	// resolution is unavailable — the result then marks the operation as
	// identity-unverifiable instead of claiming a binding that does not exist.
	AssetIdentities []AssetIdentity `json:"-"`
	// ConnectedSessionID names the session this call's explicit connect=true
	// opt-in established before the outcome key was computed, so a later
	// create failure still names the residual session.
	ConnectedSessionID string `json:"-"`
	// BoundSessionID is the session the bound identities were resolved or
	// connected from, so the durable outcome record can re-verify that
	// exact session's identity on a later replay.
	BoundSessionID string `json:"-"`
	// IdempotencyScope, when non-empty, scopes the inner idempotency key to
	// one fresh attempt: a durable-adjudicated fresh attempt after a failed
	// record must not be short-circuited by the old finished failure.
	IdempotencyScope string `json:"-"`
}

type Output struct {
	OK                  bool                          `json:"ok"`
	Text                string                        `json:"text"`
	ModelText           string                        `json:"modelText,omitempty"`
	SubmittedSeq        *uint64                       `json:"submitted_seq,omitempty"`
	WriteConfirmed      bool                          `json:"write_confirmed,omitempty"`
	Notes               string                        `json:"notes,omitempty"`
	ProductionChallenge *ExecBatchProductionChallenge `json:"-"`
	ExitCode            int                           `json:"exitCode"`
	// ExitUnknown marks a completed action whose exit code could not be
	// determined (e.g. a waited-on command still running or a bare OSC 133;D
	// without a code). It must never be recorded or replayed as exit 0.
	ExitUnknown bool             `json:"exitUnknown,omitempty"`
	Truncated   bool             `json:"truncated"`
	Panic       bool             `json:"panic,omitempty"`
	ExecFailed  bool             `json:"-"`
	Change      *Change          `json:"change,omitempty"`
	Todos       []TodoItem       `json:"todos,omitempty"`
	Plan        string           `json:"plan,omitempty"`
	Question    *Question        `json:"question,omitempty"`
	Terminal    *CreatedTerminal `json:"terminal,omitempty"`
	// CreatedTab carries the created tab's identity for the durable outcome
	// record on both foreground and background creates; the public Terminal
	// field stays foreground-only, so the background display semantics are
	// unchanged.
	CreatedTab *CreatedTerminal `json:"-"`
	// OperationID identifies an uncertain mutation (tab creation with asset
	// connection, paste submission) so a later call can reference the exact
	// operation when querying its result. It is deterministic per
	// job/call/tool and never implies exactly-once execution.
	OperationID string          `json:"operation_id,omitempty"`
	Wait        *WaitOutcome    `json:"wait,omitempty"`
	Terminals   []TerminalBrief `json:"terminals,omitempty"`

	// OutcomeUnknown marks a failed result whose mutation may still have taken effect, such as a file write that
	// stopped waiting during a mutating step; the durable outcome record keeps it apart from a plain failure.
	OutcomeUnknown bool `json:"-"`
}

type ExecBatchProductionChallenge struct {
	Detail        execbatch.ConfirmationRequiredDetail
	Confirmations []execbatch.ProductionConfirmation
}

// CreatedTerminal describes a terminal tab created by terminal_create in
// foreground mode: the client opens and attaches it in the workspace.
type CreatedTerminal struct {
	TabID     string `json:"tabId"`
	SessionID string `json:"sessionId"`
	Title     string `json:"title,omitempty"`
	Handle    string `json:"handle,omitempty"`
}

// TerminalBrief is one open terminal tab as listed by terminal_list.
type TerminalBrief struct {
	Handle    string `json:"handle"`
	TabID     string `json:"tab_id"`
	SessionID string `json:"session_id"`
	AssetID   string `json:"asset_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Title     string `json:"title,omitempty"`
	CWD       string `json:"cwd,omitempty"`
	Durable   bool   `json:"durable,omitempty"`
	Exited    bool   `json:"exited,omitempty"`
}

// TabDetail carries the per-tab identity and state surfaced by read_screen
// and context injection: kind, title, shell-reported cwd, and the exact
// handle reference. The title is the tab's current title: a user/AI-set
// custom title takes precedence, and the dynamic OSC 0/2 title surfaces
// only while no custom title is set.
type TabDetail struct {
	TabID     string
	SessionID string
	Title     string
	CWD       string
	Kind      string
	Exited    bool
	Durable   bool
}

// WaitTabOutcome is the per-tab result metadata of a wait_for call. Done
// means the wait condition was satisfied; Idle means the tab went quiet
// without satisfying it; Running reflects the OSC 133 command state. FromSeq
// and ToSeq are the exact output anchors the wait scanned, so a follow-up
// since_seq read neither repeats nor skips output. Matched is the
// fully-satisfied verdict including quiet; ConditionMatched reports the
// pattern/lines condition alone when quiet is still pending.
type WaitTabOutcome struct {
	TabID            string `json:"tab_id"`
	Matched          bool   `json:"matched"`
	ConditionMatched bool   `json:"condition_matched,omitempty"`
	Running          bool   `json:"running,omitempty"`
	IdleMS           int64  `json:"idle_ms"`
	NewLines         int    `json:"new_lines"`
	FromSeq          uint64 `json:"from_seq"`
	ToSeq            uint64 `json:"to_seq"`
	Note             string `json:"note,omitempty"`
}

// WaitOutcome is the structured result of wait_for: which tabs satisfied the
// condition, whether the wait ended satisfied or timed out, and the mode it
// ran under.
type WaitOutcome struct {
	Mode      string           `json:"mode"`
	Satisfied bool             `json:"satisfied"`
	TimedOut  bool             `json:"timed_out"`
	Tabs      []WaitTabOutcome `json:"tabs"`
}

func OK(text string) Output {
	return Output{OK: true, Text: text}
}

func Fail(err error) Output {
	if err == nil {
		err = msg.New("The operation failed (reason not recorded); try again")
	}
	return Output{Text: err.Error(), ExitCode: 1}
}

type TodoItem struct {
	Content string `json:"content" jsonschema_description:"What the item is"`
	Status  string `json:"status" jsonschema:"enum=pending,enum=in_progress,enum=completed" jsonschema_description:"Progress of the item"`
}

type Question struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
}

type Change struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	// SessionID is the session whose file system the write went to, so a client can open the file on that host.
	SessionID string `json:"sessionId,omitempty"`
	Before    string `json:"before"`
	After     string `json:"after"`
}

type Preview struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
	Kind   string `json:"kind"`
}

type Screen struct {
	Text           string
	Tail           []string
	CursorRow      int
	CursorCol      int
	Cols           int
	Rows           int
	IdleMS         int64
	Seq            uint64
	AltScreen      bool
	BracketedPaste bool
	// PromptStart and InputStart are the shell-integration (OSC 133 A/B)
	// marks of the current prompt, when the shell sent them.
	PromptStart terminal.ScreenMark
	InputStart  terminal.ScreenMark
}

type Container struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	State  string `json:"state"`
	Status string `json:"status"`
	Ports  string `json:"ports"`
}

type ExecResult struct {
	Output   string
	ExitCode int
}

type Asset struct {
	ID       string
	Name     string
	Kind     string
	Host     string
	Username string
	Tags     string
}

type AuditEntry struct {
	SessionID  string
	AssetID    string
	Kind       string
	Payload    any
	ExitCode   int
	DurationMS int64
}

type TransportResolver func(context.Context, string) (base.Transport, error)

// CommandState is the OSC 133 command lifecycle snapshot of a terminal tab,
// as tracked by the session layer.
type CommandState = shellintegr.CommandState

type Terminal interface {
	Snapshot(context.Context, string) (Screen, error)
	Write(context.Context, string, []byte) error
}

type WaitSnapshotTerminal interface {
	WaitSnapshot(context.Context, string) (Screen, error)
}

type PasteTerminal interface {
	WritePaste(context.Context, string, string) error
}

type TabSessionTerminal interface {
	TabSession(context.Context, string) (string, error)
}

type CreateTerminalOptions struct {
	Title   string
	Command string
}

type CreatedTab struct {
	TabID string
	Title string
	// Durable reports whether the tab that was actually created is a Persistent terminal.
	Durable bool
}

// CreateTerminal is the optional Terminal extension opening a new terminal
// tab on a session. The session terminal implements it; terminals without tab
// management simply do not, and the tool stays disabled.
type CreateTerminal interface {
	Create(context.Context, string, CreateTerminalOptions) (CreatedTab, error)
}

// RenameTerminal is the optional Terminal extension renaming a terminal tab.
type RenameTerminal interface {
	Rename(context.Context, string, string) error
}

// CommandStateTerminal is the optional Terminal extension exposing OSC 133
// command lifecycle state. The session terminal implements it; terminals
// without command tracking simply do not, and callers fall back to
// fire-and-forget semantics.
type CommandStateTerminal interface {
	CommandState(context.Context, string) (CommandState, error)
}

// OutputSinceTerminal is the optional Terminal extension exposing raw output
// bytes produced after a sequence anchor, plus the actual start and latest
// sequences. Terminals without a sequence-tracked ring do not implement it.
type OutputSinceTerminal interface {
	OutputSince(context.Context, string, uint64, int) ([]byte, uint64, uint64, error)
}

// AssetKindTerminal is the optional Terminal extension resolving the asset
// kind of a session on the server side, so privacy decisions never depend on
// client-supplied scope fields.
type AssetKindTerminal interface {
	SessionAssetKind(context.Context, string) (string, error)
}

// ListTabsTerminal is the optional Terminal extension enumerating the open
// terminal tabs visible to the caller. Terminals without tab management do
// not implement it, and terminal_list stays disabled.
type ListTabsTerminal interface {
	ListTerminalTabs(context.Context) ([]TerminalBrief, error)
}

// TabDetailTerminal is the optional Terminal extension reporting per-tab
// identity and state (kind, OSC title, shell-reported cwd). Terminals
// without it simply omit the detail lines from read_screen output.
type TabDetailTerminal interface {
	TabDetail(context.Context, string) (TabDetail, error)
}

// TabQuietState is one tab's quiet reading at a point in the terminal's
// state: idle milliseconds, a version that bumps on any output or lifecycle
// change to the tab, whether the tab is closed, and the unique incarnation
// of this tab's creation. Two group snapshots whose per-tab versions and
// incarnations all match describe one consistent state; a recreated tab's
// incarnation never matches the original's, so a same-ID same-version
// reading from a different incarnation is never mistaken for the same tab.
// A closed tab never counts as quietly satisfied.
type TabQuietState struct {
	TabID       string
	IdleMS      int64
	Version     uint64
	Closed      bool
	Incarnation uint64
}

// QuietGroupSnapshotTerminal is the optional Terminal extension that reads
// the quiet state of a set of tabs in one consistent snapshot with per-tab
// versions and creation incarnations. The close/error contract: the response
// must contain exactly one state per requested tab ID — every requested tab
// present exactly once, no extras — or a non-nil error; callers reject
// incomplete rosters and never treat them as a success. Terminals that
// cannot provide a consistent multi-tab read do not implement it; multi-tab
// quiet waits then degrade to a best-effort serial scan and say so in the
// result notes.
type QuietGroupSnapshotTerminal interface {
	QuietGroupSnapshot(ctx context.Context, tabIDs []string) ([]TabQuietState, error)
}

// PasteSubmitTerminal is the optional Terminal extension that writes a paste
// block and, after the requested submit delay, the Enter key under one and
// the same terminal write lock, so user input can never interleave between
// the paste and the submission. Implementations must also enforce the
// literal-newline guard inside that lock: when the in-lock bracketed-paste
// mode is off, content whose newlines would map to carriage returns is
// rejected before any byte is written. Terminals that cannot hold the lock
// across both writes do not implement it; send_keys then falls back to
// separate writes and says so explicitly in the result notes.
type PasteSubmitTerminal interface {
	WritePasteSubmit(ctx context.Context, tabID, text string, submit bool, delay time.Duration) error
}

// PasteLiteralTerminal is the optional Terminal extension that writes a
// paste under the terminal's write lock with the bracketed-paste mode read
// inside that same lock: when the mode is off, content whose newlines would
// map to carriage returns is rejected before any byte is written. The
// pre-write snapshot guard alone cannot close the on→off mode-flip window;
// terminals that do not implement this leave that window open, and send_keys
// marks it explicitly in the result notes.
type PasteLiteralTerminal interface {
	WritePasteLiteral(ctx context.Context, tabID, text string) error
}

// AssetIdentity is the immutable identity of an asset's configuration: its
// ID plus the config fingerprint the live session was connected with. A
// replaced or reconfigured asset yields a different identity, so binding an
// operation to it never attributes the old result to the new asset.
type AssetIdentity struct {
	AssetID           string
	ConfigFingerprint string
}

// SessionAssetIdentityResolver reports the immutable asset identity a
// session is currently bound to, so mutation tools can re-validate the
// resolved identity at execution time.
type SessionAssetIdentityResolver interface {
	SessionAssetIdentity(ctx context.Context, sessionID string) (AssetIdentity, error)
}

// TabExecutionIdentityTerminal reads the tab's session, stable runtime
// episode, and real asset identity from one runtime snapshot.
type TabExecutionIdentityTerminal interface {
	TabExecutionIdentity(ctx context.Context, tabID string) (sessionID, episode string, asset AssetIdentity, err error)
}

// AssetConnector is the optional dependency that connects an asset and
// returns the live session ID. Connecting is an uncertain mutation: the
// implementation reports the session it created so failures after a
// successful connect can name the residual session instead of hiding it.
type AssetConnector interface {
	ConnectAsset(ctx context.Context, assetID string) (sessionID string, err error)
}

// OutcomeAttempt is one durable outcome-ledger attempt of an operation, as
// classified for pre-side-effect adjudication and for the operation_result
// query. State is "initiated" (in-progress), "succeeded", or "failed".
type OutcomeAttempt struct {
	OperationID       string
	Kind              string
	State             string
	FailureStage      string
	ResidualSessionID string
	ResidualResource  string
	Result            json.RawMessage
	Error             string
}

// OutcomeAdjudication classifies what the durable, owner-scoped outcome
// ledger already holds under one operation prefix: the newest unfinished
// attempt, the newest finished attempt, and whether the family is conflicted
// (more than one unfinished attempt). A conflicted or unfinished family
// never reconnects blindly; a finished one replays only after its binding
// and original session identity verify.
type OutcomeAdjudication struct {
	Pending  *OutcomeAttempt
	Terminal *OutcomeAttempt
	Conflict bool
}

// DurableOutcomeLedger is the optional durable, owner-scoped outcome ledger
// used to adjudicate a recorded operation before any new side effect such as
// a connect, and to power the operation_result query. The production adapter
// is durableStoreOutcomes (outcome_store.go): it adapts the real store's
// owner-scoped agent-outcome primitives — claim, progress, complete,
// adjudicate — so records survive restarts and are isolated per owner; nil
// keeps the in-process adjudication only.
type DurableOutcomeLedger interface {
	AdjudicateOutcome(ctx context.Context, prefix string) (OutcomeAdjudication, error)
	// ClaimOutcome atomically claims the base-operation family for a new
	// attempt: it succeeds only when no in-flight attempt holds the family,
	// so concurrent callers across processes cannot both be admitted before
	// connecting. It returns the claim row's ID so the caller can tell its
	// own in-flight row from any other. A false result means another attempt
	// holds the family and the caller must adjudicate its records instead of
	// starting a new one.
	ClaimOutcome(ctx context.Context, family, kind string) (claimID string, claimed bool, err error)
	// ProgressOutcome persists the attempt's progress residual immediately
	// after a connect returns, so a crash before the final completion still
	// leaves the residual session recoverable.
	ProgressOutcome(ctx context.Context, family, residualSessionID string) error
	// CompleteOutcome writes the attempt's terminal history row and releases
	// the family claim in one transaction. The attempt's OperationID is the
	// random-nonce history ID.
	CompleteOutcome(ctx context.Context, family string, attempt OutcomeAttempt) error
	// ReleaseOutcome releases the family claim without writing a history
	// row, for the abort path where a terminal record was found after the
	// claim.
	ReleaseOutcome(ctx context.Context, family string) error
	OutcomeResult(ctx context.Context, operationID string) (OutcomeAttempt, error)
}

type Database interface {
	Tables(context.Context, string, string) ([]string, error)
	Describe(context.Context, string, string, string) (db.TableDescribe, error)
	Query(context.Context, string, string, uint64, time.Duration) (db.QueryResult, error)
	RedisScan(context.Context, string, uint64, string, uint64) (db.RedisScanResult, error)
}

type ExecTargetSet struct {
	SessionIDs []string
	Production bool
	// IdentityExemptSessionIDs lists targets that have no asset identity
	// source (managed devices). Only the resolver sets it, after verifying the
	// session kind; every other target still needs a complete bound identity.
	IdentityExemptSessionIDs []string
}

// IdentityBoundSessionIDs returns the targets that must carry an asset
// identity, in target order.
func (t ExecTargetSet) IdentityBoundSessionIDs() []string {
	if len(t.IdentityExemptSessionIDs) == 0 {
		return t.SessionIDs
	}
	exempt := make(map[string]struct{}, len(t.IdentityExemptSessionIDs))
	for _, id := range t.IdentityExemptSessionIDs {
		exempt[id] = struct{}{}
	}
	bound := make([]string, 0, len(t.SessionIDs))
	for _, id := range t.SessionIDs {
		if _, skip := exempt[id]; !skip {
			bound = append(bound, id)
		}
	}
	return bound
}

// SkillLoader is the skills-service seam consumed by the read-only
// load_skill tool. The skills Manager implements it; the interface lives
// here so the registry can expose the tool without importing the skills
// package.
type SkillLoader interface {
	LoadSkillSchema() Schema
	LoadSkill(context.Context, json.RawMessage) Output
	// SkillCatalog lists the caller's enabled skills so the prompt can tell the
	// model which skills exist and when each one applies.
	SkillCatalog(context.Context) ([]SkillSummary, error)
}

// SkillSummary is one enabled skill as the prompt presents it.
type SkillSummary struct {
	Name        string
	Description string
}

// skillLoaderConfigured reports whether a skills backend is actually
// present. A nil interface and an interface holding a typed-nil pointer
// both mean "no backend": the first would fabricate an unavailable tool,
// the second would panic on first use.
func skillLoaderConfigured(loader SkillLoader) bool {
	if loader == nil {
		return false
	}
	value := reflect.ValueOf(loader)
	switch value.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Interface, reflect.Slice, reflect.Chan:
		return !value.IsNil()
	default:
		return true
	}
}

type Dependencies struct {
	Transport           TransportResolver
	Terminal            Terminal
	TabSession          func(string) string
	ResolveAssetSession func(context.Context, string) (string, error)
	ResolveExecTargets  func(context.Context, []string, []string) (ExecTargetSet, error)
	// ResolveAssetSessionIdentity resolves an asset to its live session and
	// the immutable identity the session is bound to (asset ID plus config
	// fingerprint). Production wiring implements it with the asset row's
	// config fingerprint; when absent, mutation tools cannot bind or
	// re-validate the asset identity and mark the operation unverifiable. A
	// resolver may return ErrAssetIdentityUnverifiable when the target's
	// identity genuinely cannot be evidenced (device or inline session):
	// the operation then keeps the same visibly unverifiable path instead
	// of failing.
	ResolveAssetSessionIdentity func(context.Context, string) (string, AssetIdentity, error)
	// ResolveExecTargetIdentities resolves batch targets to sessions and the
	// immutable identity each session is bound to. Like
	// ResolveAssetSessionIdentity, it may return
	// ErrAssetIdentityUnverifiable when a target's identity genuinely cannot
	// be evidenced: the batch then runs unbound on the visibly unverifiable
	// path instead of failing.
	ResolveExecTargetIdentities func(context.Context, []string, []string) (ExecTargetSet, []AssetIdentity, error)
	ExecBatch                   func(context.Context, execbatch.Request) (execbatch.Batch, error)
	AssetConnector              AssetConnector
	Database                    Database
	ListAssets                  func(context.Context) ([]Asset, error)
	DockerPS                    func(context.Context, string) ([]Container, error)
	DockerLogs                  func(context.Context, string, string, int, string) (string, error)
	DockerExec                  func(context.Context, string, string, string) (ExecResult, error)
	DockerAct                   func(context.Context, string, string, string) error
	DockerActionAudited         bool
	LocalHistory                bool
	Audit                       func(context.Context, AuditEntry) error
	Reminders                   ReminderScheduler
	Subscriptions               TerminalSubscriber
	ScheduledJobs               ScheduledJobService
	Notify                      func(context.Context, string) error
	Grants                      *guard.Grants
	// TakeoverActive reports whether a terminal takeover currently owns the
	// tab; chat-agent terminal writes to such a tab are refused. Nil means
	// no takeover service is wired.
	TakeoverActive func(tabID string) bool
	// BackupBeforeOverwrite reports whether the session's asset currently enables the .nexterm-bak copy when an
	// existing file is overwritten. It reads the stored asset options on every call; nil means off.
	BackupBeforeOverwrite func(context.Context, Scope) bool
	// Skills is the optional owner-scoped skills backend. When configured,
	// the registry exposes the read-only load_skill tool backed by it; nil
	// keeps the tool unavailable.
	Skills SkillLoader

	// DurableTerminals lets terminal_create prefer or require a Persistent terminal and wait
	// for its readiness; nil keeps the plain create path.
	DurableTerminals DurableTerminals
	// Assets backs asset_get, asset_create and asset_update (console scope only);
	// nil leaves those tools unavailable.
	Assets AssetAdmin
	// Kube backs the read-only kube_* tools; nil leaves them unavailable.
	Kube KubeReader

	Outcome *outcome.Ledger
	// DurableOutcomes is the optional durable, owner-scoped outcome ledger
	// used to adjudicate recorded operations before any new side effect and
	// to power the operation_result query. Nil keeps the in-process
	// adjudication only.
	DurableOutcomes DurableOutcomeLedger
	Now             func() time.Time
	PollInterval    time.Duration
}

type Preparation struct {
	Preview *Preview
	change  *preparedChange
}

type preparedChange struct {
	path         string
	key          string
	version      fileVersion
	before       fileState
	after        string
	replacements int
	create       bool
	// backup records whether the overwrite asked the host for a .nexterm-bak copy.
	backup bool
}

type fileState struct {
	known   bool
	missing bool
	content string
}

func (d Dependencies) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d Dependencies) pollInterval() time.Duration {
	if d.PollInterval > 0 {
		return d.PollInterval
	}
	return 200 * time.Millisecond
}

func capText(text string) (string, bool) {
	truncated := false
	lines := strings.Split(text, "\n")
	if len(lines) > MaxOutputLines {
		lines = lines[:MaxOutputLines]
		truncated = true
	}
	text = strings.Join(lines, "\n")
	if len(text) > MaxOutputBytes {
		end := MaxOutputBytes
		for end > 0 && !utf8.ValidString(text[:end]) {
			end--
		}
		text = text[:end]
		truncated = true
	}
	if truncated {
		text += msg.T("\n[Output truncated]")
	}
	return text, truncated
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidToolCall, fmt.Sprintf(format, args...))
}

// Package ssh starts or connects to the NexTerm supervisor daemon on an SSH
// target through the session's existing SSH channel. It uploads a standalone
// target helper only when no compatible daemon can be used, and speaks the
// supervisor protocol over exec-channel bridges, so no tmux or extra listener
// is required on the target.
package ssh

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	transportssh "github.com/Hello-CTF/NexTerm/internal/transport/ssh"
)

var ErrHelperNotFound = errors.New("standalone target helper not found")

// Runner executes a command on the target and reports its outcome. err is
// reserved for transport failures; a nonzero exit is reported via exitCode.
type Runner interface {
	Run(ctx context.Context, command string, timeout time.Duration) (stdout string, exitCode int, err error)
}

// FileSystem is the remote filesystem surface needed to stage an upload.
type FileSystem interface {
	Exists(ctx context.Context, path string) (bool, error)
	Mkdir(ctx context.Context, path string) error
	Chmod(ctx context.Context, path string, mode fs.FileMode) error
	Upload(ctx context.Context, localPath, remotePath string) (int64, error)
	Rename(ctx context.Context, from, to string) error
	Delete(ctx context.Context, path string, directory bool) error
	ChecksumSHA256(ctx context.Context, path string) (string, error)
}

// Dialer opens a net.Conn carrying an exec channel running command.
type Dialer interface {
	DialExec(ctx context.Context, command string) (net.Conn, error)
}

// Host bundles the SSH channel surfaces the daemon lifecycle needs.
type Host interface {
	Runner
	FileSystem
	Dialer
}

// HelperUpdateStatus describes an update attempted while ensuring a daemon.
// RolledBack never implies that interrupted shells are alive again.
type HelperUpdateStatus struct {
	Deferred bool
	// WaitingForIdle is set when the update was deferred only because the helper still runs processes: it can
	// proceed once they end.
	WaitingForIdle bool
	Updated        bool
	// Retained is set when the running helper is another build that is kept on purpose: a later release, or
	// another build of the same release (see retainedHelperReason). Reason says which.
	Retained    bool
	Interrupted bool
	RolledBack  bool
	// DeferReason says why a deferred update did not go ahead; empty unless Deferred.
	DeferReason HelperDeferReason
	Reason      string
	Local       supervisor.RuntimeMetadata
	Running     supervisor.RuntimeMetadata
}

// HelperDeferReason classifies a deferred helper update, so the interface can name the cause and offer only the
// remedies that apply to it.
type HelperDeferReason string

const (
	// DeferBusy: the helper still runs terminals or background commands and the user did not agree to end them.
	DeferBusy HelperDeferReason = "busy"
	// DeferBusyOverAgreed: the user agreed to end processes, but more sessions run than they agreed to.
	DeferBusyOverAgreed HelperDeferReason = "busy_over_agreed"
	// DeferLocked: another update of the host's helper holds the update lock.
	DeferLocked HelperDeferReason = "locked"
	// DeferUnverifiable: the running helper, its process or its executable cannot be verified, so it is not replaced.
	DeferUnverifiable HelperDeferReason = "unverifiable"
)

// Daemon is a connected handle to a supervisor daemon on an SSH target.
type Daemon struct {
	host     Host
	Binary   string
	StateDir string
	Digest   string
	Target   Target

	RunningMetadata supervisor.RuntimeMetadata
	MetadataKnown   bool
	Temporary       bool
	Update          HelperUpdateStatus
	// Activity counts the processes the helper ran when an update last
	// checked it; ActivityKnown is false when no update read it.
	Activity      supervisor.ActivitySnapshot
	ActivityKnown bool
}

func (d *Daemon) dial(ctx context.Context) (net.Conn, error) {
	command := "exec " + quoteShell(d.Binary) + " " + supervisor.HelperCommand + " --bridge --state-dir " + quoteShell(d.StateDir)
	if d.Target.GOOS == "windows" {
		command = powerShellCommand("powershell.exe", "& "+quotePowerShell(d.Binary)+" "+supervisor.HelperCommand+" --bridge --state-dir "+quotePowerShell(d.StateDir))
	}
	return d.host.DialExec(ctx, command)
}

// Client returns a new protocol client for this daemon. Each metadata or
// activity call performs a fresh handshake through this client.
func (d *Daemon) Client() *supervisor.Client {
	return supervisor.NewRemoteClient(d.dial, d.Digest)
}

// Provider returns the durable provider speaking to this daemon.
func (d *Daemon) Provider() *supervisor.RemoteProvider {
	return supervisor.NewRemoteProvider(d.Client())
}

func (d *Daemon) RuntimeMetadata(ctx context.Context) (supervisor.RuntimeMetadata, bool, error) {
	return d.Client().RuntimeMetadata(ctx)
}

func (d *Daemon) RequireIdle(ctx context.Context) error {
	return d.Client().RequireIdle(ctx)
}

// EnsureOptions controls potentially disruptive update behavior. Compatible
// release differences are accepted with exact protocol and state checks;
// active processes are interrupted only when InterruptActive is explicitly set.
type EnsureOptions struct {
	InterruptActive bool
	// AgreedActive is how many running sessions (PTY terminals) the user
	// agreed to end with InterruptActive; a negative value means an unknown
	// number. An update that finds more sessions running is deferred; exec
	// processes are not counted.
	AgreedActive int
}

// Resolver resolves the durable provider for an SSH session transport,
// starting or connecting to the target's supervisor daemon on demand.
type Resolver struct {
	// Executable locates the required standalone target helper beside the app.
	Executable string
	// Bundled, when set, replaces Executable as the source of the target helpers: the mobile apps carry them inside
	// the app instead of beside it. It is a pointer because resolvers are copied per session.
	Bundled *helperbundle.Store
	// HelperExecutable explicitly selects an offline standalone helper import.
	HelperExecutable string
	// HelperSHA256 optionally requires HelperExecutable to retain this confirmed content digest.
	HelperSHA256 string
	// DisableAutoInstall keeps installed and running helpers usable but forbids uploads.
	DisableAutoInstall bool
	// StartTimeout bounds each daemon spawn plus readiness sequence, within EnsureTimeout.
	StartTimeout time.Duration
	// UploadTimeout bounds each staging sequence, within EnsureTimeout.
	UploadTimeout time.Duration
	// EnsureTimeout is the shared budget for discovery, both upload transports,
	// backoff and startup across all three complete cycles. It defaults to ten minutes.
	EnsureTimeout time.Duration
	// RetryBackoff is the initial delay between complete cycles. It is not an
	// additional attempt and remains inside EnsureTimeout.
	RetryBackoff time.Duration
	// UploadBytesPerSecond optionally caps the helper upload so it cannot fill a slow link shared with
	// the interactive shell. Zero, the default, leaves the upload unlimited.
	UploadBytesPerSecond int64
	// CacheDir stores gzip copies of uploaded helpers, keyed by content digest, so
	// later uploads skip recompression. Empty selects the user cache directory.
	CacheDir string
	// Progress receives helper installation and update progress. It is optional.
	Progress func(context.Context, HelperProgress)

	// deployments remembers the last verified daemon per host identity for the fast reconnect path. It is a
	// pointer because resolvers are copied per session: every copy must share one memory, and a nil memory
	// simply disables the fast path (see EnableDeploymentMemory).
	deployments *deploymentMemory
	// hostIdentity overrides how a client is keyed in deployments (tests).
	hostIdentity func(host Host, client *transportssh.Client) string

	hostFor func(ctx context.Context, client *transportssh.Client) (Host, error)
	inspect func(path string) (UploadSource, error)
	// appRelease overrides this app's release version and commit (tests); nil reads internal/version.
	appRelease func() (version, commit string)
	clientFor  func(daemon *Daemon) remoteDaemonClient
}

func (r *Resolver) gzipCacheDir() string {
	if r.CacheDir != "" {
		return r.CacheDir
	}
	return defaultHelperGzipCacheDir()
}

type HelperProgress struct {
	OperationID string
	Attempt     int
	Attempts    int
	Deadline    time.Time
	Step        int
	Steps       int
	Stage       string
	Cause       string
	Transport   string
	Path        string
	Transferred int64
	Total       int64
	Percent     int
	Done        bool
	Error       string
}

func (r *Resolver) ResolveDurable(ctx context.Context, transport base.Transport) (base.DurableProvider, error) {
	client, ok := transport.(*transportssh.Client)
	if !ok {
		return nil, fmt.Errorf("%w: remote durable tabs need an SSH transport", base.ErrUnsupported)
	}
	daemon, err := r.EnsureDaemon(ctx, client)
	if err != nil {
		return nil, classifiedError{err}
	}
	// An update that found another one running is tried again too: the other one may not finish.
	if daemon.Update.WaitingForIdle || daemon.Update.DeferReason == DeferLocked {
		return daemon.Provider().WithUpdateWaiting(), nil
	}
	return daemon.Provider(), nil
}

// EnsureDaemon connects to the target's supervisor daemon, starting it with
// an existing compatible standalone helper or uploading one as a last resort.
func (r *Resolver) EnsureDaemon(ctx context.Context, client *transportssh.Client) (*Daemon, error) {
	return r.EnsureDaemonWithOptions(ctx, client, EnsureOptions{})
}

func (r *Resolver) EnsureDaemonWithOptions(ctx context.Context, client *transportssh.Client, options EnsureOptions) (*Daemon, error) {
	host, err := r.host(ctx, client)
	if err != nil {
		return nil, err
	}
	return r.ensureOnHostWithClient(ctx, host, client, options)
}

const (
	defaultEnsureTimeout = 10 * time.Minute
	defaultStartTimeout  = 30 * time.Second
	defaultUploadTimeout = 10 * time.Minute
	defaultRetryBackoff  = 250 * time.Millisecond
	maxEnsureAttempts    = 3
	probeTimeout         = 10 * time.Second
)

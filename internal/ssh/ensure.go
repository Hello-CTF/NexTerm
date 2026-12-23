package ssh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	transportssh "github.com/Hello-CTF/NexTerm/internal/transport/ssh"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

const helperProgressSteps = 6

type targetInfo struct {
	dataRoot string
	goos     string
	goarch   string
	goarm    string
	euid     string
}

type helperOperationScope struct {
	id       string
	attempt  int
	deadline time.Time
}

type helperOperationKey struct{}

type remoteDaemonClient interface {
	List(context.Context) ([]supervisor.Info, error)
	RuntimeMetadata(context.Context) (supervisor.RuntimeMetadata, bool, error)
	Activity(context.Context) (supervisor.ActivitySnapshot, error)
}

type daemonConnection struct {
	daemon   *Daemon
	metadata supervisor.RuntimeMetadata
	known    bool
	running  bool
}

type deploymentLocation struct {
	target    Target
	paths     TargetPaths
	temporary bool
	base      string
}

var (
	errHelperProcessNotFound  = errors.New("actual helper process not found")
	errRunningProcessEvidence = errors.New("running helper process evidence unavailable")
)

type helperProcess struct {
	pid    int
	binary string
}

func (r *Resolver) ensureOnHost(ctx context.Context, host Host) (*Daemon, error) {
	return r.ensureOnHostWithClient(ctx, host, nil, EnsureOptions{})
}

func (r *Resolver) ensureOnHostWithProgress(ctx context.Context, host Host) (*Daemon, error) {
	return r.ensureOnHostWithClient(ctx, host, nil, EnsureOptions{})
}

func (r *Resolver) reportProgress(ctx context.Context, progress HelperProgress) {
	if r.Progress == nil {
		return
	}
	if scope, ok := ctx.Value(helperOperationKey{}).(helperOperationScope); ok {
		progress.OperationID = scope.id
		progress.Attempt = scope.attempt
		progress.Attempts = maxEnsureAttempts
		progress.Deadline = scope.deadline
	}
	if progress.Steps <= 0 {
		progress.Steps = helperProgressSteps
	}
	if progress.Cause == "" {
		progress.Cause = progress.Error
	}
	if progress.Error == "" && (progress.Stage == "failed" || progress.Stage == "backoff" || progress.Stage == "rollback") {
		progress.Error = progress.Cause
	}
	progress.Percent = -1
	if progress.Total > 0 {
		progress.Percent = int(progress.Transferred * 100 / progress.Total)
		if progress.Percent < 0 {
			progress.Percent = 0
		} else if progress.Percent > 100 {
			progress.Percent = 100
		}
	}
	if progress.Done && progress.Error == "" {
		progress.Percent = 100
	}
	r.Progress(ctx, progress)
}

func (r *Resolver) ensureOnHostWithClient(ctx context.Context, host Host, client *transportssh.Client, options EnsureOptions) (*Daemon, error) {
	timeout := r.EnsureTimeout
	if timeout <= 0 {
		timeout = defaultEnsureTimeout
	}
	operationCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := operationCtx.Deadline()
	operationID, err := newHelperOperationID()
	if err != nil {
		return nil, fmt.Errorf("%w: allocate helper operation identity: %v", durable.ErrUnavailable, err)
	}
	var lastErr error
	key := r.deploymentKey(host, client)
	for attempt := 1; attempt <= maxEnsureAttempts; attempt++ {
		attemptCtx := context.WithValue(operationCtx, helperOperationKey{}, helperOperationScope{id: operationID, attempt: attempt, deadline: deadline})
		if attempt == 1 {
			if daemon := r.fastEnsure(attemptCtx, host, client, key); daemon != nil {
				r.reportProgress(attemptCtx, HelperProgress{Step: helperProgressSteps, Stage: "ready", Done: true, Path: daemon.StateDir})
				return daemon, nil
			}
		}
		daemon, cycleErr := r.ensureCycle(attemptCtx, host, client, options)
		if cycleErr == nil {
			r.rememberDeployment(key, daemon)
			r.reportProgress(attemptCtx, HelperProgress{Step: helperProgressSteps, Stage: "ready", Done: true, Path: daemon.StateDir})
			return daemon, nil
		}
		lastErr = cycleErr
		if errors.Is(operationCtx.Err(), context.Canceled) && !errors.Is(cycleErr, context.Canceled) {
			// Stopping an upload also fails its reads and writes; the cancellation is the cause to report.
			cycleErr = fmt.Errorf("%w: %v", context.Canceled, cycleErr)
			lastErr = cycleErr
		}
		if operationCtx.Err() != nil || attempt == maxEnsureAttempts || permanentHelperFailure(cycleErr) {
			r.reportProgress(attemptCtx, HelperProgress{Step: helperProgressSteps, Stage: "failed", Done: true, Cause: cycleErr.Error()})
			return daemon, lastErr
		}
		r.reportProgress(attemptCtx, HelperProgress{Step: helperProgressSteps, Stage: "backoff", Cause: cycleErr.Error()})
		backoff := r.RetryBackoff
		if backoff < 0 {
			backoff = 0
		} else if backoff == 0 {
			backoff = defaultRetryBackoff
		}
		backoff *= time.Duration(attempt)
		timer := time.NewTimer(backoff)
		select {
		case <-operationCtx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			cause := context.Cause(operationCtx)
			r.reportProgress(attemptCtx, HelperProgress{Step: helperProgressSteps, Stage: "failed", Done: true, Cause: cause.Error()})
			return nil, cause
		case <-timer.C:
		}
	}
	return nil, lastErr
}

func newHelperOperationID() (string, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return "helper-" + hex.EncodeToString(nonce[:]), nil
}

func permanentHelperFailure(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, base.ErrUnsupported) || errors.Is(err, ErrHelperNotFound) ||
		errors.Is(err, ErrTrust) || errors.Is(err, ErrDigestMismatch) || errors.Is(err, ErrNoExec) ||
		errors.Is(err, ErrProtocol) || errors.Is(err, supervisor.ErrProtocol) ||
		errors.Is(err, supervisor.ErrStateMismatch) || errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, supervisor.ErrHelperUnreachable)
}

func (r *Resolver) ensureCycle(ctx context.Context, host Host, client *transportssh.Client, options EnsureOptions) (_ *Daemon, retErr error) {
	ctx = withCycleCache(ctx)
	r.reportProgress(ctx, HelperProgress{Step: 1, Stage: "discover"})
	target, err := DiscoverTarget(ctx, host)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, helperUnavailable("target discovery", err)
	}
	host, err = r.withExecFallback(host, client, target)
	if err != nil {
		return nil, err
	}
	primaryPaths, err := target.Paths()
	if err != nil {
		return nil, err
	}
	primary := deploymentLocation{target: target, paths: primaryPaths}

	source, sourceErr := r.uploadSourceForTarget(target)
	ordered, skipped, err := r.orderDeploymentLocations(ctx, host, primary, func() []deploymentLocation {
		return discoverFallbackLocations(ctx, host, target)
	})
	if err != nil {
		return nil, err
	}
	if skipped != nil {
		// A skipped temporary root only explains a failure of the rest.
		defer func() {
			if retErr != nil {
				retErr = errors.Join(retErr, skipped)
			}
		}()
	}

	for _, location := range ordered {
		connection, err := r.findRunningDaemon(ctx, host, location, source)
		if err != nil {
			if daemonRefusal(err) || errors.Is(err, errRunningProcessEvidence) || errors.Is(err, supervisor.ErrHelperUnreachable) {
				return nil, err
			}
			if errors.Is(err, errUnsafeTemporaryRoot) {
				if len(ordered) > 1 {
					continue
				}
				return nil, err
			}
			continue
		}
		if connection == nil {
			continue
		}
		connection.daemon.Temporary = location.temporary
		if source != nil {
			connection.daemon.Update.Local = localHelperMetadata(*source)
			connection.daemon.Update.Running = connection.metadata
		}
		if sourceErr == nil && source != nil && connection.known && !strings.EqualFold(connection.metadata.SHA256, source.Digest) {
			if reason := retainedHelperReason(connection.metadata, localHelperMetadata(*source)); reason != "" {
				connection.daemon.Update.Retained = true
				connection.daemon.Update.Reason = reason
				return connection.daemon, nil
			}
			if !r.DisableAutoInstall {
				return r.updateRunningDaemon(ctx, host, location, source, *connection, options)
			}
		}
		if sourceErr != nil && !errors.Is(sourceErr, ErrHelperNotFound) {
			connection.daemon.Update.Reason = "compatible daemon retained; local update evidence is unavailable: " + sourceErr.Error()
		}
		return connection.daemon, nil
	}
	var lastErr error
	for _, location := range ordered {
		if err := r.validateDeploymentLocation(ctx, host, location); err != nil {
			lastErr = err
			if len(ordered) > 1 && deploymentPathUnavailable(err) {
				continue
			}
			return nil, err
		}
		for _, binary := range lookupPathBinaries(ctx, host, location.target) {
			r.reportProgress(ctx, HelperProgress{Step: 2, Stage: "probe", Path: binary})
			if err := probeTargetBinary(ctx, host, location.target, binary); err != nil {
				lastErr = err
				continue
			}
			connection, err := r.connectOrStartDaemon(ctx, host, location, binary, nil)
			if err == nil {
				connection.daemon.Temporary = location.temporary
				return daemonWithSource(connection, source), nil
			}
			lastErr = err
			if daemonRefusal(err) || !deploymentPathUnavailable(err) {
				return nil, err
			}
			break
		}
		if sourceErr != nil || source == nil {
			if r.DisableAutoInstall {
				return nil, fmt.Errorf("%w: no compatible helper is installed and automatic helper installation is disabled", durable.ErrUnavailable)
			}
			if sourceErr != nil {
				return nil, sourceErr
			}
			return nil, fmt.Errorf("%w: %w for %s", durable.ErrUnavailable, ErrHelperNotFound, target.ID())
		}
		if err := source.ValidateForTarget(location.target); err != nil {
			return nil, err
		}
		candidate, err := location.paths.Helper(source.Digest)
		if err != nil {
			return nil, err
		}
		if r.DisableAutoInstall {
			ready, err := cachedTargetBinary(ctx, host, location.target, candidate, source.Digest)
			if err != nil {
				return nil, err
			}
			if !ready {
				lastErr = fmt.Errorf("%w: no compatible helper is installed and automatic helper installation is disabled", durable.ErrUnavailable)
				if len(ordered) > 1 {
					continue
				}
				return nil, lastErr
			}
			connection, err := r.connectOrStartDaemon(ctx, host, location, candidate, nil)
			if err != nil {
				return nil, err
			}
			connection.daemon.Temporary = location.temporary
			return daemonWithSource(connection, source), nil
		}
		binary, err := r.installTargetHelper(ctx, host, location, *source)
		if err == nil {
			var connection *daemonConnection
			connection, err = r.connectOrStartDaemon(ctx, host, location, binary, nil)
			if err == nil {
				connection.daemon.Temporary = location.temporary
				return daemonWithSource(connection, source), nil
			}
		}
		lastErr = err
		if len(ordered) > 1 && deploymentPathUnavailable(err) {
			continue
		}
		return nil, err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("%w: no usable helper deployment location", durable.ErrUnavailable)
}

// withExecFallback lets filesystem operations fall back to exec channels when the
// target has no SFTP subsystem. Test hosts injected through hostFor are left as is.
func (r *Resolver) withExecFallback(host Host, client *transportssh.Client, target Target) (Host, error) {
	if client == nil || r.hostFor != nil {
		return host, nil
	}
	execHost, err := NewExecHost(client, target)
	if err != nil {
		return nil, err
	}
	return NewFallbackHost(host, execHost), nil
}

func daemonWithSource(connection *daemonConnection, source *UploadSource) *Daemon {
	if source != nil {
		connection.daemon.Update.Local = localHelperMetadata(*source)
	}
	connection.daemon.Update.Running = connection.metadata
	return connection.daemon
}

func helperUnavailable(action string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, base.ErrUnsupported) {
		return err
	}
	return fmt.Errorf("%w: %s: %w", durable.ErrUnavailable, action, err)
}

func (r *Resolver) uploadSourceForTarget(target Target) (*UploadSource, error) {
	inspect := r.inspect
	if inspect == nil {
		inspect = InspectExecutable
	}
	if r.HelperExecutable != "" {
		source, err := inspect(r.HelperExecutable)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("%w: %w: %s", durable.ErrUnavailable, ErrHelperNotFound, r.HelperExecutable)
			}
			return nil, fmt.Errorf("inspect offline helper %s: %w", r.HelperExecutable, err)
		}
		if r.HelperSHA256 != "" && !strings.EqualFold(source.Digest, r.HelperSHA256) {
			return nil, fmt.Errorf("%w: offline helper digest %s does not match confirmed SHA256 %s", ErrDigestMismatch, source.Digest, r.HelperSHA256)
		}
		return &source, nil
	}
	name := "nexterm-helper-" + target.ID()
	if target.GOOS == "windows" {
		name += ".exe"
	}
	if r.Bundled != nil {
		return r.bundledSource(name, inspect)
	}
	if r.Executable == "" || !strings.HasPrefix(strings.ToLower(filepath.Base(r.Executable)), "nexterm") {
		return nil, fmt.Errorf("%w: %w for %s; configure a standalone offline helper", durable.ErrUnavailable, ErrHelperNotFound, target.ID())
	}
	return r.packagedSource(filepath.Join(filepath.Dir(r.Executable), name), inspect)
}

// packagedSource inspects a helper that belongs to this app's package.
func (r *Resolver) packagedSource(candidate string, inspect func(string) (UploadSource, error)) (*UploadSource, error) {
	source, err := inspect(candidate)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w: %s", durable.ErrUnavailable, ErrHelperNotFound, candidate)
		}
		return nil, fmt.Errorf("inspect target helper %s: %w", candidate, err)
	}
	if filepath.Clean(source.Path) != filepath.Clean(candidate) {
		return nil, fmt.Errorf("%w: inspected helper path %s does not match %s", ErrTrust, source.Path, candidate)
	}
	r.fillBundledRelease(&source)
	return &source, nil
}

// fillBundledRelease gives the helper shipped beside a release build of this app the app's release and commit when
// the helper carries none: release builds are trimmed of VCS data and stamp the version only through the linker,
// with the same values for the app and its helpers, so the helper reports them once it runs. Without them the
// local side could not be ordered against the host's helper, and an older app would replace a newer helper.
// Offline imports and dev builds keep what the file itself proves.
func (r *Resolver) fillBundledRelease(source *UploadSource) {
	if source.Version != "" || source.Commit != "" {
		return
	}
	release, commit := version.Version, version.Commit
	if r.appRelease != nil {
		release, commit = r.appRelease()
	}
	if !supervisor.IsReleaseBuild(supervisor.RuntimeMetadata{Version: release, Commit: commit}) {
		return
	}
	source.Version, source.Commit, source.appRelease = release, commit, true
}

func (r *Resolver) uploadSource(info targetInfo) (*UploadSource, bool, error) {
	source, err := r.uploadSourceForTarget(Target{GOOS: info.goos, GOARCH: info.goarch, GOARM: info.goarm, DataRoot: info.dataRoot, Identity: info.euid})
	return source, true, err
}

// retainedHelperReason says why a running helper of another build is kept instead of updated: it is a later
// release than the local one, or another build of the same release. Several NexTerm installations of different
// versions reach the same host; replacing by digest alone would downgrade the host's helper whenever an older one
// connects, and builds of one release would replace each other back and forth. Empty means it may be updated.
func retainedHelperReason(running, local supervisor.RuntimeMetadata) string {
	switch {
	case supervisor.ReleaseNewer(running, local):
		return msg.Sprintf("The persistent terminal component on the host is newer (%s, local %s); it stays in use and is not downgraded", running.Version, local.Version)
	case supervisor.SameRelease(running, local):
		return msg.Sprintf("The persistent terminal component on the host is the same version as this app (%s); it stays in use", running.Version)
	}
	return ""
}

func localHelperMetadata(source UploadSource) supervisor.RuntimeMetadata {
	return supervisor.RuntimeMetadata{
		Version: source.Version, Commit: source.Commit, Protocol: supervisor.ProtocolVersion, SHA256: strings.ToLower(source.Digest),
	}
}

func discoverFallbackLocations(ctx context.Context, host Host, target Target) []deploymentLocation {
	var command string
	if target.GOOS == "windows" {
		command = powerShellCommand("powershell.exe", "[Console]::Out.Write([IO.Path]::GetTempPath())")
	} else {
		command = "printf '%s\\n' \"${XDG_RUNTIME_DIR:-}\" \"${TMPDIR:-}\""
	}
	stdout, exitCode, err := host.Run(ctx, command, probeTimeout)
	if err != nil || exitCode != 0 {
		return nil
	}
	var roots []deploymentLocation
	add := func(dataRoot, baseDir string) {
		if dataRoot == "" || strings.ContainsRune(dataRoot, '\x00') {
			return
		}
		candidate := target
		candidate.DataRoot = strings.TrimRight(dataRoot, "/\\")
		if candidate.DataRoot == "" {
			return
		}
		paths, err := candidate.Paths()
		if err != nil {
			return
		}
		for _, existing := range roots {
			if existing.paths.Root == paths.Root {
				return
			}
		}
		roots = append(roots, deploymentLocation{target: candidate, paths: paths, temporary: true, base: baseDir})
	}
	if target.GOOS == "windows" {
		temporary := strings.TrimSpace(stdout)
		add(temporary, temporary)
		return roots
	}
	// The temp directory comes before XDG_RUNTIME_DIR: the XDG specification
	// binds the runtime directory to the login and has it removed when the
	// user fully logs out, which keeping files in use cannot prevent, while
	// the temp directory only ages out files nobody uses. The runtime
	// directory stays the last resort, for a temp directory that is noexec.
	lines := strings.Split(stdout, "\n")
	if target.GOOS == "darwin" {
		if len(lines) > 1 {
			temporary := strings.TrimSpace(lines[1])
			add(temporary, temporary)
		}
	} else {
		baseDir := "/tmp/nexterm-" + target.Identity
		add(baseDir, baseDir)
	}
	if len(lines) > 0 {
		xdg := strings.TrimSpace(lines[0])
		add(xdg, xdg)
	}
	return roots
}

// orderDeploymentLocations picks the locations to try. A primary location
// whose daemon state directory already exists wins outright, so the fallback
// locations are only discovered (one more remote command) when the primary
// has no state. Otherwise the primary comes first, followed by every
// temporary location that has state, so a helper running in any of them is
// found and kept; with none, by every usable temporary location. A new
// helper goes to the stable primary whenever it is usable, out of reach of
// temp cleaners. A temporary location that is unsafe or cannot be inspected
// (another account squatting /tmp/nexterm-<uid>) is skipped with a progress
// note and returned in skipped, so it never blocks the others.
func (r *Resolver) orderDeploymentLocations(ctx context.Context, host Host, primary deploymentLocation, fallbacks func() []deploymentLocation) (_ []deploymentLocation, skipped error, _ error) {
	exists, err := host.Exists(ctx, primary.paths.StateDir)
	if err != nil {
		return nil, nil, helperUnavailable("inspect existing daemon state "+primary.paths.StateDir, err)
	}
	if exists {
		return []deploymentLocation{primary}, nil, nil
	}
	var candidates []deploymentLocation
	if fallbacks != nil {
		candidates = fallbacks()
	}
	var usable, withState []deploymentLocation
	var skips []error
	skip := func(location deploymentLocation, err error) {
		err = unsafeTemporaryError(err)
		skips = append(skips, err)
		r.reportProgress(ctx, HelperProgress{Step: 3, Stage: "fallback_skipped", Path: location.paths.Root, Cause: err.Error()})
	}
	for _, location := range candidates {
		if ctx.Err() != nil {
			return nil, nil, context.Cause(ctx)
		}
		if err := validateNexTermPaths(ctx, host, location); err != nil {
			skip(location, err)
			continue
		}
		exists, err := host.Exists(ctx, location.paths.StateDir)
		if err != nil {
			skip(location, helperUnavailable("inspect existing daemon state "+location.paths.StateDir, err))
			continue
		}
		if exists {
			if location.temporary {
				if err := validateFallbackBase(ctx, host, location); err != nil {
					skip(location, err)
					continue
				}
			}
			withState = append(withState, location)
		}
		usable = append(usable, location)
	}
	if len(withState) > 0 {
		usable = withState
	}
	return append([]deploymentLocation{primary}, usable...), errors.Join(skips...), nil
}

func lookupPathBinaries(ctx context.Context, host Host, target Target) []string {
	cache := cycleCacheFrom(ctx)
	if binaries, ok := cache.pathBinaries(target.GOOS); ok {
		return binaries
	}
	binaries := runLookupPathBinaries(ctx, host, target)
	cache.storePathBinaries(target.GOOS, binaries)
	return binaries
}

func runLookupPathBinaries(ctx context.Context, host Host, target Target) []string {
	command := "command -v nexterm-helper 2>/dev/null; true"
	if target.GOOS == "windows" {
		command = powerShellCommand("powershell.exe", "$command=Get-Command nexterm-helper.exe -ErrorAction SilentlyContinue; if ($command) { [Console]::Out.Write($command.Source) }")
	}
	stdout, _, err := host.Run(ctx, command, probeTimeout)
	if err != nil {
		return nil
	}
	return nonEmptyLines(stdout)
}

func (r *Resolver) findRunningDaemon(ctx context.Context, host Host, location deploymentLocation, source *UploadSource) (*daemonConnection, error) {
	if location.temporary {
		baseExists, err := host.Exists(ctx, location.base)
		if err != nil {
			return nil, unsafeTemporaryError(err)
		}
		stateExists, err := host.Exists(ctx, location.paths.StateDir)
		if err != nil {
			return nil, unsafeTemporaryError(err)
		}
		if baseExists || stateExists {
			if err := r.validateDeploymentLocation(ctx, host, location); err != nil {
				return nil, err
			}
		}
	}
	binaries := make([]string, 0, 2)
	process, err := inspectHelperProcess(ctx, host, location.target, location.paths.StateDir)
	processRuns := err == nil
	if err == nil {
		binaries = append(binaries, process.binary)
	} else if !errors.Is(err, errHelperProcessNotFound) {
		return nil, fmt.Errorf("%w: %w", errRunningProcessEvidence, err)
	}
	connection, bridged, err := r.probeRunningBinaries(ctx, host, location, source, binaries)
	if err == nil || !processRuns || !bridged || daemonRefusal(err) {
		// No binary could even run a bridge (the executable was deleted, or
		// speaks another protocol): installing one may reach the helper
		// through its socket again, so the install path goes on.
		return connection, err
	}
	// A helper process of this state directory runs but no bridge reached
	// it: its socket was deleted (a temp cleaner), or it is still starting.
	// Starting another helper beside it would report its persistent
	// terminals as gone, so it is waited for and otherwise reported as
	// unreachable.
	connection, gone, err := r.awaitUnreachableDaemon(ctx, host, location, source, process, err)
	if gone {
		return nil, err
	}
	return connection, err
}

// remoteUnreachableWait is how long the client waits for a running helper
// that answers on no endpoint (one that is still starting) before it reports
// it unreachable.
var remoteUnreachableWait = 5 * time.Second

// awaitUnreachableDaemon waits for a live helper process that no bridge
// reached. It returns its connection when it starts answering, gone with
// probeErr when it exits, and otherwise an UnreachableHelperError. extra
// names binaries to try beside the process's own, PATH and cached ones.
func (r *Resolver) awaitUnreachableDaemon(ctx context.Context, host Host, location deploymentLocation, source *UploadSource, process helperProcess, probeErr error, extra ...string) (*daemonConnection, bool, error) {
	deadline := time.Now().Add(remoteUnreachableWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, false, context.Cause(ctx)
		case <-time.After(250 * time.Millisecond):
		}
		current, err := inspectHelperProcess(ctx, host, location.target, location.paths.StateDir)
		if errors.Is(err, errHelperProcessNotFound) {
			// It exited: nothing is stranded, a new helper may start.
			return nil, true, probeErr
		}
		if err != nil {
			return nil, false, fmt.Errorf("%w: %w", errRunningProcessEvidence, err)
		}
		cycleCacheFrom(ctx).forgetProbe(current.binary)
		connection, _, err := r.probeRunningBinaries(ctx, host, location, source, append([]string{current.binary}, extra...))
		if err == nil || daemonRefusal(err) {
			return connection, false, err
		}
		probeErr, process = err, current
	}
	unreachable := &UnreachableHelperError{PID: process.pid, StateDir: location.paths.StateDir, Temporary: location.temporary, Cause: probeErr}
	// The evidence for ending it is best-effort: without it the component
	// is still reported, just not offered for ending.
	if evidence, err := inspectUnreachableHelper(ctx, host, location.target, location.paths.StateDir); err == nil && evidence.pid == process.pid {
		unreachable.evidence = &evidence
		unreachable.Sessions, unreachable.SessionsKnown = evidence.sessions, evidence.sessionsKnown
	}
	return nil, false, unreachable
}

// probeRunningBinaries connects to the helper of location through the first
// of binaries, PATH and the cached helper that reaches it. bridged reports
// that some binary ran a bridge which then failed to reach a helper.
func (r *Resolver) probeRunningBinaries(ctx context.Context, host Host, location deploymentLocation, source *UploadSource, binaries []string) (connection *daemonConnection, bridged bool, err error) {
	running := len(binaries) > 0
	binaries = append(binaries, lookupPathBinaries(ctx, host, location.target)...)
	if source != nil && source.ValidateForTarget(location.target) == nil {
		if cached, err := location.paths.Helper(source.Digest); err == nil {
			exists, existsErr := host.Exists(ctx, cached)
			if existsErr != nil {
				return nil, false, helperUnavailable("inspect cached helper", existsErr)
			}
			if exists {
				binaries = append(binaries, cached)
			}
		}
	}
	seen := make(map[string]bool)
	var lastErr error
	reject := func(binary string, cause error) {
		lastErr = cause
		if running && ctx.Err() == nil {
			logRejectedHelper(ctx, location, binary, cause)
		}
	}
	for _, binary := range binaries {
		if seen[binary] {
			continue
		}
		seen[binary] = true
		r.reportProgress(ctx, HelperProgress{Step: 2, Stage: "probe", Path: binary})
		if err := probeTargetBinary(ctx, host, location.target, binary); err != nil {
			reject(binary, err)
			continue
		}
		if source != nil && strings.Contains(binary, strings.ToLower(source.Digest)) {
			if err := verifyTargetBinary(ctx, host, location.target, binary, source.Digest); err != nil {
				reject(binary, err)
				continue
			}
		}
		daemon := newTargetDaemon(host, location, binary)
		err = r.probeDaemon(ctx, daemon)
		if err != nil {
			if daemonRefusal(err) {
				return nil, true, fmt.Errorf("%w: running supervisor daemon is incompatible or owns different state; refusing to replace it: %w", durable.ErrUnavailable, err)
			}
			reject(binary, err)
			bridged = true
			continue
		}
		metadata, known, err := r.remoteClient(daemon).RuntimeMetadata(ctx)
		if err != nil {
			return nil, true, helperUnavailable("read running helper metadata", err)
		}
		daemon.RunningMetadata, daemon.MetadataKnown = metadata, known
		return &daemonConnection{daemon: daemon, metadata: metadata, known: known, running: true}, true, nil
	}
	return nil, bridged, lastErr
}

// logRejectedHelper records, once per cause and ensure cycle, why a binary did not reach the helper that runs on the
// host. The directories are left out, because they can name the account.
func logRejectedHelper(ctx context.Context, location deploymentLocation, binary string, cause error) {
	name := remoteTargetBase(location.target, binary)
	reason := strings.ReplaceAll(cause.Error(), binary, name)
	reason = strings.ReplaceAll(reason, location.target.DataRoot, "<data root>")
	if !cycleCacheFrom(ctx).firstReport(binary + "\x00" + reason) {
		return
	}
	slog.Warn("a running persistent terminal component was not reachable through this binary",
		"binary", name, "error", reason)
}

func newTargetDaemon(host Host, location deploymentLocation, binary string) *Daemon {
	digest, _ := supervisor.StateDigest(location.paths.StateDir, location.target.Identity)
	return &Daemon{host: host, Binary: binary, StateDir: location.paths.StateDir, Digest: digest, Target: location.target, Temporary: location.temporary}
}

func (r *Resolver) remoteClient(daemon *Daemon) remoteDaemonClient {
	if r.clientFor != nil {
		return r.clientFor(daemon)
	}
	return daemon.Client()
}

func (r *Resolver) probeDaemon(ctx context.Context, daemon *Daemon) error {
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, err := r.remoteClient(daemon).List(probeCtx)
	return err
}

func daemonRefusal(err error) bool {
	return errors.Is(err, supervisor.ErrProtocol) || errors.Is(err, supervisor.ErrVersionMismatch) || errors.Is(err, supervisor.ErrStateMismatch)
}

func (r *Resolver) connectOrStartDaemon(ctx context.Context, host Host, location deploymentLocation, binary string, expected *supervisor.RuntimeMetadata) (*daemonConnection, error) {
	if err := r.validateDeploymentLocation(ctx, host, location); err != nil {
		return nil, err
	}
	daemon := newTargetDaemon(host, location, binary)
	if err := r.probeDaemon(ctx, daemon); err == nil {
		metadata, known, err := r.remoteClient(daemon).RuntimeMetadata(ctx)
		if err != nil {
			return nil, helperUnavailable("read running helper metadata", err)
		}
		if err := verifyExpectedMetadata(metadata, known, expected); err != nil {
			return nil, err
		}
		daemon.RunningMetadata, daemon.MetadataKnown = metadata, known
		return &daemonConnection{daemon: daemon, metadata: metadata, known: known, running: true}, nil
	} else if daemonRefusal(err) {
		return nil, fmt.Errorf("%w: running supervisor daemon is incompatible or owns different state; refusing to replace it: %w", durable.ErrUnavailable, err)
	} else if process, inspectErr := inspectHelperProcess(ctx, host, location.target, location.paths.StateDir); inspectErr == nil {
		// A helper of this state directory runs but did not answer: never
		// start a second one beside it.
		connection, gone, awaitErr := r.awaitUnreachableDaemon(ctx, host, location, nil, process, err, binary)
		if !gone {
			if awaitErr != nil {
				return nil, awaitErr
			}
			if err := verifyExpectedMetadata(connection.metadata, connection.known, expected); err != nil {
				return nil, err
			}
			return connection, nil
		}
	} else if !errors.Is(inspectErr, errHelperProcessNotFound) {
		return nil, fmt.Errorf("%w: %w", errRunningProcessEvidence, inspectErr)
	}
	if err := ensureRemoteDirectory(ctx, host, location.target, location.paths.StateDir, true); err != nil {
		return nil, err
	}
	r.reportProgress(ctx, HelperProgress{Step: 5, Stage: "start", Path: binary})
	if err := spawnTargetDaemon(ctx, host, location.target, binary, location.paths.StateDir); err != nil {
		return nil, err
	}
	timeout := r.StartTimeout
	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	startCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastErr error
	for {
		if err := r.probeDaemon(startCtx, daemon); err == nil {
			metadata, known, metadataErr := r.remoteClient(daemon).RuntimeMetadata(startCtx)
			if metadataErr != nil {
				lastErr = metadataErr
			} else if expectedErr := verifyExpectedMetadata(metadata, known, expected); expectedErr != nil {
				return nil, expectedErr
			} else {
				daemon.RunningMetadata, daemon.MetadataKnown = metadata, known
				return &daemonConnection{daemon: daemon, metadata: metadata, known: known}, nil
			}
		} else {
			if daemonRefusal(err) {
				return nil, fmt.Errorf("%w: spawned supervisor daemon cannot serve this client; refusing to replace it: %w", durable.ErrUnavailable, err)
			}
			lastErr = err
		}
		if startCtx.Err() != nil {
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			return nil, fmt.Errorf("%w: supervisor daemon did not become ready: %v", durable.ErrUnavailable, lastErr)
		}
		select {
		case <-startCtx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func verifyExpectedMetadata(metadata supervisor.RuntimeMetadata, known bool, expected *supervisor.RuntimeMetadata) error {
	if expected == nil {
		return nil
	}
	if !known {
		return fmt.Errorf("%w: started helper did not prove runtime metadata", ErrProtocol)
	}
	if metadata.Protocol != expected.Protocol || !strings.EqualFold(metadata.SHA256, expected.SHA256) ||
		expected.Version != "" && metadata.Version != expected.Version || expected.Commit != "" && metadata.Commit != expected.Commit {
		return fmt.Errorf("%w: started helper metadata does not match the staged binary", ErrProtocol)
	}
	return nil
}

func (r *Resolver) startOrConnect(ctx context.Context, host Host, binary, stateDir, digest string) (*Daemon, error) {
	daemon := &Daemon{host: host, Binary: binary, StateDir: stateDir, Digest: digest, Target: Target{GOOS: "linux", GOARCH: "amd64"}}
	if err := r.probeDaemon(ctx, daemon); err == nil {
		return daemon, nil
	} else if daemonRefusal(err) {
		return nil, fmt.Errorf("%w: running supervisor daemon cannot serve this client: %w", durable.ErrUnavailable, err)
	}
	if err := spawnDaemon(ctx, host, binary, stateDir); err != nil {
		return nil, err
	}
	timeout := r.StartTimeout
	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if err := r.probeDaemon(ctx, daemon); err == nil {
			return daemon, nil
		} else if daemonRefusal(err) {
			return nil, fmt.Errorf("%w: spawned supervisor daemon cannot serve this client: %w", durable.ErrUnavailable, err)
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, fmt.Errorf("%w: supervisor daemon did not become ready: %v", durable.ErrUnavailable, lastErr)
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func spawnTargetDaemon(ctx context.Context, host Host, target Target, binary, stateDir string) error {
	command, err := target.LaunchCommand(binary, stateDir)
	if err != nil {
		return err
	}
	if _, exitCode, err := host.Run(ctx, command, probeTimeout); err != nil {
		return helperUnavailable("spawn supervisor daemon", err)
	} else if exitCode != 0 {
		return fmt.Errorf("%w: prepare supervisor daemon exited with %d", durable.ErrUnavailable, exitCode)
	}
	return nil
}

func spawnDaemon(ctx context.Context, host Host, binary, stateDir string) error {
	command := "mkdir -p -- " + quoteShell(stateDir) + " && chmod 700 " + quoteShell(stateDir) +
		" && { setsid " + quoteShell(binary) + " " + supervisor.HelperCommand + " --state-dir " + quoteShell(stateDir) +
		" >>" + quoteShell(stateDir+"/helper.log") + " 2>&1 </dev/null & }"
	if _, exitCode, err := host.Run(ctx, command, probeTimeout); err != nil {
		return helperUnavailable("spawn supervisor daemon", err)
	} else if exitCode != 0 {
		return fmt.Errorf("%w: prepare supervisor daemon exited with %d", durable.ErrUnavailable, exitCode)
	}
	return nil
}

func verifyTargetBinary(ctx context.Context, host Host, target Target, binary, expectedDigest string) error {
	actualDigest, err := host.ChecksumSHA256(ctx, binary)
	if err != nil {
		return helperUnavailable("digest cached helper "+binary, err)
	}
	if !strings.EqualFold(actualDigest, expectedDigest) {
		return fmt.Errorf("%w: cached helper %s", ErrDigestMismatch, binary)
	}
	return probeTargetBinary(ctx, host, target, binary)
}

func verifyRemoteBinary(ctx context.Context, host Host, binary, expectedDigest string) error {
	return verifyTargetBinary(ctx, host, Target{GOOS: "linux", GOARCH: "amd64"}, binary, expectedDigest)
}

func probeTargetBinary(ctx context.Context, host Host, target Target, binary string) error {
	cache := cycleCacheFrom(ctx)
	if err, ok := cache.probeResult(binary); ok {
		return err
	}
	err := runProbeTargetBinary(ctx, host, target, binary)
	if ctx.Err() == nil {
		cache.storeProbe(binary, err)
	}
	return err
}

func runProbeTargetBinary(ctx context.Context, host Host, target Target, binary string) error {
	command, err := target.probeCommand(binary)
	if err != nil {
		return err
	}
	stdout, exitCode, err := host.Run(ctx, command, probeTimeout)
	if err != nil {
		return helperUnavailable("execute helper probe "+binary, err)
	}
	if exitCode != 0 {
		return transferError(TransferStageProbe, binary, remoteCommandFailure(exitCode, "", stdout))
	}
	if actual := strings.TrimSpace(stdout); actual != strconv.Itoa(supervisor.ProtocolVersion) {
		return fmt.Errorf("%w: helper probe %s reported protocol %q, want %d", ErrProtocol, binary, actual, supervisor.ProtocolVersion)
	}
	return nil
}

func probeBinary(ctx context.Context, host Host, binary string) error {
	return probeTargetBinary(ctx, host, Target{GOOS: "linux", GOARCH: "amd64"}, binary)
}

func cachedTargetBinary(ctx context.Context, host Host, target Target, binary, digest string) (bool, error) {
	exists, err := host.Exists(ctx, binary)
	if err != nil {
		return false, helperUnavailable("check cached helper "+binary, err)
	}
	if !exists {
		return false, nil
	}
	if err := verifyTargetBinary(ctx, host, target, binary, digest); err != nil {
		return true, err
	}
	return true, nil
}

func (r *Resolver) installTargetHelper(ctx context.Context, host Host, location deploymentLocation, source UploadSource) (string, error) {
	if err := r.validateDeploymentLocation(ctx, host, location); err != nil {
		return "", err
	}
	if err := ensureTargetDirectories(ctx, host, location.target, location.paths); err != nil {
		return "", err
	}
	uploadCtx, cancel := context.WithTimeout(ctx, r.uploadTimeout())
	defer cancel()
	r.reportProgress(uploadCtx, HelperProgress{Step: 3, Stage: "cache", Path: location.paths.BinDir})
	binary, err := StageUploadLimited(uploadCtx, host, location.target, source, true, r.Progress, r.UploadBytesPerSecond)
	cycleCacheFrom(ctx).forgetProbe(binary)
	if err != nil {
		return binary, helperUnavailable("install target helper", err)
	}
	return binary, nil
}

func (r *Resolver) uploadTimeout() time.Duration {
	if r.UploadTimeout > 0 {
		return r.UploadTimeout
	}
	return defaultUploadTimeout
}

func (r *Resolver) updateRunningDaemon(ctx context.Context, host Host, location deploymentLocation, source *UploadSource, current daemonConnection, options EnsureOptions) (result *Daemon, retErr error) {
	local := localHelperMetadata(*source)
	// The started helper must prove the staged content; a release the bundled helper only inherited from the app
	// is not required of it, so a differently stamped helper cannot fail the switch after the old one stopped.
	expected := local
	if source.appRelease {
		expected.Version, expected.Commit = "", ""
	}
	current.daemon.Update.Local = local
	current.daemon.Update.Running = current.metadata
	if !current.known {
		current.daemon.Update.Deferred = true
		current.daemon.Update.DeferReason = DeferUnverifiable
		current.daemon.Update.Reason = "running helper version is not provable; compatible daemon retained"
		return current.daemon, nil
	}
	deferUpdate := func(kind HelperDeferReason, reason string) (*Daemon, error) {
		current.daemon.Update.Deferred = true
		current.daemon.Update.DeferReason = kind
		current.daemon.Update.Reason = reason
		r.reportProgress(ctx, HelperProgress{Step: 5, Stage: "deferred", Cause: reason, Path: current.daemon.StateDir})
		return current.daemon, nil
	}
	// A busy helper cannot be replaced yet, so nothing is uploaded that the caller would wait for in vain. The
	// checks after the upload stay: terminals may start while it runs.
	check, err := r.updateIdleAllowed(ctx, current.daemon, options)
	if err != nil {
		return nil, err
	}
	if !check.allowed {
		current.daemon.Update.WaitingForIdle = true
		return deferUpdate(check.deferReason, check.reason)
	}
	r.reportProgress(ctx, HelperProgress{Step: 4, Stage: "install_update", Path: location.paths.BinDir})
	candidate, err := r.installTargetHelper(ctx, host, location, *source)
	if err != nil {
		return nil, err
	}
	lock := remoteTargetJoin(location.target, location.paths.Root, ".helper-update")
	locked, err := acquireUpdateLock(ctx, host, location.target, lock)
	if err != nil {
		return nil, err
	}
	if !locked {
		current.daemon.Update.Deferred = true
		current.daemon.Update.DeferReason = DeferLocked
		current.daemon.Update.Reason = "another helper update is in progress"
		return current.daemon, nil
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		if err := host.Delete(cleanupCtx, lock, true); err != nil && !errors.Is(err, fs.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("%w: remove helper update lock %s: %v", durable.ErrUnavailable, lock, err))
		}
	}()

	if err := r.recheckUpdateDaemon(ctx, current.daemon, current.metadata); err != nil {
		return nil, err
	}
	check, err = r.updateIdleAllowed(ctx, current.daemon, options)
	if err != nil {
		return nil, err
	}
	if !check.allowed {
		current.daemon.Update.WaitingForIdle = true
		return deferUpdate(check.deferReason, check.reason)
	}
	process, err := inspectHelperProcess(ctx, host, location.target, location.paths.StateDir)
	if err != nil {
		return deferUpdate(DeferUnverifiable, "actual running helper process and rollback path are not provable: "+err.Error())
	}
	oldDigest, err := host.ChecksumSHA256(ctx, process.binary)
	if err != nil || !strings.EqualFold(oldDigest, current.metadata.SHA256) {
		if err == nil {
			err = fmt.Errorf("actual executable digest %s does not match running metadata %s", oldDigest, current.metadata.SHA256)
		}
		return deferUpdate(DeferUnverifiable, "actual running executable is not preserved and verifiable: "+err.Error())
	}
	if err := r.recheckUpdateDaemon(ctx, current.daemon, current.metadata); err != nil {
		return nil, err
	}
	check, err = r.updateIdleAllowed(ctx, current.daemon, options)
	if err != nil {
		return nil, err
	}
	if !check.allowed {
		current.daemon.Update.WaitingForIdle = true
		return deferUpdate(check.deferReason, check.reason)
	}
	current.daemon.Update.Interrupted = check.interrupting
	r.reportProgress(ctx, HelperProgress{Step: 5, Stage: "switch", Path: candidate})
	if err := stopHelperProcess(ctx, host, location.target, process); err != nil {
		return nil, err
	}
	if err := r.waitDaemonStopped(ctx, current.daemon); err != nil {
		return nil, err
	}
	updated, updateErr := r.connectOrStartDaemon(ctx, host, location, candidate, &expected)
	if updateErr == nil {
		updated.daemon.Update = current.daemon.Update
		updated.daemon.Update.Updated = true
		updated.daemon.Update.Local = local
		updated.daemon.Update.Running = current.metadata
		r.reportProgress(ctx, HelperProgress{Step: 6, Stage: "updated", Path: candidate})
		return updated.daemon, nil
	}

	r.reportProgress(ctx, HelperProgress{Step: 6, Stage: "rollback", Cause: updateErr.Error(), Path: process.binary})
	rollbackTimeout := r.StartTimeout
	if rollbackTimeout <= 0 {
		rollbackTimeout = defaultStartTimeout
	}
	rollbackCtx, cancel := context.WithTimeout(context.Background(), rollbackTimeout)
	defer cancel()
	rollbackErr := r.rollbackDaemon(rollbackCtx, host, location, candidate, process.binary, local, current.metadata)
	if rollbackErr != nil {
		return nil, errors.Join(fmt.Errorf("helper update failed: %w", updateErr), fmt.Errorf("helper rollback failed; interrupted shells were not revived: %w", rollbackErr))
	}
	current.daemon.Update.RolledBack = true
	return current.daemon, fmt.Errorf("helper update failed and previous daemon was restored without reviving interrupted shells: %w", updateErr)
}

func (r *Resolver) recheckUpdateDaemon(ctx context.Context, daemon *Daemon, expected supervisor.RuntimeMetadata) error {
	if err := r.probeDaemon(ctx, daemon); err != nil {
		return helperUnavailable("recheck daemon before helper switch", err)
	}
	metadata, known, err := r.remoteClient(daemon).RuntimeMetadata(ctx)
	if err != nil {
		return helperUnavailable("recheck running metadata before helper switch", err)
	}
	if err := verifyExpectedMetadata(metadata, known, &expected); err != nil {
		return err
	}
	return nil
}

// idleCheck is the outcome of updateIdleAllowed. interrupting is set when the switch goes ahead over running
// processes the user agreed to end; deferReason and reason say why it may not go ahead.
type idleCheck struct {
	allowed      bool
	interrupting bool
	deferReason  HelperDeferReason
	reason       string
}

// updateIdleAllowed reads the helper's daemon-wide activity, records it on daemon, and says whether the switch
// may go ahead: when nothing runs, or when the user agreed to interrupt and no more processes run than they agreed
// to end.
func (r *Resolver) updateIdleAllowed(ctx context.Context, daemon *Daemon, options EnsureOptions) (idleCheck, error) {
	activity, err := r.remoteClient(daemon).Activity(ctx)
	if err != nil {
		return idleCheck{}, helperUnavailable("check daemon-wide activity", err)
	}
	daemon.Activity, daemon.ActivityKnown = activity, true
	if !activity.Active() {
		return idleCheck{allowed: true}, nil
	}
	if !options.InterruptActive {
		return idleCheck{deferReason: DeferBusy, reason: "active PTY/exec processes; update deferred until idle"}, nil
	}
	// The user agrees to a number of sessions (PTY terminals); exec processes are not counted.
	if options.AgreedActive >= 0 && activity.PTY > options.AgreedActive {
		return idleCheck{
			deferReason: DeferBusyOverAgreed,
			reason:      fmt.Sprintf("%d sessions run, more than the %d agreed to end; update deferred", activity.PTY, options.AgreedActive),
		}, nil
	}
	return idleCheck{allowed: true, interrupting: true}, nil
}

// updateLockMaxAge bounds how long an update may hold the host's update lock. An update finishes well within one
// ensure budget; a lock older than this was left by an update whose connection or app went away, and is taken over.
const updateLockMaxAge = 2 * defaultEnsureTimeout

// acquireUpdateLock takes the host's helper update lock directory. It reports false while another update holds a
// lock younger than updateLockMaxAge. An older lock is abandoned: it is removed, judged by the host's own clock, and
// taken once more. A failed age check leaves the lock in place as if it were fresh.
func acquireUpdateLock(ctx context.Context, host Host, target Target, lock string) (bool, error) {
	err := host.Mkdir(ctx, lock)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return false, helperUnavailable("lock helper update", err)
	}
	if !removeAbandonedUpdateLock(ctx, host, target, lock) {
		return false, nil
	}
	err = host.Mkdir(ctx, lock)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	return false, helperUnavailable("lock helper update", err)
}

// removeAbandonedUpdateLock removes lock when it is an empty directory older than updateLockMaxAge and reports
// whether it did.
func removeAbandonedUpdateLock(ctx context.Context, host Host, target Target, lock string) bool {
	minutes := int(updateLockMaxAge / time.Minute)
	command := "find " + quoteShell(lock) + " -maxdepth 0 -type d -mmin +" + strconv.Itoa(minutes) +
		" -exec rmdir {} \\; -exec echo removed \\;"
	if target.GOOS == "windows" {
		command = powerShellCommand("powershell.exe", "$p = "+quotePowerShell(lock)+"; $i = Get-Item -LiteralPath $p -Force -ErrorAction Stop; "+
			"if ($i.PSIsContainer -and $i.LastWriteTimeUtc -lt [DateTime]::UtcNow.AddMinutes(-"+strconv.Itoa(minutes)+")) "+
			"{ Remove-Item -LiteralPath $p -ErrorAction Stop; 'removed' }")
	}
	output, code, err := host.Run(ctx, command, probeTimeout)
	return err == nil && code == 0 && strings.TrimSpace(output) == "removed"
}

func (r *Resolver) waitDaemonStopped(ctx context.Context, daemon *Daemon) error {
	timeout := r.StartTimeout
	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastErr error
	for {
		err := r.probeDaemon(waitCtx, daemon)
		if err == nil {
			lastErr = errors.New("daemon is still serving")
		} else {
			if daemonRefusal(err) {
				return helperUnavailable("unexpected daemon appeared during switch", err)
			}
			_, processErr := inspectHelperProcess(waitCtx, daemon.host, daemon.Target, daemon.StateDir)
			if errors.Is(processErr, errHelperProcessNotFound) {
				return nil
			}
			if processErr == nil {
				lastErr = errors.New("actual helper process is still running")
			} else {
				lastErr = processErr
			}
		}
		if waitCtx.Err() != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return fmt.Errorf("%w: old helper did not stop before switch: %v", durable.ErrUnavailable, lastErr)
		}
		select {
		case <-waitCtx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (r *Resolver) rollbackDaemon(ctx context.Context, host Host, location deploymentLocation, newBinary, oldBinary string, newMetadata, oldMetadata supervisor.RuntimeMetadata) error {
	newDaemon := newTargetDaemon(host, location, newBinary)
	process, processErr := inspectHelperProcess(ctx, host, location.target, location.paths.StateDir)
	if processErr == nil && process.binary == newBinary {
		digest, err := host.ChecksumSHA256(ctx, process.binary)
		if err != nil {
			return fmt.Errorf("digest actual executable during rollback: %w", err)
		}
		if !strings.EqualFold(digest, newMetadata.SHA256) {
			return fmt.Errorf("refusing to stop an unverified executable during rollback: %w", ErrDigestMismatch)
		}
		if err := stopHelperProcess(ctx, host, location.target, process); err != nil {
			return err
		}
		if err := r.waitDaemonStopped(ctx, newDaemon); err != nil {
			return err
		}
	} else if processErr == nil && process.binary != oldBinary {
		return fmt.Errorf("running process path changed during rollback")
	} else if processErr != nil && !errors.Is(processErr, errHelperProcessNotFound) {
		return processErr
	} else if processErr != nil {
		if err := r.probeDaemon(ctx, newDaemon); err == nil {
			return fmt.Errorf("running daemon has no provable process identity during rollback: %w", processErr)
		} else if daemonRefusal(err) {
			return fmt.Errorf("incompatible running daemon preserved during rollback: %w", err)
		}
	}
	_, err := r.connectOrStartDaemon(ctx, host, location, oldBinary, &oldMetadata)
	return err
}

func inspectHelperProcess(ctx context.Context, host Host, target Target, stateDir string) (helperProcess, error) {
	pidPath := remoteTargetJoin(target, stateDir, "helper.pid")
	var command string
	if target.GOOS == "windows" {
		script := "$ErrorActionPreference='Stop'; if (-not (Test-Path -LiteralPath " + quotePowerShell(pidPath) + ")) { exit 73 }; " +
			"$pidValue=[int](Get-Content -LiteralPath " + quotePowerShell(pidPath) + " -Raw).Trim(); " +
			"$process=Get-CimInstance Win32_Process -Filter \"ProcessId=$pidValue\"; if (-not $process) { exit 73 }; " +
			"if (-not $process.CommandLine.Contains(" + quotePowerShell(supervisor.HelperCommand) + ") -or -not $process.CommandLine.Contains(" + quotePowerShell(stateDir) + ")) { exit 74 }; " +
			"if (-not $process.ExecutablePath) { exit 74 }; [Console]::Out.WriteLine($pidValue); [Console]::Out.Write($process.ExecutablePath)"
		command = powerShellCommand("powershell.exe", script)
	} else if target.GOOS == "darwin" {
		command = "pid=$(cat " + quoteShell(pidPath) + " 2>/dev/null) || exit 73; case \"$pid\" in ''|*[!0-9]*) exit 74;; esac; " +
			"cmdline=$(ps -p \"$pid\" -o command=) || exit 73; case \"$cmdline\" in *" + supervisor.HelperCommand + "*" + quoteShell(stateDir) + "*) ;; *) exit 74;; esac; " +
			"[ \"$(ps -p \"$pid\" -o uid= | tr -d ' ')\" = \"$(id -u)\" ] || exit 74; " +
			"exe=$(ps -p \"$pid\" -o comm=) || exit 74; printf '%s\\n%s\\n' \"$pid\" \"$exe\""
	} else {
		command = linuxHelperPIDScript(stateDir) + "case \"$pid\" in ''|*[!0-9]*) exit 74;; esac; " +
			"[ -d /proc/\"$pid\" ] || { printf 'missing\\n'; exit 73; }; [ \"$(stat -c %u /proc/\"$pid\")\" = \"$(id -u)\" ] || exit 74; cmdline=$(tr '\\0' ' ' < /proc/\"$pid\"/cmdline) || exit 74; case \"$cmdline\" in *" + supervisor.HelperCommand + "*" + quoteShell(stateDir) + "*) ;; *) exit 74;; esac; " +
			"exe=$(readlink /proc/\"$pid\"/exe) || exit 74; printf '%s\\n%s\\n' \"$pid\" \"$exe\""
	}
	stdout, exitCode, err := host.Run(ctx, command, probeTimeout)
	if err != nil {
		return helperProcess{}, helperUnavailable("inspect actual helper process", err)
	}
	lines := nonEmptyLines(stdout)
	if len(lines) == 1 && lines[0] == "missing" || exitCode == 73 {
		return helperProcess{}, fmt.Errorf("%w: %w", durable.ErrUnavailable, errHelperProcessNotFound)
	}
	if exitCode != 0 {
		return helperProcess{}, fmt.Errorf("%w: actual helper process inspection exited with %d", durable.ErrUnavailable, exitCode)
	}
	if len(lines) != 2 {
		return helperProcess{}, fmt.Errorf("%w: unexpected helper process evidence %q", durable.ErrUnavailable, stdout)
	}
	pid, err := strconv.Atoi(lines[0])
	if err != nil || pid <= 0 {
		return helperProcess{}, fmt.Errorf("%w: invalid helper pid", durable.ErrUnavailable)
	}
	binary := strings.TrimSpace(lines[1])
	if target.GOOS == "windows" && !windowsAbsolutePath(binary) || target.GOOS != "windows" && !path.IsAbs(binary) {
		return helperProcess{}, fmt.Errorf("%w: actual helper executable path is not absolute", durable.ErrUnavailable)
	}
	return helperProcess{pid: pid, binary: binary}, nil
}

func stopHelperProcess(ctx context.Context, host Host, target Target, process helperProcess) error {
	command := "kill -TERM " + strconv.Itoa(process.pid)
	if target.GOOS == "windows" {
		command = powerShellCommand("powershell.exe", "$ErrorActionPreference='Stop'; Stop-Process -Id "+strconv.Itoa(process.pid)+" -Force")
	}
	_, exitCode, err := host.Run(ctx, command, probeTimeout)
	if err != nil {
		return helperUnavailable("stop actual helper process", err)
	}
	if exitCode != 0 {
		return fmt.Errorf("%w: stop helper process %d exited with %d", durable.ErrUnavailable, process.pid, exitCode)
	}
	return nil
}

func ensureTargetDirectories(ctx context.Context, host Host, target Target, paths TargetPaths) error {
	if err := ensureRemoteDirectory(ctx, host, target, paths.Root, true); err != nil {
		return err
	}
	return ensureRemoteDirectory(ctx, host, target, paths.BinDir, true)
}

func ensureRemoteDirectory(ctx context.Context, host Host, target Target, directory string, private bool) error {
	// One command classifies the directory and all of its ancestors, instead of
	// one round trip per level while walking up to the first existing one.
	chain := directoryChain(target, directory)
	kinds, err := remoteDirectoryKinds(ctx, host, target, chain...)
	if err != nil {
		return err
	}
	var missing []string
	existing := -1
	for index, kind := range kinds {
		if kind != "missing" {
			existing = index
			break
		}
		missing = append(missing, chain[index])
	}
	if existing < 0 {
		return fmt.Errorf("%w: no existing ancestor for %s", durable.ErrUnavailable, directory)
	}
	current := chain[existing]
	switch kinds[existing] {
	case "directory":
		if len(missing) == 0 && private {
			if err := host.Chmod(ctx, current, 0o700); err != nil {
				return helperUnavailable("mark NexTerm directory private "+current, err)
			}
		}
	case "symlink":
		if len(missing) == 0 {
			return fmt.Errorf("%w: %s is a symbolic link", durable.ErrUnavailable, current)
		}
	default:
		return fmt.Errorf("%w: %s exists and is not a directory", durable.ErrUnavailable, current)
	}
	for index := len(missing) - 1; index >= 0; index-- {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		dir := missing[index]
		if err := host.Mkdir(ctx, dir); err != nil && !errors.Is(err, fs.ErrExist) {
			kind, inspectErr := remoteDirectoryKind(ctx, host, target, dir)
			if inspectErr != nil {
				return errors.Join(helperUnavailable("create remote directory "+dir, err), inspectErr)
			}
			if kind != "directory" {
				return helperUnavailable("create remote directory "+dir, err)
			}
		}
		// Each created level is verified before a child is created inside it.
		kind, err := remoteDirectoryKind(ctx, host, target, dir)
		if err != nil {
			return err
		}
		if kind == "missing" {
			if fallback, ok := host.(interface{ switchToFallback() bool }); ok && fallback.switchToFallback() {
				if err := host.Mkdir(ctx, dir); err != nil && !errors.Is(err, fs.ErrExist) {
					return helperUnavailable("create remote directory through exec "+dir, err)
				}
				kind, err = remoteDirectoryKind(ctx, host, target, dir)
				if err != nil {
					return err
				}
			}
		}
		if kind != "directory" {
			return fmt.Errorf("%w: created path %s is %s, not a private directory", durable.ErrUnavailable, dir, kind)
		}
		if private && dir == directory {
			if err := host.Chmod(ctx, dir, 0o700); err != nil {
				return helperUnavailable("mark NexTerm directory private "+dir, err)
			}
		}
	}
	return nil
}

// directoryChain lists directory followed by its ancestors up to the root.
func directoryChain(target Target, directory string) []string {
	chain := []string{directory}
	current := directory
	for len(chain) < 64 {
		parent := remoteTargetDir(target, current)
		if parent == current || parent == "" {
			break
		}
		chain = append(chain, parent)
		current = parent
	}
	return chain
}

func remoteDirectoryKind(ctx context.Context, host Host, target Target, directory string) (string, error) {
	kinds, err := remoteDirectoryKinds(ctx, host, target, directory)
	if err != nil {
		return "", err
	}
	return kinds[0], nil
}

// remoteDirectoryKinds classifies every path as symlink, directory, other or
// missing with a single remote command, returning one kind per input in order.
func remoteDirectoryKinds(ctx context.Context, host Host, target Target, directories ...string) ([]string, error) {
	if len(directories) == 0 {
		return nil, nil
	}
	var command string
	if target.GOOS == "windows" {
		quoted := make([]string, len(directories))
		for index, directory := range directories {
			quoted[index] = quotePowerShell(directory)
		}
		script := "$ErrorActionPreference='Stop'; foreach ($p in @(" + strings.Join(quoted, ",") + ")) { if (-not (Test-Path -LiteralPath $p)) { [Console]::Out.WriteLine('missing') } else { $item=Get-Item -LiteralPath $p -Force; if ($item.LinkType -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) { [Console]::Out.WriteLine('symlink') } elseif ($item.PSIsContainer) { [Console]::Out.WriteLine('directory') } else { [Console]::Out.WriteLine('other') } } }"
		command = powerShellCommand("powershell.exe", "# nexterm-directory-kind\n"+script)
	} else {
		quoted := make([]string, len(directories))
		for index, directory := range directories {
			quoted[index] = quoteShell(directory)
		}
		command = "# nexterm-directory-kind\nfor d in " + strings.Join(quoted, " ") + "; do if [ -L \"$d\" ]; then printf 'symlink\\n'; elif [ -d \"$d\" ]; then printf 'directory\\n'; elif [ -e \"$d\" ]; then printf 'other\\n'; else printf 'missing\\n'; fi; done"
	}
	label := strings.Join(directories, ", ")
	stdout, exitCode, err := host.Run(ctx, command, probeTimeout)
	if err != nil {
		return nil, helperUnavailable("inspect remote directory "+label, err)
	}
	if exitCode != 0 {
		return nil, fmt.Errorf("%w: inspect remote directory %s exited with %d", durable.ErrUnavailable, label, exitCode)
	}
	lines := nonEmptyLines(stdout)
	if len(lines) != len(directories) {
		return nil, fmt.Errorf("%w: unexpected directory response %q", ErrProtocol, stdout)
	}
	for _, kind := range lines {
		switch kind {
		case "directory", "missing", "symlink", "other":
		default:
			return nil, fmt.Errorf("%w: unexpected directory response %q", ErrProtocol, stdout)
		}
	}
	return lines, nil
}

var errUnsafeTemporaryRoot = errors.New("unsafe temporary helper root")

func unsafeTemporaryError(err error) error {
	if err == nil || errors.Is(err, errUnsafeTemporaryRoot) {
		return err
	}
	return fmt.Errorf("%w: %w: %w", durable.ErrUnavailable, errUnsafeTemporaryRoot, err)
}

func validateNexTermPaths(ctx context.Context, host Host, location deploymentLocation) error {
	if !location.temporary {
		return nil
	}
	directories := []string{location.paths.Root, location.paths.BinDir, location.paths.StateDir}
	kinds, err := remoteDirectoryKinds(ctx, host, location.target, directories...)
	if err != nil {
		return unsafeTemporaryError(err)
	}
	for index, kind := range kinds {
		if kind != "missing" && kind != "directory" {
			return fmt.Errorf("%w: %w: NexTerm private path %s is %s", durable.ErrUnavailable, errUnsafeTemporaryRoot, directories[index], kind)
		}
	}
	return nil
}

func (r *Resolver) validateDeploymentLocation(ctx context.Context, host Host, location deploymentLocation) error {
	if !location.temporary {
		return nil
	}
	r.reportProgress(ctx, HelperProgress{Step: 3, Stage: "fallback", Path: location.paths.Root, Cause: "using a verified private temporary helper root because the home directory cannot hold an executable helper; the running helper keeps its files in use so OS temporary-directory cleanup leaves them, and a new helper goes to the home directory once it is usable"})
	if err := validateFallbackBase(ctx, host, location); err != nil {
		return unsafeTemporaryError(err)
	}
	return validateNexTermPaths(ctx, host, location)
}

func validateFallbackBase(ctx context.Context, host Host, location deploymentLocation) error {
	if !location.temporary || location.base == "" {
		return fmt.Errorf("%w: temporary helper base is not configured", durable.ErrUnavailable)
	}
	if strings.HasPrefix(location.base, "/tmp/nexterm-") {
		if err := ensureRemoteDirectory(ctx, host, location.target, location.base, true); err != nil {
			return err
		}
	}
	var command string
	if location.target.GOOS == "windows" {
		script := "$ErrorActionPreference='Stop'; $item=Get-Item -LiteralPath " + quotePowerShell(location.base) + " -Force; if (-not $item.PSIsContainer -or $item.LinkType -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) { exit 74 }; " +
			"$owner=(Get-Acl -LiteralPath " + quotePowerShell(location.base) + ").Owner; $identity=[Security.Principal.WindowsIdentity]::GetCurrent(); " +
			"$sid=$identity.User.Translate([Security.Principal.NTAccount]).Value; if ($owner -ne $identity.Name -and $owner -ne $sid) { exit 74 }; [Console]::Out.Write('ok')"
		command = powerShellCommand("powershell.exe", script)
	} else {
		quoted := quoteShell(location.base)
		stat := "stat -c '%u %a' -- "
		if location.target.GOOS == "darwin" {
			stat = "stat -f '%u %Lp' -- "
		}
		command = "# nexterm-private-base\nif [ -L " + quoted + " ] || [ ! -d " + quoted + " ]; then exit 74; fi; " +
			"set -- $(" + stat + quoted + ") || exit 74; [ \"$1\" = \"$(id -u)\" ] && [ \"$2\" = 700 ] || exit 74; printf 'ok\\n'"
	}
	stdout, exitCode, err := host.Run(ctx, command, probeTimeout)
	if err != nil {
		return helperUnavailable("validate private temporary helper directory", err)
	}
	if exitCode != 0 || strings.TrimSpace(stdout) != "ok" {
		return fmt.Errorf("%w: %w: temporary helper base %s must be a non-symlink directory owned by the target user with private permissions", durable.ErrUnavailable, errUnsafeTemporaryRoot, location.base)
	}
	return nil
}

func deploymentPathUnavailable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, supervisor.ErrHelperUnreachable) || errors.Is(err, ErrTrust) || errors.Is(err, ErrDigestMismatch) || errors.Is(err, ErrProtocol) || errors.Is(err, supervisor.ErrProtocol) {
		return false
	}
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrNoExec) || errors.Is(err, errUnsafeTemporaryRoot) {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, fragment := range []string{"permission denied", "access denied", "operation not permitted", "read-only file system", "noexec", "not a directory"} {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}

func nonEmptyLines(output string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

func (h *clientHost) Delete(ctx context.Context, path string, directory bool) error {
	filesystem, err := h.filesystem(ctx)
	if err != nil {
		return err
	}
	return filesystem.Delete(ctx, path, directory)
}

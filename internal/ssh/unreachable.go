package ssh

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	transportssh "github.com/Hello-CTF/NexTerm/internal/transport/ssh"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

// UnreachableHelperError reports a helper process on the target that runs
// for the state directory but answers on no endpoint. Its persistent
// terminals still run, so they are not reported as gone and no second
// helper is started beside it.
type UnreachableHelperError struct {
	PID       int
	StateDir  string
	Temporary bool
	Cause     error
	// Sessions counts the persistent terminals the helper's registry records
	// as running; it is meaningful only when SessionsKnown is set.
	Sessions      int
	SessionsKnown bool

	evidence *unreachableEvidence
}

func (e *UnreachableHelperError) Error() string {
	return fmt.Sprintf("%v: %v: helper pid %d for %s: %v", durable.ErrUnavailable, supervisor.ErrHelperUnreachable, e.PID, e.StateDir, e.Cause)
}

func (e *UnreachableHelperError) Unwrap() []error {
	return []error{durable.ErrUnavailable, supervisor.ErrHelperUnreachable}
}

// UserMessage names the process and its state directory, so the user can
// find it on the host.
func (e *UnreachableHelperError) UserMessage() string {
	return msg.Sprintf("The persistent terminal component (pid %d, state %s) is running but cannot be reached. Its persistent terminals keep running, so no second component was started; reconnect later, or end it", e.PID, e.StateDir)
}

// ConsentToken names this process for EndUnreachableHelper: its pid, start
// time, state directory and the number of terminals the user agrees to end.
// It is empty when the process evidence could not be read, and then the
// component cannot be ended from the app.
func (e *UnreachableHelperError) ConsentToken() string {
	if e.evidence == nil {
		return ""
	}
	sessions := e.Sessions
	if !e.SessionsKnown {
		sessions = -1
	}
	data, _ := json.Marshal(unreachableConsent{PID: e.PID, Start: e.evidence.start, StateDir: e.StateDir, Sessions: sessions})
	return unreachableConsentPrefix + base64.RawURLEncoding.EncodeToString(data)
}

const unreachableConsentPrefix = "unreachable."

type unreachableConsent struct {
	PID      int    `json:"pid"`
	Start    string `json:"start"`
	StateDir string `json:"state_dir"`
	// Sessions is -1 when the user agreed to an unknown number.
	Sessions int `json:"sessions"`
}

func parseUnreachableConsent(token string) (unreachableConsent, bool) {
	encoded, ok := strings.CutPrefix(token, unreachableConsentPrefix)
	if !ok {
		return unreachableConsent{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return unreachableConsent{}, false
	}
	var consent unreachableConsent
	if err := json.Unmarshal(data, &consent); err != nil || consent.PID <= 0 || consent.Start == "" || consent.StateDir == "" || consent.Sessions < -1 {
		return unreachableConsent{}, false
	}
	return consent, true
}

// unreachableEvidence identifies a helper process: pid, start time (as the
// platform reports it) and the running terminals its registry records.
type unreachableEvidence struct {
	pid           int
	binary        string
	start         string
	sessions      int
	sessionsKnown bool
}

// linuxHelperPIDScript sets pid to the helper of stateDir: from helper.pid,
// or, when a cleaner deleted that file, from the process holding the flock
// of helper.lock (/proc/locks names it). Missing evidence prints "missing"
// and exits 73.
func linuxHelperPIDScript(stateDir string) string {
	pidPath := remoteTargetJoin(Target{GOOS: "linux"}, stateDir, "helper.pid")
	lockPath := remoteTargetJoin(Target{GOOS: "linux"}, stateDir, "helper.lock")
	return "pid=$(cat " + quoteShell(pidPath) + " 2>/dev/null); " +
		"if [ -z \"$pid\" ]; then ino=$(stat -c %i -- " + quoteShell(lockPath) + " 2>/dev/null) && " +
		"pid=$(awk -v ino=\"$ino\" '$2 == \"FLOCK\" { n = split($6, id, \":\"); if (id[n] == ino) { print $5; exit } }' /proc/locks 2>/dev/null); fi; " +
		"[ -n \"$pid\" ] || { printf 'missing\\n'; exit 73; }; "
}

// unreachableEvidenceScript prints pid, executable, start time, running
// terminal count and whether that count is complete for the helper of
// stateDir. It exits 73 when no helper process runs and 74 when the process
// is not this account's helper of stateDir.
func unreachableEvidenceScript(target Target, stateDir string) (string, error) {
	sessions := remoteTargetJoin(target, stateDir, "sessions")
	count := "n=0; known=1; for f in " + quoteShell(sessions) + "/*/session.json; do [ -e \"$f\" ] || continue; " +
		"if [ ! -r \"$f\" ]; then known=0; continue; fi; grep -q '\"running\":true' \"$f\" && n=$((n+1)); done; "
	switch target.GOOS {
	case "linux":
		return linuxHelperPIDScript(stateDir) + "case \"$pid\" in ''|*[!0-9]*) exit 74;; esac; " +
			"[ -d /proc/\"$pid\" ] || { printf 'missing\\n'; exit 73; }; [ \"$(stat -c %u /proc/\"$pid\")\" = \"$(id -u)\" ] || exit 74; " +
			"cmdline=$(tr '\\0' ' ' < /proc/\"$pid\"/cmdline) || exit 74; case \"$cmdline\" in *--bridge*) exit 74;; *" + supervisor.HelperCommand + "*" + quoteShell(stateDir) + "*) ;; *) exit 74;; esac; " +
			"exe=$(readlink /proc/\"$pid\"/exe) || exit 74; start=$(sed 's/^.*) //' /proc/\"$pid\"/stat | cut -d' ' -f20) || exit 74; [ -n \"$start\" ] || exit 74; " +
			count + "printf '%s\\n%s\\n%s\\n%s\\n%s\\n' \"$pid\" \"$exe\" \"$start\" \"$n\" \"$known\"", nil
	case "darwin":
		pidPath := remoteTargetJoin(target, stateDir, "helper.pid")
		return "pid=$(cat " + quoteShell(pidPath) + " 2>/dev/null) || { printf 'missing\\n'; exit 73; }; case \"$pid\" in ''|*[!0-9]*) exit 74;; esac; " +
			"cmdline=$(ps -p \"$pid\" -o command=) || { printf 'missing\\n'; exit 73; }; case \"$cmdline\" in *--bridge*) exit 74;; *" + supervisor.HelperCommand + "*" + quoteShell(stateDir) + "*) ;; *) exit 74;; esac; " +
			"[ \"$(ps -p \"$pid\" -o uid= | tr -d ' ')\" = \"$(id -u)\" ] || exit 74; exe=$(ps -p \"$pid\" -o comm=) || exit 74; " +
			"start=$(ps -p \"$pid\" -o lstart= | tr -s ' ') || exit 74; [ -n \"$start\" ] || exit 74; " +
			count + "printf '%s\\n%s\\n%s\\n%s\\n%s\\n' \"$pid\" \"$exe\" \"$start\" \"$n\" \"$known\"", nil
	}
	return "", fmt.Errorf("%w: ending an unreachable helper on %s", ErrUnsupportedTarget, target.GOOS)
}

// ErrUnsupportedTarget reports a helper operation the target platform does not offer.
var ErrUnsupportedTarget = errors.New("unsupported on this target")

func inspectUnreachableHelper(ctx context.Context, host Host, target Target, stateDir string) (unreachableEvidence, error) {
	command, err := unreachableEvidenceScript(target, stateDir)
	if err != nil {
		return unreachableEvidence{}, err
	}
	stdout, exitCode, err := host.Run(ctx, command, probeTimeout)
	if err != nil {
		return unreachableEvidence{}, helperUnavailable("inspect unreachable helper", err)
	}
	if exitCode == 73 {
		return unreachableEvidence{}, fmt.Errorf("%w: %w", durable.ErrUnavailable, errHelperProcessNotFound)
	}
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if exitCode != 0 || len(lines) != 5 {
		return unreachableEvidence{}, fmt.Errorf("%w: helper process evidence is not provable (exit %d)", durable.ErrUnavailable, exitCode)
	}
	pid, pidErr := strconv.Atoi(strings.TrimSpace(lines[0]))
	sessions, sessionsErr := strconv.Atoi(strings.TrimSpace(lines[3]))
	start := strings.TrimSpace(lines[2])
	if pidErr != nil || pid <= 0 || sessionsErr != nil || sessions < 0 || start == "" {
		return unreachableEvidence{}, fmt.Errorf("%w: unexpected helper process evidence %q", durable.ErrUnavailable, stdout)
	}
	return unreachableEvidence{pid: pid, binary: strings.TrimSpace(lines[1]), start: start, sessions: sessions, sessionsKnown: strings.TrimSpace(lines[4]) == "1"}, nil
}

// ErrUnreachableHelperChanged reports that the helper named by a consent no
// longer runs unreachable as the same process with no more terminals.
var ErrUnreachableHelperChanged = errors.New("the unreachable persistent terminal component changed since it was confirmed")

// unreachableStopGrace and unreachableKillWait bound how long a TERM and a
// KILL may take to end an unreachable helper.
var (
	unreachableStopGrace = 5 * time.Second
	unreachableKillWait  = 5 * time.Second
)

// EndUnreachableHelper ends the unreachable helper a consent token names,
// after the user agreed to end its running persistent terminals. It checks
// that the state directory is one of this account's helper locations, and
// before each signal that the same process (pid, start time, owner,
// arguments) still runs unreachable with no more terminals than agreed. It
// sends TERM, waits, checks again and sends KILL.
func (r *Resolver) EndUnreachableHelper(ctx context.Context, client *transportssh.Client, token string) error {
	consent, ok := parseUnreachableConsent(token)
	if !ok {
		return fmt.Errorf("%w: malformed consent to end an unreachable helper", durable.ErrInvalidInput)
	}
	host, err := r.host(ctx, client)
	if err != nil {
		return err
	}
	target, err := DiscoverTarget(ctx, host)
	if err != nil {
		return helperUnavailable("target discovery", err)
	}
	if host, err = r.withExecFallback(host, client, target); err != nil {
		return err
	}
	location, err := helperLocationFor(ctx, host, target, consent.StateDir)
	if err != nil {
		return err
	}
	verify := func() (unreachableEvidence, error) {
		evidence, err := inspectUnreachableHelper(ctx, host, target, consent.StateDir)
		if err != nil {
			return evidence, err
		}
		switch {
		case evidence.pid != consent.PID || evidence.start != consent.Start:
			return evidence, fmt.Errorf("%w: pid %d now runs the helper, the consent covered pid %d", ErrUnreachableHelperChanged, evidence.pid, consent.PID)
		case consent.Sessions >= 0 && (!evidence.sessionsKnown || evidence.sessions > consent.Sessions):
			return evidence, fmt.Errorf("%w: more persistent terminals run than the %d agreed to end", ErrUnreachableHelperChanged, consent.Sessions)
		}
		return evidence, nil
	}
	evidence, err := verify()
	if err != nil {
		return err
	}
	if connection, _, err := r.probeRunningBinaries(ctx, host, location, nil, []string{evidence.binary}); err == nil && connection != nil {
		return fmt.Errorf("%w: the component answers on its endpoint again", ErrUnreachableHelperChanged)
	}
	gone := func(limit time.Duration) (bool, error) {
		deadline := time.Now().Add(limit)
		for {
			current, err := inspectUnreachableHelper(ctx, host, target, consent.StateDir)
			if errors.Is(err, errHelperProcessNotFound) || err == nil && (current.pid != consent.PID || current.start != consent.Start) {
				return true, nil
			}
			if ctx.Err() != nil {
				return false, context.Cause(ctx)
			}
			if time.Now().After(deadline) {
				return false, nil
			}
			select {
			case <-ctx.Done():
				return false, context.Cause(ctx)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if err := signalRemoteProcess(ctx, host, consent.PID, "TERM"); err != nil {
		return err
	}
	if done, err := gone(unreachableStopGrace); done || err != nil {
		return err
	}
	if _, err := verify(); err != nil {
		if done, goneErr := gone(0); done {
			return goneErr
		}
		return err
	}
	if err := signalRemoteProcess(ctx, host, consent.PID, "KILL"); err != nil {
		return err
	}
	if done, err := gone(unreachableKillWait); done || err != nil {
		return err
	}
	return fmt.Errorf("%w: supervisor helper %d did not exit", durable.ErrUnavailable, consent.PID)
}

func signalRemoteProcess(ctx context.Context, host Host, pid int, signal string) error {
	_, exitCode, err := host.Run(ctx, "kill -"+signal+" "+strconv.Itoa(pid), probeTimeout)
	if err != nil {
		return helperUnavailable("signal unreachable helper", err)
	}
	if exitCode != 0 {
		return fmt.Errorf("%w: kill -%s %d exited with %d", durable.ErrUnavailable, signal, pid, exitCode)
	}
	return nil
}

// helperLocationFor returns the deployment location whose state directory is
// stateDir: the home location or one of the temporary ones. A consent can
// name no other directory.
func helperLocationFor(ctx context.Context, host Host, target Target, stateDir string) (deploymentLocation, error) {
	paths, err := target.Paths()
	if err != nil {
		return deploymentLocation{}, err
	}
	if paths.StateDir == stateDir {
		return deploymentLocation{target: target, paths: paths}, nil
	}
	for _, location := range discoverFallbackLocations(ctx, host, target) {
		if location.paths.StateDir == stateDir {
			return location, nil
		}
	}
	return deploymentLocation{}, fmt.Errorf("%w: %s is not a persistent terminal component directory of this account", durable.ErrInvalidInput, stateDir)
}

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// UnreachableHelperError is ErrHelperUnreachable with the helper process it
// names: a live helper of the state directory that answers on no endpoint.
// Its terminals still run, so they are never reported as gone; ending them
// needs StopUnreachableHelper with the user's consent.
type UnreachableHelperError struct {
	PID int
	// StartTime identifies the process beside its pid; zero when unknown.
	StartTime uint64
	// Sessions counts the persistent terminals the helper's registry records
	// as running; it is meaningful only when SessionsKnown is set.
	Sessions int
	// SessionsKnown is false when the registry could not be read whole, so
	// the count may be short.
	SessionsKnown bool
}

func (e *UnreachableHelperError) Error() string {
	if !e.SessionsKnown {
		return fmt.Sprintf("%v: helper pid %d, number of running persistent terminals unknown", ErrHelperUnreachable, e.PID)
	}
	return fmt.Sprintf("%v: helper pid %d, %d persistent terminals recorded as running", ErrHelperUnreachable, e.PID, e.Sessions)
}

func (e *UnreachableHelperError) Unwrap() error { return ErrHelperUnreachable }

// ConsentToken names exactly this helper process and the number of terminals
// the user agrees to end: "unreachable:pid:start:sessions", where sessions is
// -1 when the user agreed to an unknown number.
func (e *UnreachableHelperError) ConsentToken() string {
	sessions := e.Sessions
	if !e.SessionsKnown {
		sessions = -1
	}
	return fmt.Sprintf("unreachable:%d:%d:%d", e.PID, e.StartTime, sessions)
}

func parseUnreachableConsent(token string) (UnreachableHelperError, bool) {
	parts := strings.Split(token, ":")
	if len(parts) != 4 || parts[0] != "unreachable" {
		return UnreachableHelperError{}, false
	}
	pid, pidErr := strconv.Atoi(parts[1])
	start, startErr := strconv.ParseUint(parts[2], 10, 64)
	sessions, sessionsErr := strconv.Atoi(parts[3])
	if pidErr != nil || startErr != nil || sessionsErr != nil || pid <= 0 || sessions < -1 {
		return UnreachableHelperError{}, false
	}
	if sessions < 0 {
		return UnreachableHelperError{PID: pid, StartTime: start}, true
	}
	return UnreachableHelperError{PID: pid, StartTime: start, Sessions: sessions, SessionsKnown: true}, true
}

// unreachableHelper describes the helper process the pid file of stateDir
// names when it still runs as that directory's helper.
func unreachableHelper(stateDir string) (*UnreachableHelperError, bool) {
	pid, ok := liveHelperPID(stateDir)
	if !ok {
		return nil, false
	}
	sessions, known := recordedRunningSessions(stateDir)
	helper := &UnreachableHelperError{PID: pid, Sessions: sessions, SessionsKnown: known}
	if start, err := helperProcessStartTime(pid); err == nil {
		helper.StartTime = start
	}
	return helper, true
}

// recordedRunningSessions counts the registry entries of stateDir that are
// marked running. It only reads: a helper that runs keeps them current. known
// is false when the registry or any entry in it cannot be read, since the
// count may then be short; a registry not created yet holds none.
func recordedRunningSessions(stateDir string) (count int, known bool) {
	root := sessionsRoot(stateDir)
	dirents, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, true
	}
	if err != nil {
		return 0, false
	}
	known = true
	for _, dirent := range dirents {
		if !dirent.IsDir() {
			continue
		}
		entry, err := readEntry(root, dirent.Name())
		if err != nil {
			known = false
			continue
		}
		if entry.Running {
			count++
		}
	}
	return count, known
}

// sameUnreachableHelper reports whether the helper consent names still runs
// unreachable, as the same process, with no more terminals than agreed.
func sameUnreachableHelper(stateDir string, consent UnreachableHelperError) error {
	current, ok := unreachableHelper(stateDir)
	switch {
	case !ok:
		return fmt.Errorf("%w: helper pid %d no longer runs for this state directory", ErrHelperChanged, consent.PID)
	case current.PID != consent.PID || current.StartTime != consent.StartTime:
		return fmt.Errorf("%w: pid %d now runs the helper, consent covered pid %d", ErrHelperChanged, current.PID, consent.PID)
	case !consent.SessionsKnown:
		// The user agreed to end an unknown number of terminals.
		return nil
	case !current.SessionsKnown:
		return fmt.Errorf("%w: the number of running terminals can no longer be read, consent covered %d", ErrHelperChanged, consent.Sessions)
	case current.Sessions > consent.Sessions:
		return fmt.Errorf("%w: the helper now records %d running terminals, consent covered %d", ErrHelperChanged, current.Sessions, consent.Sessions)
	}
	return nil
}

// StopUnreachableHelper ends the unreachable helper the consent token names,
// and with it every terminal it runs: TERM, a bounded wait, then KILL, each
// signal sent only after the process is verified again (pid file, command
// line naming this state directory, start time). A helper that answers on an
// endpoint again, or changed, is refused with ErrHelperChanged. It returns
// once the state lock is released, so a new helper can start.
func StopUnreachableHelper(ctx context.Context, stateDir, token string) error {
	consent, ok := parseUnreachableConsent(token)
	if !ok {
		return fmt.Errorf("%w: malformed consent to end an unreachable helper", ErrInvalidInput)
	}
	absolute, err := absStateDir(stateDir)
	if err != nil {
		return err
	}
	if _, err := inspectHelperVersion(ctx, absolute, ProtocolVersion); err == nil || !errors.Is(err, errNoListener) {
		return fmt.Errorf("%w: the helper answers on its endpoint again", ErrHelperChanged)
	}
	logHelperRequest(absolute, "stop_unreachable_request", "pid", consent.PID, "sessions", consent.Sessions, "sessions_known", consent.SessionsKnown)
	verify := func() error { return sameUnreachableHelper(absolute, consent) }
	if err := verify(); err != nil {
		return err
	}
	// Held from just after the check, so a reused pid is never signalled
	// where the platform can pin the process.
	process, err := openUnreachableHelper(consent.PID)
	if err != nil {
		return fmt.Errorf("stop supervisor helper %d: %w", consent.PID, err)
	}
	defer process.close()
	if err := process.signal(false); err != nil {
		return fmt.Errorf("stop supervisor helper %d: %w", consent.PID, err)
	}
	gone := func(limit time.Duration) bool {
		deadline := time.Now().Add(limit)
		for {
			if _, ok := unreachableHelper(absolute); !ok {
				return true
			}
			if ctx.Err() != nil || time.Now().After(deadline) {
				return false
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if !gone(helperStopGrace) {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := verify(); err != nil {
			if _, ok := unreachableHelper(absolute); !ok {
				return waitHelperUnlocked(ctx, absolute, helperUnlockWait)
			}
			return err
		}
		if err := process.signal(true); err != nil {
			return fmt.Errorf("kill supervisor helper %d: %w", consent.PID, err)
		}
		if !gone(helperKillWait) {
			return fmt.Errorf("%w: supervisor helper %d did not exit", ErrUnavailable, consent.PID)
		}
	}
	return waitHelperUnlocked(ctx, absolute, helperUnlockWait)
}

func absStateDir(stateDir string) (string, error) {
	if stateDir == "" {
		return "", fmt.Errorf("%w: helper state directory is required", ErrInvalidInput)
	}
	absolute, err := filepath.Abs(stateDir)
	if err != nil {
		return "", fmt.Errorf("%w: helper state directory: %v", ErrInvalidInput, err)
	}
	return absolute, nil
}

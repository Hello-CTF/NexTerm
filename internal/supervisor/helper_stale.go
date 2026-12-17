package supervisor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"golang.org/x/mod/semver"
)

// StaleAgainst reports whether the helper speaks this protocol but runs another build than local. Only a
// helper that reported the digest of its executable can be told apart; an unreported build is never
// called stale.
func (h RunningHelper) StaleAgainst(local RuntimeMetadata) bool {
	return h.Protocol == ProtocolVersion && h.Runtime != nil &&
		h.Runtime.SHA256 != "" && local.SHA256 != "" && h.Runtime.SHA256 != local.SHA256 &&
		!sameRelease(*h.Runtime, local)
}

// sameRelease reports two builds of one release (same valid release version and commit). The desktop and
// the agent are different executables of one release and share a helper, so their digests differ without either
// being older. A commit labelled dirty (`<commit>+dirty`) is not a reproducible release. Dev builds (no release version or commit) are told apart by digest only.
func sameRelease(a, b RuntimeMetadata) bool {
	return isReleaseBuild(a) && isReleaseBuild(b) &&
		strings.TrimPrefix(a.Version, "v") == strings.TrimPrefix(b.Version, "v") && a.Commit == b.Commit
}

// IsReleaseBuild reports a release build: a valid release version other than 0.0.0 and a clean commit.
func IsReleaseBuild(m RuntimeMetadata) bool {
	return isReleaseBuild(m)
}

func isReleaseBuild(m RuntimeMetadata) bool {
	version := strings.TrimPrefix(m.Version, "v")
	return semver.IsValid("v"+version) && version != "0.0.0" && m.Commit != "" && m.Commit != "unknown" && !strings.Contains(m.Commit, "dirty")
}

// NewerThan reports whether the helper speaks this protocol but was released after local. Only two
// semantic versions can be ordered; a dev build or an unreported version is never called newer, so
// the usual stale handling applies to it. A client never replaces a newer helper: two apps sharing
// one helper would otherwise downgrade and upgrade each other.
func (h RunningHelper) NewerThan(local RuntimeMetadata) bool {
	if h.Protocol != ProtocolVersion || h.Runtime == nil {
		return false
	}
	return ReleaseNewer(*h.Runtime, local)
}

// ReleaseNewer reports whether running carries a later semantic version than local. Versions that are not both
// semantic versions (a dev build, an unreported version) are never ordered.
func ReleaseNewer(running, local RuntimeMetadata) bool {
	helper, mine := "v"+strings.TrimPrefix(running.Version, "v"), "v"+strings.TrimPrefix(local.Version, "v")
	return semver.IsValid(helper) && semver.IsValid(mine) && semver.Compare(helper, mine) > 0
}

// SameRelease reports two builds of one release; see sameRelease.
func SameRelease(a, b RuntimeMetadata) bool {
	return sameRelease(a, b)
}

// ReleaseOlder reports whether running and local are both release builds and running carries the lower version.
// It is the only case in which a client replaces an idle helper of another build on its own: two builds of one
// version, or a dev build on either side, would otherwise replace each other's helper back and forth.
func ReleaseOlder(running, local RuntimeMetadata) bool {
	return isReleaseBuild(running) && isReleaseBuild(local) &&
		semver.Compare("v"+strings.TrimPrefix(running.Version, "v"), "v"+strings.TrimPrefix(local.Version, "v")) < 0
}

// HelperBuild is the result of comparing the helper that serves a state directory with this build.
type HelperBuild struct {
	Helper RunningHelper
	Local  RuntimeMetadata
	// Stale is set when the helper runs an older build of the same protocol, or was started in another
	// SHELL or PATH than a helper started now would get.
	Stale bool
	// Newer is set when the helper runs a newer release than this build. It is never stale and is never
	// replaced by this build.
	Newer bool
	// StaleReason is "build" or "env" while Stale, and empty otherwise.
	StaleReason string
	// StartShell is the SHELL the stale helper inherited; ExpectedShell is the one a new helper gets.
	StartShell, ExpectedShell string
	// Sessions is the number of live sessions the helper runs; SessionsKnown is false when it did not
	// report them.
	Sessions      int
	SessionsKnown bool
	// ConsentToken names exactly this helper and its sessions for ReplaceStaleHelper; empty unless Stale.
	ConsentToken string
	// Replaced is set by EnsureHelperBuild when it replaced a stale helper that ran no session.
	Replaced bool
	// EnvKept is set by EnsureHelperBuild when an env-stale helper was left alone because the
	// directory is shared (HelperConfig.KeepEnvStale).
	EnvKept bool
}

// Notice is the text shown while a helper of an older build still runs sessions; empty when there is
// nothing to say. A helper that is stale only by environment is replaced silently, so it has no notice,
// unless EnsureHelperBuild kept it because the directory is shared.
func (b HelperBuild) Notice() string {
	if b.EnvKept {
		return msg.T("The persistent terminal component was started by the desktop app and inherits the desktop app's startup environment (SHELL or PATH), which differs from this agent's; the agent will not replace it, and persistent terminals created through the agent also inherit that environment.")
	}
	if !b.Stale || b.StaleReason == "env" || !b.SessionsKnown || b.Sessions == 0 {
		return ""
	}
	return StaleHelperNotice(helperRelease(b.Helper.Runtime), helperRelease(&b.Local), b.Sessions)
}

func helperRelease(metadata *RuntimeMetadata) string {
	if metadata == nil || metadata.Version == "" {
		return msg.T("Unknown")
	}
	return metadata.Version
}

// StaleHelperNotice is the non-blocking notice for a host component of an older build that still runs
// persistent terminals.
func StaleHelperNotice(running, current string, sessions int) string {
	return msg.Sprintf("The host-side component is outdated (%s, current %s) and %d persistent terminals are still running; it will update automatically once they all end.", running, current, sessions)
}

// InspectHelperBuild compares the helper serving stateDir with the running build without changing
// anything. ErrHelperNotRunning means no helper serves.
func InspectHelperBuild(ctx context.Context, stateDir string) (HelperBuild, error) {
	local, err := CurrentRuntimeMetadata()
	if err != nil {
		return HelperBuild{}, err
	}
	return inspectHelperBuild(ctx, stateDir, local)
}

func inspectHelperBuild(ctx context.Context, stateDir string, local RuntimeMetadata) (HelperBuild, error) {
	running, err := InspectHelper(ctx, stateDir)
	if err != nil {
		return HelperBuild{}, err
	}
	return describeHelperBuild(running, local, expectedStartEnv()), nil
}

// describeHelperBuild compares an inspected helper with the running build.
func describeHelperBuild(running RunningHelper, local RuntimeMetadata, expected StartEnv) HelperBuild {
	reason := running.StaleReason(local, expected)
	newer := running.NewerThan(local)
	if newer {
		reason = ""
	}
	build := HelperBuild{Helper: running, Local: local, Stale: reason != "", StaleReason: reason, Newer: newer}
	if reason == "env" {
		build.StartShell, build.ExpectedShell = running.StartEnv.Shell, expected.Shell
	}
	build.SessionsKnown = running.ActivityKnown
	if running.ActivityKnown {
		build.Sessions = running.Activity.Total()
	}
	if build.Stale {
		build.ConsentToken = HelperConsentToken(running)
	}
	return build
}

// EnsureHelperBuild replaces a helper of an older build when, and only when, it reports that it runs no
// session. A stale helper that still runs sessions is left untouched and returned for the caller to
// report; ending it needs ReplaceStaleHelper with the user's consent. A helper that is not running, or
// cannot be inspected, is not an error here.
func EnsureHelperBuild(ctx context.Context, config HelperConfig) (HelperBuild, error) {
	local, err := configRelease(config)
	if err != nil {
		return HelperBuild{}, err
	}
	return ensureHelperBuild(ctx, config, local)
}

func ensureHelperBuild(ctx context.Context, config HelperConfig, local RuntimeMetadata) (HelperBuild, error) {
	build, err := inspectHelperBuild(ctx, config.StateDir, local)
	if err != nil {
		if errors.Is(err, ErrHelperNotRunning) {
			return HelperBuild{}, nil
		}
		return HelperBuild{}, err
	}
	if !build.Stale {
		return build, nil
	}
	logHelperRequest(config.StateDir, "stale_detected", "reason", build.StaleReason, "pid", build.Helper.PID,
		"sessions", build.Sessions, "sessions_known", build.SessionsKnown)
	if build.StaleReason == "env" && config.KeepEnvStale && build.Helper.SpawnedBy == SpawnedByDesktop {
		logHelperRequest(config.StateDir, "stale_env_kept", "pid", build.Helper.PID,
			"sessions", build.Sessions, "sessions_known", build.SessionsKnown)
		build.EnvKept = true
		return build, nil
	}
	if !build.SessionsKnown || build.Sessions != 0 {
		logHelperRequest(config.StateDir, "stale_deferred", "reason", build.StaleReason, "pid", build.Helper.PID,
			"sessions", build.Sessions, "sessions_known", build.SessionsKnown)
		return build, nil
	}
	if _, _, err := replaceStaleHelper(ctx, config, build.ConsentToken, local); err != nil {
		logHelperRequest(config.StateDir, "stale_replace_refused", "reason", build.StaleReason, "pid", build.Helper.PID, "error", err.Error())
		return build, err
	}
	logHelperRequest(config.StateDir, "stale_replaced", "reason", build.StaleReason, "pid", build.Helper.PID)
	build.Replaced = true
	return build, nil
}

// ReplaceStaleHelper ends the same-protocol helper of an older build that the consent token names, with
// all its sessions, and starts this build's helper. The helper is verified against the consent
// (process, state directory, no more sessions than agreed) and a helper that changed, or is no longer
// older, is refused with a fresh *LegacyHelperError (Stale) before anything is signalled. Stopping is
// StopHelper: the owner and pid of the endpoint are verified, then TERM, a bounded wait, KILL, and the
// wait for the state lock. Replacements of one state directory are serialized across processes by
// helper.replace.lock. When this build's helper does not start, the older helper's executable is
// started again when it is known, and a *HelperReplaceError reports the failure. Nothing is retried.
func ReplaceStaleHelper(ctx context.Context, config HelperConfig, token string) (*Helper, ReplaceResult, error) {
	local, err := configRelease(config)
	if err != nil {
		return nil, ReplaceResult{}, err
	}
	return replaceStaleHelper(ctx, config, token, local)
}

// configRelease is the build a helper started with config runs: config.Release, or this executable.
func configRelease(config HelperConfig) (RuntimeMetadata, error) {
	if config.Release != nil {
		return *config.Release, nil
	}
	return CurrentRuntimeMetadata()
}

func replaceStaleHelper(ctx context.Context, config HelperConfig, token string, local RuntimeMetadata) (*Helper, ReplaceResult, error) {
	consent, ok := ParseHelperConsent(token)
	if !ok || consent.Protocol != ProtocolVersion {
		return nil, ReplaceResult{}, fmt.Errorf("%w: malformed helper replacement consent", ErrInvalidInput)
	}
	stateDir, err := filepath.Abs(config.StateDir)
	if err != nil || config.StateDir == "" {
		return nil, ReplaceResult{}, fmt.Errorf("%w: helper state directory is required", ErrInvalidInput)
	}
	config.StateDir = stateDir
	config.NoSpawn = false
	logHelperRequest(stateDir, "replace_request", "consent", token, "protocol", consent.Protocol, "pid", consent.PID, "sessions", consent.Activity.Total())
	unlock, err := waitReplaceLock(ctx, stateDir)
	if err != nil {
		return nil, ReplaceResult{}, &HelperReplaceError{Stage: ReplaceVerify, Cause: err}
	}
	defer unlock()
	steps := replaceSteps{
		verify: func(ctx context.Context, protocol int) (RunningHelper, error) {
			running, err := inspectHelperVersion(ctx, stateDir, protocol)
			if errors.Is(err, errNoListener) {
				return RunningHelper{}, fmt.Errorf("%w: %v", ErrHelperNotRunning, err)
			}
			return running, err
		},
		stop: func(ctx context.Context, expected RunningHelper) (StopResult, error) {
			return stopHelper(ctx, stateDir, expected)
		},
		start: func(ctx context.Context) (*Helper, error) {
			return ConnectHelper(ctx, config)
		},
		restore: func(ctx context.Context, executable string, protocol int) (bool, error) {
			return restoreHelper(ctx, stateDir, executable, protocol)
		},
		stillOlder: func(running RunningHelper) bool {
			return !running.NewerThan(local) && running.StaleReason(local, expectedStartEnv()) != ""
		},
	}
	helper, result, _, err := steps.run(ctx, consent)
	return helper, result, err
}

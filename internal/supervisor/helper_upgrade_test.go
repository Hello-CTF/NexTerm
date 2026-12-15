package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
)

func TestReplaceTransitionTableEndsEveryPathWithoutLoops(t *testing.T) {
	terminal := map[ReplaceStage]bool{ReplaceReady: true, ReplaceFailed: true}
	for stage, next := range replaceTransitions {
		if terminal[stage] != (len(next) == 0) {
			t.Fatalf("stage %s: terminal %v but %d transitions", stage, terminal[stage], len(next))
		}
		for _, target := range next {
			if _, ok := replaceTransitions[target]; !ok {
				t.Fatalf("transition %s -> %s leads to an undefined stage", stage, target)
			}
		}
	}
	// Every path from verify is finite and ends in a terminal stage.
	var walk func(stage ReplaceStage, seen []ReplaceStage)
	walk = func(stage ReplaceStage, seen []ReplaceStage) {
		if slices.Contains(seen, stage) {
			t.Fatalf("replacement can loop: %v -> %s", seen, stage)
		}
		next := replaceTransitions[stage]
		if len(next) == 0 && !terminal[stage] {
			t.Fatalf("path %v ends in non-terminal %s", seen, stage)
		}
		for _, target := range next {
			walk(target, append(slices.Clone(seen), stage))
		}
	}
	walk(ReplaceVerify, nil)
}

func TestHelperConsentTokenRoundTripsAndCovers(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	for _, helper := range []RunningHelper{
		{Protocol: ProtocolVersion, PID: 41, Activity: ActivitySnapshot{PTY: 2, Exec: 1}, ActivityKnown: true, StartTime: 9001, StateDigest: digest},
		{Protocol: ProtocolVersion, PID: 41, StateDigest: digest},
	} {
		parsed, ok := ParseHelperConsent(HelperConsentToken(helper))
		if !ok || !ConsentCovers(parsed, helper) || parsed.StartTime != helper.StartTime {
			t.Fatalf("token of %+v = %+v, %v; want it to cover the helper", helper, parsed, ok)
		}
	}
	// Platforms that cannot read the start time leave it empty.
	if parsed, ok := ParseHelperConsent("3:41:1:1::" + digest[:consentDigestLength]); !ok || parsed.StartTime != 0 {
		t.Fatalf("token without start time = %+v, %v", parsed, ok)
	}
	consent := RunningHelper{Protocol: ProtocolVersion, PID: 41, Activity: ActivitySnapshot{PTY: 2}, ActivityKnown: true, StartTime: 9001, StateDigest: digest[:consentDigestLength]}
	for name, current := range map[string]RunningHelper{
		"more sessions":    {Protocol: ProtocolVersion, PID: 41, Activity: ActivitySnapshot{PTY: 2, Exec: 1}, ActivityKnown: true, StartTime: 9001, StateDigest: digest},
		"another pid":      {Protocol: ProtocolVersion, PID: 42, Activity: ActivitySnapshot{PTY: 1}, ActivityKnown: true, StartTime: 9001, StateDigest: digest},
		"a reused pid":     {Protocol: ProtocolVersion, PID: 41, Activity: ActivitySnapshot{PTY: 1}, ActivityKnown: true, StartTime: 9002, StateDigest: digest},
		"another state":    {Protocol: ProtocolVersion, PID: 41, Activity: ActivitySnapshot{PTY: 1}, ActivityKnown: true, StartTime: 9001, StateDigest: strings.Repeat("cd", 32)},
		"count now hidden": {Protocol: ProtocolVersion, PID: 41, StartTime: 9001, StateDigest: digest},
		"another protocol": {Protocol: ProtocolVersion + 1, PID: 41, ActivityKnown: true, StartTime: 9001, StateDigest: digest},
	} {
		if ConsentCovers(consent, current) {
			t.Fatalf("%s: consent %+v covered %+v", name, consent, current)
		}
	}
	downgraded := consent
	downgraded.StartTime = 0
	if ConsentCovers(downgraded, RunningHelper{Protocol: ProtocolVersion, PID: 41, ActivityKnown: true, StartTime: 9001, StateDigest: digest}) {
		t.Fatal("a consent without start time covered a helper with one")
	}
	noDigest := consent
	noDigest.StateDigest = ""
	if ConsentCovers(noDigest, RunningHelper{Protocol: ProtocolVersion, PID: 41, ActivityKnown: true, StartTime: 9001, StateDigest: digest}) {
		t.Fatal("a consent without a state digest covered a helper")
	}
	if !ConsentCovers(consent, RunningHelper{Protocol: ProtocolVersion, PID: 41, Activity: ActivitySnapshot{PTY: 1}, ActivityKnown: true, StartTime: 9001, StateDigest: digest}) {
		t.Fatal("consent did not cover a helper whose sessions dropped since")
	}
	for _, token := range []string{"", "2:41:1", "2:41:1:3", "2:41:1:2:5:ab", "0:41:1:1", "2:0:1:1", "2:41:-1:1", "x:41:1:1", "2:41:1:1:x:", "2:41:1:1:0:", "2:41:1:1:5:XYZ", "2:41:1:1:5", "2:41:1:1", "2:41:1:1::", "2:41:1:1:5:"} {
		if _, ok := ParseHelperConsent(token); ok {
			t.Fatalf("malformed token %q parsed", token)
		}
	}
}

type replaceOutcome struct {
	verify     error // nil, ErrHelperNotRunning or another error
	stale      bool
	executable bool
	forced     bool
	stop       error
	start      error
	restore    error
	ours       bool
}

var (
	inspectErr = errors.New("inspect failed")
	stopErr    = errors.New("stop failed")
	startErr   = errors.New("start failed")
	restoreErr = errors.New("restore failed")
)

// TestReplaceStepsFollowTheTable runs every combination of step outcomes and
// checks the stages taken, what was called and the reported result.
func TestReplaceStepsFollowTheTable(t *testing.T) {
	consent := RunningHelper{Protocol: ProtocolVersion, PID: 7, Activity: ActivitySnapshot{PTY: 1}, ActivityKnown: true, StateDigest: strings.Repeat("ab", 8)}
	for _, verify := range []error{nil, ErrHelperNotRunning, inspectErr} {
		for _, stale := range []bool{false, true} {
			for _, executable := range []bool{false, true} {
				for _, forced := range []bool{false, true} {
					for _, stop := range []error{nil, stopErr} {
						for _, start := range []error{nil, startErr} {
							for _, restore := range []error{nil, restoreErr} {
								for _, ours := range []bool{false, true} {
									outcome := replaceOutcome{verify: verify, stale: stale, executable: executable, forced: forced, stop: stop, start: start, restore: restore, ours: ours}
									t.Run(fmt.Sprintf("%+v", outcome), func(t *testing.T) {
										checkReplaceOutcome(t, consent, outcome)
									})
								}
							}
						}
					}
				}
			}
		}
	}
}

func checkReplaceOutcome(t *testing.T, consent RunningHelper, outcome replaceOutcome) {
	var calls []string
	steps := replaceSteps{
		verify: func(context.Context, int) (RunningHelper, error) {
			calls = append(calls, "verify")
			if outcome.verify != nil {
				return RunningHelper{}, outcome.verify
			}
			current := consent
			if outcome.stale {
				current.Activity.Exec = 1
			}
			return current, nil
		},
		stop: func(context.Context, RunningHelper) (StopResult, error) {
			calls = append(calls, "stop")
			result := StopResult{Forced: outcome.forced}
			if outcome.executable {
				result.Executable = "/old/helper"
			}
			return result, outcome.stop
		},
		start: func(context.Context) (*Helper, error) {
			calls = append(calls, "start")
			if outcome.start != nil {
				return nil, outcome.start
			}
			return &Helper{}, nil
		},
		restore: func(_ context.Context, executable string, protocol int) (bool, error) {
			calls = append(calls, "restore")
			if executable != "/old/helper" || protocol != consent.Protocol {
				t.Fatalf("restore(%q, %d), want the old helper's executable and protocol", executable, protocol)
			}
			return outcome.ours, outcome.restore
		},
		stillOlder: func(RunningHelper) bool { return true },
	}
	helper, result, trace, err := steps.run(context.Background(), consent)
	for index := 1; index < len(trace); index++ {
		if !slices.Contains(replaceTransitions[trace[index-1]], trace[index]) {
			t.Fatalf("trace %v takes %s -> %s outside the table", trace, trace[index-1], trace[index])
		}
	}
	last := trace[len(trace)-1]
	if (last == ReplaceReady) != (err == nil) || (helper != nil) != (err == nil) || last != ReplaceReady && last != ReplaceFailed {
		t.Fatalf("trace %v ended with helper %v, error %v", trace, helper, err)
	}
	stopped := outcome.verify == nil && !outcome.stale && outcome.stop == nil
	if result.Stopped != stopped || result.Forced != (outcome.verify == nil && !outcome.stale && outcome.forced) {
		t.Fatalf("result %+v after %v, want stopped %v", result, calls, stopped)
	}
	var stale *LegacyHelperError
	var failed *HelperReplaceError
	if errors.As(err, &failed) && (failed.Stopped != result.Stopped || failed.Forced != result.Forced) {
		t.Fatalf("failure %+v does not carry the stop result %+v", failed, result)
	}
	switch {
	case errors.Is(outcome.verify, inspectErr):
		if !errors.As(err, &failed) || failed.Stage != ReplaceVerify || slices.Contains(calls, "stop") {
			t.Fatalf("inspection failure = %v after %v, want a verify failure that stops nothing", err, calls)
		}
	case outcome.verify == nil && outcome.stale:
		if !errors.As(err, &stale) || !stale.Stale || stale.ConsentToken == "" || slices.Contains(calls, "stop") {
			t.Fatalf("stale consent = %v after %v, want a fresh LegacyHelperError and nothing stopped", err, calls)
		}
	case outcome.verify == nil && outcome.stop != nil:
		if !errors.As(err, &failed) || failed.Stage != ReplaceTerminate || slices.Contains(calls, "start") {
			t.Fatalf("stop failure = %v after %v, want a terminate failure that starts nothing", err, calls)
		}
	case outcome.start == nil:
		if err != nil {
			t.Fatalf("replacement = %v after %v, want success", err, calls)
		}
		if outcome.verify != nil && slices.Contains(calls, "stop") {
			t.Fatal("a helper that already exited was stopped")
		}
	default:
		restoring := outcome.verify == nil && outcome.executable
		if slices.Contains(calls, "restore") != restoring {
			t.Fatalf("calls %v, restore expected %v", calls, restoring)
		}
		rolledBack := restoring && outcome.restore == nil && outcome.ours
		if !errors.As(err, &failed) || failed.Stage != ReplaceStart || !errors.Is(err, ErrHelperReplaceFailed) || failed.RolledBack != rolledBack {
			t.Fatalf("start failure = %#v, want a start failure, rolled back %v", err, rolledBack)
		}
	}
	if count := len(calls); count > 4 {
		t.Fatalf("calls %v: a replacement runs each step at most once", calls)
	}
}

func TestRegistryRemovesProtocol2Recordings(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	orphan := filepath.Join(stateDir, sessionsDirName, ids.New())
	recorded := filepath.Join(stateDir, sessionsDirName, ids.New())
	for _, dir := range []string{orphan, recorded} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, recordingName), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := fmt.Sprintf(`{"id":%q,"created_at":%q,"incarnation":%q,"cols":80,"rows":24,"running":true}`,
		filepath.Base(recorded), time.Now().UTC().Format(time.RFC3339Nano), ids.New())
	if err := os.WriteFile(filepath.Join(recorded, entryName), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	supervisor, err := New(Config{StateDir: stateDir, CommandTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = supervisor.Close() })
	for _, dir := range []string{orphan, recorded} {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("protocol 2 session directory %s after load: %v, want it removed", dir, err)
		}
	}
	sessions, err := supervisor.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("sessions after load = %+v, want none", sessions)
	}
}

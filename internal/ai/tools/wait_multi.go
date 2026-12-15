package tools

import (
	"bytes"
	"context"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"regexp"
	"strings"
	"time"
)

const (
	maxWaitTabs          = 16
	maxWaitLines         = 100_000
	waitStateReadTimeout = 2 * time.Second
)

// waitNoCompleteRound is the quiet state a tab reports when the wait timed out before one complete read of it.
var waitNoCompleteRound = msg.T("Timed out before one complete read of the quiet state")

// waitTarget is the per-tab scan state of an anchored multi-tab wait_for
// call. The anchor is the exact output sequence the wait started from, so
// already-visible content can never false-match and the reported anchors let
// a follow-up read resume without repeating or skipping output. Pattern and
// line conditions are tracked separately and combine as AND; satisfied is
// the fully-satisfied verdict including the quiet requirement.
type waitTarget struct {
	tabID          string
	fromSeq        uint64
	scanPos        uint64
	carry          []byte
	newLines       int
	patternMatched bool
	linesMatched   bool
	matched        bool
	satisfied      bool
	latest         uint64
	idleMS         int64
	idleErr        string
	// setupIdle is the idle reading taken when the wait started, reported until the quiet state is evaluated.
	setupIdle int64
	cols      int
	rows      int
	note      string
}

// waitForTabs waits across multiple tabs for a pattern, a new-line count,
// or both (AND), under any/all semantics. A single tab honors since_seq as
// its anchor; every other tab is anchored at the latest output sequence the
// wait observed at start.
func (r *Registry) waitForTabs(waitContext context.Context, jobID string, scope Scope, tabIDs []string, regex *regexp.Regexp, pattern string, lines int, quietMS int64, mode string, sinceSeq uint64) Output {
	if len(tabIDs) > maxWaitTabs {
		return Fail(invalid(msg.T("tab_ids allows at most %d tabs"), maxWaitTabs))
	}
	if sinceSeq > 0 && len(tabIDs) > 1 {
		return Fail(invalid("%s", msg.T("Multi-tab waits cannot use a single since_seq anchor; each tab is automatically anchored to its latest sequence number when the wait begins")))
	}
	if quietMS > 0 {
		if _, ok := r.deps.Terminal.(WaitSnapshotTerminal); !ok {
			return Fail(msg.New("This terminal does not support synchronous quiet snapshots"))
		}
	}
	targets := make([]*waitTarget, 0, len(tabIDs))
	seen := make(map[string]bool, len(tabIDs))
	for _, requested := range tabIDs {
		tabID, err := r.waitResolveTab(waitContext, jobID, scope, requested)
		if err != nil {
			if waitContext.Err() == context.DeadlineExceeded {
				return r.waitTabsResult(waitContext, targets, mode, false, true)
			}
			return Fail(err)
		}
		if seen[tabID] {
			continue
		}
		seen[tabID] = true
		target := &waitTarget{tabID: tabID}
		if quietMS > 0 {
			// Until a complete round reads it, a tab's quiet state is unknown;
			// a timeout before then must say so rather than report idle 0.
			target.idleMS = -1
			target.idleErr = waitNoCompleteRound
		}
		targets = append(targets, target)
	}
	for _, target := range targets {
		screen, err := r.waitSnapshot(waitContext, target.tabID, quietMS > 0)
		if err != nil {
			if waitContext.Err() == context.DeadlineExceeded {
				return r.waitTabsResult(waitContext, targets, mode, false, true)
			}
			return Fail(err)
		}
		target.cols, target.rows = screen.Cols, screen.Rows
		target.setupIdle = screen.IdleMS
		if quietMS == 0 {
			target.idleMS = screen.IdleMS
		}
		_, _, latest, err := r.waitOutputSince(waitContext, target.tabID, 0, 1)
		if err != nil {
			if waitContext.Err() == context.DeadlineExceeded {
				return r.waitTabsResult(waitContext, targets, mode, false, true)
			}
			return Fail(err)
		}
		target.fromSeq = latest
		if sinceSeq > 0 {
			if err := anchorBeyondLatest(sinceSeq, latest); err != nil {
				return Fail(err)
			}
			target.fromSeq = sinceSeq
		}
		target.scanPos = target.fromSeq
		target.latest = target.fromSeq
	}
	ticker := time.NewTicker(r.deps.pollInterval())
	defer ticker.Stop()
	quietOnly := regex == nil && lines == 0
	evaluate := func(rescan bool) int {
		satisfied := 0
		for _, target := range targets {
			// The pattern/lines condition latches, but quiet is re-evaluated
			// for every matched tab each pass: a previously satisfied tab
			// that became busy or whose snapshot fails is revoked, so a
			// success return never rests on a stale idle verdict.
			if rescan && !target.matched {
				r.scanWaitTarget(waitContext, target, regex, lines)
			}
			if quietMS > 0 && target.matched {
				if screen, err := r.waitSnapshot(waitContext, target.tabID, true); err == nil {
					target.idleMS = screen.IdleMS
					target.idleErr = ""
				} else if waitContext.Err() == nil {
					// A failed quiet snapshot must never reuse stale idle to
					// fake success: the tab goes unsatisfied with the failure
					// recorded for the timeout output. A read cut off by the
					// wait deadline keeps the last observed state for the
					// timeout output instead.
					target.idleMS = -1
					target.idleErr = msg.Sprintf("Quiet snapshot failed: %s", err.Error())
				}
				// A quiet-only wait is satisfied by silence itself.
				if quietOnly {
					target.matched = target.idleMS >= quietMS
				}
			}
			target.satisfied = target.matched && (quietMS == 0 || target.idleMS >= quietMS)
			if target.satisfied {
				satisfied++
			}
		}
		return satisfied
	}
	for {
		// Past the deadline the reads are cut off, so the timeout output
		// reports the last complete round instead of a partial one.
		satisfied := 0
		var previous []waitTarget
		if waitContext.Err() == nil {
			previous = make([]waitTarget, len(targets))
			for i, target := range targets {
				previous[i] = *target
			}
			satisfied = evaluate(true)
		}
		ready := waitContext.Err() == nil && ((mode == "any" && satisfied > 0) || (mode == "all" && satisfied == len(targets)))
		if previous != nil && waitContext.Err() != nil {
			// The deadline passed during or right after this round, before
			// its verdict could be verified as a group and returned: roll
			// back to the last complete round, including its recorded
			// failures, so the timeout output never reports an unverified
			// fresh verdict.
			for i, target := range targets {
				*target = previous[i]
			}
			ready = false
		} else if previous != nil {
			// A complete round has now read every tab; a tab whose quiet
			// state is not evaluated yet (its pattern has not matched) reports
			// its starting idle reading instead of the no-complete-read note.
			for _, target := range targets {
				if target.idleErr == waitNoCompleteRound {
					target.idleErr = ""
					target.idleMS = target.setupIdle
				}
			}
		}
		if ready {
			if quietMS > 0 {
				// The success return and its headline/metadata must come
				// from one consistent group state: with the capability, two
				// consecutive version-identical group reads; without it, the
				// serial pass with an explicit degradation mark.
				if states, agreed, capable := r.quietGroupConsistent(waitContext, targets); capable {
					if agreed {
						consistent := applyGroupQuietStates(targets, states, quietMS)
						if (mode == "any" && consistent > 0) || (mode == "all" && consistent == len(targets)) {
							return r.waitTabsResult(waitContext, targets, mode, true, false)
						}
					}
					// The group moved during verification or is unverifiable
					// right now: keep waiting with the freshest state.
				} else if final := evaluate(false); (mode == "any" && final > 0) || (mode == "all" && final == len(targets)) {
					result := r.waitTabsResult(waitContext, targets, mode, true, false)
					result.Notes += "; multi-tab quiet state is a best-effort serial snapshot, not a consistent group version"
					result.Text += msg.T("; the multi-tab quiet state is a best-effort serial snapshot, not a consistent version")
					return result
				}
			} else {
				return r.waitTabsResult(waitContext, targets, mode, true, false)
			}
		}
		select {
		case <-waitContext.Done():
			if waitContext.Err() == context.DeadlineExceeded {
				return r.waitTabsResult(waitContext, targets, mode, false, true)
			}
			return Fail(waitContext.Err())
		case <-ticker.C:
		}
	}
}

// quietGroupConsistent reads the group's quiet state and requires two
// consecutive per-tab version-identical snapshots, so a success verdict
// comes from one consistent state. Every read must cover the exact
// requested roster — each requested tab exactly once, no missing,
// duplicate, or extra entries; an incomplete roster or a failed read
// never produces a success. capable is false when the terminal does not
// implement the consistent-snapshot extension; agreed is false when the
// group kept moving, the roster was incomplete, or the read failed.
func (r *Registry) quietGroupConsistent(waitContext context.Context, targets []*waitTarget) (states []TabQuietState, agreed, capable bool) {
	snapshotter, ok := r.deps.Terminal.(QuietGroupSnapshotTerminal)
	if !ok {
		return nil, false, false
	}
	tabIDs := make([]string, 0, len(targets))
	requested := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		tabIDs = append(tabIDs, target.tabID)
		requested[target.tabID] = struct{}{}
	}
	var previous []TabQuietState
	for attempt := 0; attempt < 3; attempt++ {
		current, err := boundedCall(waitContext, func() ([]TabQuietState, error) {
			return snapshotter.QuietGroupSnapshot(waitContext, tabIDs)
		})
		if err != nil {
			markGroupQuietFailure(targets, msg.Sprintf("Failed to read the group snapshot: %s", err.Error()))
			return nil, false, true
		}
		if !quietRosterExact(current, requested) {
			markGroupQuietFailure(targets, msg.T("The group snapshot roster is incomplete (tabs are missing, duplicated, or extra)"))
			return nil, false, true
		}
		if previous != nil && quietVersionsEqual(previous, current) {
			return current, true, true
		}
		previous = current
	}
	markGroupQuietFailure(targets, msg.T("The group snapshot version keeps changing, so a consistent state cannot be obtained"))
	return nil, false, true
}

// markGroupQuietFailure revokes every target's satisfied verdict, clears the
// stale idle reading, and records the visible failure reason for the timeout
// output. A later valid snapshot — per-tab or group — re-evaluates success
// and clears the error.
func markGroupQuietFailure(targets []*waitTarget, reason string) {
	for _, target := range targets {
		target.satisfied = false
		target.idleMS = -1
		target.idleErr = reason
	}
}

// quietRosterExact reports whether the response covers the requested tab
// set exactly: every requested ID present exactly once, nothing else.
func quietRosterExact(states []TabQuietState, requested map[string]struct{}) bool {
	if len(states) != len(requested) {
		return false
	}
	seen := make(map[string]struct{}, len(states))
	for _, state := range states {
		if _, ok := requested[state.TabID]; !ok {
			return false
		}
		if _, duplicate := seen[state.TabID]; duplicate {
			return false
		}
		seen[state.TabID] = struct{}{}
	}
	return len(seen) == len(requested)
}

func quietVersionsEqual(a, b []TabQuietState) bool {
	if len(a) != len(b) {
		return false
	}
	// The contract guarantees each requested tab exactly once, not response
	// order: compare versions by TabID, never by slice index. The incarnation
	// and closed fact ride with the version: a tab recreated under the same
	// ID between the two reads (a same-version coincidence from a different
	// incarnation) or closed in between is never one consistent state.
	type versionedState struct {
		version     uint64
		incarnation uint64
		closed      bool
	}
	states := make(map[string]versionedState, len(a))
	for _, state := range a {
		states[state.TabID] = versionedState{version: state.Version, incarnation: state.Incarnation, closed: state.Closed}
	}
	for _, state := range b {
		previous, ok := states[state.TabID]
		if !ok || previous.version != state.Version || previous.incarnation != state.Incarnation || previous.closed != state.Closed {
			return false
		}
	}
	return true
}

// applyGroupQuietStates recomputes per-tab satisfaction from one agreed
// group snapshot and returns the satisfied count. A closed tab can never be
// quietly satisfied: the verdict is revoked with the closure recorded, the
// same contract as a failed per-tab quiet snapshot.
func applyGroupQuietStates(targets []*waitTarget, states []TabQuietState, quietMS int64) int {
	consistent := 0
	for _, target := range targets {
		for _, state := range states {
			if state.TabID == target.tabID {
				if state.Closed {
					target.satisfied = false
					target.idleMS = -1
					target.idleErr = msg.T("The tab is closed")
					break
				}
				target.idleMS = state.IdleMS
				target.idleErr = ""
				target.satisfied = target.matched && state.IdleMS >= quietMS
			}
		}
		if target.satisfied {
			consistent++
		}
	}
	return consistent
}

// scanWaitTarget advances one tab's scan cursor through the output produced
// after its anchor, counting newly rendered lines and matching the pattern
// against the new output only.
func (r *Registry) scanWaitTarget(waitContext context.Context, target *waitTarget, regex *regexp.Regexp, lines int) {
	data, start, latest, err := r.waitOutputSince(waitContext, target.tabID, target.scanPos, waitScanBytes)
	if err != nil {
		if waitContext.Err() == nil {
			target.note = msg.Sprintf("Failed to read the output: %s", err.Error())
		}
		return
	}
	if start > target.scanPos && target.note == "" {
		target.note = msg.T("Some output has been evicted")
	}
	// New lines are counted from the raw stream: each line feed completes one
	// line, and a trailing partial line counts once its line feed arrives.
	target.newLines += bytes.Count(data, []byte{'\n'})
	if regex != nil && !target.patternMatched {
		window := make([]byte, 0, len(target.carry)+len(data))
		window = append(window, target.carry...)
		window = append(window, data...)
		if MatchWaitLines(regex, renderOutputDiff(window, target.cols, target.rows)) {
			target.patternMatched = true
		}
	}
	if lines > 0 && target.newLines >= lines {
		target.linesMatched = true
	}
	// Pattern and line conditions combine as AND: a wait asking for both
	// ends only when both hold.
	target.matched = (regex == nil || target.patternMatched) && (lines <= 0 || target.linesMatched)
	if len(data) > 0 {
		target.carry = appendScanOverlap(target.carry, data)
		target.scanPos = start + uint64(len(data))
		target.latest = latest
	}
}

// appendScanOverlap keeps the last waitScanOverlap bytes of carry+data, so a
// pattern spanning a scan window seam still matches on the next pass.
func appendScanOverlap(carry, data []byte) []byte {
	if len(data) >= waitScanOverlap {
		return append(carry[:0], data[len(data)-waitScanOverlap:]...)
	}
	keep := waitScanOverlap - len(data)
	if keep > len(carry) {
		keep = len(carry)
	}
	merged := make([]byte, 0, keep+len(data))
	merged = append(merged, carry[len(carry)-keep:]...)
	return append(merged, data...)
}

// waitTabsResult renders the structured multi-tab outcome and its text
// summary; per-tab anchors and line counts ride in the wait metadata. Only
// fully-satisfied tabs (condition plus quiet) count as satisfied anywhere.
func (r *Registry) waitTabsResult(ctx context.Context, targets []*waitTarget, mode string, satisfied, timedOut bool) Output {
	// A timed-out wait arrives with its deadline already expired; the
	// command state is read with a short fresh budget so running is real.
	stateContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), waitStateReadTimeout)
	defer cancel()
	outcome := &WaitOutcome{Mode: mode, Satisfied: satisfied, TimedOut: timedOut, Tabs: make([]WaitTabOutcome, 0, len(targets))}
	matchedIDs := make([]string, 0, len(targets))
	var summary strings.Builder
	for _, target := range targets {
		note := target.note
		if target.idleErr != "" {
			if note != "" {
				note += "; "
			}
			note += target.idleErr
		}
		tab := WaitTabOutcome{
			TabID:            target.tabID,
			Matched:          target.satisfied,
			ConditionMatched: target.matched,
			IdleMS:           target.idleMS,
			NewLines:         target.newLines,
			FromSeq:          target.fromSeq,
			ToSeq:            target.latest,
			Note:             note,
		}
		tabID := target.tabID
		if state, err := boundedCall(stateContext, func() (CommandState, error) { return r.commandState(stateContext, tabID) }); err == nil {
			tab.Running = state.Running
		}
		outcome.Tabs = append(outcome.Tabs, tab)
		if target.satisfied {
			matchedIDs = append(matchedIDs, target.tabID)
		}
		fmt.Fprintf(&summary, "\n- %s matched=%v new_lines=%d idle=%dms from_seq=%d to_seq=%d",
			target.tabID, target.satisfied, target.newLines, target.idleMS, target.fromSeq, target.latest)
		if note != "" {
			summary.WriteString(" (" + note + ")")
		}
	}
	var headline string
	switch {
	case satisfied && mode == "any":
		headline = msg.Sprintf("Tab %s met the wait condition", strings.Join(matchedIDs, ", "))
	case satisfied:
		headline = msg.Sprintf("All %d tabs have met the wait condition", len(targets))
	case timedOut && mode == "any":
		headline = msg.Sprintf("Wait timed out; %d/%d tabs met the condition", len(matchedIDs), len(targets))
	default:
		headline = msg.Sprintf("Wait timed out; only %d/%d tabs met the condition", len(matchedIDs), len(targets))
	}
	exit := 0
	if !satisfied {
		exit = 1
	}
	return Output{OK: satisfied, Text: headline + summary.String(), ExitCode: exit, Wait: outcome}
}

package sync

import (
	"maps"
	"slices"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// failedApplyRetry is how long an object that failed maxPendingRounds times waits for its next try.
const failedApplyRetry = time.Hour

// failedApply is a remote version that this device could not store. It is never recorded as reconciled and the local copy
// is not sent, since that would undo the change of the other device. It lives in memory only, so a restart tries again.
type failedApply struct {
	blobHash string
	rounds   int
	retryAt  time.Time
	// localHash is the local copy at the failure, empty before the first look; absent tells that there was none.
	localHash string
	absent    bool
	// warning is what went wrong. It is reported while the object is tried in every round; then the count of the waiting
	// objects stands for it.
	warning string
}

func (f *failedApply) waits(now time.Time) bool {
	return f.rounds > maxPendingRounds && now.Before(f.retryAt)
}

func (e *Engine) applyFailed(userID, objectID, blobHash, warning string) {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	failed := e.failedApplies[userID][objectID]
	if failed == nil || failed.blobHash != blobHash {
		failed = &failedApply{blobHash: blobHash}
		if e.failedApplies == nil {
			e.failedApplies = map[string]map[string]*failedApply{}
		}
		if e.failedApplies[userID] == nil {
			e.failedApplies[userID] = map[string]*failedApply{}
		}
		e.failedApplies[userID][objectID] = failed
	}
	failed.rounds++
	failed.warning, failed.retryAt = warning, time.Now().Add(failedApplyRetry)
}

func (e *Engine) applySettled(userID, objectID string) {
	e.pendingDone(objectID)
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	delete(e.failedApplies[userID], objectID)
}

// failedApplyDue reports whether a waiting object is to be tried again, which takes a full listing.
func (e *Engine) failedApplyDue(userID string) bool {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	now := time.Now()
	for _, failed := range e.failedApplies[userID] {
		if !failed.waits(now) {
			return true
		}
	}
	return false
}

// waitingBlobs returns the blobs that a full listing leaves out, and forgets the ones the server no longer has.
func (e *Engine) waitingBlobs(userID string, entries []IDEntry) map[string]bool {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	if len(e.failedApplies[userID]) == 0 {
		return nil
	}
	listed := make(map[string]bool, len(entries))
	for _, entry := range entries {
		listed[entry.BlobHash] = true
	}
	now, waiting := time.Now(), map[string]bool{}
	for id, failed := range e.failedApplies[userID] {
		if !listed[failed.blobHash] {
			delete(e.failedApplies[userID], id)
		} else if failed.waits(now) {
			waiting[failed.blobHash] = true
		}
	}
	return waiting
}

// noteAbsentFailures remembers which failed objects have no local copy: one that appears later was made here.
func (e *Engine) noteAbsentFailures(userID string, objects map[string]localObject) {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	for id, failed := range e.failedApplies[userID] {
		if _, exists := objects[id]; !exists && failed.localHash == "" {
			failed.absent = true
		}
	}
}

// failedApplyHolds reports whether the local copy of an object must stay here because the remote version could not be
// stored: it is the one that was last sent or received, so it holds no change of this device. Without a record of that
// nothing tells an edit from an old copy, and it stays as well. An edit that was not sent before the failure waits for the
// retries, since the remote version may be the newer one; an edit made after the failure is sent at once.
func (e *Engine) failedApplyHolds(userID, objectID string, local localObject, payloadHash string, state syncStateSnapshot, found bool, report *SyncReport) bool {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	failed := e.failedApplies[userID][objectID]
	if failed == nil {
		return false
	}
	if failed.localHash == "" && !failed.absent {
		failed.localHash = payloadHash
	}
	if found && (e.payloadHashMatches(e.cachedMergeKey(), objectID, state.payloadHash, payloadHash) || isQuarantined(state.payloadHash)) || !found && !failed.absent {
		return true
	}
	if failed.localHash == payloadHash && failed.rounds <= maxPendingRounds {
		return true
	}
	delete(report.unresolvedRefs, objectID)
	note := msg.Sprintf("Your change of %s replaces a change of another device that could not be stored on this device.", compareName(objectID, local.kind, local.plaintext))
	if !slices.Contains(report.Warnings, note) {
		report.notef("%s", note)
	}
	return false
}

// forgetFailedApplies drops the list when this device signs out. The next round then lists every object again, as after
// a restart: without the list, the old copies would otherwise be sent.
func (e *Engine) forgetFailedApplies() {
	e.pendingMu.Lock()
	failed := e.failedApplies
	e.failedApplies = nil
	e.pendingMu.Unlock()
	e.cursorMu.Lock()
	defer e.cursorMu.Unlock()
	for userID := range failed {
		delete(e.cursors, userID)
	}
}

// reportFailedApplies counts what waits, also in the rounds that did not try it, and reports whether anything does.
func (e *Engine) reportFailedApplies(userID string, report *SyncReport) bool {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	waiting := 0
	for _, id := range slices.Sorted(maps.Keys(e.failedApplies[userID])) {
		failed := e.failedApplies[userID][id]
		if failed.rounds <= maxPendingRounds {
			continue
		}
		waiting++
		if failed.rounds == maxPendingRounds+1 && slices.Contains(report.Warnings, failed.warning) {
			e.logger.Warn("sync object waits: it cannot be stored", "object", id, "error", failed.warning)
		}
		report.Warnings = slices.DeleteFunc(report.Warnings, func(warning string) bool { return warning == failed.warning })
		report.markUnresolvedRef(id)
	}
	if waiting > 0 {
		report.notef(msg.T("%d changes of other devices cannot be stored on this device. The copies here are not sent. The sync tries again every hour and after a restart."), waiting)
	}
	return waiting > 0
}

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
	// revision is the time of the local copy, once known: a later one is an edit made since, which is sent.
	revision int64
	known    bool
	// warning is what went wrong, repeated while the object waits.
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

// failedApplyHolds reports whether the local copy of an object must stay here because the remote version could not be
// stored. An edit made since the failure is sent.
func (e *Engine) failedApplyHolds(userID, objectID string, local localObject, report *SyncReport) bool {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	failed := e.failedApplies[userID][objectID]
	if failed == nil {
		return false
	}
	revision := localRevision(local.kind, local.plaintext)
	if !failed.known {
		failed.revision, failed.known = revision, true
	}
	if revision <= failed.revision {
		return true
	}
	delete(e.failedApplies[userID], objectID)
	delete(report.unresolvedRefs, objectID)
	return false
}

// reportFailedApplies names what waits, also in the rounds that did not try it, and reports whether anything does.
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
		if failed.warning != "" && !slices.Contains(report.Warnings, failed.warning) {
			report.notef("%s", failed.warning)
		}
		report.markUnresolvedRef(id)
	}
	if waiting > 0 {
		report.notef(msg.T("%d changes of other devices cannot be stored on this device. The copies here are not sent. The sync tries again every hour and after a restart."), waiting)
	}
	return waiting > 0
}

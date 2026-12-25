package sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

const (
	CommandApplyObjects = "sync_apply_objects"
	CommandRecordBases  = "sync_record_bases"
)

const (
	// maxApplyObjectsPerCall caps objects per apply call; callers batch beyond it.
	maxApplyObjectsPerCall = 256
	// maxApplyObjectBytes caps a single object's plaintext, aligned with maxSyncObjectBytes (64MiB transcript content + JSON/base64 headroom).
	maxApplyObjectBytes = maxSyncObjectBytes
)

const (
	ApplyResultApplied   = "applied"
	ApplyResultIdentical = "identical"
	ApplyResultSkipped   = "skipped"
)

// ApplyObject is one sync object already decrypted by the browser; the server applies plaintext only and never receives passwords or DEKs.
type ApplyObject struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	Payload  json.RawMessage `json:"payload"`
	BlobHash string          `json:"blobHash,omitempty"`
}

type ApplyObjectsRequest struct {
	Objects []ApplyObject `json:"objects"`
}

type RecordBasesRequest struct {
	Objects []ApplyObject `json:"objects"`
}

type RecordBasesResult struct {
	Recorded int `json:"recorded"`
}

type ApplyObjectResult struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Result  string `json:"result"`
	Warning string `json:"warning,omitempty"`

	changed map[string]bool
}

type ApplyObjectsResult struct {
	Applied   int                 `json:"applied"`
	Identical int                 `json:"identical"`
	Skipped   int                 `json:"skipped"`
	Objects   []ApplyObjectResult `json:"objects"`

	// changed names the kinds whose local copy the call changed.
	changed map[string]bool
}

func (s *Service) ApplyObjects(ctx context.Context, request ApplyObjectsRequest) (ApplyObjectsResult, error) {
	userID, _ := UserIDFromContext(ctx)
	result, err := s.engine.applyPlainObjects(applyingRemote(ctx), request, userID)
	if err != nil {
		s.engine.logger.Warn("sync apply failed", "user", userID, "received", len(request.Objects), "error", err)
		return result, err
	}
	if len(request.Objects) > 0 {
		attrs := []any{"user", userID, "received", len(request.Objects),
			"applied", result.Applied, "identical", result.Identical, "skipped", result.Skipped}
		if result.Skipped > 0 {
			s.engine.logger.Warn("sync apply", append(attrs, "kinds", skippedApplyKinds(result))...)
		} else {
			s.engine.logger.Info("sync apply", attrs...)
		}
	}
	s.afterKindsChanged(ctx, result.changed)
	if result.Applied > 0 {
		if s.profilesReload != nil {
			if err := s.profilesReload(ctx); err != nil {
				s.engine.logger.Warn("reload synced AI profiles failed", "error", err)
			}
		}
		if s.permissionsReload != nil {
			if err := s.permissionsReload(ctx); err != nil {
				s.engine.logger.Error("reload synced AI permission failed; cached entries invalidated and denied until reload succeeds", "error", err)
			}
		}
		if s.grantsReload != nil {
			if err := s.grantsReload(ctx); err != nil {
				s.engine.logger.Error("reload synced AI grants failed; cached entries invalidated and denied until reload succeeds", "error", err)
			}
		}
		_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: userID, Applied: true})
	}
	return result, nil
}

// RecordBases records keyed merge bases on the server after a browser tab pushes merged-kind objects.
func (s *Service) RecordBases(ctx context.Context, request RecordBasesRequest) (RecordBasesResult, error) {
	userID, _ := UserIDFromContext(ctx)
	return s.engine.recordPlainBases(ctx, request, userID)
}

func skippedApplyKinds(result ApplyObjectsResult) map[string]int {
	kinds := map[string]int{}
	for _, object := range result.Objects {
		if object.Result == ApplyResultSkipped {
			kinds[object.Kind]++
		}
	}
	return kinds
}

func (e *Engine) applyPlainObjects(ctx context.Context, request ApplyObjectsRequest, userIDs ...string) (ApplyObjectsResult, error) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	if len(request.Objects) > maxApplyObjectsPerCall {
		return ApplyObjectsResult{}, ipc.NewError(ipc.CodeBadParam,
			msg.Sprintf("A single apply exceeds the object limit of %d", maxApplyObjectsPerCall))
	}
	if err := e.preflightAIObjects(ctx, request.Objects); err != nil {
		return ApplyObjectsResult{}, err
	}
	// Kinds that default off are checked against the account's own switches here too,
	// so a browser cannot write them for an account that has not opted in.
	var optIn kindOptIn
	gate := firstUserID(userIDs) != ""
	if gate {
		loaded, err := loadKindOptIn(ctx, e.store, firstUserID(userIDs))
		if err != nil {
			return ApplyObjectsResult{}, err
		}
		optIn = loaded
	}
	result := ApplyObjectsResult{Objects: make([]ApplyObjectResult, len(request.Objects))}
	batchReport := &SyncReport{}
	for _, index := range applyObjectOrder(request.Objects) {
		object := request.Objects[index]
		var entry ApplyObjectResult
		if gate && !optIn.allowsServerApply(object) {
			entry = ApplyObjectResult{ID: object.ID, Kind: object.Kind, Result: ApplyResultSkipped, Warning: msg.T("This sync content switch is off, so it was skipped")}
		} else {
			entry = e.applyPlainObjectWithReport(ctx, object, batchReport, userIDs...)
		}
		for kind := range entry.changed {
			if result.changed == nil {
				result.changed = map[string]bool{}
			}
			result.changed[kind] = true
		}
		switch entry.Result {
		case ApplyResultApplied:
			result.Applied++
		case ApplyResultIdentical:
			result.Identical++
		default:
			result.Skipped++
		}
		result.Objects[index] = entry
	}
	arrived := &SyncReport{changedKinds: result.changed}
	if err := e.settlePendingReferences(ctx, arrived); err != nil {
		return result, err
	}
	result.changed = arrived.changedKinds
	return result, nil
}

func applyObjectOrder(objects []ApplyObject) []int {
	indices := make([]int, len(objects))
	groups := make(map[string]int)
	credentials := make(map[string]int)
	for index, object := range objects {
		indices[index] = index
		var byID map[string]int
		switch object.Kind {
		case KindGroup:
			byID = groups
		case KindCredential:
			byID = credentials
		}
		if _, exists := byID[object.ID]; byID != nil && !exists {
			byID[object.ID] = index
		}
	}
	sort.SliceStable(indices, func(left, right int) bool {
		return objectKindRank(objects[indices[left]].Kind) < objectKindRank(objects[indices[right]].Kind)
	})
	ordered := make([]int, 0, len(indices))
	visited := make(map[int]bool)
	var visit func(int)
	visit = func(index int) {
		if visited[index] {
			return
		}
		visited[index] = true
		if objects[index].Kind == KindGroup {
			var group groupObject
			if json.Unmarshal(objects[index].Payload, &group) == nil {
				if group.ParentID != nil {
					if parent, found := groups[*group.ParentID]; found {
						visit(parent)
					}
				}
				// Groups rank before credentials; a default credential in the same batch goes first so it is not cleared.
				if group.DefaultCredID != nil {
					if credential, found := credentials[*group.DefaultCredID]; found {
						visit(credential)
					}
				}
			}
		}
		ordered = append(ordered, index)
	}
	for _, index := range indices {
		visit(index)
	}
	return ordered
}

func applyBlobHash(hexHash string, canonical []byte) [32]byte {
	if decoded, err := hex.DecodeString(hexHash); err == nil && len(decoded) == sha256.Size {
		return [32]byte(decoded)
	}
	return sha256.Sum256(canonical)
}

func (e *Engine) recordPlainBases(ctx context.Context, request RecordBasesRequest, userID string) (RecordBasesResult, error) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	if len(request.Objects) > maxApplyObjectsPerCall {
		return RecordBasesResult{}, ipc.NewError(ipc.CodeBadParam,
			msg.Sprintf("A single apply exceeds the object limit of %d", maxApplyObjectsPerCall))
	}
	if userID == "" || e.loadMergeKey(ctx) == nil {
		return RecordBasesResult{}, nil
	}
	recorded := 0
	for _, object := range request.Objects {
		if !mergedTarget(object.Kind, object.ID) || len(object.Payload) == 0 || len(object.Payload) > maxApplyObjectBytes {
			continue
		}
		canonical, err := canonicalApplyPayload(object)
		if err != nil {
			continue
		}
		blobHash := applyBlobHash(object.BlobHash, canonical)
		base := e.baseOf(ctx, object.ID, object.Kind, canonical, blobHash)
		if base == nil {
			continue
		}
		payloadHash := e.storedPayloadHash(ctx, object.ID, objectPayloadHash(canonical))
		if err := e.syncStatePut(ctx, userID, object.ID, &payloadHash, blobHash, base); err != nil {
			return RecordBasesResult{Recorded: recorded}, err
		}
		recorded++
	}
	return RecordBasesResult{Recorded: recorded}, nil
}

// applyPlainObject validates and applies a single plaintext object; validation failures are isolated as that object's skipped + warning and do not block the whole batch.
func (e *Engine) applyPlainObject(ctx context.Context, object ApplyObject, userIDs ...string) ApplyObjectResult {
	return e.applyPlainObjectWithReport(ctx, object, nil, userIDs...)
}

func (e *Engine) applyPlainObjectWithReport(ctx context.Context, object ApplyObject, batchReport *SyncReport, userIDs ...string) ApplyObjectResult {
	entry := ApplyObjectResult{ID: object.ID, Kind: object.Kind, Result: ApplyResultSkipped}
	reject := func(format string, args ...any) ApplyObjectResult {
		entry.Warning = fmt.Sprintf(format, args...)
		return entry
	}
	spec, ok := lookupKind(object.Kind)
	if !ok {
		return reject(msg.T("Unsupported sync object kind %q"), object.Kind)
	}
	if spec.strictID {
		if err := store.EnsureID(object.ID); err != nil {
			return reject("%v", err)
		}
	} else if !validObjectID(object.ID) {
		return reject("%v", ipc.NewError(ipc.CodeBadParam, msg.T("The sync object ID is invalid")))
	}
	if len(object.Payload) == 0 {
		return reject("%s", msg.T("The object data is empty"))
	}
	if len(object.Payload) > maxApplyObjectBytes {
		return reject(msg.T("The object data exceeds the size limit of %d bytes"), int64(maxApplyObjectBytes))
	}
	canonical, err := canonicalApplyPayload(object)
	if err != nil {
		return reject("%v", err)
	}
	if spec.validateApply != nil {
		if warning := spec.validateApply(e, ctx, canonical); warning != "" {
			return reject("%s", warning)
		}
	}
	userID := firstUserID(userIDs)
	report := &SyncReport{}
	if batchReport != nil {
		report.mergedRevisions = batchReport.mergedRevisions
	}
	var merge *remoteMerge
	var base []byte
	var blobHash [32]byte
	applyCtx, applyPayload := ctx, canonical
	if userID != "" {
		blobHash = applyBlobHash(object.BlobHash, canonical)
		merge, err = e.mergeRemote(ctx, userID, object.ID, object.Kind, canonical, report)
		if err != nil {
			return reject("%v", err)
		}
		base = e.baseOf(ctx, object.ID, object.Kind, canonical, blobHash)
		if merge != nil && merge.plaintext != nil {
			applyPayload = merge.plaintext
			applyCtx = context.WithValue(ctx, mergedFromKey{}, merge.from)
		}
	}
	applied, identical := false, false
	if merge == nil || !merge.kept {
		applied, identical = e.applyDecryptedObject(applyCtx, object.ID, object.Kind, applyPayload, report, userIDs...)
	}
	if merge != nil && (applied || !report.hasUnresolvedRef(object.ID)) {
		report.reportMerge(merge)
		if applied && object.Kind == KindSnippet && batchReport != nil {
			if batchReport.mergedRevisions == nil {
				batchReport.mergedRevisions = map[string]int64{}
			}
			batchReport.mergedRevisions[object.ID] = merge.revision
		}
	}
	if userID != "" && base != nil && !report.hasUnresolvedRef(object.ID) {
		payloadHash := e.storedPayloadHash(ctx, object.ID, objectPayloadHash(canonical))
		switch {
		case merge != nil && merge.plaintext != nil:
			_ = e.syncStatePut(ctx, userID, object.ID, nil, blobHash, base)
		case applied || identical:
			_ = e.syncStatePut(ctx, userID, object.ID, &payloadHash, blobHash, base)
		default:
			_ = e.syncStatePut(ctx, userID, object.ID, nil, blobHash, base)
		}
	}
	report.flushClockSkewWarning()
	entry.Warning = strings.Join(report.Warnings, "; ")
	entry.changed = report.changedKinds
	if applied {
		entry.Result = ApplyResultApplied
	} else if identical {
		entry.Result = ApplyResultIdentical
	}
	return entry
}

// canonicalApplyPayload strictly decodes the transport payload into the corresponding protocol struct and re-encodes it as canonical JSON:
// identical byte decisions and equal-revision LWW hashes are based on the canonical payload, independent of the source device's encoding.
func canonicalApplyPayload(object ApplyObject) ([]byte, error) {
	spec, ok := lookupKind(object.Kind)
	if !ok {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Unsupported sync object kind"))
	}
	decoded, err := spec.newPayload(object.ID)
	if err != nil {
		return nil, err
	}
	if !json.Valid(object.Payload) {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The object data is not valid JSON"))
	}
	decoder := json.NewDecoder(bytes.NewReader(object.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(decoded); err != nil {
		return nil, ipc.WrapError(ipc.CodeBadParam, msg.T("The object data does not match the object kind"), err)
	}
	if spec.idInPayload {
		identified, ok := decoded.(identifiedPayload)
		if !ok || identified.payloadID() != object.ID {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The object data ID does not match the object ID"))
		}
	}
	return marshalObject(decoded)
}

func firstUserID(ids []string) string {
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

// applyDecryptedObject applies one decrypted object by kind; pull-merge and browser plaintext application share the same apply semantics.
func (e *Engine) applyDecryptedObject(ctx context.Context, objectID, kind string, plaintext []byte, report *SyncReport, userIDs ...string) (bool, bool) {
	spec, ok := lookupKind(kind)
	if !ok {
		return false, false
	}
	// A far-future revision would outrank every later edit or deletion (LWW), so it is skipped, not applied.
	if remote := localRevision(kind, plaintext); remote > time.Now().Add(remoteClockTolerance).UnixMilli() {
		report.futureSkipped++
		return false, false
	}
	applied, identical := spec.apply(e, ctx, objectID, plaintext, report, firstUserID(userIDs))
	if applied && kind != KindTombstone {
		report.markChanged(kind)
	}
	return applied, identical
}

// validateGroupApply rejects a browser-applied group whose parent is itself or has not synced yet.
func (e *Engine) validateGroupApply(ctx context.Context, canonical []byte) string {
	var group groupObject
	if err := json.Unmarshal(canonical, &group); err != nil {
		return err.Error()
	}
	if group.ParentID == nil || *group.ParentID == "" {
		return ""
	}
	if *group.ParentID == group.ID {
		return msg.T("A group cannot be its own parent")
	}
	if _, err := e.store.GroupGet(ctx, *group.ParentID); isNotFound(err) {
		tombstone, found, tombstoneErr := e.syncTombstoneGet(ctx, *group.ParentID)
		if tombstoneErr != nil {
			return msg.Sprintf("Unable to check the parent deletion marker: %v", tombstoneErr)
		}
		if !found || tombstone.Kind != KindGroup || tombstone.DeletedAt < group.UpdatedAt {
			return msg.Sprintf("Parent group %s has not been synced yet. Try again later.", *group.ParentID)
		}
	} else if err != nil {
		return msg.Sprintf("Unable to check the parent group: %v", err)
	}
	return ""
}

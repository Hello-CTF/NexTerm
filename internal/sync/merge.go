package sync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

const (
	// syncTranscriptMaxContentBytes: transcript records larger than this only sync metadata (matches the local 64MiB transcript limit).
	syncTranscriptMaxContentBytes = 64 << 20
	maxSyncWarnings               = 100
	transcriptCacheMaxBytes       = 16 << 20
	transcriptCacheMaxEntries     = 128
)

type localObject struct {
	kind      string
	plaintext []byte
}

// objectRevision returns the record's effective revision: the deletion time participates in the comparison, so deleting counts as one revision.
func objectRevision(updatedAt int64, deletedAt *int64) int64 {
	if deletedAt != nil && *deletedAt > updatedAt {
		return *deletedAt
	}
	return updatedAt
}

func localRevision(kind string, plaintext []byte) int64 {
	var payload struct {
		UpdatedAt int64  `json:"updatedAt"`
		DeletedAt *int64 `json:"deletedAt"`
		AddedAt   int64  `json:"addedAt"`
		EndedAt   int64  `json:"endedAt"`
	}
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		return 0
	}
	var source revisionSource
	if spec, ok := lookupKind(kind); ok {
		source = spec.revision
	}
	switch source {
	case revisionEnded:
		return payload.EndedAt
	case revisionAdded:
		return payload.AddedAt
	case revisionDeleted:
		if payload.DeletedAt != nil {
			return *payload.DeletedAt
		}
		return 0
	}
	if payload.DeletedAt != nil && *payload.DeletedAt > payload.UpdatedAt {
		return *payload.DeletedAt
	}
	return payload.UpdatedAt
}

// remoteWins decides LWW: the higher revision wins; ties break by payload sha256 lexicographic order, so bidirectional sync converges without negotiation.
func remoteWins(remoteRevision, localRevision int64, remotePlaintext, localPlaintext []byte) bool {
	if remoteRevision != localRevision {
		return remoteRevision > localRevision
	}
	return bytes.Compare([]byte(objectPayloadHash(remotePlaintext)), []byte(objectPayloadHash(localPlaintext))) > 0
}

// remoteClockTolerance bounds how far ahead of the local clock a remote revision or tombstone time may be
// (grant objects use the stricter aiGrantFutureTolerance).
const remoteClockTolerance = 24 * time.Hour

// flushClockSkewWarning turns the counts of objects affected by clock skew into visible warnings.
// Any warning comparing this device with the sync server names both clocks.
func (report *SyncReport) flushClockSkewWarning() {
	if report.clock.skewed() {
		hours := max(int(report.clock.ahead.Abs().Round(time.Hour)/time.Hour), 1)
		if report.clockHeld > 0 {
			report.warnf(msg.T("The clock of this device and the sync server differ by about %d hours, so %d changes were held back. Check the clock on this device and on the sync server."), hours, report.clockHeld)
		} else if report.clock.ahead.Abs() > remoteClockTolerance {
			report.warnf(msg.T("The clock of this device and the sync server differ by about %d hours. Check the clock on this device and on the sync server."), hours)
		}
	} else if report.clockHeld > 0 {
		report.futureSkipped += report.clockHeld
	}
	if report.redated > 0 {
		report.warnf(msg.T("%d changes on this device were dated more than 24 hours ahead. They now have the current time and sync again."), report.redated)
	}
	report.clockHeld, report.redated = 0, 0
	if report.futureSkipped == 0 {
		return
	}
	report.warnf(msg.T("%d changes from other devices were skipped because their time is more than 24 hours ahead of the current time. Correct the clock on the devices involved."), report.futureSkipped)
	report.futureSkipped = 0
}

func (report *SyncReport) flushNewerWarning() {
	if report.newerSkipped == 0 {
		return
	}
	report.warnf(msg.T("%d objects were written by a newer version of NexTerm. They are kept unchanged in the account; update NexTerm on this device to use them."), report.newerSkipped)
	report.newerSkipped = 0
}

// warnf reports something that went wrong. While an object is applied it also means that nothing was decided about the
// object; notef is for an outcome that is final.
func (report *SyncReport) warnf(format string, args ...any) {
	report.failures++
	report.notef(format, args...)
}

func (report *SyncReport) notef(format string, args ...any) {
	if len(report.Warnings) >= maxSyncWarnings {
		return
	}
	report.Warnings = append(report.Warnings, fmt.Sprintf(format, args...))
}

// collectLocalObjects scans the full local replica and produces deterministic payloads; the local replica stays identical before and after login.
// Known hosts, AI profiles, AI permissions, AI grants, and preferences are collected per the session user's opt-in: when off, the corresponding objects and their tombstones are not collected
// (disabling sync must not delete remote objects).
func (e *Engine) collectLocalObjects(ctx context.Context, report *SyncReport, optIn kindOptIn, userIDs ...string) (map[string]localObject, error) {
	return e.collectLocalKinds(ctx, report, optIn, firstUserID(userIDs), func(string) bool { return true })
}

// collectLocalKinds is collectLocalObjects for some kinds.
func (e *Engine) collectLocalKinds(ctx context.Context, report *SyncReport, optIn kindOptIn, userID string, wanted func(kind string) bool) (map[string]localObject, error) {
	collection := &localCollection{objects: map[string]localObject{}, report: report, optIn: optIn, userID: userID}
	for index := range syncKinds {
		spec := &syncKinds[index]
		if spec.collect == nil || !wanted(spec.kind) || !optIn.enabled(spec.optIn) || (spec.collectNeedsUser && collection.userID == "") {
			continue
		}
		if err := spec.collect(e, ctx, collection); err != nil {
			return nil, err
		}
	}
	// Tombstones always collect last: one replaces a live object only when it is newer.
	if err := e.collectTombstoneObjects(ctx, collection); err != nil {
		return nil, err
	}
	return collection.objects, nil
}

func (e *Engine) collectGroupObjects(ctx context.Context, c *localCollection) error {
	groups, err := e.store.GroupList(ctx)
	if err != nil {
		return err
	}
	for _, group := range groups {
		payload, err := marshalObject(groupObjectFromRow(group))
		if err != nil {
			return err
		}
		c.objects[group.ID] = localObject{KindGroup, payload}
	}
	return nil
}

func (e *Engine) collectCredentialObjects(ctx context.Context, c *localCollection) error {
	credentials, err := e.store.CredentialList(ctx)
	if err != nil {
		return err
	}
	if len(credentials) > 0 {
		// Credentials are not synced this round while the vault is locked/uninitialized (same deferred semantics as keyed AI profiles); other objects are collected as usual.
		// Credentials stay out of objects, so no reconciliation state is written; the next round after unlock pushes them automatically.
		if err := e.requireVault(ctx); err != nil {
			c.report.warnf(msg.T("%d credentials were skipped in this sync because the credential vault is locked; the remaining entries synced normally: %v"), len(credentials), err)
			credentials = nil
		}
	}
	for _, row := range credentials {
		secret, err := e.vault.DecryptCredentialString(ctx, row)
		if err != nil {
			c.report.warnf(msg.T("Failed to decrypt credential %s; not synced this time: %v"), row.ID, err)
			continue
		}
		payload, err := marshalObject(credentialObject{
			ID: row.ID, Name: row.Name, Kind: row.Kind, Secret: secret, UpdatedAt: row.UpdatedAt,
		})
		if err != nil {
			return err
		}
		c.objects[row.ID] = localObject{KindCredential, payload}
	}
	return nil
}

func (e *Engine) collectSnippetObjects(ctx context.Context, c *localCollection) error {
	snippets, err := e.store.SnippetList(ctx)
	if err != nil {
		return err
	}
	for _, snippet := range snippets {
		payload, err := marshalObject(snippetObjectFromRow(snippet))
		if err != nil {
			return err
		}
		c.objects[snippet.ID] = localObject{KindSnippet, payload}
	}
	return nil
}

func (e *Engine) collectAssetObjects(ctx context.Context, c *localCollection) error {
	assets, err := e.store.AssetList(ctx, true)
	if err != nil {
		return err
	}
	for _, asset := range assets {
		if asset.Builtin || asset.ID == store.BuiltinLocalAssetID {
			continue
		}
		payload, err := marshalObject(assetObjectFromRow(asset))
		if err != nil {
			return err
		}
		c.objects[asset.ID] = localObject{KindAsset, payload}
	}
	return nil
}

func (e *Engine) collectTranscriptObjects(ctx context.Context, c *localCollection) error {
	transcripts, err := e.store.TranscriptListOptedIn(ctx)
	if err != nil {
		return err
	}
	for _, transcript := range transcripts {
		payload, err := e.transcriptPayload(ctx, transcript)
		if err != nil {
			c.report.warnf(msg.T("Failed to package session recording %s; not synced this time: %v"), transcript.ID, err)
			continue
		}
		c.objects[transcript.ID] = localObject{KindTranscript, payload}
	}
	return nil
}

func (e *Engine) collectKnownHostObjects(ctx context.Context, c *localCollection) error {
	knownHosts, err := e.store.KnownHostList(ctx)
	if err != nil {
		return err
	}
	for _, row := range knownHosts {
		payload, err := marshalObject(knownHostObject{
			ID: row.ID, Host: row.Host, Port: row.Port, KeyType: row.KeyType,
			Fingerprint: row.Fingerprint, AddedAt: row.AddedAt,
		})
		if err != nil {
			return err
		}
		c.objects[row.ID] = localObject{KindKnownHost, payload}
	}
	return nil
}

func (e *Engine) collectAIProfileObjects(ctx context.Context, c *localCollection) error {
	profileState, profileRevision, _, err := e.aiProfilesLoad(ctx)
	if err != nil {
		if !errors.Is(err, errAIProfilesCorrupt) {
			return err
		}
		c.report.warnf(msg.T("AI model profile data is corrupted; not synced this time: %v"), err)
		return nil
	}
	for _, record := range profileState.Profiles {
		key, err := e.revealAIProfileKey(ctx, record.APIKey)
		if err != nil {
			c.report.warnf(msg.T("Failed to decrypt AI model profile %s; not synced this time: %v"), record.ID, err)
			continue
		}
		record.APIKey = key
		payload, err := marshalObject(aiProfilePayloadFromRecord(record, record.revision(profileRevision)))
		if err != nil {
			return err
		}
		c.objects[record.ID] = localObject{KindAIProfile, payload}
	}
	return nil
}

// collectTombstoneObjects adds deletion tombstones for opted-in target kinds; a live object newer than its tombstone is kept.
// Credential tombstones are stored separately and win same-ID conflicts with sync tombstones.
func (e *Engine) collectTombstoneObjects(ctx context.Context, c *localCollection) error {
	tombstones, err := e.syncTombstoneList(ctx, e.aiSharedAccess(ctx))
	if err != nil {
		return err
	}
	knownHostMetas, err := e.knownHostTombstoneMetas(ctx)
	if err != nil {
		return err
	}
	silent, err := e.knownHostSilentTombstones(ctx)
	if err != nil {
		return err
	}
	for _, tombstone := range tombstones {
		if _, known := lookupKind(tombstone.Kind); !known || !c.optIn.allowsKind(tombstone.Kind) {
			// A deletion of a kind this build does not sync (such as a retired kind left in an old database) is never pushed.
			continue
		}
		if tombstone.Kind == KindKnownHost && silent[tombstone.ID] {
			continue
		}
		if live, exists := c.objects[tombstone.ID]; exists && localRevision(live.kind, live.plaintext) > tombstone.DeletedAt {
			continue
		}
		object := tombstoneObject{TargetKind: tombstone.Kind, DeletedAt: tombstone.DeletedAt}
		if tombstone.Kind == KindKnownHost {
			if meta, found := knownHostMetas[tombstone.ID]; found {
				object.Host, object.Port, object.KeyType = meta.Host, meta.Port, meta.KeyType
			}
		}
		payload, err := marshalObject(object)
		if err != nil {
			return err
		}
		c.objects[tombstone.ID] = localObject{KindTombstone, payload}
	}
	credentialTombstones, err := e.store.CredentialTombstoneList(ctx)
	if err != nil {
		return err
	}
	for _, tombstone := range credentialTombstones {
		if live, exists := c.objects[tombstone.ID]; exists && localRevision(live.kind, live.plaintext) > tombstone.DeletedAt {
			continue
		}
		payload, err := marshalObject(tombstoneObject{TargetKind: KindCredential, DeletedAt: tombstone.DeletedAt})
		if err != nil {
			return err
		}
		c.objects[tombstone.ID] = localObject{KindTombstone, payload}
	}
	return nil
}

func transcriptCacheKeyFor(ctx context.Context, transcript store.TranscriptRow) transcriptCacheKey {
	key := transcriptCacheKey{
		owner: ipc.OwnerID(ctx), id: transcript.ID, sessionID: transcript.SessionID,
		assetID: transcript.AssetID, assetName: transcript.AssetName, assetKind: transcript.AssetKind,
		startedAt: transcript.StartedAt, bytes: transcript.Bytes, chunks: transcript.Chunks,
		truncated: transcript.Truncated, contentOmitted: transcript.ContentOmitted,
	}
	if transcript.EndedAt != nil {
		key.hasEndedAt = true
		key.endedAt = *transcript.EndedAt
	}
	return key
}

func transcriptCacheID(key transcriptCacheKey) string {
	return key.owner + "\x00" + key.id
}

func (e *Engine) transcriptPayload(ctx context.Context, transcript store.TranscriptRow) ([]byte, error) {
	key := transcriptCacheKeyFor(ctx, transcript)
	cacheID := transcriptCacheID(key)
	e.transcriptCacheMu.RLock()
	cached, found := e.transcriptCache[cacheID]
	e.transcriptCacheMu.RUnlock()
	if found && cached.key == key {
		return cached.payload, nil
	}

	object := transcriptObject{
		ID: transcript.ID, SessionID: transcript.SessionID, AssetID: transcript.AssetID,
		AssetName: transcript.AssetName, AssetKind: transcript.AssetKind,
		StartedAt: transcript.StartedAt, Truncated: transcript.Truncated,
		Bytes: transcript.Bytes, Chunks: transcript.Chunks,
	}
	if transcript.EndedAt != nil {
		object.EndedAt = *transcript.EndedAt
	}
	var payload []byte
	var err error
	if transcript.Bytes > syncTranscriptMaxContentBytes {
		object.ContentOmitted = true
		payload, err = marshalObject(object)
	} else {
		chunks, readErr := e.transcriptChunksAll(ctx, transcript.ID)
		if readErr != nil {
			return nil, readErr
		}
		object.Content = make([]transcriptChunkObject, 0, len(chunks))
		for _, chunk := range chunks {
			object.Content = append(object.Content, transcriptChunkObject{
				Seq: chunk.Seq, TabID: chunk.TabID, TS: chunk.TS, Kind: chunk.Kind, Data: chunk.Data,
			})
		}
		payload, err = marshalObject(object)
	}
	if err != nil {
		return nil, err
	}
	e.putTranscriptCache(cacheID, transcriptCacheEntry{key: key, payload: payload, payloadHash: objectPayloadHash(payload)})
	return payload, nil
}

func (e *Engine) putTranscriptCache(cacheID string, entry transcriptCacheEntry) {
	size := len(entry.payload)
	if size > transcriptCacheMaxBytes {
		return
	}
	e.transcriptCacheMu.Lock()
	defer e.transcriptCacheMu.Unlock()
	if e.transcriptCache == nil {
		e.transcriptCache = make(map[string]transcriptCacheEntry)
	}
	if prev, exists := e.transcriptCache[cacheID]; exists {
		e.transcriptCacheBytes -= len(prev.payload)
		delete(e.transcriptCache, cacheID)
	}
	for len(e.transcriptCache) >= transcriptCacheMaxEntries || e.transcriptCacheBytes+size > transcriptCacheMaxBytes {
		if len(e.transcriptCacheOrder) == 0 {
			clear(e.transcriptCache)
			e.transcriptCacheBytes = 0
			break
		}
		oldest := e.transcriptCacheOrder[0]
		e.transcriptCacheOrder[0] = ""
		e.transcriptCacheOrder = e.transcriptCacheOrder[1:]
		if prev, ok := e.transcriptCache[oldest]; ok {
			e.transcriptCacheBytes -= len(prev.payload)
			delete(e.transcriptCache, oldest)
		}
	}
	if len(e.transcriptCacheOrder) == 0 {
		e.transcriptCacheOrder = nil
	}
	e.transcriptCache[cacheID] = entry
	e.transcriptCacheBytes += size
	e.transcriptCacheOrder = append(e.transcriptCacheOrder, cacheID)
}

func (e *Engine) clearTranscriptCache() {
	e.transcriptCacheMu.Lock()
	e.transcriptCache = map[string]transcriptCacheEntry{}
	e.transcriptCacheBytes = 0
	e.transcriptCacheOrder = nil
	e.transcriptCacheMu.Unlock()
}

// localPayloadHash reuses the hash stored beside an immutable transcript payload. The byte comparison
// protects against a concurrent cache replacement; all other object kinds retain the existing hash path.
func (e *Engine) localPayloadHash(ctx context.Context, id string, object localObject) string {
	if object.kind == KindTranscript {
		cacheID := ipc.OwnerID(ctx) + "\x00" + id
		e.transcriptCacheMu.RLock()
		cached, found := e.transcriptCache[cacheID]
		e.transcriptCacheMu.RUnlock()
		if found && bytes.Equal(cached.payload, object.plaintext) {
			return cached.payloadHash
		}
	}
	return objectPayloadHash(object.plaintext)
}

func (e *Engine) transcriptChunksAll(ctx context.Context, transcriptID string) ([]store.TranscriptChunkRow, error) {
	chunks := []store.TranscriptChunkRow{}
	afterSeq := int64(0)
	for {
		page, err := e.store.TranscriptChunks(ctx, transcriptID, afterSeq, 8<<20)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			return chunks, nil
		}
		chunks = append(chunks, page...)
		afterSeq = page[len(page)-1].Seq + 1
	}
}

// applyRemoteObject decrypts and LWW-applies one remote object; apply failures are isolated as warnings and do not block the whole sync round.
// identical means remote and local content match, counted as reconciled; when local wins, payload_hash is left empty so the blob hash difference drives the re-push.
// known_host/AI profiles (including their tombstones) with opt-in hard-off are only counted and skipped: not applied and not reconciled, staying unreconciled for a later re-pull once enabled.
func (e *Engine) applyRemoteObject(ctx context.Context, session *remoteSession, object WireObjectSeq, report *SyncReport, optIn kindOptIn) error {
	report.Pulled++
	userID, pulled := session.userID, object
	opened, err := session.open(object)
	if err == nil && opened.id != object.ID {
		if err := e.syncStateForget(ctx, userID, object.ID); err != nil {
			return err
		}
		object.ID = opened.id
	}
	if err == nil && opened.retired {
		// Recorded as seen so it is not pulled again; nothing local is collected for it, so it is never pushed.
		report.PullSkipped++
		return e.syncStatePut(ctx, userID, object.ID, nil, hashBlob(object.Blob), nil)
	}
	if err != nil {
		report.DecryptFailed++
		report.warnf(msg.T("Failed to decrypt object %s (key mismatch or corrupted data); quarantined"), object.ID)
		return e.quarantineObject(ctx, userID, object.ID, hashBlob(object.Blob))
	}
	if opened.unknown {
		// Held back like an unreadable object, so nothing overwrites it and an upgrade reads it again.
		report.PullSkipped++
		report.newerSkipped++
		return e.quarantineObject(ctx, userID, object.ID, hashBlob(object.Blob))
	}
	kind, plaintext := opened.kind, opened.plaintext
	if !report.settling && isSnippetCompanion(kind, plaintext) {
		report.Pulled--
		report.companions = append(report.companions, pulled)
		return nil
	}
	delete(report.ignored, object.ID)
	if !optIn.allowsRemote(kind, plaintext) {
		report.PullSkipped++
		e.applySettled(userID, object.ID)
		if spec, ok := lookupKind(kind); ok && kind != KindTombstone {
			if report.ignored == nil {
				report.ignored = map[string]optInID{}
			}
			report.ignored[object.ID] = spec.optIn
		}
		return nil
	}
	// Applying credentials requires an unlocked vault: while locked, neither apply nor reconcile (same semantics as opt-in hard-off),
	// staying unreconciled so the next round after unlock re-pulls and applies automatically; recording the blob hash would be mistaken for convergence and skip forever.
	if kind == KindCredential {
		if err := e.requireVault(ctx); err != nil {
			report.PullSkipped++
			report.leftPending = true
			report.warnf(msg.T("Applying credential %s is deferred: the credential vault is locked, and the next sync round will retry automatically after you unlock it"), object.ID)
			return nil
		}
	}
	// An AI or voice profile carrying a key needs the vault just like a credential: stay unreconciled so the next round after unlock applies it.
	if kind == KindAIProfile || kind == KindVoiceProfile {
		var profile struct {
			APIKey string `json:"apiKey"`
		}
		if json.Unmarshal(plaintext, &profile) == nil && profile.APIKey != "" {
			if err := e.requireVault(ctx); err != nil {
				report.PullSkipped++
				// Also keeps this round from pushing the local copy of the same profile back over the pending remote one.
				report.markUnresolvedRef(object.ID)
				if kind == KindVoiceProfile {
					report.warnf(msg.T("Voice input profile %s deferred: the credential vault is locked; it is retried automatically in the next sync after unlocking"), object.ID)
				} else {
					report.warnf(msg.T("AI model profile %s deferred: the credential vault is locked; it is retried automatically in the next sync after unlocking"), object.ID)
				}
				return nil
			}
		}
	}
	report.clock = session.client.clockReading()
	if isFutureRevision(kind, plaintext, time.Now()) {
		redated, handled, err := e.futureObject(ctx, userID, object, localObject{kind, plaintext}, report, optIn)
		if err != nil {
			return err
		}
		if handled {
			report.PullSkipped++
			return nil
		}
		plaintext = redated
	}
	payloadHash, blobHash := objectPayloadHash(plaintext), hashBlob(object.Blob)
	merge, err := e.mergeRemote(ctx, userID, object.ID, kind, plaintext, report)
	if err != nil {
		return err
	}
	base := e.baseOf(ctx, object.ID, kind, plaintext, blobHash)
	applyCtx := ctx
	if merge != nil && merge.plaintext != nil {
		plaintext, applyCtx = merge.plaintext, context.WithValue(ctx, mergedFromKey{}, merge.from)
	}
	delete(report.kept, object.ID)
	if report.compared == nil {
		report.compared = map[string]bool{}
	}
	report.compared[object.ID] = true
	warningsBefore, failuresBefore := len(report.Warnings), report.failures
	applied, identical := false, false
	if merge == nil || !merge.kept {
		applied, identical = e.applyDecryptedObject(applyCtx, object.ID, kind, plaintext, report, userID)
	}
	failed := !applied && !identical && report.failures > failuresBefore
	if failed && !report.hasUnresolvedRef(object.ID) {
		// The local copy did not win, the remote one could not be stored.
		warning := ""
		if len(report.Warnings) > warningsBefore {
			warning = report.Warnings[len(report.Warnings)-1]
		}
		e.applyFailed(userID, object.ID, hashBlobHex(object.Blob), warning)
		report.markUnresolvedRef(object.ID)
	}
	if merge != nil && merge.plaintext != nil && !applied && !identical {
		report.markUnresolvedRef(object.ID) // edited here since; the next round merges again
	} else if !applied && !identical && !failed && !report.hasUnresolvedRef(object.ID) {
		yields, err := e.yieldFuture(ctx, userID, object.ID, localObject{kind, plaintext}, report, optIn)
		if err != nil {
			return err
		}
		if yields {
			applied, identical = e.applyDecryptedObject(ctx, object.ID, kind, plaintext, report, userID)
		}
	}
	if !report.hasUnresolvedRef(object.ID) {
		e.applySettled(userID, object.ID)
	}
	if merge != nil && (applied || !report.hasUnresolvedRef(object.ID)) {
		report.reportMerge(merge)
		if applied && kind == KindSnippet {
			if report.mergedRevisions == nil {
				report.mergedRevisions = map[string]int64{}
			}
			report.mergedRevisions[object.ID] = merge.revision
		}
	}
	report.PullSkipped++
	if applied {
		report.Applied++
		report.PullSkipped--
	}
	switch {
	case report.hasUnresolvedRef(object.ID):
		// Reference-degraded or failed apply: not reconciled. A group, asset or snippet is retried at the end of this pull in case a
		// later object supplies the reference; otherwise the next round re-pulls and recovers once the dependency arrives.
		if (merge == nil || merge.plaintext == nil) && (kind == KindGroup || kind == KindAsset || kind == KindSnippet) {
			if report.degraded == nil {
				report.degraded = map[string]degradedObject{}
			}
			// One pull can return an object twice (by ID, then again from the cursor); keep every warning it added.
			previous := report.degraded[object.ID]
			report.degraded[object.ID] = degradedObject{
				object: object, kind: kind, plaintext: plaintext, applied: applied || previous.applied,
				warnings: append(previous.warnings, report.Warnings[warningsBefore:]...),
			}
		}
	case merge != nil && merge.plaintext != nil:
		// The merged version is still to be sent.
		e.syncStatePut(ctx, userID, object.ID, nil, blobHash, base)
	case applied || identical:
		if kept, ok := report.kept[object.ID]; ok {
			payloadHash, base = kept, nil
			delete(report.compared, object.ID)
		}
		storedHash := e.storedPayloadHash(ctx, object.ID, payloadHash)
		e.syncStatePut(ctx, userID, object.ID, &storedHash, blobHash, base)
	default:
		e.syncStatePut(ctx, userID, object.ID, nil, blobHash, base)
	}
	return nil
}

// settleDegradedRefs re-applies the groups, assets and snippets this round applied with a cleared reference once the
// referenced object has arrived later in the same round, through the same degraded-form restore the next round
// would use. A restored object is reconciled, and the warning that called its reference cleared is withdrawn.
// It repeats while it makes progress, so a chain of such references settles in one round.
func (e *Engine) settleDegradedRefs(ctx context.Context, userID string, report *SyncReport) {
	for progress := true; progress && len(report.degraded) > 0; {
		progress = false
		for _, id := range slices.Sorted(maps.Keys(report.degraded)) {
			pending := report.degraded[id]
			// A scratch report: an object whose reference is still missing must not warn or count again.
			retry := &SyncReport{}
			applied, identical := e.applyDecryptedObject(ctx, id, pending.kind, pending.plaintext, retry, userID)
			if retry.hasUnresolvedRef(id) || (!applied && !identical) {
				continue
			}
			progress = true
			delete(report.degraded, id)
			delete(report.unresolvedRefs, id)
			e.applySettled(userID, id)
			for kind := range retry.changedKinds {
				report.markChanged(kind)
			}
			if applied && !pending.applied {
				report.Applied++
				report.PullSkipped--
			}
			for _, warning := range pending.warnings {
				if index := slices.Index(report.Warnings, warning); index >= 0 {
					report.Warnings = slices.Delete(report.Warnings, index, index+1)
				}
			}
			for _, warning := range retry.Warnings {
				report.warnf("%s", warning)
			}
			payloadHash := e.storedPayloadHash(ctx, id, objectPayloadHash(pending.plaintext))
			blobHash := hashBlob(pending.object.Blob)
			e.syncStatePut(ctx, userID, id, &payloadHash, blobHash, e.baseOf(ctx, id, pending.kind, pending.plaintext, blobHash))
		}
	}
}

// quarantineObject records the blob hash of an undecryptable object to avoid re-pulling it every round and prevent an automatic local push from overwriting it.
func (e *Engine) quarantineObject(ctx context.Context, userID, objectID string, blobHash [32]byte) error {
	payloadHash := quarantineMarker()
	if err := e.syncStatePut(ctx, userID, objectID, &payloadHash, blobHash, nil); err != nil {
		e.logger.Warn("sync quarantine record failed", "error", err)
		return err
	}
	return nil
}

func (e *Engine) applyGroupObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload groupObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Group data is corrupted: %v"), err)
		return false, false
	}
	local, err := e.store.GroupGet(ctx, payload.ID)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check group %s: %v"), payload.ID, err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for group %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	payload = normalizeGroupDefaults(payload)
	parentID := payload.ParentID
	unresolvedParent := false
	if parentID != nil {
		if *parentID == "" {
			parentID = nil
		} else if _, err := e.store.GroupGet(ctx, *parentID); isNotFound(err) {
			parentID = nil
			deleted, found, tombstoneErr := e.syncTombstoneGet(ctx, *payload.ParentID)
			if tombstoneErr != nil {
				report.warnf(msg.T("Unable to check the parent deletion marker of group %s: %v"), payload.ID, tombstoneErr)
				return false, false
			}
			unresolvedParent = !found || deleted.Kind != KindGroup || deleted.DeletedAt < payload.UpdatedAt
			if unresolvedParent {
				report.notef(msg.T("The parent %s of group %s has not been synced yet; imported as a top-level group for now and restored automatically once the parent arrives"), *payload.ParentID, payload.ID)
			} else {
				report.notef(msg.T("The parent %s of group %s has been deleted; imported as a top-level group"), *payload.ParentID, payload.ID)
			}
		} else if err != nil {
			report.warnf(msg.T("Unable to check the parent of group %s: %v"), payload.ID, err)
			return false, false
		}
	}
	// A default credential that has not synced yet is cleared like an asset's, and restored once it arrives.
	missingCred, unresolvedCred := false, false
	if payload.DefaultCredID != nil {
		if credential, err := e.arrivedCredential(ctx, payload.DefaultCredID, payload.UpdatedAt); err == nil && credential.id == nil {
			missingCred, unresolvedCred = true, credential.pending != nil
			report.notef(msg.T("The default credential %s of group %s has not been synced to this machine yet; the reference was cleared temporarily and will be restored automatically after the credential syncs"), *payload.DefaultCredID, payload.ID)
		} else if err != nil {
			report.warnf(msg.T("Unable to check the default credential of group %s: %v"), payload.ID, err)
			return false, false
		}
	}
	if exists {
		localPayload, err := marshalObject(groupObjectFromRow(local))
		if err != nil {
			report.warnf(msg.T("Failed to encode local data for group %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			if unresolvedParent || unresolvedCred {
				report.markUnresolvedRef(payload.ID)
			}
			return false, true
		}
		// Peers that predate group defaults drop the fields when they re-publish a group they only received, at the
		// same revision. That echo must not erase the defaults here; a genuinely newer edit still wins.
		if payload.UpdatedAt == local.UpdatedAt && !payload.hasDefaults() && groupObjectFromRow(local).hasDefaults() {
			stripped := groupObjectFromRow(local)
			stripped.DefaultUsername, stripped.DefaultAuthKind, stripped.DefaultKeyPath = nil, nil, nil
			stripped.DefaultCredID, stripped.DefaultJumpAssetID = nil, nil
			if strippedPayload, err := marshalObject(stripped); err == nil && bytes.Equal(strippedPayload, plaintext) {
				return false, true
			}
		}
		// The local row may be the reference-degraded form of the remote payload (parent or credential not yet
		// present when it was applied). The degraded form is not a user edit and bypasses the revision contest.
		degradedLocal := false
		for _, dropParent := range []bool{true, false} {
			for _, dropCred := range []bool{true, false} {
				if !dropParent && !dropCred {
					continue
				}
				degraded := payload
				if dropParent {
					degraded.ParentID = nil
				}
				if dropCred {
					degraded.DefaultCredID = nil
				}
				degradedPayload, err := marshalObject(degraded)
				if err != nil {
					report.warnf(msg.T("Failed to encode the compatibility format of group %s: %v"), payload.ID, err)
					return false, false
				}
				if bytes.Equal(degradedPayload, localPayload) {
					degradedLocal = true
				}
			}
		}
		if lost, whole := lostReferences(local, payload); !degradedLocal && lost.any() && reflect.DeepEqual(whole, payload) {
			return e.keepReferences(payload.ID, localPayload, lost, report, func() error {
				row := groupObjectFromRow(local)
				row.UpdatedAt++
				row.ParentID, row.DefaultCredID = local.ParentID, local.DefaultCredID
				row.pendingParentID, row.pendingCredID, row.pendingJumpAssetID = local.PendingParentID, local.PendingDefaultCredID, local.PendingDefaultJumpAssetID
				return e.groupUpsert(ctx, row, local.ParentID, &local)
			})
		}
		if !degradedLocal && !remoteTakes(ctx, payload.UpdatedAt, local.UpdatedAt, plaintext, localPayload) {
			return false, false
		}
	}
	if unresolvedCred {
		payload.pendingCredID = payload.DefaultCredID
	}
	if missingCred {
		payload.DefaultCredID = nil
	}
	if unresolvedParent {
		payload.pendingParentID = payload.ParentID
	}
	if parentID != nil {
		parents, err := e.groupParents(ctx)
		if err != nil {
			report.warnf(msg.T("Unable to read the local group topology: %v"), err)
			return false, false
		}
		switch mergedGroupTopology(payload.ID, parentID, parents) {
		case groupTopologyCycle:
			report.warnf(msg.T("The parent of group %s would form a cycle after merging; imported as a top-level group"), payload.ID)
			parentID = nil
		case groupTopologyTooDeep:
			report.warnf(msg.T("The merged ancestor chain of group %s exceeds 64 levels; imported as a top-level group"), payload.ID)
			parentID = nil
		}
	}
	var snapshot *store.AssetGroupRow
	if exists {
		snapshot = &local
	}
	if err := e.groupUpsert(ctx, payload, parentID, snapshot); err != nil {
		report.warnf(msg.T("Failed to apply group %s: %v"), payload.ID, err)
		return false, false
	}
	if unresolvedParent || unresolvedCred {
		report.markUnresolvedRef(payload.ID)
	}
	return true, false
}

// normalizeGroupDefaults turns blank default fields into absent ones.
func normalizeGroupDefaults(payload groupObject) groupObject {
	for _, field := range []**string{&payload.DefaultUsername, &payload.DefaultAuthKind, &payload.DefaultKeyPath, &payload.DefaultCredID, &payload.DefaultJumpAssetID} {
		if *field != nil && strings.TrimSpace(**field) == "" {
			*field = nil
		}
	}
	return payload
}

// groupUpsert mirrors store.GroupUpsert semantics and clears the same-ID deletion tombstone in the same transaction:
// once a newer group beats an old tombstone, no tombstone that could roll back the object may remain.
// The write binds to the snapshot the LWW decision was made on (nil for a group that did not exist locally).
func (e *Engine) groupUpsert(ctx context.Context, payload groupObject, parentID *string, snapshot *store.AssetGroupRow) error {
	if err := store.EnsureID(payload.ID); err != nil {
		return err
	}
	if strings.TrimSpace(payload.Name) == "" {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The group name cannot be empty"))
	}
	return e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return e.groupUpsertTxBound(ctx, tx, payload, parentID, snapshot)
	})
}

// groupUpsertTxBound writes one group inside a transaction with the write bound to the
// caller's snapshot: the planner's equal-revision winner lands while a concurrent local
// write is never overwritten (the conflict leaves the object unreconciled for the next
// round). The explicit bundle import passes the pre-import snapshot, and its second
// topology pass passes the first pass's written content.
func (e *Engine) groupUpsertTxBound(ctx context.Context, tx *gorm.DB, payload groupObject, parentID *string, snapshot *store.AssetGroupRow) error {
	row := groupRowFromObject(ctx, payload, parentID)
	if snapshot == nil {
		if err := store.UpsertOwnerGuardedExpected(ctx, tx, row, groupWriteColumns, 0); err != nil {
			return err
		}
	} else {
		if _, err := store.UpsertOwnerGuardedExpectedContent(ctx, tx, row, groupWriteColumns, snapshot); err != nil {
			return err
		}
	}
	tombstone := e.store.Query().SyncTombstone
	if _, err := store.QueryOn(e.store.GORM(), tx, tombstone.WithContext(ctx)).
		Where(tombstone.ID.Eq(payload.ID)).
		Where(ownerConditions(ctx, tombstone.TableName())...).
		Delete(); err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return nil
}

var groupWriteColumns = []string{
	"parent_id", "name", "sort", "updated_at",
	"default_username", "default_auth_kind", "default_key_path", "default_cred_id", "default_jump_asset_id",
	"pending_parent_id", "pending_default_cred_id", "pending_default_jump_asset_id",
}

func groupRowFromObject(ctx context.Context, payload groupObject, parentID *string) *store.AssetGroupRow {
	payload = normalizeGroupDefaults(payload)
	return &store.AssetGroupRow{
		ID: payload.ID, ParentID: parentID, Name: strings.TrimSpace(payload.Name), Sort: payload.Sort,
		CreatedAt: payload.CreatedAt, UpdatedAt: payload.UpdatedAt, OwnerID: ipc.OwnerID(ctx),
		DefaultUsername: payload.DefaultUsername, DefaultAuthKind: payload.DefaultAuthKind, DefaultKeyPath: payload.DefaultKeyPath,
		DefaultCredID: payload.DefaultCredID, DefaultJumpAssetID: payload.DefaultJumpAssetID,
		PendingParentID: payload.pendingParentID, PendingDefaultCredID: payload.pendingCredID, PendingDefaultJumpAssetID: payload.pendingJumpAssetID,
	}
}

func (e *Engine) groupParents(ctx context.Context) (map[string]*string, error) {
	groups, err := e.store.GroupList(ctx)
	if err != nil {
		return nil, err
	}
	parents := make(map[string]*string, len(groups))
	for _, group := range groups {
		parents[group.ID] = group.ParentID
	}
	return parents, nil
}

func sameReference(a, b *string) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// strippedAsset reports whether stripped is whole without one or both of its references and nothing else changed, the
// time of the last change included.
func strippedAsset(whole, stripped assetObject) bool {
	lost := whole.GroupID != nil && stripped.GroupID == nil || whole.CredID != nil && stripped.CredID == nil
	if stripped.GroupID == nil {
		whole.GroupID = nil
	}
	if stripped.CredID == nil {
		whole.CredID = nil
	}
	return lost && reflect.DeepEqual(whole, stripped)
}

func strippedSnippet(whole, stripped snippetObject) bool {
	lost := whole.GroupID != nil && stripped.GroupID == nil
	whole.GroupID = nil
	return lost && reflect.DeepEqual(whole, stripped)
}

// lostReference tells what an incomplete copy lacks: a parent group or something else whose target is on this device,
// or only targets this device waits for itself.
type lostReference struct{ parent, resolved, waiting bool }

func (l *lostReference) add(whole, stripped, resolved *string, parent bool) (lost bool) {
	switch {
	case whole == nil || stripped != nil:
		return false
	case resolved == nil:
		l.waiting = true
	case parent:
		l.parent = true
	default:
		l.resolved = true
	}
	return true
}

func (l *lostReference) any() bool { return l.parent || l.resolved || l.waiting }

// lostReferences returns the references a group payload lacks and the local payload without them.
func lostReferences(local store.AssetGroupRow, payload groupObject) (lost lostReference, rest groupObject) {
	rest = groupObjectFromRow(local)
	if lost.add(rest.ParentID, payload.ParentID, local.ParentID, true) {
		rest.ParentID = nil
	}
	if lost.add(rest.DefaultCredID, payload.DefaultCredID, local.DefaultCredID, false) {
		rest.DefaultCredID = nil
	}
	return lost, rest
}

type keptReference struct {
	count int
	last  time.Time
}

const (
	keptReferenceBurst = 3
	keptReferencePause = time.Minute
)

// keepReferences answers an object that differs from the local one only by missing references, at the same time of the
// last change. Every edit sets a new time, and so does the deletion of a group or credential for everything that refers
// to it, so this is what a release before 2.1 pushes: after the object arrived before its group or credential, and
// also after one of those releases deleted the credential. In the second case the marker of the deletion clears the
// reference again.
//
// With a target of a missing reference on this device the local form stays and gets a newer time, which those releases
// accept. A device whose own reference still waits must not answer: the target may be gone for good, and the other
// device would clear it again without end. It keeps the reference to itself and records the object as reconciled; once
// the target arrives, settlePendingReferences has the object compared again.
//
// An older device that cannot open its vault clears the reference each time, so after a few answers they pause. A
// parent group is then left alone: the other device may have cleared it because of a cycle, which no answer resolves.
func (e *Engine) keepReferences(id string, local []byte, lost lostReference, report *SyncReport, write func() error) (applied, identical bool) {
	answers := e.keptReferences[id]
	exhausted := answers.count >= keptReferenceBurst
	if !lost.resolved && (!lost.parent || exhausted) {
		if report.kept == nil {
			report.kept = map[string]string{}
		}
		report.kept[id] = objectPayloadHash(local)
		return false, true
	}
	if exhausted && time.Since(answers.last) < keptReferencePause {
		report.markUnresolvedRef(id)
		return false, false
	}
	if err := write(); err != nil {
		if !errors.Is(err, store.ErrWriteConflict) {
			e.logger.Warn("sync could not keep the references of an object", "id", id, "error", err)
		}
		report.markUnresolvedRef(id)
		return false, false
	}
	if e.keptReferences == nil {
		e.keptReferences = map[string]keptReference{}
	}
	e.keptReferences[id] = keptReference{count: answers.count + 1, last: time.Now()}
	return true, false
}

// assetObjectFromRow builds the sync payload of an asset. A reference that is still to arrive counts as set, so an edit
// made here meanwhile does not remove it from the account; groups and snippets do the same.
func assetObjectFromRow(row store.AssetRow) assetObject {
	return assetObject{
		ID: row.ID, GroupID: cmp.Or(row.GroupID, row.PendingGroupID), Kind: row.Kind, Name: row.Name,
		Host: row.Host, Port: row.Port, Username: row.Username, AuthKind: row.AuthKind,
		KeyPath: row.KeyPath, CredID: cmp.Or(row.CredID, row.PendingCredID), OptionsJSON: row.OptionsJSON,
		Tags: row.Tags, Note: row.Note, Sort: row.Sort, CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt, DeletedAt: row.DeletedAt,
	}
}

func (e *Engine) applyAssetObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload assetObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("The asset data is corrupted: %v"), err)
		return false, false
	}
	if payload.ID == store.BuiltinLocalAssetID {
		report.notef("%s", msg.T("The built-in \"This device\" does not accept sync overwrites"))
		return false, false
	}
	local, err := e.store.AssetGet(ctx, payload.ID)
	exists, degraded := err == nil, false
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check asset %s: %v"), payload.ID, err)
		return false, false
	}
	group, err := e.arrivedGroup(ctx, payload.GroupID, payload.UpdatedAt)
	if err != nil {
		report.warnf(msg.T("Unable to check the group of asset %s: %v"), payload.ID, err)
		return false, false
	}
	credential, err := e.arrivedCredential(ctx, payload.CredID, payload.UpdatedAt)
	if err != nil {
		report.warnf(msg.T("Unable to check the credential of asset %s: %v"), payload.ID, err)
		return false, false
	}
	pending := group.pending != nil || credential.pending != nil
	if exists {
		if local.Builtin {
			return false, false
		}
		localObject := assetObjectFromRow(local)
		localPayload, err := marshalObject(localObject)
		if err != nil {
			report.warnf(msg.T("Failed to encode the local data of asset %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			if pending {
				report.markUnresolvedRef(payload.ID)
			}
			return false, true
		}
		// Local may be the reference-degraded form that a release before 2.1 stored: the group or the credential had not
		// arrived when it was applied. That is not a user edit and does not take part in the revision contest.
		if degraded = strippedAsset(payload, localObject); !degraded {
			if strippedAsset(localObject, payload) {
				row := local
				row.UpdatedAt = objectRevision(local.UpdatedAt, local.DeletedAt) + 1
				var lost lostReference
				lost.add(localObject.GroupID, payload.GroupID, local.GroupID, false)
				lost.add(localObject.CredID, payload.CredID, local.CredID, false)
				return e.keepReferences(payload.ID, localPayload, lost, report, func() error {
					_, err := e.store.AssetUpsertGuarded(ctx, row, &local)
					return err
				})
			}
			if !remoteTakes(ctx, objectRevision(payload.UpdatedAt, payload.DeletedAt), objectRevision(local.UpdatedAt, local.DeletedAt), plaintext, localPayload) {
				return false, false
			}
		}
	}
	row := store.AssetRow{
		ID: payload.ID, GroupID: group.id, PendingGroupID: group.pending, Kind: payload.Kind, Name: payload.Name,
		Host: payload.Host, Port: payload.Port, Username: payload.Username, AuthKind: payload.AuthKind,
		KeyPath: payload.KeyPath, CredID: credential.id, PendingCredID: credential.pending, OptionsJSON: payload.OptionsJSON,
		Tags: payload.Tags, Note: payload.Note, Sort: payload.Sort, CreatedAt: payload.CreatedAt,
		UpdatedAt: payload.UpdatedAt, DeletedAt: payload.DeletedAt,
	}
	if pending {
		report.markUnresolvedRef(payload.ID)
	}
	if degraded && sameReference(row.GroupID, local.GroupID) && sameReference(row.CredID, local.CredID) &&
		sameReference(row.PendingGroupID, local.PendingGroupID) && sameReference(row.PendingCredID, local.PendingCredID) {
		return false, false // nothing arrived since
	}
	if !degraded {
		if credential.pending != nil {
			report.warnf(msg.T("Asset %s references credential %s, which has not been synced to this device yet. The reference was cleared for now and will be restored after the credential syncs."), payload.ID, *credential.pending)
		}
		if group.pending != nil {
			report.warnf(msg.T("Asset %s references group %s, which has not been synced to this device yet. The reference was cleared for now and will be restored after the group syncs."), payload.ID, *group.pending)
		} else if group.id == nil && payload.GroupID != nil && *payload.GroupID != "" {
			report.warnf(msg.T("Asset %s references group %s, which does not exist, so the reference was cleared"), payload.ID, *payload.GroupID)
		}
	}
	// The LWW decision above was made against the local snapshot; the guarded upsert
	// lands only when that snapshot is still current, so a concurrent reconciler or
	// user write is never silently overwritten. A conflict leaves the object
	// unreconciled: the next round re-pulls and re-decides on the fresh state.
	var base *store.AssetRow
	if exists {
		base = &local
	}
	if _, err := e.store.AssetUpsertGuarded(ctx, row, base); err != nil {
		if errors.Is(err, store.ErrWriteConflict) {
			report.warnf(msg.T("Asset %s was updated on this device and was not overwritten this time. It will be merged again in the next sync round."), payload.ID)
			return false, false
		}
		report.warnf(msg.T("Failed to apply asset %s: %v"), payload.ID, err)
		return false, false
	}
	if warning := store.ServerSSHAssetWarning(ctx, row); warning != "" {
		report.warnf("%s", warning)
	}
	return true, false
}

func (e *Engine) applyCredentialObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload credentialObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Credential data is corrupted: %v"), err)
		return false, false
	}
	if err := e.requireVault(ctx); err != nil {
		report.warnf(msg.T("Credential %s requires the credential vault to be unlocked before it can be applied: %v"), payload.ID, err)
		return false, false
	}
	local, err := e.store.CredentialGetRow(ctx, payload.ID)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check credential %s: %v"), payload.ID, err)
		return false, false
	}
	if tombstone, err := e.store.CredentialTombstoneGet(ctx, payload.ID); err == nil && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	} else if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check the deletion marker for credential %s: %v"), payload.ID, err)
		return false, false
	}
	if exists {
		secret, err := e.vault.DecryptCredentialString(ctx, local)
		if err != nil {
			report.warnf(msg.T("Failed to decrypt credential %s locally: %v"), payload.ID, err)
			return false, false
		}
		localPayload, err := marshalObject(credentialObject{
			ID: local.ID, Name: local.Name, Kind: local.Kind, Secret: secret, UpdatedAt: local.UpdatedAt,
		})
		if err != nil {
			report.warnf(msg.T("Failed to encode local data for credential %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.UpdatedAt, plaintext, localPayload) {
			return false, false
		}
	}
	nonce, blob, err := e.vault.EncryptCredential(ctx, payload.Secret)
	if err != nil {
		report.warnf(msg.T("Failed to re-encrypt credential %s: %v"), payload.ID, err)
		return false, false
	}
	var snapshot *store.CredentialRow
	if exists {
		snapshot = &local
	}
	if err := e.credentialUpsert(ctx, payload, nonce, blob, snapshot); err != nil {
		report.warnf(msg.T("Failed to apply credential %s: %v"), payload.ID, err)
		return false, false
	}
	return true, false
}

// credentialUpsert mirrors store.CredentialPut but preserves the peer revision: the store layer writes updated_at with the local clock,
// while sync payload hashing goes by the revision, which must be preserved verbatim for idempotent reconciliation.
// The write binds to the snapshot the LWW decision was made on (nil for a credential that did not exist locally):
// the planner's equal-revision winner lands only while that snapshot is still current, and a concurrent local
// write is never overwritten — the conflict leaves the object unreconciled for the next round to re-decide.
// The write and the deletion-tombstone clearing share one transaction: once a newer credential beats an old tombstone, no tombstone that could roll back the object may remain.
func (e *Engine) credentialUpsert(ctx context.Context, payload credentialObject, nonce, blob []byte, snapshot *store.CredentialRow) error {
	return e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, err := e.credentialUpsertTxBound(ctx, tx, payload, nonce, blob, snapshot)
		return err
	})
}

// credentialUpsertTxBound is the snapshot-bound credential write: an existing row is
// updated only when its content still equals the snapshot's, and a new row is inserted
// only when it is still absent. The explicit bundle import passes the pre-import snapshot
// so a later local credential write is never blindly overwritten. The boolean result
// reports whether the write actually landed; a false nil-error result is a genuine
// idempotent replay (the snapshot already carried the target content), which the caller
// must not record as a write of its own.
func (e *Engine) credentialUpsertTxBound(ctx context.Context, tx *gorm.DB, payload credentialObject, nonce, blob []byte, snapshot *store.CredentialRow) (bool, error) {
	row := &store.CredentialRow{ID: payload.ID, Name: payload.Name, Kind: payload.Kind, Cipher: store.CipherAES256GCM, Nonce: nonce, Blob: blob, KEKHint: e.vault.KEKHint(), CreatedAt: payload.UpdatedAt, UpdatedAt: payload.UpdatedAt, OwnerID: ipc.OwnerID(ctx)}
	landed := true
	if snapshot == nil {
		if err := store.UpsertOwnerGuardedExpected(ctx, tx, row, []string{"name", "kind", "cipher", "nonce", "blob", "kek_hint", "updated_at"}, 0); err != nil {
			return false, err
		}
	} else {
		var err error
		if landed, err = store.UpsertOwnerGuardedExpectedContent(ctx, tx, row, []string{"name", "kind", "cipher", "nonce", "blob", "kek_hint", "updated_at"}, snapshot); err != nil {
			return false, err
		}
	}
	tombstone := e.store.Query().CredentialTombstone
	if _, err := store.QueryOn(e.store.GORM(), tx, tombstone.WithContext(ctx)).
		Where(tombstone.ID.Eq(payload.ID)).
		Where(ownerConditions(ctx, tombstone.TableName())...).
		Delete(); err != nil {
		return false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return landed, nil
}

// snippetObjectFromRow builds the sync payload of a snippet. It carries only the original field set, so a
// multi-step snippet reads as a single-step one (body = commands joined by newlines) to clients that predate
// steps; the steps travel in the snippet_steps companion object.
func snippetObjectFromRow(row store.SnippetRow) snippetObject {
	return snippetObject{
		ID: row.ID, GroupID: cmp.Or(row.GroupID, row.PendingGroupID), Name: row.Name, Body: row.Body,
		Sort: row.Sort, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

// snippetRowFromObject builds the row of a received snippet payload. Steps and description are not part of the
// payload; the caller decides what happens to the local ones.
func snippetRowFromObject(payload snippetObject) store.SnippetRow {
	return store.SnippetRow{
		ID: payload.ID, GroupID: payload.GroupID, Name: payload.Name, Body: payload.Body,
		Sort: payload.Sort, CreatedAt: payload.CreatedAt, UpdatedAt: payload.UpdatedAt,
	}
}

func (e *Engine) applySnippetObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload snippetObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("The snippet data is corrupted: %v"), err)
		return false, false
	}
	row := snippetRowFromObject(payload)
	local, err := e.store.SnippetGet(ctx, payload.ID)
	exists, degraded := err == nil, false
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check snippet %s: %v"), payload.ID, err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for snippet %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	group, err := e.arrivedGroup(ctx, payload.GroupID, payload.UpdatedAt)
	if err != nil {
		report.warnf(msg.T("Unable to check the group of snippet %s: %v"), payload.ID, err)
		return false, false
	}
	row.GroupID, row.PendingGroupID = group.id, group.pending
	if exists {
		localObject := snippetObjectFromRow(local)
		localPayload, err := marshalObject(localObject)
		if err != nil {
			report.warnf(msg.T("Failed to encode the local data of snippet %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			if group.pending != nil {
				report.markUnresolvedRef(payload.ID)
			}
			return false, true
		}
		if degraded = strippedSnippet(payload, localObject); !degraded {
			if strippedSnippet(localObject, payload) {
				row := local
				row.UpdatedAt++
				var lost lostReference
				lost.add(localObject.GroupID, payload.GroupID, local.GroupID, false)
				return e.keepReferences(payload.ID, localPayload, lost, report, func() error { return e.snippetUpsert(ctx, row, &local) })
			}
			if !remoteTakes(ctx, payload.UpdatedAt, local.UpdatedAt, plaintext, localPayload) {
				return false, false
			}
		}
	}
	if group.pending != nil {
		report.markUnresolvedRef(payload.ID)
	}
	if degraded && row.GroupID == nil && sameReference(row.PendingGroupID, local.PendingGroupID) {
		return false, false // nothing arrived since
	}
	if group.pending != nil {
		report.warnf(msg.T("Snippet %s references group %s, which has not been synced to this device yet. The reference was cleared for now and will be restored after the group syncs."), payload.ID, *group.pending)
	} else if group.id == nil && payload.GroupID != nil && *payload.GroupID != "" {
		report.warnf(msg.T("Group %s referenced by snippet %s does not exist, so the reference was cleared"), *payload.GroupID, payload.ID)
	}
	var snapshot *store.SnippetRow
	if exists {
		snapshot = &local
		row.Description, row.Steps = keptSnippetSteps(local, row.Body)
	}
	if err := e.snippetUpsert(ctx, row, snapshot); err != nil {
		report.warnf(msg.T("Failed to apply snippet %s: %v"), payload.ID, err)
		return false, false
	}
	return true, false
}

func (e *Engine) applyTombstoneObject(ctx context.Context, objectID string, plaintext []byte, report *SyncReport, userID string) (bool, bool) {
	var payload tombstoneObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Deletion marker data is corrupted: %v"), err)
		return false, false
	}
	target, ok := lookupKind(payload.TargetKind)
	if !ok || target.applyTombstone == nil {
		report.warnf(msg.T("The target kind %s of the deletion marker object is not supported"), payload.TargetKind)
		return false, false
	}
	applied, identical := target.applyTombstone(e, ctx, objectID, payload, report, userID)
	if applied {
		report.markChanged(target.kind)
	}
	return applied, identical
}

func (e *Engine) applyGroupTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	local, err := e.store.GroupGet(ctx, objectID)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check group %s: %v"), objectID, err)
		return false, false
	}
	if exists && local.UpdatedAt > deletedAt {
		return false, false
	}
	if exists {
		if err := e.store.GroupDeleteAt(ctx, objectID, deletedAt); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for group %s: %v"), objectID, err)
			return false, false
		}
	} else if err := e.syncTombstonePut(ctx, objectID, KindGroup, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for group %s: %v"), objectID, err)
		return false, false
	}
	return true, false
}

func (e *Engine) applySnippetTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	local, err := e.store.SnippetGet(ctx, objectID)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check snippet %s: %v"), objectID, err)
		return false, false
	}
	if exists && local.UpdatedAt > deletedAt {
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindSnippet, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker of snippet %s: %v"), objectID, err)
		return false, false
	}
	if exists {
		if err := e.store.SnippetDeleteSynced(ctx, objectID); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for snippet %s: %v"), objectID, err)
			return false, false
		}
	}
	return true, false
}

func (e *Engine) applyCredentialTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	local, err := e.store.CredentialGetRow(ctx, objectID)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check credential %s: %v"), objectID, err)
		return false, false
	}
	if exists && local.UpdatedAt > deletedAt {
		return false, false
	}
	if exists {
		if err := e.store.CredentialDeleteRow(ctx, objectID, deletedAt); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for credential %s: %v"), objectID, err)
			return false, false
		}
	}
	if err := e.store.CredentialTombstonePut(ctx, objectID, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for credential %s: %v"), objectID, err)
		return false, false
	}
	return true, false
}

func (e *Engine) applyTranscriptTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	local, err := e.store.TranscriptGet(ctx, objectID)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check session recording %s: %v"), objectID, err)
		return false, false
	}
	if exists && !local.SyncOptIn {
		// Local opt-out record is kept: treated as reconciled with the remote tombstone; the local copy does not participate in pushes.
		return false, true
	}
	if exists && local.Starred {
		// Another device deleted its copy (often by its own cleanup); the star keeps this one, now as a local-only record.
		if err := e.store.TranscriptKeepLocal(ctx, objectID); err != nil {
			report.warnf(msg.T("Session recording %s is starred, but keeping the local copy failed: %v"), objectID, err)
			return false, false
		}
		if err := e.syncTombstonePut(ctx, objectID, KindTranscript, deletedAt); err != nil {
			report.warnf(msg.T("Failed to record the deletion marker for session recording %s: %v"), objectID, err)
			return false, false
		}
		return false, true
	}
	if err := e.syncTombstonePut(ctx, objectID, KindTranscript, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for session recording %s: %v"), objectID, err)
		return false, false
	}
	if exists {
		transcript := e.store.Query().TranscriptRow
		if _, err := transcript.WithContext(ctx).
			Where(transcript.ID.Eq(objectID)).
			Where(ownerConditions(ctx, transcript.TableName())...).
			Delete(); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for session recording %s: %v"), objectID, err)
			return false, false
		}
	}
	return true, false
}

func (e *Engine) applyTranscriptObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload transcriptObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Session recording data is corrupted: %v"), err)
		return false, false
	}
	if payload.EndedAt <= 0 {
		report.warnf(msg.T("Session recording %s has not ended; not synced"), payload.ID)
		return false, false
	}
	if _, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for session recording %s: %v"), payload.ID, err)
		return false, false
	} else if found {
		return false, false
	}
	local, err := e.store.TranscriptGet(ctx, payload.ID)
	exists := err == nil
	if err != nil && !isNotFound(err) {
		report.warnf(msg.T("Unable to check session recording %s: %v"), payload.ID, err)
		return false, false
	}
	if exists {
		if local.ContentOmitted && !payload.ContentOmitted && len(payload.Content) > 0 {
			if err := e.upgradeTranscriptContent(ctx, local.ID, payload); err != nil {
				report.warnf(msg.T("Failed to complete the content of session recording %s: %v"), payload.ID, err)
				return false, false
			}
			return true, false
		}
		// Transcript content is immutable: an existing local copy counts as identical.
		return false, true
	}
	row := store.TranscriptRow{
		ID: payload.ID, SessionID: payload.SessionID, AssetID: payload.AssetID,
		AssetName: payload.AssetName, AssetKind: payload.AssetKind,
		StartedAt: payload.StartedAt, EndedAt: &payload.EndedAt,
		Bytes: payload.Bytes, Chunks: payload.Chunks, Truncated: payload.Truncated,
		ContentOmitted: payload.ContentOmitted,
	}
	chunks := make([]store.TranscriptChunkRow, 0, len(payload.Content))
	for _, chunk := range payload.Content {
		chunks = append(chunks, store.TranscriptChunkRow{Seq: chunk.Seq, TabID: chunk.TabID, TS: chunk.TS, Kind: chunk.Kind, Data: chunk.Data})
	}
	if err := e.store.TranscriptInsertSynced(ctx, row, chunks); err != nil {
		report.warnf(msg.T("Failed to apply session recording %s: %v"), payload.ID, err)
		return false, false
	}
	return true, false
}

func (e *Engine) upgradeTranscriptContent(ctx context.Context, transcriptID string, payload transcriptObject) error {
	return e.store.TranscriptReplaceContent(ctx, transcriptID, payload.Bytes, payload.Chunks, payload.Truncated, chunksToRows(payload.Content))
}

func chunksToRows(chunks []transcriptChunkObject) []store.TranscriptChunkRow {
	rows := make([]store.TranscriptChunkRow, 0, len(chunks))
	for _, chunk := range chunks {
		rows = append(rows, store.TranscriptChunkRow{Seq: chunk.Seq, TabID: chunk.TabID, TS: chunk.TS, Kind: chunk.Kind, Data: chunk.Data})
	}
	return rows
}

func (e *Engine) applyKnownHostObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload knownHostObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Known hosts data is corrupted: %v"), err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for known host %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.AddedAt {
		return false, false
	}
	local, exists, err := e.knownHostByID(ctx, payload.ID)
	if err != nil {
		report.warnf(msg.T("Unable to check known host %s: %v"), payload.ID, err)
		return false, false
	}
	if exists {
		localPayload, err := marshalObject(knownHostObject{
			ID: local.ID, Host: local.Host, Port: local.Port, KeyType: local.KeyType,
			Fingerprint: local.Fingerprint, AddedAt: local.AddedAt,
		})
		if err != nil {
			report.warnf(msg.T("Failed to encode local data for known host %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.AddedAt, local.AddedAt, plaintext, localPayload) {
			return false, false
		}
	}
	// Only one row may exist per (host, port, keyType): same-triple rows with different IDs are decided by LWW,
	// the loser row is deleted and tombstoned at the winner's revision, so multiple devices converge on one object per host.
	displacedID := ""
	if conflict, found, err := e.store.KnownHostGet(ctx, payload.Host, payload.Port, payload.KeyType); err != nil {
		report.warnf(msg.T("Unable to check host, port and key type combination conflicts for known host %s: %v"), payload.ID, err)
		return false, false
	} else if found && conflict.ID != payload.ID {
		conflictPayload, err := marshalObject(knownHostObject{
			ID: conflict.ID, Host: conflict.Host, Port: conflict.Port, KeyType: conflict.KeyType,
			Fingerprint: conflict.Fingerprint, AddedAt: conflict.AddedAt,
		})
		if err != nil {
			report.warnf(msg.T("Failed to encode conflict data for known host %s: %v"), payload.ID, err)
			return false, false
		}
		if !remoteWins(payload.AddedAt, conflict.AddedAt, plaintext, conflictPayload) {
			// The local winner keeps the triple, but the remote loser object still lives on the server: tombstone the loser at the winner's revision so this
			// round's collect/push overwrites it with the tombstone, otherwise the old fingerprint would revive on new devices when the winner is deleted later.
			// A local live row with the same ID (an incarnation with a different triple) cannot coexist with the loser tombstone; yield the original ID before tombstoning.
			var incarnation *store.KnownHostRow
			if exists {
				incarnation = &local
			}
			if err := e.knownHostTombstoneLoser(ctx, payload, incarnation, conflict.AddedAt); err != nil {
				report.warnf(msg.T("Failed to record the deletion marker for known host conflict entry %s: %v"), payload.ID, err)
				return false, false
			}
			return false, false
		}
		displacedID = conflict.ID
	}
	var snapshot *store.KnownHostRow
	if exists {
		snapshot = &local
	}
	if err := e.knownHostUpsert(ctx, payload, displacedID, snapshot); err != nil {
		report.warnf(msg.T("Failed to apply known host %s: %v"), payload.ID, err)
		return false, false
	}
	return true, false
}

// applyKnownHostTombstone distinguishes conflict tombstones from user-initiated deletions: a conflict tombstone carries the original loser triple,
// and a local row with the same ID but a different triple whose revision is not newer is the winning incarnation, which must not be cleared as a user
// deletion - it is safely re-IDed and propagated with this round's collect/push, while the conflict tombstone only clears the original slot.
// Same-triple loser rows and user deletions are cleared by ID.
func (e *Engine) applyKnownHostTombstone(ctx context.Context, objectID string, payload tombstoneObject, report *SyncReport) (bool, bool) {
	local, exists, err := e.knownHostByID(ctx, objectID)
	if err != nil {
		report.warnf(msg.T("Unable to check known host %s: %v"), objectID, err)
		return false, false
	}
	if exists && local.AddedAt > payload.DeletedAt {
		return false, false
	}
	conflict := payload.Host != "" || payload.KeyType != ""
	if exists && conflict && (local.Host != payload.Host || local.Port != payload.Port || local.KeyType != payload.KeyType) {
		newID, err := e.knownHostReincarnationID(&local)
		if err != nil {
			report.warnf(msg.T("Failed to reassign an ID to known host conflict entry %s: %v"), objectID, err)
			return false, false
		}
		err = e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			knownHost := e.store.Query().KnownHostRow
			if _, err := store.QueryOn(e.store.GORM(), tx, knownHost.WithContext(ctx)).
				Where(knownHost.ID.Eq(local.ID)).
				Where(ownerConditions(ctx, knownHost.TableName())...).
				UpdateColumns(map[string]any{"id": newID}); err != nil {
				return err
			}
			return e.knownHostTombstoneRecordTx(ctx, tx, objectID, payload.DeletedAt, &knownHostTombstoneMeta{Host: payload.Host, Port: payload.Port, KeyType: payload.KeyType})
		})
		if err != nil {
			report.warnf(msg.T("Failed to record the deletion marker for the conflict entry of known host %s: %v"), objectID, err)
			return false, false
		}
		return true, false
	}
	err = e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if exists {
			knownHost := e.store.Query().KnownHostRow
			if _, err := store.QueryOn(e.store.GORM(), tx, knownHost.WithContext(ctx)).
				Where(knownHost.ID.Eq(objectID)).
				Where(ownerConditions(ctx, knownHost.TableName())...).
				Delete(); err != nil {
				return err
			}
		}
		var meta *knownHostTombstoneMeta
		if conflict {
			meta = &knownHostTombstoneMeta{Host: payload.Host, Port: payload.Port, KeyType: payload.KeyType}
		}
		return e.knownHostTombstoneRecordTx(ctx, tx, objectID, payload.DeletedAt, meta)
	})
	if err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for known host %s: %v"), objectID, err)
		return false, false
	}
	return true, false
}

func (e *Engine) applyAIProfileObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("Applying AI model profiles requires an account identity: %v"), err)
		return false, false
	}
	var payload aiProfileObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("AI model profile data is corrupted: %v"), err)
		return false, false
	}
	if payload.APIKey != "" {
		if err := e.requireVault(ctx); err != nil {
			report.warnf(msg.T("AI model profile %s requires the credential vault to be unlocked before it can be applied: %v"), payload.ID, err)
			return false, false
		}
	}
	state, revision, _, err := e.aiProfilesLoad(ctx)
	if err != nil {
		report.warnf(msg.T("Unable to read AI model profile %s: %v"), payload.ID, err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for AI model profile %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	local, exists := state.find(payload.ID)
	if exists {
		localKey, err := e.revealAIProfileKey(ctx, local.APIKey)
		if err != nil {
			report.warnf(msg.T("Failed to decrypt AI model profile %s locally: %v"), payload.ID, err)
			return false, false
		}
		local.APIKey = localKey
		localPayload, err := marshalObject(aiProfilePayloadFromRecord(local, local.revision(revision)))
		if err != nil {
			report.warnf(msg.T("Failed to encode local data for AI model profile %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.revision(revision), plaintext, localPayload) {
			report.notef(msg.T("The local changes to AI model profile %s are newer; the local version was kept and will sync to other devices"), payload.ID)
			return false, false
		}
	}
	state.pinLegacyRevisions(revision)
	record := aiProfileRecordFromPayload(payload)
	if record.APIKey != "" {
		envelope, err := e.protectAIProfileKey(ctx, record.APIKey)
		if err != nil {
			report.warnf(msg.T("Failed to re-encrypt AI model profile %s: %v"), payload.ID, err)
			return false, false
		}
		record.APIKey = envelope
	}
	record.Received = local.Received
	if receivesEncrypted(ctx) && (!exists || !sameModelService(payload, local)) {
		record.Received = true
		if state.ActiveID != nil && *state.ActiveID == record.ID {
			state.ActiveID = nil
		}
	}
	state.upsert(record)
	state.ensureActive()
	// The record keeps the remote edit time, so it never looks newer locally. The row time is only the fallback clock
	// of profiles without their own stamp and must not move, except to seed a row that did not exist yet.
	if revision == 0 {
		revision = payload.UpdatedAt
	}
	if err := e.aiProfilesSave(ctx, state, revision, payload.ID); err != nil {
		report.warnf(msg.T("Failed to apply AI model profile %s: %v"), payload.ID, err)
		return false, false
	}
	return true, false
}

// sameModelService reports whether prompts still go to the same place. A new key alone is an ordinary change.
func sameModelService(payload aiProfileObject, local aiProfileRecord) bool {
	proxy := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	return payload.BaseURL == local.BaseURL && payload.Provider == local.Provider && proxy(payload.Proxy) == proxy(local.Proxy)
}

func (e *Engine) applyAIProfileTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("AI model profile deletion markers require an account identity: %v"), err)
		return false, false
	}
	state, revision, _, err := e.aiProfilesLoad(ctx)
	if err != nil {
		report.warnf(msg.T("Unable to read AI model profile %s: %v"), objectID, err)
		return false, false
	}
	local, exists := state.find(objectID)
	if exists && local.revision(revision) > deletedAt {
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindAIProfile, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for AI model profile %s: %v"), objectID, err)
		return false, false
	}
	if exists {
		state.remove(objectID)
		state.pinLegacyRevisions(revision)
		state.ensureActive()
		if err := e.aiProfilesSave(ctx, state, revision, ""); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for AI model profile %s: %v"), objectID, err)
			return false, false
		}
	}
	return true, false
}

func unmarshalObject(plaintext []byte, dst any) error {
	if err := json.Unmarshal(plaintext, dst); err != nil {
		return ipc.WrapError(ipc.CodeBadParam, msg.T("The sync object data is not valid JSON"), err)
	}
	return nil
}

func (e *Engine) requireVault(ctx context.Context) error {
	if e.vault == nil {
		return ipc.NewError(ipc.CodeVaultLocked, msg.T("The credential vault is unavailable; credentials cannot be synced"))
	}
	status := e.vault.Status()
	if !status.Initialized {
		return ipc.NewError(ipc.CodeVaultNotInit, msg.T("The credential vault is not initialized; credentials cannot be synced"))
	}
	if !status.Unlocked {
		return ipc.NewError(ipc.CodeVaultLocked, msg.T("The credential vault is locked; unlock it first"))
	}
	return nil
}

func sortObjectsForPush(objects map[string]localObject) []string {
	ids := make([]string, 0, len(objects))
	for id := range objects {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		left, right := objects[ids[i]], objects[ids[j]]
		if left.kind != right.kind {
			return objectKindRank(left.kind) < objectKindRank(right.kind)
		}
		return ids[i] < ids[j]
	})
	ordered := make([]string, 0, len(ids))
	state := make(map[string]uint8, len(ids))
	var visit func(string)
	visit = func(id string) {
		if state[id] != 0 {
			return
		}
		state[id] = 1
		object := objects[id]
		if object.kind == KindGroup {
			var group groupObject
			if json.Unmarshal(object.plaintext, &group) == nil && group.ParentID != nil {
				if parent, ok := objects[*group.ParentID]; ok && parent.kind == KindGroup {
					visit(*group.ParentID)
				}
			}
		}
		state[id] = 2
		ordered = append(ordered, id)
	}
	for _, id := range ids {
		visit(id)
	}
	return ordered
}

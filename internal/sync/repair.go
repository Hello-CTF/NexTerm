package sync

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const CommandRepairUndecryptable = "sync_repair_undecryptable"

type RepairUndecryptableRequest struct {
	ID               string `json:"id"`
	Action           string `json:"action"`
	UserID           string `json:"userId"`
	CompareToken     string `json:"compareToken"`
	RemoteSeq        int64  `json:"remoteSeq"`
	RemoteBlobHash   string `json:"remoteBlobHash"`
	LocalKind        string `json:"localKind,omitempty"`
	LocalPayloadHash string `json:"localPayloadHash,omitempty"`
}

type RepairUndecryptableResult struct {
	Repaired bool `json:"repaired"`
}

func syncCompareToken(session *remoteSession, optIn kindOptIn) string {
	mac := hmac.New(sha256.New, session.credentialKey())
	_, _ = mac.Write([]byte("nexterm/sync/compare/v1\x00" + session.key + "\x00" + session.userID + "\x00" + session.credentialHash))
	for _, spec := range optInSpecs {
		if optIn[spec.id] {
			_, _ = mac.Write([]byte{1})
		} else {
			_, _ = mac.Write([]byte{0})
		}
	}
	_, _ = mac.Write([]byte(session.revision()))
	return hex.EncodeToString(mac.Sum(nil))
}

func repairStale() error {
	return ipc.NewError(ipc.CodeForbidden, msg.T("The local or server data has changed. Refresh the comparison and confirm again."))
}

// RepairUndecryptable is called only after a desktop user confirms one compare row. It rechecks
// the current account, DEK, opt-in settings, local copy and cloud ciphertext before a CAS write.
func (s *Service) RepairUndecryptable(ctx context.Context, request RepairUndecryptableRequest) (_ RepairUndecryptableResult, returnErr error) {
	defer func() {
		if errors.Is(returnErr, errHeadMismatch) {
			returnErr = repairStale()
		}
	}()
	if err := s.requireDesktop(); err != nil {
		return RepairUndecryptableResult{}, err
	}
	if !validObjectID(request.ID) || request.RemoteSeq <= 0 || len(request.RemoteBlobHash) != 64 ||
		(request.Action != "restore-local" && request.Action != "clear-cloud") {
		return RepairUndecryptableResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("The repair parameters are invalid; refresh the comparison result"))
	}
	if request.Action == "restore-local" && (request.LocalKind == "" || len(request.LocalPayloadHash) != 64) {
		return RepairUndecryptableResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("The checksum information of the local copy is incomplete"))
	}
	if request.Action == "clear-cloud" && (request.LocalKind != "" || request.LocalPayloadHash != "") {
		return RepairUndecryptableResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("A local copy cannot be provided when clearing the server copy"))
	}

	// Sync rounds and link writes run under engine.opMu, so holding it keeps
	// them from racing this repair; the link is read after acquiring it.
	s.engine.opMu.Lock()
	defer s.engine.opMu.Unlock()

	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	if secret.URL == "" || secret.Username == "" || secret.Password == "" {
		return RepairUndecryptableResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("A sync link requires the URL, username and passphrase to be configured together"))
	}
	session, err := s.engine.ensureSession(ctx, remoteConfigFromSecret(secret))
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	currentUserID, err := session.client.me(ctx)
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	if currentUserID != session.userID {
		return RepairUndecryptableResult{}, repairStale()
	}
	if err := session.verify(ctx, remoteConfigFromSecret(secret), session); err != nil {
		return RepairUndecryptableResult{}, err
	}
	optIn, err := s.engine.loadKindOptIn(ctx, session.userID)
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	expectedToken := syncCompareToken(session, optIn)
	if session.userID != request.UserID || subtle.ConstantTimeCompare([]byte(expectedToken), []byte(request.CompareToken)) != 1 {
		return RepairUndecryptableResult{}, repairStale()
	}
	idsResponse, err := session.list(ctx, "")
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	var entry IDEntry
	found := false
	for _, candidate := range idsResponse.Entries {
		if candidate.ID == request.ID || candidate.ID == session.listedID(request.ID) {
			entry = candidate
			found = true
			break
		}
	}
	if !found || entry.Seq != request.RemoteSeq || entry.BlobHash != request.RemoteBlobHash {
		return RepairUndecryptableResult{}, repairStale()
	}
	pullResponse, err := session.pull(ctx, idsResponse.MaxSeq, []string{entry.ID}, maxPullBytes)
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	if pullResponse.Head != idsResponse.Head || len(pullResponse.Objects) != 1 ||
		pullResponse.Objects[0].ID != entry.ID || pullResponse.Objects[0].Seq != entry.Seq ||
		hashBlobHex(pullResponse.Objects[0].Blob) != entry.BlobHash {
		return RepairUndecryptableResult{}, repairStale()
	}
	if opened, err := session.open(pullResponse.Objects[0]); err == nil && !opened.retired {
		return RepairUndecryptableResult{}, ipc.NewError(ipc.CodeForbidden, msg.T("The server data can now be read. Refresh the comparison."))
	}

	// Read local data after checking the cloud. Clearing must search every
	// optional kind, including kinds hidden from the current sync comparison.
	collectionOptIn := optIn
	if request.Action == "clear-cloud" {
		collectionOptIn = allKindOptIn()
	}
	localReport := &SyncReport{}
	objects, err := s.engine.collectLocalObjects(ctx, localReport, collectionOptIn, session.userID)
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	local, localFound := objects[request.ID]
	if request.Action == "restore-local" {
		if !localFound || local.kind != request.LocalKind || objectPayloadHash(local.plaintext) != request.LocalPayloadHash {
			return RepairUndecryptableResult{}, repairStale()
		}
		blob, err := session.seal(request.ID, local, false)
		if err != nil {
			return RepairUndecryptableResult{}, err
		}
		if err := session.verify(ctx, remoteConfigFromSecret(secret), session); err != nil {
			return RepairUndecryptableResult{}, err
		}
		response, err := session.push(ctx, idsResponse.Head, []WireObject{{ID: request.ID, Blob: blob}})
		if err != nil {
			return RepairUndecryptableResult{}, err
		}
		if response.Applied != 1 {
			return RepairUndecryptableResult{}, ipc.NewError(ipc.CodeForbidden, msg.T("The server did not confirm the repair. Refresh the comparison."))
		}
		return RepairUndecryptableResult{Repaired: true}, nil
	}
	if localFound || len(localReport.Warnings) != 0 {
		return RepairUndecryptableResult{}, repairStale()
	}
	if found, err := s.localCopyListedAs(ctx, session, objects, entry.ID); err != nil || found {
		return RepairUndecryptableResult{}, cmp.Or(err, repairStale())
	}
	// Built-in assets and recordings with per-record sync disabled are omitted by
	// collectLocalObjects but still count as local same-ID copies for a delete.
	if _, err := s.store.AssetGet(ctx, request.ID); err == nil {
		return RepairUndecryptableResult{}, repairStale()
	} else if !isNotFound(err) {
		return RepairUndecryptableResult{}, err
	}
	if _, err := s.store.TranscriptGet(ctx, request.ID); err == nil {
		return RepairUndecryptableResult{}, repairStale()
	} else if !isNotFound(err) {
		return RepairUndecryptableResult{}, err
	}
	if err := session.verify(ctx, remoteConfigFromSecret(secret), session); err != nil {
		return RepairUndecryptableResult{}, err
	}
	response, err := session.remove(ctx, idsResponse.Head, entry.ID, entry.BlobHash)
	if err != nil {
		return RepairUndecryptableResult{}, err
	}
	if !response.Deleted {
		return RepairUndecryptableResult{}, ipc.NewError(ipc.CodeForbidden, msg.T("The server did not confirm the clear. Refresh the comparison."))
	}
	return RepairUndecryptableResult{Repaired: true}, nil
}

// localCopyListedAs finds a local copy of an encrypted object whose real id is unknown because it cannot be opened.
// Assets and recordings are looked up in their tables too, because some of them are left out of objects.
func (s *Service) localCopyListedAs(ctx context.Context, session *remoteSession, objects map[string]localObject, listed string) (bool, error) {
	if !strings.HasPrefix(listed, wireAliasPrefix) {
		return false, nil
	}
	ids := slices.Collect(maps.Keys(objects))
	asset, transcript := s.store.Query().AssetRow, s.store.Query().TranscriptRow
	var assetIDs, transcriptIDs []string
	if err := asset.WithContext(ctx).Pluck(asset.ID, &assetIDs); err != nil {
		return false, syncDBError(err)
	}
	if err := transcript.WithContext(ctx).Pluck(transcript.ID, &transcriptIDs); err != nil {
		return false, syncDBError(err)
	}
	return slices.ContainsFunc(slices.Concat(ids, assetIDs, transcriptIDs), func(id string) bool { return session.listedID(id) == listed }), nil
}

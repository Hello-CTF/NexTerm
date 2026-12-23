package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// E2EEWorkspaceTransfer copies the open items into the encrypted account. An item counts as transferred only after the
// objects that carry it were read back from the account and compared.
func (s *Service) E2EEWorkspaceTransfer(ctx context.Context, request E2EEWorkspaceTransferRequest) (result E2EEWorkspaceTransferResult, err error) {
	result.Conflicts = []E2EEWorkspaceConflict{}
	useServer := map[E2EEWorkspaceItemRef]bool{}
	for _, ref := range request.UseServer {
		useServer[ref] = true
	}
	err = s.workspaceRun(ctx, func(ctx context.Context) error {
		s.workspacing.report(E2EEWorkspaceReading, "", 0, 0)
		kinds, total, err := s.workspaceOpenKinds(ctx, E2EEWorkspaceTransfer, request.Kinds)
		if err != nil {
			return err
		}
		done := int64(0)
		for _, kind := range kinds {
			for after := ""; ; {
				var page E2EEWorkspacePageResponse
				s.workspacing.report(E2EEWorkspaceReading, kind.Kind, done, total)
				if err := s.workspacePost(ctx, e2eeWorkspaceItemsPath, E2EEWorkspacePageRequest{Protocol: E2EEProtocolVersion, Kind: kind.Kind, After: after,
					OnlyOpen: true, Objects: true}, &page); err != nil {
					return err
				}
				var copied []E2EEWorkspaceItemRef
				var conflicts []E2EEWorkspaceConflict
				if err := s.workspaceSession(ctx, func(session *remoteSession, a *encryptedAccount) error {
					var err error
					copied, conflicts, err = s.transferPage(ctx, a, page.Items, useServer, func(step E2EEWorkspaceStep) {
						s.workspacing.report(step, kind.Kind, done, total)
					})
					return err
				}); err != nil {
					return err
				}
				settled, _, err := s.settleItems(ctx, E2EEWorkspaceTransferred, copied)
				result.Transferred += settled
				if err != nil {
					return err
				}
				result.Conflicts = append(result.Conflicts, conflicts...)
				for _, item := range page.Items {
					done += item.Records
					if item.Unavailable != "" {
						result.Unavailable += item.Records
					}
				}
				if page.Next == "" {
					break
				}
				after = page.Next
			}
		}
		return nil
	})
	if result.Transferred > 0 {
		// The objects reach this device like those of any other one.
		s.wake()
	}
	result.Problem, err = e2eeResult(err)
	return result, err
}

// accountObject is what the encrypted account holds under an id.
type accountObject struct {
	openedObject
	unreadable bool
}

// readAccount returns the objects the account has under the ids. Nothing is remembered from an earlier page.
func readAccount(ctx context.Context, a *encryptedAccount, ids []string) (map[string]accountObject, error) {
	if err := a.loadRefs(ctx); err != nil {
		return nil, err
	}
	var missing []string
	for _, id := range ids {
		if _, listed := a.refs[a.wireID(id)]; listed {
			missing = append(missing, id)
		}
	}
	found := map[string]accountObject{}
	for len(missing) > 0 {
		response, err := a.pull(ctx, 0, missing[:min(len(missing), maxPullIDLookup)], maxPullBytes)
		if err != nil {
			return nil, err
		}
		for _, object := range response.Objects {
			opened, err := a.open(object)
			found[object.ID] = accountObject{openedObject: opened, unreadable: err != nil || opened.id != object.ID}
		}
		rest := missing[:0:0]
		for _, id := range missing {
			if _, ok := found[id]; !ok {
				rest = append(rest, id)
			}
		}
		if len(rest) == len(missing) {
			return nil, errHeadMismatch
		}
		missing = rest
	}
	return found, nil
}

func (s *Service) transferPage(ctx context.Context, a *encryptedAccount, items []E2EEWorkspacePageItem, useServer map[E2EEWorkspaceItemRef]bool,
	report func(E2EEWorkspaceStep)) (copied []E2EEWorkspaceItemRef, conflicts []E2EEWorkspaceConflict, err error) {
	seen, ids := map[string]bool{}, []string{}
	for _, item := range items {
		for _, object := range item.Objects {
			if !seen[object.ID] {
				seen[object.ID], ids = true, append(ids, object.ID)
			}
		}
	}
	held, err := readAccount(ctx, a, ids)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UnixMilli()
	// want is what the account shall hold after this page, push what it does not hold yet.
	want, push := map[string]localObject{}, map[string]localObject{}
	for _, item := range items {
		if item.Unavailable != "" || len(item.Objects) == 0 {
			continue
		}
		next, conflict := map[string]localObject{}, (*E2EEWorkspaceConflict)(nil)
		changed := map[string]bool{}
		for _, object := range item.Objects {
			current, exists := held[object.ID]
			if planned, ok := want[object.ID]; ok { // another item of the page has the same object
				current, exists = accountObject{openedObject: openedObject{id: object.ID, kind: planned.kind, plaintext: planned.plaintext}}, true
			}
			plan, differs := planTransfer(object, current, exists, useServer[item.E2EEWorkspaceItemRef], now)
			if differs {
				conflict = &E2EEWorkspaceConflict{E2EEWorkspaceItemRef: item.E2EEWorkspaceItemRef, Name: item.Name,
					ServerUpdatedAt: localRevision(object.Kind, object.Payload), AccountDeleted: current.kind == KindTombstone}
				if !current.unreadable && !current.unknown {
					conflict.AccountUpdatedAt = localRevision(current.kind, current.plaintext)
				}
				break
			}
			next[object.ID], changed[object.ID] = plan, !exists || !bytes.Equal(plan.plaintext, current.plaintext)
		}
		if conflict != nil {
			conflicts = append(conflicts, *conflict)
			continue
		}
		for id, object := range next {
			want[id] = object
			if changed[id] {
				push[id] = object
			}
		}
		copied = append(copied, item.E2EEWorkspaceItemRef)
	}
	if len(push) > 0 {
		report(E2EEWorkspaceSending)
		var objects []WireObject
		for _, id := range sortObjectsForPush(push) {
			blob, err := a.seal(id, push[id], true)
			if err != nil {
				return nil, nil, err
			}
			objects = append(objects, WireObject{ID: id, Blob: blob})
		}
		hashes := make([]string, len(objects))
		for len(objects) > 0 {
			var batch []WireObject
			batch, _, objects, hashes = takePushBatch(objects, hashes)
			if _, err := a.push(ctx, a.head(), batch); err != nil {
				return nil, nil, err
			}
		}
	}
	report(E2EEWorkspaceComparing)
	stored, err := readAccount(ctx, a, ids)
	if err != nil {
		return nil, nil, err
	}
	for id, object := range want {
		if got, ok := stored[id]; !ok || got.unreadable || got.kind != object.kind || !bytes.Equal(got.plaintext, object.plaintext) {
			return nil, nil, ipc.WrapError(ipc.CodeCrypto, msg.T("The copy in the encrypted account does not match the data on the server. Nothing was marked as transferred."), errCopyDiffers)
		}
	}
	return copied, conflicts, nil
}

// planTransfer returns what the account shall hold for the object of the server. differs is set when that would replace
// something the user has to decide about.
func planTransfer(object E2EEWorkspaceObject, current accountObject, exists, useServer bool, now int64) (plan localObject, differs bool) {
	incoming := localObject{object.Kind, object.Payload}
	if !exists {
		return incoming, false
	}
	if current.unreadable || current.unknown || current.retired {
		return incoming, true // never replace what a newer version may have written
	}
	held := localObject{current.kind, current.plaintext}
	if current.kind == object.Kind {
		if sameContent(object.Payload, current.plaintext) {
			return held, false
		}
		if merged, all, ok := mergedTransfer(object.Payload, current.plaintext, useServer, now); ok && all {
			return localObject{object.Kind, merged}, false
		}
	}
	if !useServer {
		return incoming, true
	}
	next, err := withRevision(object.Kind, object.Payload, max(now, localRevision(current.kind, current.plaintext)+1))
	if err != nil {
		return incoming, true
	}
	return localObject{object.Kind, next}, false
}

func decodeFields(payload []byte) (fields map[string]any, ok bool) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	return fields, decoder.Decode(&fields) == nil && fields != nil
}

// sameContent compares two payloads of one kind without the time of the last change.
func sameContent(a, b []byte) bool {
	first, ok := decodeFields(a)
	second, both := decodeFields(b)
	if !ok || !both {
		return false
	}
	for _, name := range []string{"updatedAt", "addedAt"} {
		delete(first, name)
		delete(second, name)
	}
	return reflect.DeepEqual(first, second)
}

// withRevision gives the payload a newer time, so that every device takes it.
func withRevision(kind string, payload []byte, revision int64) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	name := "updatedAt"
	if spec, ok := lookupKind(kind); ok && spec.revision == revisionAdded {
		name = "addedAt"
	}
	fields[name] = strconv.AppendInt(nil, revision, 10)
	return json.Marshal(fields)
}

// mergedTransfer joins a preference that is a list of entries. all is false when an entry of the server would not be in
// the result as it is; with useServer the entries of the server win.
func mergedTransfer(server, held []byte, useServer bool, now int64) (merged []byte, all, ok bool) {
	var incoming, current preferenceObject
	if json.Unmarshal(server, &incoming) != nil || json.Unmarshal(held, &current) != nil || incoming.Key != current.Key || !account.PreferenceKeyMerged(incoming.Key) {
		return nil, false, false
	}
	theirs, first := account.ParseMergedPreference(incoming.Key, incoming.Value)
	ours, second := account.ParseMergedPreference(current.Key, current.Value)
	if !first || !second {
		return nil, false, false
	}
	if useServer {
		for index := range theirs.Items {
			item := &theirs.Items[index]
			if other, found := ours.Get(item.ID); found && !item.Removed {
				item.At = max(item.At, other.At+1)
			}
		}
	}
	joined := mergeset.Merge(ours, theirs)
	if !joined.Fits() {
		return nil, false, true
	}
	for _, item := range theirs.Live() {
		if kept, found := joined.Get(item.ID); !found || kept.Removed || !bytes.Equal(kept.Value, item.Value) {
			return nil, false, true
		}
	}
	if joined.Equal(ours) {
		return held, true, true
	}
	current.Value, current.UpdatedAt = json.RawMessage(joined.JSON()), max(now, current.UpdatedAt+1)
	merged, err := marshalObject(current)
	return merged, err == nil, true
}

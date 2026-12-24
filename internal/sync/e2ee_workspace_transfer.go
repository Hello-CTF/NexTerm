package sync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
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
	result.Conflicts, result.Waiting, result.Review = []E2EEWorkspaceConflict{}, []E2EEWorkspaceWaiting{}, []E2EEWorkspaceReview{}
	result.Full = []E2EEWorkspaceFull{}
	choices := newTransferChoices(request)
	err = s.workspaceRun(ctx, func(ctx context.Context) error {
		s.workspacing.report(E2EEWorkspaceReading, "", 0, 0)
		kinds, total, err := s.workspaceOpenKinds(ctx, E2EEWorkspaceTransfer, request.Kinds, false)
		if err != nil {
			return err
		}
		// What others refer to goes first.
		slices.SortStableFunc(kinds, func(a, b E2EEWorkspaceEntry) int { return cmp.Compare(transferRank(a.Kind), transferRank(b.Kind)) })
		done, waiting, unresolved := int64(0), []E2EEWorkspacePageItem(nil), map[E2EEWorkspaceItemRef]E2EEWorkspacePageItem{}
		for _, kind := range kinds {
			var pages workspacePaging
			for after := ""; ; {
				var page E2EEWorkspacePageResponse
				s.workspacing.report(E2EEWorkspaceReading, kind.Kind, done, total)
				if err := s.workspacePost(ctx, e2eeWorkspaceItemsPath, E2EEWorkspacePageRequest{Protocol: E2EEProtocolVersion, Kind: kind.Kind, After: after,
					OnlyOpen: true, Objects: true}, &page); err != nil {
					return err
				}
				if err := pages.follows(kind.Kind, after, page); err != nil {
					return err
				}
				var moved transferredPage
				if err := s.workspaceTransferSession(ctx, func(a *encryptedAccount) error {
					var err error
					moved, err = s.transferPage(ctx, a, page.Items, choices, func(step E2EEWorkspaceStep) {
						s.workspacing.report(step, kind.Kind, done, total)
					})
					return err
				}); err != nil {
					return err
				}
				settled, _, err := s.settleItems(ctx, E2EEWorkspaceTransferred, itemRefs(moved.copied))
				result.Transferred += settled
				if err == nil {
					_, _, err = s.settleItems(ctx, E2EEWorkspaceAccountKept, itemRefs(moved.kept))
				}
				if err != nil {
					return err
				}
				result.Conflicts = append(result.Conflicts, moved.conflicts...)
				result.Review = append(result.Review, moved.review...)
				result.Full = append(result.Full, moved.full...)
				if len(result.Conflicts)+len(result.Review)+len(result.Full) > maxWorkspaceQuestions {
					return e2eeFailBecause(E2EEReasonWorkspaceUnexpected, errors.New("more questions than a person can answer"))
				}
				for _, item := range moved.unresolved {
					unresolved[item.E2EEWorkspaceItemRef] = item
				}
				result.Replaced += moved.replaced
				waiting = append(waiting, moved.waiting...)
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
		// A host can name a jump host of a later page.
		for index := range result.Review {
			if item, ok := unresolved[result.Review[index].E2EEWorkspaceItemRef]; ok {
				if review := workspaceReview(item, &choices.known); review != nil {
					result.Review[index] = *review
				}
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		// Items can refer to each other, so only now everything had its turn.
		var complete []E2EEWorkspacePageItem
		if err := s.workspaceTransferSession(ctx, func(a *encryptedAccount) error {
			var err error
			complete, result.Waiting, err = checkReferences(ctx, a, waiting)
			return err
		}); err != nil {
			return err
		}
		settled, _, err := s.settleItems(ctx, E2EEWorkspaceTransferred, itemRefs(complete))
		result.Transferred += settled
		return err
	})
	if result.Waiting == nil {
		result.Waiting = []E2EEWorkspaceWaiting{}
	}
	if result.Transferred > 0 {
		// The objects reach this device like those of any other one.
		s.wake()
	}
	result.Problem, err = e2eeResult(err)
	return result, err
}

// workspaceTransferSession runs fn again when another device changed the account meanwhile: nothing of its push was taken
// then, and the next attempt reads what the other device wrote.
func (s *Service) workspaceTransferSession(ctx context.Context, fn func(a *encryptedAccount) error) error {
	for attempt := 0; ; attempt++ {
		err := s.workspaceSession(ctx, func(_ *remoteSession, a *encryptedAccount) error { return fn(a) })
		if !errors.Is(err, errHeadMismatch) || attempt == 5 {
			return err
		}
		if err := sleepContext(ctx, conflictBackoff(attempt)); err != nil {
			return err
		}
	}
}

// maxWorkspacePages ends a list or an export that a server never lets end.
const maxWorkspacePages = 1 << 20

// workspacePaging follows the pages of one kind. They go forward and hold nothing else.
type workspacePaging struct{ count int }

func (p *workspacePaging) follows(kind, after string, page E2EEWorkspacePageResponse) error {
	if slices.ContainsFunc(page.Items, func(item E2EEWorkspacePageItem) bool { return item.Kind != kind }) {
		return e2eeFailBecause(E2EEReasonWorkspaceUnexpected, errors.New("items of another kind"))
	}
	if p.count++; page.Next != "" && (page.Next <= after || p.count >= maxWorkspacePages) {
		return e2eeFailBecause(E2EEReasonWorkspaceUnexpected, errors.New("the pages do not end"))
	}
	return nil
}

func transferRank(kind string) int {
	if index := slices.Index([]string{"credentials", "groups", "hosts", "ai_profiles", "voice_profiles", "snippets"}, kind); index >= 0 {
		return index
	}
	return len(workspaceTargetKinds)
}

func itemRefs(items []E2EEWorkspacePageItem) []E2EEWorkspaceItemRef {
	refs := make([]E2EEWorkspaceItemRef, 0, len(items))
	for _, item := range items {
		refs = append(refs, item.E2EEWorkspaceItemRef)
	}
	return refs
}

func (o accountObject) live() bool {
	return !o.unreadable && !o.unknown && !o.retired && o.kind != KindTombstone
}

// checkReferences separates the items whose references the account can follow. A reference counts when its target is in
// the account, or when the user gave the target up and so knows that it is gone. A target the server does not have
// either is not a reference: the copy is as complete as the original then.
func checkReferences(ctx context.Context, a *encryptedAccount, items []E2EEWorkspacePageItem) (complete []E2EEWorkspacePageItem, waiting []E2EEWorkspaceWaiting, err error) {
	needed := map[string]bool{}
	for _, item := range items {
		for _, reference := range item.References {
			if reference.State != E2EEWorkspaceGivenUp {
				needed[reference.ID] = true
			}
		}
	}
	held, err := readAccount(ctx, a, slices.Sorted(maps.Keys(needed)))
	if err != nil {
		return nil, nil, err
	}
	for _, item := range items {
		var missing []E2EEWorkspaceReference
		for _, reference := range item.References {
			if object, ok := held[reference.ID]; reference.State != E2EEWorkspaceGivenUp && (!ok || !object.live()) {
				missing = append(missing, reference)
			}
		}
		if len(missing) > 0 {
			name := ""
			for _, object := range item.Objects {
				if names := entryNames(object.ID, object.Kind, object.Payload); name == "" && len(names) > 0 {
					name, _ = cutText(names[0].name, maxWorkspaceNameRunes)
				}
			}
			waiting = append(waiting, E2EEWorkspaceWaiting{E2EEWorkspaceItemRef: item.E2EEWorkspaceItemRef, Name: name, Missing: missing})
		} else {
			complete = append(complete, item)
		}
	}
	return complete, waiting, nil
}

// transferredPage is what became of a page. waiting are the items that refer to something the account does not have yet.
type transferredPage struct {
	copied, waiting []E2EEWorkspacePageItem
	// kept were deleted on the server, and the account or this device has a version that stays.
	kept      []E2EEWorkspacePageItem
	conflicts []E2EEWorkspaceConflict
	review    []E2EEWorkspaceReview
	full      []E2EEWorkspaceFull
	// unresolved are the items of review that name an entry nobody knows so far.
	unresolved []E2EEWorkspacePageItem
	replaced   int64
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
	return pullAccount(ctx, a, ids)
}

// pullAccount is readAccount on the list that was verified last.
func pullAccount(ctx context.Context, a *encryptedAccount, ids []string) (map[string]accountObject, error) {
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

func (s *Service) transferPage(ctx context.Context, a *encryptedAccount, items []E2EEWorkspacePageItem, choices *transferChoices,
	report func(E2EEWorkspaceStep)) (moved transferredPage, err error) {
	if choices == nil {
		choices = newTransferChoices(E2EEWorkspaceTransferRequest{})
	}
	seen, ids := map[string]bool{}, []string{}
	for _, item := range items {
		for _, object := range item.Objects {
			if !seen[object.ID] {
				seen[object.ID], ids = true, append(ids, object.ID)
			}
		}
	}
	if err := acceptWorkspacePage(a.userID, items); err != nil {
		return transferredPage{}, err
	}
	held, err := readAccount(ctx, a, ids)
	if err != nil {
		return transferredPage{}, err
	}
	known := &choices.known
	if err := known.load(ctx, a); err != nil {
		return transferredPage{}, err
	}
	known.offer(items)
	var newKeys []knownHostObject
	now := time.Now().UnixMilli()
	// want is what the account shall hold after this page, push what it does not hold yet.
	want, push := map[string]localObject{}, map[string]localObject{}
	for _, item := range items {
		if item.Unavailable != "" || len(item.Objects) == 0 {
			continue
		}
		// A host keeps its row when the user deletes it. It is never offered as a live one: any other version stays, and
		// without one it is copied as deleted.
		deleted := slices.ContainsFunc(item.Objects, func(object E2EEWorkspaceObject) bool { return compareDeleted(object.Kind, object.Payload) })
		if deleted && slices.ContainsFunc(item.Objects, func(object E2EEWorkspaceObject) bool {
			_, inAccount := held[object.ID]
			_, planned := want[object.ID]
			_, onDevice := known.device[object.ID]
			return inAccount || planned || onDevice
		}) {
			moved.kept = append(moved.kept, item)
			continue
		}
		useServer := choices.useServer[item.E2EEWorkspaceItemRef]
		next, conflict, replaced := map[string]localObject{}, (*E2EEWorkspaceConflict)(nil), int64(0)
		var full *E2EEWorkspaceFull
		present := map[string]bool{} // the account or the device has this very entry, only the rest of the list changes
		changed := map[string]bool{}
		var hostKey *knownHostObject
		for _, object := range item.Objects {
			current, inAccount := held[object.ID]
			if planned, ok := want[object.ID]; ok { // another item of the page has the same object
				current, inAccount = accountObject{openedObject: openedObject{id: object.ID, kind: planned.kind, plaintext: planned.plaintext}}, true
			}
			stored := current.plaintext
			var device accountObject
			onDevice := false
			if object.Kind == KindKnownHost && (!inAccount || current.kind == KindTombstone) {
				var key knownHostObject
				if err := json.Unmarshal(object.Payload, &key); err != nil {
					return transferredPage{}, err
				}
				same, listed, other := known.hostKey(key, newKeys)
				if same != nil { // it takes the place of the key under another id
					id := object.ID
					key.ID = same.ID
					if object.Payload, err = marshalObject(key); err != nil {
						return transferredPage{}, err
					}
					object.ID = same.ID
					version, err := hostKeyVersion(same)
					if err != nil {
						return transferredPage{}, err
					}
					if listed {
						current, inAccount, stored = version, true, version.plaintext
					} else {
						if inAccount && same.ID != id { // deleted under its own id, and trusted on this device under another one
							current, inAccount, stored = accountObject{}, false, nil
						}
						device, onDevice = version, true
					}
				} else if hostKey = &key; other != nil && !inAccount && !useServer { // it would be trusted next to the one the user checked
					version, err := hostKeyVersion(other)
					if err != nil {
						return transferredPage{}, err
					}
					_, listed := known.byID[other.ID]
					conflict = transferConflict(item, object, version, !listed, known)
				}
			}
			if conflict != nil {
				changed[object.ID] = true
				break
			}
			if !onDevice {
				device, onDevice = known.deviceVersion(object)
			}
			// A list that syncs as a whole: the newer one wins there. When that is the one of this device, both are joined.
			newerList, joinedEntry, noRoom, noList := false, false, false, false
			if onDevice && inAccount && !current.unreadable && !current.unknown && !current.retired && workspaceOrderedList(preferenceOf(object.Payload).Key) {
				newer := localRevision(device.kind, device.plaintext) > localRevision(current.kind, current.plaintext)
				switch {
				case current.kind != KindPreference:
					newerList = newer
				case newer && device.kind == KindPreference:
					joined, full, ok := joinOrderedLists(current.plaintext, device.plaintext, now)
					if ok {
						_, listed := entryVersion(object.Payload, current.plaintext)
						_, joinedEntry = entryVersion(object.Payload, joined)
						joinedEntry = joinedEntry && !listed
						current.plaintext = joined
					}
					// The one that cannot be read is the one to show.
					noRoom, noList = full, !ok && !full && validPreference(preferenceOf(current.plaintext))
					onDevice = false
				default: // only the entry itself matters
					payload, found := entryVersion(object.Payload, device.plaintext)
					device.plaintext, onDevice = payload, found
				}
			}
			if inAccount && holdsSameOrdered(object.Payload, current.plaintext) {
				present[object.ID] = true
			}
			plan, differs := planTransfer(object, current, inAccount, useServer, now)
			differs = differs || noRoom || noList
			version, fromDevice := current, !inAccount && onDevice || joinedEntry
			if noList {
				version, fromDevice = device, true
			}
			// The next round would bring a deletion on this device to the account and undo the copy.
			deletedHere := onDevice && inAccount && deletedLater(object, device, current)
			if unchanged := inAccount && !differs && bytes.Equal(plan.plaintext, stored); (!unchanged || deletedHere) && onDevice && (!differs || newerList) {
				// The account does not decide this, so the version of the device has to.
				onlyDevice, other := planTransfer(object, device, true, useServer, now)
				switch {
				case other || !inAccount || newerList || deletedHere && !isMergedPreference(object.Payload):
					plan, differs, version, fromDevice = onlyDevice, other, device, true
				case isMergedPreference(object.Payload):
					object.Payload = onlyDevice.plaintext
					plan, differs = planTransfer(object, current, true, useServer, now)
				case localRevision(plan.kind, plan.plaintext) < localRevision(onlyDevice.kind, onlyDevice.plaintext):
					plan = onlyDevice
				}
			}
			if noRoom || differs && listIsFull(object, version, useServer) {
				full = &E2EEWorkspaceFull{E2EEWorkspaceItemRef: item.E2EEWorkspaceItemRef, List: preferenceOf(object.Payload).Key}
				full.Name, full.NameCut, _ = known.nameOf(item.Objects)
				break
			}
			if differs {
				changed[object.ID] = true
				conflict = transferConflict(item, object, version, fromDevice, known)
				break
			}
			if useServer && (inAccount || fromDevice) && !addsQuickCommand(object) {
				if _, differs := planTransfer(object, version, true, false, now); differs && !transferConflict(item, object, version, false, known).AccountDeleted {
					replaced++
				}
			}
			next[object.ID], changed[object.ID] = plan, !inAccount || !bytes.Equal(plan.plaintext, stored)
		}
		if full != nil {
			moved.full = append(moved.full, *full)
			continue
		}
		unseen := false
		if slices.ContainsFunc(slices.Collect(maps.Keys(changed)), func(id string) bool { return changed[id] && !present[id] && !deleted }) {
			review := workspaceReview(item, known)
			if unseen = review != nil && choices.approved[item.E2EEWorkspaceItemRef] != review.Content; unseen {
				moved.review = append(moved.review, *review)
				if slices.ContainsFunc(review.Fields, func(field E2EEWorkspaceReviewField) bool { return field.Missing }) {
					moved.unresolved = append(moved.unresolved, item)
				}
			}
		}
		if conflict != nil {
			moved.conflicts = append(moved.conflicts, *conflict)
		}
		if conflict != nil || unseen {
			continue
		}
		moved.replaced += replaced
		if hostKey != nil {
			newKeys = append(newKeys, *hostKey)
		}
		for id, object := range next {
			if !seen[id] {
				seen[id], ids = true, append(ids, id)
			}
			want[id] = object
			if changed[id] {
				push[id] = object
			}
		}
		moved.copied = append(moved.copied, item)
	}
	if len(push) > 0 {
		report(E2EEWorkspaceSending)
		var objects []WireObject
		for _, id := range sortObjectsForPush(push) {
			blob, err := a.seal(id, push[id], true)
			if err != nil {
				return transferredPage{}, err
			}
			objects = append(objects, WireObject{ID: id, Blob: blob})
		}
		hashes := make([]string, len(objects))
		for len(objects) > 0 {
			var batch []WireObject
			batch, _, objects, hashes = takePushBatch(objects, hashes)
			if _, err := a.push(ctx, a.head(), batch); err != nil {
				return transferredPage{}, err
			}
		}
	}
	report(E2EEWorkspaceComparing)
	stored, err := readAccount(ctx, a, ids)
	if err != nil {
		return transferredPage{}, err
	}
	for id, object := range want {
		if got, ok := stored[id]; !ok || got.unreadable || got.kind != object.kind || !bytes.Equal(got.plaintext, object.plaintext) {
			return transferredPage{}, ipc.WrapError(ipc.CodeCrypto, msg.T("The copy in the encrypted account does not match the data on the server. Nothing was marked as transferred."), errCopyDiffers)
		}
	}
	for id := range push {
		if _, found := known.byID[id]; !found {
			if _, found = known.device[id]; !found {
				known.brought[id] = true
			}
		}
	}
	complete, waiting, err := checkReferences(ctx, a, moved.copied)
	if err != nil {
		return transferredPage{}, err
	}
	if len(waiting) > 0 {
		late := map[E2EEWorkspaceItemRef]bool{}
		for _, item := range waiting {
			late[item.E2EEWorkspaceItemRef] = true
		}
		for _, item := range moved.copied {
			if late[item.E2EEWorkspaceItemRef] {
				moved.waiting = append(moved.waiting, item)
			}
		}
	}
	moved.copied = complete
	return moved, nil
}

// deletedLater reports whether device holds a deletion of the object that the version of the account is not newer than.
func deletedLater(object E2EEWorkspaceObject, device, current accountObject) bool {
	if current.unreadable || current.unknown || current.retired {
		return false
	}
	if theirs, ours, ok := mergedLists(object.Payload, device.plaintext); ok && len(theirs.Items) == 1 {
		here, found := ours.Get(theirs.Items[0].ID)
		_, listed, ok := mergedLists(object.Payload, current.plaintext)
		there, held := listed.Get(theirs.Items[0].ID)
		return found && here.Removed && ok && held && !there.Removed && here.At >= there.At
	}
	return compareDeleted(device.kind, device.plaintext) && !compareDeleted(current.kind, current.plaintext) &&
		localRevision(device.kind, device.plaintext) >= localRevision(current.kind, current.plaintext)
}

func hostKeyVersion(key *knownHostObject) (accountObject, error) {
	payload, err := marshalObject(*key)
	return accountObject{openedObject: openedObject{id: key.ID, kind: KindKnownHost, plaintext: payload}}, err
}

// transferConflict describes the version of the account, or of this device. In a list that is one entry of it.
func transferConflict(item E2EEWorkspacePageItem, object E2EEWorkspaceObject, current accountObject, onDevice bool, known *workspaceKnown) *E2EEWorkspaceConflict {
	conflict := &E2EEWorkspaceConflict{E2EEWorkspaceItemRef: item.E2EEWorkspaceItemRef, OnDevice: onDevice, Fields: []E2EEWorkspaceConflictField{},
		ServerUpdatedAt: localRevision(object.Kind, object.Payload), AccountDeleted: !current.unreadable && !current.unknown && compareDeleted(current.kind, current.plaintext)}
	conflict.Name, conflict.NameCut, conflict.NameExists = known.nameOf(item.Objects)
	if current.unreadable || current.unknown {
		return conflict
	}
	conflict.AccountUpdatedAt = localRevision(current.kind, current.plaintext)
	if theirs, ours, ok := mergedLists(object.Payload, current.plaintext); ok && len(theirs.Items) == 1 {
		if entry, found := ours.Get(theirs.Items[0].ID); found {
			conflict.ServerUpdatedAt, conflict.AccountUpdatedAt, conflict.AccountDeleted = theirs.Items[0].At, entry.At, entry.Removed
		}
	}
	if conflict.AccountDeleted { // what would come back, all of it
		for _, object := range item.Objects {
			conflict.Fields = append(conflict.Fields, conflictFields(object.Kind, object.Payload, object.Kind, nil, known)...)
		}
		return conflict
	}
	if current.kind != object.Kind {
		return conflict
	}
	other := current.plaintext
	if isListPreference(object.Payload) {
		found := false
		if other, found = entryVersion(object.Payload, other); !found {
			return conflict // this version cannot read the list
		}
	}
	conflict.Fields = conflictFields(object.Kind, object.Payload, current.kind, other, known)
	return conflict
}

// listIsFull reports whether an entry was refused only because the list has no room for it. version is the list it was
// planned for.
func listIsFull(object E2EEWorkspaceObject, version accountObject, useServer bool) bool {
	if version.unreadable || version.unknown || version.retired || version.kind != KindPreference || !isListPreference(object.Payload) ||
		!validPreference(preferenceOf(version.plaintext)) {
		return false
	}
	_, found := entryVersion(object.Payload, version.plaintext)
	return !found || useServer
}

// planTransfer returns what the account shall hold for the object of the server. differs is set when that would replace
// something the user has to decide about.
func planTransfer(object E2EEWorkspaceObject, current accountObject, exists, useServer bool, now int64) (plan localObject, differs bool) {
	incoming := localObject{object.Kind, object.Payload}
	if !exists {
		payload, err := withoutFuture(object, now)
		return localObject{object.Kind, payload}, err != nil
	}
	if current.unreadable || current.unknown || current.retired {
		return incoming, true // never replace what a newer version may have written
	}
	held := localObject{current.kind, current.plaintext}
	if current.kind == object.Kind {
		if sameContent(object.Payload, current.plaintext) {
			return held, false
		}
		if isListPreference(object.Payload) {
			// The object holds one entry. It must never take the place of the whole list of the account.
			merged, all, ok := mergedTransfer(object.Payload, current.plaintext, useServer, now)
			return localObject{object.Kind, merged}, !ok || !all
		}
	}
	if !useServer {
		return incoming, true
	}
	next, err := withRevision(object, max(now, localRevision(current.kind, current.plaintext)+1))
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

// sameContent compares two payloads of one kind without the fields no person decides on. A deleted host is another version.
func sameContent(a, b []byte) bool {
	first, ok := decodeFields(a)
	second, both := decodeFields(b)
	if !ok || !both {
		return false
	}
	for name := range workspaceBookkeeping {
		delete(first, name)
		delete(second, name)
	}
	return reflect.DeepEqual(first, second)
}

// workspaceBookkeeping are the fields no person decides on. Two versions that differ only there are the same.
var workspaceBookkeeping = map[string]bool{"updatedAt": true, "addedAt": true, "createdAt": true, "sort": true, "order": true}

// withRevision gives the payload a newer time, so that every device takes it.
func withRevision(object E2EEWorkspaceObject, revision int64) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object.Payload, &fields); err != nil {
		return nil, err
	}
	name := "updatedAt"
	if spec, ok := lookupKind(object.Kind); ok && spec.revision == revisionAdded {
		name = "addedAt"
	}
	fields[name] = strconv.AppendInt(nil, revision, 10)
	payload, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return canonicalApplyPayload(ApplyObject{ID: object.ID, Kind: object.Kind, Payload: payload})
}

// withoutFuture limits the times of a new object to now. Devices refuse an object from the future, and its time would win
// over every later edit.
func withoutFuture(object E2EEWorkspaceObject, now int64) ([]byte, error) {
	if set, _, ok := mergedLists(object.Payload, object.Payload); ok {
		preference := preferenceOf(object.Payload)
		for index := range set.Items {
			set.Items[index].At = min(set.Items[index].At, now)
		}
		preference.Value = json.RawMessage(set.JSON())
		payload, err := marshalObject(preference)
		if err != nil {
			return nil, err
		}
		object.Payload = payload
	}
	var deletion struct {
		DeletedAt *int64 `json:"deletedAt"`
	}
	if json.Unmarshal(object.Payload, &deletion) == nil && deletion.DeletedAt != nil && *deletion.DeletedAt > now {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(object.Payload, &fields); err != nil {
			return nil, err
		}
		fields["deletedAt"] = strconv.AppendInt(nil, now, 10)
		payload, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		if object.Payload, err = canonicalApplyPayload(ApplyObject{ID: object.ID, Kind: object.Kind, Payload: payload}); err != nil {
			return nil, err
		}
	}
	if localRevision(object.Kind, object.Payload) <= now {
		return object.Payload, nil
	}
	return withRevision(object, now)
}

// mergedLists reads two payloads of one preference that is a list of entries.
func mergedLists(server, held []byte) (theirs, ours mergeset.Set, ok bool) {
	var incoming, current preferenceObject
	if json.Unmarshal(server, &incoming) != nil || json.Unmarshal(held, &current) != nil || incoming.Key != current.Key || !account.PreferenceKeyMerged(incoming.Key) {
		return theirs, ours, false
	}
	theirs, first := account.ParseMergedPreference(incoming.Key, incoming.Value)
	ours, second := account.ParseMergedPreference(current.Key, current.Value)
	return theirs, ours, first && second
}

// mergedTransfer joins a preference that is a list of entries. all is false when an entry of the server would not be in
// the result as it is; with useServer the entries of the server win.
func mergedTransfer(server, held []byte, useServer bool, now int64) (merged []byte, all, ok bool) {
	if merged, all, ok = orderedTransfer(server, held, useServer, now); ok {
		return merged, all, ok
	}
	theirs, ours, ok := mergedLists(server, held)
	if !ok {
		return nil, false, false
	}
	var current preferenceObject
	if json.Unmarshal(held, &current) != nil {
		return nil, false, false
	}
	for index := range theirs.Items {
		item := &theirs.Items[index]
		item.At = min(item.At, now) // a time in the future would win over every later edit
		other, found := ours.Get(item.ID)
		switch {
		case item.Removed || !found:
		case !other.Removed && (bytes.Equal(other.Value, item.Value) || sameContent(other.Value, item.Value)):
			*item = other
		case !useServer:
			return nil, false, true // the user decides, whatever time the server names
		default:
			item.At = max(item.At, other.At+1)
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

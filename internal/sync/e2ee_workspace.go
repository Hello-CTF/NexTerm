package sync

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// The device side of the readable data that the browser workspace of an encrypted account left on the server. The server
// decides what may be deleted; the device copies, compares, exports and asks.

// workspaceStatusWait bounds a status request, which waits for a running sync round.
const workspaceStatusWait = 20 * time.Second

// workspaceRun is the transfer, export or request for a deletion of this process; there is at most one.
type workspaceRun struct {
	mu       stdsync.Mutex
	progress atomic.Pointer[E2EEWorkspaceProgress]
	cancel   atomic.Pointer[context.CancelFunc]
}

func (r *workspaceRun) report(step E2EEWorkspaceStep, kind string, done, total int64) {
	r.progress.Store(&E2EEWorkspaceProgress{Step: step, Kind: kind, Done: done, Total: max(done, total)})
}

func (s *Service) workspaceRun(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := s.requireDesktop(); err != nil {
		return err
	}
	run := &s.workspacing
	if !run.mu.TryLock() {
		return e2eeFail(E2EEReasonSwitchRunning)
	}
	defer run.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	run.cancel.Store(&cancel)
	defer func() {
		run.cancel.Store(nil)
		run.progress.Store(nil)
	}()
	err := fn(ctx)
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return e2eeFail(E2EEReasonCancelled)
	}
	return err
}

// workspaceSession runs fn on the verified account. The server answers only a session that is linked to a device of the
// account, which verify takes care of.
func (s *Service) workspaceSession(ctx context.Context, fn func(session *remoteSession, a *encryptedAccount) error) error {
	return s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := a.verify(ctx, config, session); err != nil {
			return err
		}
		return fn(session, a)
	})
}

// workspacePost asks without anything of the objects of the account.
func (s *Service) workspacePost(ctx context.Context, path string, request, response any) error {
	return s.workspaceSession(ctx, func(session *remoteSession, _ *encryptedAccount) error {
		return workspaceCall(ctx, session, path, request, response)
	})
}

func workspaceCall(ctx context.Context, session *remoteSession, path string, request, response any) error {
	return switchPost(ctx, session.client, e2eePathPrefix+path, request, response)
}

func (s *Service) workspaceStatus(ctx context.Context) (status E2EEWorkspaceStatus, err error) {
	ctx, cancel := context.WithTimeout(ctx, workspaceStatusWait)
	defer cancel()
	var response E2EEWorkspaceStatusResponse
	err = s.workspacePost(ctx, e2eeWorkspaceStatusPath, E2EEWorkspacePlainRequest{Protocol: E2EEProtocolVersion}, &response)
	if err != nil {
		status.State = E2EEWorkspaceUnclear
		status.Problem, err = e2eeResult(err)
		return status, err
	}
	return E2EEWorkspaceStatus{State: E2EEWorkspaceState(response.State), Digest: response.Digest, Total: response.Total,
		Deleted: response.Deleted, Left: response.Left, Missing: response.Missing}, nil
}

// E2EEWorkspaceStatus answers at once while this device works on the data, without asking the server.
func (s *Service) E2EEWorkspaceStatus(ctx context.Context) (E2EEWorkspaceStatus, error) {
	if progress := s.workspacing.progress.Load(); progress != nil {
		return E2EEWorkspaceStatus{State: E2EEWorkspaceUnclear, Progress: progress}, nil
	}
	return s.workspaceStatus(ctx)
}

func (s *Service) E2EEWorkspaceInventory(ctx context.Context) (inventory E2EEWorkspaceInventory, err error) {
	var response E2EEWorkspaceInventoryResponse
	if err = s.workspacePost(ctx, e2eeWorkspaceInventoryPath, E2EEWorkspacePlainRequest{Protocol: E2EEProtocolVersion}, &response); err == nil {
		inventory = response.Inventory
	}
	if inventory.Entries == nil {
		inventory.Entries = []E2EEWorkspaceEntry{}
	}
	inventory.Problem, err = e2eeResult(err)
	return inventory, err
}

func (s *Service) E2EEWorkspaceItems(ctx context.Context, request E2EEWorkspaceItemsRequest) (result E2EEWorkspaceItemsResult, err error) {
	result.Items = []E2EEWorkspaceItem{}
	var page E2EEWorkspacePageResponse
	if err = s.workspacePost(ctx, e2eeWorkspaceItemsPath, E2EEWorkspacePageRequest{Protocol: E2EEProtocolVersion, Kind: request.Kind, After: request.After,
		OnlyOpen: request.OnlyOpen}, &page); err == nil {
		for _, item := range page.Items {
			result.Items = append(result.Items, item.E2EEWorkspaceItem)
		}
		result.Next = page.Next
	}
	result.Problem, err = e2eeResult(err)
	return result, err
}

// settleItems records decisions in portions the server takes.
func (s *Service) settleItems(ctx context.Context, status E2EEWorkspaceItemState, items []E2EEWorkspaceItemRef) (settled, changed int64, err error) {
	for part := range slices.Chunk(items, maxWorkspaceSettle) {
		var response E2EEWorkspaceSettleResponse
		if err := s.workspacePost(ctx, e2eeWorkspaceSettlePath, E2EEWorkspaceSettleRequest{Protocol: E2EEProtocolVersion, Status: status, Items: part}, &response); err != nil {
			return settled, changed, err
		}
		settled, changed = settled+response.Settled, changed+response.Changed
	}
	return settled, changed, nil
}

// itemsInAccount returns the items of which the account has a version, as it is stored there now. An item that changed
// passes, so that the server reports it.
func (s *Service) itemsInAccount(ctx context.Context, refs []E2EEWorkspaceItemRef) (held []E2EEWorkspaceItemRef, missing int64, err error) {
	wanted, absent := map[string][]E2EEWorkspaceItemRef{}, map[string]bool{}
	for _, ref := range refs {
		if kind := workspaceKindNamed(ref.Kind); kind == nil || kind.fate != E2EEWorkspaceTransfer {
			return nil, 0, ipc.BadParam(msg.Errorf("This data cannot be marked like that"))
		}
		wanted[ref.Kind] = append(wanted[ref.Kind], ref)
	}
	for kind, refs := range wanted {
		var pages workspacePaging
		for after := ""; ; {
			var page E2EEWorkspacePageResponse
			if err := s.workspacePost(ctx, e2eeWorkspaceItemsPath, E2EEWorkspacePageRequest{Protocol: E2EEProtocolVersion, Kind: kind, After: after, Objects: true}, &page); err != nil {
				return nil, 0, err
			}
			if err := pages.follows(kind, after, page); err != nil {
				return nil, 0, err
			}
			items := slices.DeleteFunc(slices.Clone(page.Items), func(item E2EEWorkspacePageItem) bool { return !slices.Contains(refs, item.E2EEWorkspaceItemRef) })
			if err := s.workspaceSession(ctx, func(_ *remoteSession, a *encryptedAccount) error {
				if err := acceptWorkspacePage(a.userID, page.Items); err != nil {
					return err
				}
				var ids []string
				for _, item := range items {
					for _, object := range item.Objects {
						ids = append(ids, object.ID)
					}
				}
				objects, err := readAccount(ctx, a, slices.Compact(slices.Sorted(slices.Values(ids))))
				var known workspaceKnown
				if err == nil && kind == "known_hosts" {
					err = known.load(ctx, a)
				}
				for _, item := range items {
					if kind == "known_hosts" {
						// The account may hold its key of the host under another id.
						absent[workspaceKey(kind, item.ID)] = !slices.ContainsFunc(item.Objects, func(object E2EEWorkspaceObject) bool {
							var key knownHostObject
							if json.Unmarshal(object.Payload, &key) != nil {
								return false
							}
							return known.hasHost(key) || objects[object.ID].kind == KindKnownHost
						})
						continue
					}
					absent[workspaceKey(kind, item.ID)] = len(item.Objects) == 0 || slices.ContainsFunc(item.Objects, func(object E2EEWorkspaceObject) bool {
						current, ok := objects[object.ID]
						return !ok || !current.live() || compareDeleted(current.kind, current.plaintext) || !holdsEntries(object, current)
					})
				}
				return err
			}); err != nil {
				return nil, 0, err
			}
			if page.Next == "" {
				break
			}
			after = page.Next
		}
	}
	for _, ref := range refs {
		if absent[workspaceKey(ref.Kind, ref.ID)] {
			missing++
		} else {
			held = append(held, ref)
		}
	}
	return held, missing, nil
}

// holdsEntries reports whether the list of the account has a version of every entry in the object.
func holdsEntries(object E2EEWorkspaceObject, current accountObject) bool {
	if held, list := holdsOrderedEntry(object.Payload, current.plaintext); list {
		return held
	}
	theirs, ours, ok := mergedLists(object.Payload, current.plaintext)
	if !ok {
		return current.kind == object.Kind && object.Kind != KindPreference || object.Kind == KindPreference && !isMergedPreference(object.Payload)
	}
	return !slices.ContainsFunc(theirs.Live(), func(item mergeset.Item) bool {
		held, found := ours.Get(item.ID)
		return !found || held.Removed
	})
}

func isMergedPreference(payload []byte) bool {
	var preference preferenceObject
	return json.Unmarshal(payload, &preference) == nil && account.PreferenceKeyMerged(preference.Key)
}

func (s *Service) E2EEWorkspaceGiveUp(ctx context.Context, request E2EEWorkspaceGiveUpRequest) (result E2EEWorkspaceGiveUpResult, err error) {
	status := E2EEWorkspaceGivenUp
	if request.Undo {
		status = E2EEWorkspaceOpen
	}
	err = s.workspaceRun(ctx, func(ctx context.Context) error {
		items := request.Items
		if request.KeepAccount && !request.Undo {
			status = E2EEWorkspaceAccountKept
			if items, result.Missing, err = s.itemsInAccount(ctx, items); err != nil {
				return err
			}
		}
		result.GivenUp, result.Changed, err = s.settleItems(ctx, status, items)
		return err
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

// E2EEWorkspaceDelete asks for the deletion of what the user saw. The server goes on by itself then.
func (s *Service) E2EEWorkspaceDelete(ctx context.Context, request E2EEWorkspaceDeleteRequest) (status E2EEWorkspaceStatus, err error) {
	var response E2EEWorkspaceStatusResponse
	sent := false
	err = s.workspaceRun(ctx, func(ctx context.Context) error {
		s.workspacing.report(E2EEWorkspaceChecking, "", 0, 0)
		return s.workspaceSession(ctx, func(session *remoteSession, _ *encryptedAccount) error {
			sent = true
			return workspaceCall(ctx, session, e2eeWorkspaceDeletePath, E2EEWorkspaceConfirmRequest{Protocol: E2EEProtocolVersion, Digest: request.Digest,
				Deletable: request.Deletable, Lost: request.Lost, Account: request.AccountKept, Password: request.Password, Code: request.Code}, &response)
		})
	})
	if err == nil {
		return E2EEWorkspaceStatus{State: E2EEWorkspaceState(response.State), Digest: response.Digest, Total: response.Total,
			Deleted: response.Deleted, Left: response.Left, Missing: response.Missing}, nil
	}
	var refused *e2eeReasonError
	lost := sent && (!errors.As(err, &refused) || refused.reason == E2EEReasonCancelled)
	status, _ = s.workspaceStatus(context.WithoutCancel(ctx))
	confirmed := (status.State == E2EEWorkspaceDeleting || status.State == E2EEWorkspaceDone) && status.Digest == request.Digest
	switch {
	case confirmed && (lost || refused != nil && refused.reason == E2EEReasonWorkspaceDeleting):
		return status, nil // this request, or an earlier one with the same confirmation, took effect
	case lost:
		status = E2EEWorkspaceStatus{State: E2EEWorkspaceUnclear} // the request may still arrive
	}
	status.Problem, err = e2eeResult(err)
	return status, err
}

// E2EEWorkspaceStop ends the transfer or the export of this device. It does not touch a deletion on the server.
func (s *Service) E2EEWorkspaceStop(ctx context.Context) (E2EEWorkspaceStatus, error) {
	if cancel := s.workspacing.cancel.Load(); cancel != nil {
		(*cancel)()
	}
	if err := lockStep(ctx, &s.workspacing.mu); err != nil {
		problem, err := e2eeResult(err)
		return E2EEWorkspaceStatus{State: E2EEWorkspaceUnclear, Problem: problem}, err
	}
	s.workspacing.mu.Unlock()
	return s.workspaceStatus(ctx)
}

// workspaceOpenKinds reads the inventory and returns the open records of each kind with the fate, limited to the kinds
// that are asked for.
func (s *Service) workspaceOpenKinds(ctx context.Context, fate E2EEWorkspaceFate, only []string, exported bool) (kinds []E2EEWorkspaceEntry, total int64, err error) {
	for _, name := range only {
		if kind := workspaceKindNamed(name); kind == nil || kind.fate != fate {
			return nil, 0, ipc.BadParam(msg.Errorf("This data cannot be marked like that"))
		}
	}
	var response E2EEWorkspaceInventoryResponse
	if err := s.workspacePost(ctx, e2eeWorkspaceInventoryPath, E2EEWorkspacePlainRequest{Protocol: E2EEProtocolVersion}, &response); err != nil {
		return nil, 0, err
	}
	for _, entry := range response.Inventory.Entries {
		count := entry.Open
		if exported {
			count += entry.Exported
		}
		if entry.Fate == fate && count > 0 && (len(only) == 0 || slices.Contains(only, entry.Kind)) {
			kinds, total = append(kinds, entry), total+count
		}
	}
	return kinds, total, nil
}

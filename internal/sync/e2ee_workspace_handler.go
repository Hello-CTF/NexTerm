package sync

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	stdsync "sync"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

const (
	e2eeWorkspaceStatusPath    = "workspace/status"
	e2eeWorkspaceInventoryPath = "workspace/inventory"
	e2eeWorkspaceItemsPath     = "workspace/items"
	e2eeWorkspaceExportPath    = "workspace/export"
	e2eeWorkspaceSettlePath    = "workspace/settle"
	e2eeWorkspaceDeletePath    = "workspace/delete"

	workspaceItemsPage   = 200
	workspaceObjectsPage = 4 << 20
	maxWorkspaceSettle   = 5000
)

type E2EEWorkspacePlainRequest struct {
	Protocol int `json:"protocol"`
}

type E2EEWorkspaceStatusResponse struct {
	Protocol int    `json:"protocol"`
	State    string `json:"state"`
	Digest   string `json:"digest,omitempty"`
	Total    int64  `json:"total"`
	Deleted  int64  `json:"deleted"`
	Left     int64  `json:"left"`
	Missing  int64  `json:"missing"`
}

type E2EEWorkspaceInventoryResponse struct {
	Protocol  int                    `json:"protocol"`
	Inventory E2EEWorkspaceInventory `json:"inventory"`
}

// E2EEWorkspacePageRequest asks for a page of items, with Objects also for what carries them.
type E2EEWorkspacePageRequest struct {
	Protocol int    `json:"protocol"`
	Kind     string `json:"kind"`
	After    string `json:"after,omitempty"`
	OnlyOpen bool   `json:"only_open,omitempty"`
	Objects  bool   `json:"objects,omitempty"`
}

type E2EEWorkspacePageItem struct {
	E2EEWorkspaceItem
	Objects []E2EEWorkspaceObject `json:"objects,omitempty"`
}

type E2EEWorkspacePageResponse struct {
	Protocol int                     `json:"protocol"`
	Items    []E2EEWorkspacePageItem `json:"items"`
	Next     string                  `json:"next,omitempty"`
}

type E2EEWorkspaceReadRequest struct {
	Protocol int    `json:"protocol"`
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Cursor   string `json:"cursor,omitempty"`
}

type E2EEWorkspaceReadResponse struct {
	Protocol int                 `json:"protocol"`
	Parts    []E2EEWorkspacePart `json:"parts"`
	Next     string              `json:"next,omitempty"`
}

type E2EEWorkspaceSettleRequest struct {
	Protocol int                    `json:"protocol"`
	Status   E2EEWorkspaceItemState `json:"status"`
	Items    []E2EEWorkspaceItemRef `json:"items"`
}

type E2EEWorkspaceSettleResponse struct {
	Protocol int   `json:"protocol"`
	Settled  int64 `json:"settled"`
	Changed  int64 `json:"changed"`
}

type E2EEWorkspaceConfirmRequest struct {
	Protocol  int    `json:"protocol"`
	Digest    string `json:"digest"`
	Deletable int64  `json:"deletable"`
	Lost      int64  `json:"lost"`
	Account   int64  `json:"account_kept"`
	Password  string `json:"password"`
	Code      string `json:"code,omitempty"`
}

// E2EEWorkspaceDeleted says how a deletion ended, without any content.
type E2EEWorkspaceDeleted struct {
	Digest, MemberID     string
	Total, Deleted, Left int64
	// Missing are files that were not found.
	Missing int64
}

// workspaceServer runs the deletions of all accounts, one per account.
type workspaceServer struct {
	*workspaceStore
	database *store.Store
	engine   *Engine
	finished func(userID string, result E2EEWorkspaceDeleted)
	// forget makes the program drop what it holds in memory of the settings of the account.
	forget func(ctx context.Context, userID string)

	mu      stdsync.Mutex
	running map[string]bool
	done    stdsync.WaitGroup
}

func newWorkspaceServer(e2ee *e2eeStore, engine *Engine) *workspaceServer {
	return &workspaceServer{workspaceStore: &workspaceStore{e2eeStore: e2ee}, database: engine.store, engine: engine, running: map[string]bool{}}
}

// UseE2EEWorkspace gives the handler the files of the server and tells it whom to inform about a finished deletion. Call
// it before serving.
func (h *ObjectHandler) UseE2EEWorkspace(files E2EEWorkspaceFiles, finished func(userID string, result E2EEWorkspaceDeleted)) {
	if h.workspace != nil {
		h.workspace.files, h.workspace.finished = files, finished
	}
}

// run goes on with a confirmed deletion in the background. When it fails, the next status request or start of the
// server tries again.
func (h *ObjectHandler) run(userID string) {
	w := h.workspace
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running[userID] {
		return
	}
	w.running[userID] = true
	w.done.Go(func() {
		done, err := w.remove(context.Background(), userID)
		if w.forget != nil {
			// Also after an interruption. A manager that kept the old settings could write them back later.
			w.forget(context.Background(), userID)
		}
		w.mu.Lock()
		delete(w.running, userID)
		w.mu.Unlock()
		switch {
		case errors.Is(err, errWorkspaceHalted):
			h.logger.Info("deletion of readable server data was halted", "user", userID)
		case err != nil:
			h.logger.Error("deletion of readable server data was interrupted", "user", userID, "error", err)
		default:
			h.logger.Info("readable server data deleted", "user", userID, "total", done.Total, "deleted", done.Deleted, "left", done.Remaining, "missing", done.Missing)
			if w.finished != nil {
				w.finished(userID, E2EEWorkspaceDeleted{Digest: done.Digest, MemberID: done.MemberID, Total: done.Total, Deleted: done.Deleted, Left: done.Remaining, Missing: done.Missing})
			}
		}
	})
}

func (h *ObjectHandler) serveE2EEWorkspace(w http.ResponseWriter, r *http.Request, userID, action string) {
	session := e2eeSessionFrom(r.Context())
	if h.workspace == nil || session.Switch == nil || session.ID == "" {
		http.NotFound(w, r)
		return
	}
	fail := func(err error) { h.switchFailed(w, action, userID, err) }
	// allowed decodes the request and refuses everybody who is not a device of the encrypted account.
	allowed := func(request any, protocol *int) bool {
		if !decodeSyncRequest(w, r, request) || !e2eeProtocolOK(w, *protocol) {
			return false
		}
		if err := h.e2ee.requireMember(r.Context(), userID, session.ID); err != nil {
			fail(err)
			return false
		}
		return true
	}
	switch action {
	case e2eeWorkspaceStatusPath:
		var request E2EEWorkspacePlainRequest
		if allowed(&request, &request.Protocol) {
			h.serveWorkspaceStatus(w, r, userID, fail)
		}
	case e2eeWorkspaceInventoryPath:
		var request E2EEWorkspacePlainRequest
		if allowed(&request, &request.Protocol) {
			inventory, err := h.workspace.inventory(r.Context(), userID)
			if err != nil {
				fail(err)
				return
			}
			writeSyncJSON(w, http.StatusOK, E2EEWorkspaceInventoryResponse{Protocol: E2EEProtocolVersion, Inventory: inventory})
		}
	case e2eeWorkspaceItemsPath:
		var request E2EEWorkspacePageRequest
		if allowed(&request, &request.Protocol) {
			items, next, err := h.workspace.page(r.Context(), userID, request)
			if err != nil {
				fail(err)
				return
			}
			writeSyncJSON(w, http.StatusOK, E2EEWorkspacePageResponse{Protocol: E2EEProtocolVersion, Items: items, Next: next})
		}
	case e2eeWorkspaceExportPath:
		var request E2EEWorkspaceReadRequest
		if allowed(&request, &request.Protocol) {
			kind := workspaceKindNamed(request.Kind)
			if kind == nil || kind.fate != E2EEWorkspaceExport || request.ID == "" {
				fail(e2eeInvalid("kind"))
				return
			}
			if _, err := h.workspace.active(r.Context(), userID); err != nil {
				fail(err)
				return
			}
			parts, next, err := h.workspace.export(r.Context(), h.workspace.database, userID, kind, request.ID, request.Cursor)
			if err != nil {
				fail(err)
				return
			}
			writeSyncJSON(w, http.StatusOK, E2EEWorkspaceReadResponse{Protocol: E2EEProtocolVersion, Parts: parts, Next: next})
		}
	case e2eeWorkspaceSettlePath:
		var request E2EEWorkspaceSettleRequest
		if allowed(&request, &request.Protocol) {
			if len(request.Items) > maxWorkspaceSettle {
				fail(e2eeInvalid("too many items"))
				return
			}
			settled, changed, err := h.workspace.settle(r.Context(), userID, session.ID, request.Status, request.Items)
			if err != nil {
				fail(err)
				return
			}
			response := E2EEWorkspaceSettleResponse{Protocol: E2EEProtocolVersion, Changed: changed}
			for count := range maps.Values(settled) {
				response.Settled += count
			}
			if response.Settled > 0 {
				session.Switch.audit("e2ee_workspace_"+string(request.Status), map[string]any{"items": settled})
			}
			writeSyncJSON(w, http.StatusOK, response)
		}
	case e2eeWorkspaceDeletePath:
		var request E2EEWorkspaceConfirmRequest
		if allowed(&request, &request.Protocol) {
			if err := h.confirmWorkspace(r, userID, session, request); err != nil {
				fail(err)
				return
			}
			h.serveWorkspaceStatus(w, r, userID, fail)
		}
	default:
		http.NotFound(w, r)
	}
}

func (a *E2EESwitchAuthority) audit(kind string, detail map[string]any) {
	if a.Audit != nil {
		a.Audit(kind, detail)
	}
}

func (h *ObjectHandler) confirmWorkspace(r *http.Request, userID string, session E2EESession, request E2EEWorkspaceConfirmRequest) error {
	hash, refusal, err := session.Switch.Verify(r.Context(), request.Password, request.Code)
	if err != nil || refusal != "" {
		return orRefused(err, refusal)
	}
	// Nothing of the account may still write what is about to be deleted. New work is refused since the switch.
	if session.Switch.Stop == nil {
		return switchRefused(E2EEReasonWorkspaceInUse)
	}
	if err := session.Switch.Stop(r.Context()); err != nil {
		h.logger.Warn("deletion of readable server data refused: work is still running", "user", userID, "error", err)
		return switchRefused(E2EEReasonWorkspaceInUse)
	}
	if err := h.workspace.confirm(r.Context(), userID, workspaceConfirm{Digest: request.Digest, Deletable: request.Deletable, Lost: request.Lost, AccountKept: request.Account,
		SessionID: session.ID, PasswordHash: hash}); err != nil {
		return err
	}
	session.Switch.audit("e2ee_workspace_delete", map[string]any{"digest": request.Digest, "items": request.Deletable, "items_lost": request.Lost, "items_account_kept": request.Account})
	return nil
}

func (h *ObjectHandler) serveWorkspaceStatus(w http.ResponseWriter, r *http.Request, userID string, fail func(error)) {
	row, err := h.workspace.status(r.Context(), userID)
	if err != nil {
		fail(err)
		return
	}
	if row.State == store.E2EEWorkspaceDeleting {
		h.run(userID)
	}
	writeSyncJSON(w, http.StatusOK, E2EEWorkspaceStatusResponse{Protocol: E2EEProtocolVersion, State: row.State, Digest: row.Digest, Total: row.Total, Deleted: row.Deleted, Left: row.Remaining, Missing: row.Missing})
}

func transferKinds() (kinds []*workspaceKind) {
	for index := range workspaceKinds {
		if workspaceKinds[index].fate == E2EEWorkspaceTransfer {
			kinds = append(kinds, &workspaceKinds[index])
		}
	}
	return kinds
}

func (w *workspaceServer) inventory(ctx context.Context, userID string) (E2EEWorkspaceInventory, error) {
	view, err := w.view(ctx, userID)
	if err != nil {
		return E2EEWorkspaceInventory{}, err
	}
	_, sources, err := w.sources(ctx, w.engine, userID, transferKinds())
	if err != nil {
		return E2EEWorkspaceInventory{}, err
	}
	files, err := w.irregular(userID)
	if err != nil {
		return E2EEWorkspaceInventory{}, err
	}
	unavailable, locked := map[string]int64{}, map[string]int64{}
	for _, item := range view.units {
		key := workspaceKey(item.kind.name, item.id)
		if view.stateOf(item) == E2EEWorkspaceOpen && (sources[key].unavailable != "" || files[key]) {
			unavailable[item.kind.name] += item.records
			if sources[key].unavailable == workspaceLocked {
				locked[item.kind.name] += item.records
			}
		}
	}
	for index := range view.entries {
		entry := &view.entries[index]
		entry.Unavailable, entry.Locked = unavailable[entry.Kind], locked[entry.Kind]
		if entry.Fate == E2EEWorkspaceTransfer {
			entry.Partial = workspacePartial(entry.Kind)
		}
	}
	return E2EEWorkspaceInventory{Digest: view.digest, Entries: slices.Clip(append([]E2EEWorkspaceEntry{}, view.entries...)),
		Deletable: view.deletable, Lost: view.lost, AccountKept: view.accountKept, Open: view.open}, nil
}

// irregular names the kept files that cannot be read as files.
func (w *workspaceServer) irregular(userID string) (map[string]bool, error) {
	if w.files == nil {
		return nil, nil
	}
	files, err := w.files.Kept(userID)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, file := range files {
		if file.Irregular {
			names[workspaceKey(workspaceKeptFiles, file.ID)] = true
		}
	}
	return names, nil
}

func (w *workspaceServer) page(ctx context.Context, userID string, request E2EEWorkspacePageRequest) (page []E2EEWorkspacePageItem, next string, err error) {
	page = []E2EEWorkspacePageItem{}
	kind := workspaceKindNamed(request.Kind)
	if kind == nil || !kind.deletable() {
		return page, "", nil // what stays is listed by the inventory only
	}
	view, err := w.view(ctx, userID)
	if err != nil {
		return nil, "", err
	}
	var sources map[string]workspaceSource
	current := map[string]string{}
	if kind.fate == E2EEWorkspaceTransfer {
		var items []*workspaceItem
		if items, sources, err = w.sources(ctx, w.engine, userID, []*workspaceKind{kind}); err != nil {
			return nil, "", err
		}
		for _, item := range items {
			for _, unit := range item.units() {
				current[unit.id] = unit.ref().Hash
			}
		}
	}
	files, err := w.irregular(userID)
	if err != nil {
		return nil, "", err
	}
	size := 0
	for _, item := range view.units {
		if item.kind != kind || item.id <= request.After {
			continue
		}
		state := view.stateOf(item)
		if state == store.E2EEWorkspaceItemLost {
			state = E2EEWorkspaceGivenUp
		}
		if request.OnlyOpen && state != E2EEWorkspaceOpen {
			continue
		}
		if len(page) == workspaceItemsPage || size >= workspaceObjectsPage {
			return page, page[len(page)-1].ID, nil
		}
		key := workspaceKey(kind.name, item.id)
		entry := E2EEWorkspacePageItem{E2EEWorkspaceItem: E2EEWorkspaceItem{E2EEWorkspaceItemRef: item.ref(), Name: item.name, Bytes: item.bytes,
			Records: item.records, UpdatedAt: item.updated, State: state, Unavailable: sources[key].unavailable}}
		entry.References = view.references(item, sources[key].objects)
		if files[key] {
			entry.Unavailable = workspaceDamaged
		}
		if request.Objects {
			if current[item.id] != entry.Hash {
				return nil, "", switchRefused(E2EEReasonWorkspaceChanged)
			}
			entry.Objects = sources[key].objects
			for _, object := range entry.Objects {
				size += len(object.Payload)
			}
		}
		page = append(page, entry)
	}
	return page, "", nil
}

package sync

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// E2EEWorkspaceFile is one entry the server keeps for the account outside the database.
type E2EEWorkspaceFile struct {
	ID    string
	Name  string
	Bytes int64
	// Content changes whenever the files of the entry do.
	Content  string
	Modified int64
	// Records is how many entries it stands for; 0 is one.
	Records int64
	// Irregular is set when the entry holds something that cannot be read as a file.
	Irregular bool
}

// E2EEWorkspaceFiles reaches the files of the server. Every method looks only at entries that name the account as their
// owner; an entry without a readable owner is not the account's.
type E2EEWorkspaceFiles interface {
	Kept(userID string) ([]E2EEWorkspaceFile, error)
	OpenKept(userID, id string) (name string, file io.ReadSeekCloser, err error)
	RemoveKept(userID, id string) error
	// Leftovers returns what the account has under one of the names below, or fails with ErrE2EEWorkspaceFileUnreadable.
	// RemoveLeftover deletes an entry that still has the content, or fails with ErrE2EEWorkspaceFileChanged. An entry that
	// is in use counts as changed.
	Leftovers(userID, name string) ([]E2EEWorkspaceFile, error)
	RemoveLeftover(userID, name string, file E2EEWorkspaceFile) error
	// RemoveEmpty deletes what an interrupted removal left of an entry: a directory that holds only the name of its owner.
	RemoveEmpty(userID, name, id string) error
	// HostKeys returns the copy of the host keys the account trusts, or nil when there is none. RemoveHostKeys deletes that
	// file while it still has this content.
	HostKeys(userID string) ([]byte, error)
	RemoveHostKeys(userID string, content []byte) error
	// RemoveHostKeyLeftovers deletes the unfinished drafts of that file.
	RemoveHostKeyLeftovers(userID string) error
	// Others returns the entries of the data directory that hold something of the account and that no other method
	// returns, as a count and a size per top level name, and under E2EEWorkspaceUnassigned what could belong to anybody.
	Others(userID string) (map[string][2]int64, error)
}

const workspaceKeptFiles = "kept_files"

// The entries of the data directory that hold what accounts kept or left behind. The last two are one file for all accounts.
const (
	E2EEWorkspaceKeptDirectory    = "files"
	E2EEWorkspaceStagedFiles      = "blobs"
	E2EEWorkspaceInventoryWatches = "inventory-ssh-watches.json"
	E2EEWorkspaceStagingTargets   = "chunked-staging-targets.json"
)

var (
	// ErrE2EEWorkspaceFileChanged says that an entry has another content by now, or is being used.
	ErrE2EEWorkspaceFileChanged = errors.New("the entry changed")
	// ErrE2EEWorkspaceFileUnreadable says that nobody can tell what a file holds of the account.
	ErrE2EEWorkspaceFileUnreadable = errors.New("the file cannot be read completely")
)

// E2EEWorkspaceShared is a file with entries of many accounts, seen by the program that writes it. Both methods hold the
// lock of that program. A file that cannot be read completely is an error and stays as it is.
type E2EEWorkspaceShared interface {
	// Owned returns the entries of the account in one form, and how many there are.
	Owned(userID string) (content []byte, entries int64, err error)
	// Remove deletes them from the file and from memory while they still are the content, or fails with
	// ErrE2EEWorkspaceFileChanged.
	Remove(userID string, content []byte) error
}

// E2EEWorkspaceUnassigned stands for the files of the data directory that neither name an account nor are known.
const E2EEWorkspaceUnassigned = "*"

var (
	// errWorkspaceHeld leaves an item in place because rows outside of it depend on it.
	errWorkspaceHeld = errors.New("other rows depend on the item")
	// errWorkspaceHalted ends a deletion that is not confirmed any more.
	errWorkspaceHalted = errors.New("the deletion was called off")
)

// workspaceStore reads and deletes the readable data that a server still holds for an encrypted account. What may be
// deleted is decided three times: workspaceKinds names the data, a row of user_e2ee_workspace_item names the item with
// the content the user saw, and the item must still have that content when it is deleted.
type workspaceStore struct {
	*e2eeStore
	files E2EEWorkspaceFiles
}

type workspaceView struct {
	entries  []E2EEWorkspaceEntry
	items    []*workspaceItem // of the kinds a deletion may reach
	units    []*workspaceItem // the items, with the entries of a list in place of the list
	targets  map[string][]*workspaceItem
	status   map[string]E2EEWorkspaceItemState
	digest   string
	revision int64
	state    string

	deletable, lost, accountKept, open int64
}

func workspaceKey(kind, id string) string { return kind + "\x00" + id }

func (v *workspaceView) stateOf(item *workspaceItem) E2EEWorkspaceItemState {
	return cmp.Or(v.status[workspaceKey(item.kind.name, item.id)], E2EEWorkspaceOpen)
}

// ofFiles reports whether the items of the kind are entries of the data directory.
func (k *workspaceKind) ofFiles() bool { return k.deletable() && len(k.files) > 0 }

func (o *workspaceStore) fileItems(userID string, kind *workspaceKind, only string) ([]*workspaceItem, error) {
	if o.files == nil {
		return nil, nil
	}
	var files []E2EEWorkspaceFile
	var err error
	if kind.name == workspaceKeptFiles {
		files, err = o.files.Kept(userID)
	} else {
		files, err = o.files.Leftovers(userID, kind.files[0])
	}
	if err != nil {
		return nil, err
	}
	var items []*workspaceItem
	for _, file := range files {
		if only != "" && file.ID != only {
			continue
		}
		sum := sha256.Sum256([]byte(file.Content))
		items = append(items, &workspaceItem{kind: kind, id: file.ID, hash: sum[:], name: file.Name, records: max(file.Records, 1), bytes: file.Bytes,
			updated: file.Modified, file: &file})
	}
	slices.SortFunc(items, func(a, b *workspaceItem) int { return strings.Compare(a.id, b.id) })
	return items, nil
}

func (o *workspaceStore) itemsOf(ctx context.Context, tx *gorm.DB, userID string, kind *workspaceKind, only string, lock bool) ([]*workspaceItem, error) {
	if kind.ofFiles() {
		return o.fileItems(userID, kind, only)
	}
	return readWorkspaceItems(ctx, tx, userID, kind, only, lock)
}

func validWorkspaceUser(userID string) error {
	// Every account id is a ULID. Anything else could match unrelated setting keys.
	if !ids.Valid(userID) {
		return e2eeInvalid("account id")
	}
	return nil
}

// active returns the state row of an account whose encryption is on.
func (o *workspaceStore) active(ctx context.Context, userID string) (*store.UserE2EE, error) {
	q := o.q.UserE2EE
	row, err := q.WithContext(ctx).Where(q.UserID.Eq(userID)).First()
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, syncDBError(err)
	}
	if err != nil || row.Mode != string(account.E2EEActive) {
		return nil, switchRefused(E2EEReasonNotEncrypted)
	}
	return row, nil
}

// view reads everything the server holds for the account. It writes nothing, and two views of the same data are equal.
func (o *workspaceStore) view(ctx context.Context, userID string) (view *workspaceView, err error) {
	if err := validWorkspaceUser(userID); err != nil {
		return nil, err
	}
	err = o.snapshot(ctx, func(tx *gorm.DB) error {
		row, err := store.QueryOn(o.db, tx, o.q.UserE2EE.WithContext(ctx)).Where(o.q.UserE2EE.UserID.Eq(userID)).First()
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err != nil || row.Mode != string(account.E2EEActive) {
			return switchRefused(E2EEReasonNotEncrypted)
		}
		view, err = o.viewIn(ctx, tx, userID)
		return err
	})
	return view, err
}

func (o *workspaceStore) viewIn(ctx context.Context, tx *gorm.DB, userID string) (*workspaceView, error) {
	view := &workspaceView{status: map[string]E2EEWorkspaceItemState{}}
	workspace, decision := o.q.UserE2EEWorkspace, o.q.UserE2EEWorkspaceItem
	state, err := store.QueryOn(o.db, tx, workspace.WithContext(ctx)).Where(workspace.UserID.Eq(userID)).First()
	switch {
	case err == nil:
		view.state, view.revision = state.State, state.Revision
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return nil, err
	}
	rows, err := store.QueryOn(o.db, tx, decision.WithContext(ctx)).Where(decision.UserID.Eq(userID)).Find()
	if err != nil {
		return nil, err
	}
	decided := make(map[string]*store.UserE2EEWorkspaceItem, len(rows))
	for _, row := range rows {
		decided[workspaceKey(row.Kind, row.ItemID)] = row
	}
	settings, err := readWorkspaceSettings(tx.WithContext(ctx), userID)
	if err != nil {
		return nil, err
	}
	var others map[string][2]int64
	if o.files != nil {
		if others, err = o.files.Others(userID); err != nil {
			return nil, err
		}
		if content, err := o.files.HostKeys(userID); err != nil {
			return nil, err
		} else if content != nil {
			// What a row explains is part of the known hosts.
			left, err := unexplainedHostKeys(ctx, tx, userID, content, nil)
			if err != nil {
				return nil, err
			}
			if left > 0 {
				others = maps.Clone(others)
				if others == nil {
					others = map[string][2]int64{}
				}
				others[platform.HostKeyDir] = [2]int64{left, int64(len(content))}
			}
		}
	}

	digest := sha256.New()
	for index := range workspaceKinds {
		kind := &workspaceKinds[index]
		entry := E2EEWorkspaceEntry{Kind: kind.name, Fate: kind.fate, Undecided: kind.undecided}
		if kind.deletable() {
			items, err := o.itemsOf(ctx, tx, userID, kind, "", false)
			if errors.Is(err, ErrE2EEWorkspaceFileUnreadable) {
				// It can hold something of the account, so it blocks as an unknown file.
				if others = maps.Clone(others); others == nil {
					others = map[string][2]int64{}
				}
				others[kind.files[0]] = [2]int64{1, 0}
			} else if err != nil {
				return nil, err
			}
			var units []*workspaceItem
			for _, item := range items {
				units = append(units, item.units()...)
				if item.entries != nil {
					fmt.Fprintf(digest, "list %q %q %x\n", kind.name, item.id, item.hash)
				}
			}
			view.units = append(view.units, units...)
			for _, item := range units {
				key, status := workspaceKey(kind.name, item.id), E2EEWorkspaceOpen
				if row := decided[key]; row != nil && bytes.Equal(row.Hash, item.hash) {
					status = E2EEWorkspaceItemState(row.Status)
				}
				if kind.fate == E2EEWorkspaceLost {
					status = store.E2EEWorkspaceItemLost
				}
				entry.Items, entry.Bytes = entry.Items+item.records, entry.Bytes+item.bytes
				switch status {
				case E2EEWorkspaceTransferred:
					entry.Transferred += item.records
				case E2EEWorkspaceExported:
					entry.Exported += item.records
				case E2EEWorkspaceGivenUp:
					entry.GivenUp += item.records
				case E2EEWorkspaceAccountKept:
					entry.AccountKept += item.records
				case store.E2EEWorkspaceItemLost:
					view.lost += item.records
				default:
					status = E2EEWorkspaceOpen
					entry.Open += item.records
				}
				view.status[key] = status
				fmt.Fprintf(digest, "%q %q %x %q %d\n", kind.name, item.id, item.hash, status, item.records)
			}
			view.items = append(view.items, items...)
			view.lost += entry.GivenUp
			view.accountKept += entry.AccountKept
			view.open += entry.Open
			view.deletable += entry.Items
		} else {
			for _, table := range kind.tables {
				var count int64
				if err := workspaceOwned(tx.WithContext(ctx), table, userID).Count(&count).Error; err != nil {
					return nil, err
				}
				entry.Items += count
			}
			for _, setting := range settings {
				if matchWorkspaceSetting(setting.Key, userID) == kind {
					entry.Items, entry.Bytes = entry.Items+1, entry.Bytes+int64(len(setting.Value))
				}
			}
			for _, file := range kind.files {
				entry.Items, entry.Bytes = entry.Items+others[file][0], entry.Bytes+others[file][1]
				delete(others, file)
			}
		}
		if entry.Items > 0 {
			view.entries = append(view.entries, entry)
		}
	}
	unknown, err := workspaceUnknown(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	for name, count := range others {
		unknown["file "+name] = count[0]
	}
	names := make([]string, 0, len(unknown))
	for name := range unknown {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		view.entries = append(view.entries, E2EEWorkspaceEntry{Kind: name, Fate: E2EEWorkspaceUnknown, Items: unknown[name], Open: unknown[name]})
		view.open += unknown[name]
		fmt.Fprintf(digest, "unknown %q %d\n", name, unknown[name])
	}
	view.digest = hex.EncodeToString(digest.Sum(nil))
	return view, nil
}

// lockWorkspace locks the account for a decision of the session's device. The mode must be active: while encryption is
// being turned on or off nothing is decided or deleted.
func (o *workspaceStore) lockWorkspace(ctx context.Context, tx *gorm.DB, userID, sessionID string) (row *store.UserE2EE, workspace *store.UserE2EEWorkspace, member string, err error) {
	if row, _, err = o.switchRow(ctx, tx, userID); err != nil {
		return nil, nil, "", err
	}
	if row == nil || row.Mode != string(account.E2EEActive) {
		return nil, nil, "", switchRefused(E2EEReasonNotEncrypted)
	}
	if member, err = o.sessionMemberOf(ctx, tx, row, sessionID); err != nil {
		return nil, nil, "", err
	}
	q := o.q.UserE2EEWorkspace
	workspace, err = store.QueryOn(o.db, tx, q.WithContext(ctx)).Where(q.UserID.Eq(userID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		workspace = &store.UserE2EEWorkspace{UserID: userID, UpdatedAt: o.now().UnixMilli()}
		err = tx.WithContext(ctx).Omit(clause.Associations).Create(workspace).Error
	}
	if err == nil && workspace.State == store.E2EEWorkspaceDeleting {
		err = switchRefused(E2EEReasonWorkspaceDeleting)
	}
	return row, workspace, member, err
}

func (o *workspaceStore) updateWorkspace(ctx context.Context, tx *gorm.DB, userID string, columns map[string]any) error {
	columns["updated_at"] = o.now().UnixMilli()
	q := o.q.UserE2EEWorkspace
	_, err := store.QueryOn(o.db, tx, q.WithContext(ctx)).Where(q.UserID.Eq(userID)).UpdateColumns(columns)
	return err
}

func workspaceStatusAllowed(kind *workspaceKind, status E2EEWorkspaceItemState) bool {
	switch status {
	case E2EEWorkspaceTransferred, E2EEWorkspaceAccountKept:
		return kind.fate == E2EEWorkspaceTransfer
	case E2EEWorkspaceExported:
		return kind.fate == E2EEWorkspaceExport
	case E2EEWorkspaceGivenUp:
		return kind.fate == E2EEWorkspaceTransfer || kind.fate == E2EEWorkspaceExport
	}
	return false
}

// settle records what a device did with items, or that the user gives them up. An item that has another content by now
// is not settled and counts as changed. With the status open, items whose copy on the server the user gave up need a
// decision again. The result
// counts records per kind.
func (o *workspaceStore) settle(ctx context.Context, userID, sessionID string, status E2EEWorkspaceItemState, refs []E2EEWorkspaceItemRef) (settled map[string]int64, changed int64, err error) {
	if err := validWorkspaceUser(userID); err != nil {
		return nil, 0, err
	}
	current := map[string]*workspaceItem{}
	read := map[string]bool{}
	for _, ref := range refs {
		kind := workspaceKindNamed(ref.Kind)
		wanted := status
		if status == E2EEWorkspaceOpen {
			wanted = E2EEWorkspaceGivenUp
		}
		if kind == nil || !workspaceStatusAllowed(kind, wanted) {
			return nil, 0, ipc.BadParam(msg.Errorf("This data cannot be marked like that"))
		}
		if read[ref.Kind] {
			continue
		}
		read[ref.Kind] = true
		if err := o.snapshot(ctx, func(tx *gorm.DB) error {
			items, err := o.itemsOf(ctx, tx, userID, kind, "", false)
			for _, item := range items {
				for _, unit := range item.units() {
					current[workspaceKey(kind.name, unit.id)] = unit
				}
			}
			return err
		}); err != nil {
			return nil, 0, err
		}
	}
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		settled, changed = map[string]int64{}, 0
		_, workspace, _, err := o.lockWorkspace(ctx, tx, userID, sessionID)
		if err != nil {
			return err
		}
		now := o.now().UnixMilli()
		var rows []store.UserE2EEWorkspaceItem
		seen := map[string]bool{}
		for _, ref := range refs {
			key := workspaceKey(ref.Kind, ref.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			item := current[key]
			if item == nil || item.ref() != ref {
				changed++
				continue
			}
			if status == E2EEWorkspaceOpen {
				q := o.q.UserE2EEWorkspaceItem
				result, err := store.QueryOn(o.db, tx, q.WithContext(ctx)).Where(q.UserID.Eq(userID), q.Kind.Eq(ref.Kind), q.ItemID.Eq(ref.ID),
					q.Status.In(string(E2EEWorkspaceGivenUp), string(E2EEWorkspaceAccountKept))).Delete()
				if err != nil {
					return err
				}
				if result.RowsAffected > 0 {
					settled[ref.Kind] += item.records
				}
				continue
			}
			settled[ref.Kind] += item.records
			rows = append(rows, store.UserE2EEWorkspaceItem{UserID: userID, Kind: ref.Kind, ItemID: ref.ID, Hash: item.hash, Status: string(status), Records: item.records, UpdatedAt: now})
		}
		if len(rows) == 0 && len(settled) == 0 {
			return nil
		}
		if len(rows) == 0 {
			return o.updateWorkspace(ctx, tx, userID, map[string]any{"revision": workspace.Revision + 1})
		}
		if err := tx.WithContext(ctx).Omit(clause.Associations).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "kind"}, {Name: "item_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"hash", "status", "records", "updated_at"}),
		}).CreateInBatches(rows, e2eeWriteBatchRows).Error; err != nil {
			return err
		}
		return o.updateWorkspace(ctx, tx, userID, map[string]any{"revision": workspace.Revision + 1})
	})
	return settled, changed, err
}

type workspaceConfirm struct {
	Digest          string
	Deletable, Lost int64
	AccountKept     int64
	SessionID       string
	PasswordHash    string // as it was verified before
}

// confirm starts the deletion of exactly what the user saw. From here on the decisions are the complete list of what is
// deleted: whatever is written later is not on it.
func (o *workspaceStore) confirm(ctx context.Context, userID string, request workspaceConfirm) error {
	view, err := o.view(ctx, userID)
	if err != nil {
		return err
	}
	switch {
	case view.state == store.E2EEWorkspaceDeleting:
		return switchRefused(E2EEReasonWorkspaceDeleting)
	case view.digest != request.Digest || view.deletable != request.Deletable || view.lost != request.Lost || view.accountKept != request.AccountKept:
		return switchRefused(E2EEReasonWorkspaceChanged)
	case view.open > 0:
		return switchRefused(E2EEReasonWorkspaceOpen)
	}
	return o.transaction(ctx, func(tx *gorm.DB) error {
		row, workspace, member, err := o.lockWorkspace(ctx, tx, userID, request.SessionID)
		if err != nil {
			return err
		}
		if row.CleanupState != "" {
			return e2eeChanging()
		}
		user, err := o.usableAccount(ctx, tx, userID)
		if err != nil {
			return err
		}
		if user.PasswordHash != request.PasswordHash {
			return switchRefused(E2EEReasonWrongPassword)
		}
		if workspace.Revision != view.revision {
			return switchRefused(E2EEReasonWorkspaceChanged)
		}
		now := o.now().UnixMilli()
		decision := o.q.UserE2EEWorkspaceItem
		if _, err := store.QueryOn(o.db, tx, decision.WithContext(ctx)).Where(decision.UserID.Eq(userID)).Delete(); err != nil {
			return err
		}
		rows := make([]store.UserE2EEWorkspaceItem, 0, len(view.items))
		for _, item := range view.items {
			status := view.stateOf(item)
			if item.entries != nil {
				status = E2EEWorkspaceTransferred // every entry has a decision, or view.open would not be 0
			}
			rows = append(rows, store.UserE2EEWorkspaceItem{UserID: userID, Kind: item.kind.name, ItemID: item.id, Hash: item.hash,
				Status: string(status), Records: item.records, UpdatedAt: now})
		}
		if len(rows) > 0 {
			if err := tx.WithContext(ctx).Omit(clause.Associations).CreateInBatches(rows, e2eeWriteBatchRows).Error; err != nil {
				return err
			}
		}
		return o.updateWorkspace(ctx, tx, userID, map[string]any{"state": store.E2EEWorkspaceDeleting, "revision": workspace.Revision + 1,
			"digest": view.digest, "member_id": member, "total": view.deletable, "deleted": 0, "remaining": 0, "missing": 0})
	})
}

func (o *workspaceStore) status(ctx context.Context, userID string) (store.UserE2EEWorkspace, error) {
	q := o.q.UserE2EEWorkspace
	row, err := q.WithContext(ctx).Where(q.UserID.Eq(userID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return store.UserE2EEWorkspace{}, nil
	}
	if err != nil {
		return store.UserE2EEWorkspace{}, syncDBError(err)
	}
	return *row, nil
}

// deleting locks a confirmed deletion of an account that is still in the state the user confirmed it in.
func (o *workspaceStore) deleting(ctx context.Context, tx *gorm.DB, userID string) (*store.UserE2EEWorkspace, error) {
	row, _, err := o.switchRow(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if row == nil || row.Mode != string(account.E2EEActive) {
		return nil, errWorkspaceHalted
	}
	if _, err := o.usableAccount(ctx, tx, userID); err != nil {
		var refused *ipc.Error
		if errors.As(err, &refused) || errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errWorkspaceHalted
		}
		return nil, err
	}
	q := o.q.UserE2EEWorkspace
	workspace, err := store.QueryOn(o.db, tx, q.WithContext(ctx)).Where(q.UserID.Eq(userID), q.State.Eq(store.E2EEWorkspaceDeleting)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errWorkspaceHalted
	}
	return workspace, err
}

// remove goes on with a confirmed deletion. One that may not go on ends for good: whatever stopped it, the rest needs a
// new confirmation, also when the account can be used again later.
func (o *workspaceStore) remove(ctx context.Context, userID string) (done *store.UserE2EEWorkspace, err error) {
	done, err = o.removeConfirmed(ctx, userID)
	if !errors.Is(err, errWorkspaceHalted) {
		return done, err
	}
	if halted := o.transaction(ctx, func(tx *gorm.DB) error {
		if _, err := o.deleting(ctx, tx, userID); !errors.Is(err, errWorkspaceHalted) {
			return err
		}
		return store.HaltE2EEWorkspaceDeletion(ctx, o.db, tx, o.q, userID)
	}); halted != nil {
		return nil, halted
	}
	return nil, err
}

// removeConfirmed deletes the confirmed items one by one and can go on after an interruption at any point. An item that
// changed after the confirmation stays.
func (o *workspaceStore) removeConfirmed(ctx context.Context, userID string) (done *store.UserE2EEWorkspace, err error) {
	if err := validWorkspaceUser(userID); err != nil {
		return nil, err
	}
	if err := o.removeHostKeyCopy(ctx, userID); err != nil {
		return nil, err
	}
	decision := o.q.UserE2EEWorkspaceItem
	for {
		rows, err := decision.WithContext(ctx).Select(decision.Kind, decision.ItemID).Where(decision.UserID.Eq(userID)).Find()
		if err != nil {
			return nil, syncDBError(err)
		}
		slices.SortFunc(rows, func(a, b *store.UserE2EEWorkspaceItem) int {
			return cmp.Or(cmp.Compare(workspaceOrder(a.Kind), workspaceOrder(b.Kind)), strings.Compare(a.ItemID, b.ItemID))
		})
		progress, held := false, false
		for _, row := range rows {
			switch err := o.removeItem(ctx, userID, row.Kind, row.ItemID, false); {
			case errors.Is(err, errWorkspaceHeld):
				held = true
			case err != nil:
				return nil, err
			default:
				progress = true
			}
		}
		if held && progress {
			continue // a group goes after the groups in it
		}
		for _, row := range rows {
			if !held {
				break
			}
			if err := o.removeItem(ctx, userID, row.Kind, row.ItemID, true); err != nil {
				return nil, err
			}
		}
		break
	}
	// What is left changed or arrived after the confirmation. The next inventory shows it as undecided.
	var remaining int64
	if err := o.snapshot(ctx, func(tx *gorm.DB) error {
		view, err := o.viewIn(ctx, tx, userID)
		if err == nil {
			remaining = view.deletable
		}
		return err
	}); err != nil {
		return nil, err
	}
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		var err error
		if done, err = o.deleting(ctx, tx, userID); err != nil {
			return err
		}
		done.State, done.Remaining = store.E2EEWorkspaceDone, remaining
		return o.updateWorkspace(ctx, tx, userID, map[string]any{"state": done.State, "remaining": remaining})
	})
	if err != nil {
		return nil, err
	}
	return done, nil
}

// removeHostKeyCopy deletes the second copy of the known hosts that the server keeps in a file. It goes before the rows,
// because only they tell what its entries are: all of them have to belong to rows whose deletion is confirmed. When the
// deletion is interrupted, the server writes the file again from the rows that are left.
func (o *workspaceStore) removeHostKeyCopy(ctx context.Context, userID string) error {
	if o.files == nil {
		return nil
	}
	content, err := o.files.HostKeys(userID)
	if err != nil {
		return err
	}
	return o.transaction(ctx, func(tx *gorm.DB) error {
		if _, err := o.deleting(ctx, tx, userID); err != nil {
			return err
		}
		if err := o.files.RemoveHostKeyLeftovers(userID); err != nil || content == nil {
			return err
		}
		kind, q := workspaceKindNamed("known_hosts"), o.q.UserE2EEWorkspaceItem
		decisions, err := store.QueryOn(o.db, tx, q.WithContext(ctx)).Where(q.UserID.Eq(userID), q.Kind.Eq(kind.name)).Find()
		if err != nil || len(decisions) == 0 {
			return err
		}
		items, err := o.itemsOf(ctx, tx, userID, kind, "", true)
		if err != nil {
			return err
		}
		hashes, confirmed := map[string][]byte{}, map[string]bool{}
		for _, item := range items {
			hashes[item.id] = item.hash
		}
		for _, decision := range decisions {
			confirmed[decision.ItemID] = workspaceStatusAllowed(kind, E2EEWorkspaceItemState(decision.Status)) && bytes.Equal(hashes[decision.ItemID], decision.Hash)
		}
		left, err := unexplainedHostKeys(ctx, tx, userID, content, confirmed)
		if err != nil || left > 0 {
			return err
		}
		return o.files.RemoveHostKeys(userID, content)
	})
}

// unexplainedHostKeys counts the entries of the copy that no known host of the account explains, or only one that is not
// in confirmed when that is given. A copy that cannot be read counts as one.
func unexplainedHostKeys(ctx context.Context, tx *gorm.DB, userID string, content []byte, confirmed map[string]bool) (int64, error) {
	type hostKey struct {
		Host        string `json:"host"`
		Port        int32  `json:"port"`
		KeyType     string `json:"keyType"`
		Fingerprint string `json:"fingerprint"`
		Key         string `json:"key"`
	}
	var file struct {
		Version int       `json:"version"`
		Keys    []hostKey `json:"keys"`
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&file) != nil || decoder.More() || file.Version != 1 {
		return 1, nil
	}
	var rows []store.KnownHostRow
	if err := workspaceOwned(tx.WithContext(ctx), "known_host", userID).Find(&rows).Error; err != nil {
		return 0, err
	}
	explained := map[hostKey]bool{}
	for _, row := range rows {
		if confirmed == nil || confirmed[row.ID] {
			explained[hostKey{Host: row.Host, Port: row.Port, KeyType: row.KeyType, Fingerprint: row.Fingerprint}] = true
		}
	}
	left := int64(0)
	for _, key := range file.Keys {
		key.Key = "" // the fingerprint stands for it
		if !explained[key] {
			left++
		}
	}
	return left, nil
}

func workspaceOrder(name string) int {
	return slices.IndexFunc(workspaceKinds, func(kind workspaceKind) bool { return kind.name == name })
}

// removeItem deletes one confirmed item together with its decision, or only the decision when the item may not go any
// more. leave drops the decision in any case.
func (o *workspaceStore) removeItem(ctx context.Context, userID, name, id string, leave bool) error {
	return o.transaction(ctx, func(tx *gorm.DB) error {
		workspace, err := o.deleting(ctx, tx, userID)
		if err != nil {
			return err
		}
		q := o.q.UserE2EEWorkspaceItem
		decision, err := store.QueryOn(o.db, tx, q.WithContext(ctx)).Where(q.UserID.Eq(userID), q.Kind.Eq(name), q.ItemID.Eq(id)).First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		kind, deleted, missing := workspaceKindNamed(name), int64(0), int64(0)
		allowed := kind != nil && (kind.fate == E2EEWorkspaceLost && decision.Status == store.E2EEWorkspaceItemLost ||
			workspaceStatusAllowed(kind, E2EEWorkspaceItemState(decision.Status)))
		if allowed && !leave {
			items, err := o.itemsOf(ctx, tx, userID, kind, id, true)
			unreadable := errors.Is(err, ErrE2EEWorkspaceFileUnreadable)
			if err != nil && !unreadable {
				return err
			}
			switch {
			case unreadable: // stays
			case len(items) == 0 && kind.ofFiles():
				// It went before its decision when an earlier attempt was interrupted here, or the server removed an old
				// upload by itself. It can also be in the data directory of another server, so it does not count as deleted.
				missing = decision.Records
				if err := o.files.RemoveEmpty(userID, kind.files[0], id); err != nil {
					return err
				}
			case len(items) == 0:
				deleted = decision.Records
			case len(items) == 1 && bytes.Equal(items[0].hash, decision.Hash):
				switch {
				case kind.name == workspaceKeptFiles:
					err = o.files.RemoveKept(userID, id)
				case kind.ofFiles():
					err = o.files.RemoveLeftover(userID, kind.files[0], *items[0].file)
				default:
					err = deleteWorkspaceRows(ctx, tx, userID, items[0])
				}
				switch {
				case err == nil:
					deleted = decision.Records
				case !errors.Is(err, ErrE2EEWorkspaceFileChanged): // a changed one stays like any other
					return err
				}
			}
		}
		if _, err := store.QueryOn(o.db, tx, q.WithContext(ctx)).Where(q.UserID.Eq(userID), q.Kind.Eq(name), q.ItemID.Eq(id)).Delete(); err != nil {
			return err
		}
		if deleted+missing == 0 {
			return nil
		}
		return o.updateWorkspace(ctx, tx, userID, map[string]any{"deleted": workspace.Deleted + deleted, "missing": workspace.Missing + missing})
	})
}

func (o *workspaceStore) unfinished(ctx context.Context) (userIDs []string, err error) {
	q := o.q.UserE2EEWorkspace
	err = q.WithContext(ctx).Where(q.State.Eq(store.E2EEWorkspaceDeleting)).Order(q.UserID).Pluck(q.UserID, &userIDs)
	return userIDs, syncDBError(err)
}

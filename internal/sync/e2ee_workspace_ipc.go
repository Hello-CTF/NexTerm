package sync

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

const (
	CommandE2EEWorkspaceStatus    = "sync_e2ee_workspace_status"
	CommandE2EEWorkspaceInventory = "sync_e2ee_workspace_inventory"
	CommandE2EEWorkspaceItems     = "sync_e2ee_workspace_items"
	CommandE2EEWorkspaceTransfer  = "sync_e2ee_workspace_transfer"
	CommandE2EEWorkspaceExport    = "sync_e2ee_workspace_export"
	CommandE2EEWorkspaceGiveUp    = "sync_e2ee_workspace_give_up"
	CommandE2EEWorkspaceDelete    = "sync_e2ee_workspace_delete"
	CommandE2EEWorkspaceStop      = "sync_e2ee_workspace_stop"
)

// E2EEWorkspaceState is how far the deletion of the readable server data is.
type E2EEWorkspaceState string

const (
	// E2EEWorkspaceIdle: nothing was confirmed, or an earlier deletion was called off.
	E2EEWorkspaceIdle E2EEWorkspaceState = ""
	// E2EEWorkspaceDeleting: the user confirmed, and the server deletes what was confirmed, also after a restart.
	E2EEWorkspaceDeleting E2EEWorkspaceState = "deleting"
	// E2EEWorkspaceDone: everything that was confirmed is deleted. Left counts what changed after the confirmation and
	// was therefore kept; it needs a new decision.
	E2EEWorkspaceDone E2EEWorkspaceState = "done"
	// E2EEWorkspaceUnclear: the server did not say, see Problem. Never present this as a deletion that did not begin; ask
	// for the status again.
	E2EEWorkspaceUnclear E2EEWorkspaceState = "unknown"
)

// E2EEWorkspaceStatus is cheap to read. It counts nothing on the server.
type E2EEWorkspaceStatus struct {
	State E2EEWorkspaceState `json:"state"`
	// Digest is the one the user confirmed for this deletion.
	Digest  string `json:"digest,omitempty"`
	Total   int64  `json:"total"`
	Deleted int64  `json:"deleted"`
	Left    int64  `json:"left"`
	// Missing counts confirmed files that the server did not find when it came to delete them. They may be in the data
	// directory of another server that uses the same database.
	Missing int64 `json:"missing"`
	// Progress is set while this device transfers, exports or asks for the deletion.
	Progress *E2EEWorkspaceProgress `json:"progress,omitempty"`
	Problem  *E2EEProblem           `json:"problem,omitempty"`
}

type E2EEWorkspaceStep string

const (
	E2EEWorkspaceReading   E2EEWorkspaceStep = "reading"
	E2EEWorkspaceSending   E2EEWorkspaceStep = "sending"
	E2EEWorkspaceComparing E2EEWorkspaceStep = "comparing"
	E2EEWorkspaceSaving    E2EEWorkspaceStep = "saving"
	E2EEWorkspaceChecking  E2EEWorkspaceStep = "checking"
)

type E2EEWorkspaceProgress struct {
	Step  E2EEWorkspaceStep `json:"step"`
	Kind  string            `json:"kind,omitempty"`
	Done  int64             `json:"done"`
	Total int64             `json:"total"`
}

// E2EEWorkspaceInventory is all readable data the server holds for the account, counted by kind.
type E2EEWorkspaceInventory struct {
	// Digest stands for exactly this data and these decisions. The deletion names it.
	Digest  string               `json:"digest"`
	Entries []E2EEWorkspaceEntry `json:"entries"`
	// Deletable counts the items the deletion removes, Lost those of them that nobody has a copy of: given up, or of a
	// kind with the fate lost. AccountKept counts those the user settled for the version of the encrypted account.
	Deletable   int64 `json:"deletable"`
	Lost        int64 `json:"lost"`
	AccountKept int64 `json:"accountKept"`
	// Open counts the items without a decision. The deletion is refused until it is 0.
	Open    int64        `json:"open"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

// E2EEWorkspaceEntry is one kind. Kinds without items are left out.
type E2EEWorkspaceEntry struct {
	Kind string            `json:"kind"`
	Fate E2EEWorkspaceFate `json:"fate"`
	// Undecided marks a kind that stays because the user was not asked about it yet.
	Undecided bool  `json:"undecided"`
	Items     int64 `json:"items"`
	Bytes     int64 `json:"bytes"`
	// All counts are records, so the command history counts its commands and not one item. Transferred, Exported, GivenUp,
	// AccountKept and Open add up to Items for the fates transfer and export. Unavailable is the part of
	// Open that cannot be transferred, such as a secret the server cannot decrypt: it can only be given up.
	Transferred int64 `json:"transferred"`
	Exported    int64 `json:"exported"`
	GivenUp     int64 `json:"givenUp"`
	AccountKept int64 `json:"accountKept"`
	Open        int64 `json:"open"`
	Unavailable int64 `json:"unavailable"`
	// Locked is the part of Unavailable that is only locked away: the operator of the server started it without the master
	// key, or with a wrong one, so its credential vault is locked. No user can unlock it. The user waits for the operator or
	// gives the items up.
	Locked int64 `json:"locked"`
	// Partial names what a transfer or an export of this kind leaves out.
	Partial []string `json:"partial,omitempty"`
}

type E2EEWorkspaceItemState string

const (
	E2EEWorkspaceOpen        E2EEWorkspaceItemState = "open"
	E2EEWorkspaceTransferred E2EEWorkspaceItemState = "transferred"
	E2EEWorkspaceExported    E2EEWorkspaceItemState = "exported"
	// E2EEWorkspaceGivenUp: the user agreed to lose the item. Nobody has a copy.
	E2EEWorkspaceGivenUp E2EEWorkspaceItemState = "given_up"
	// E2EEWorkspaceAccountKept: the account has another version, and the user chose that one.
	E2EEWorkspaceAccountKept E2EEWorkspaceItemState = "account_kept"
)

// E2EEWorkspaceItemsRequest asks for one page of a kind. OnlyOpen leaves out what has a decision.
type E2EEWorkspaceItemsRequest struct {
	Kind     string `json:"kind"`
	After    string `json:"after,omitempty"`
	OnlyOpen bool   `json:"onlyOpen,omitempty"`
}

type E2EEWorkspaceItemsResult struct {
	Items []E2EEWorkspaceItem `json:"items"`
	// Next is the After of the next page, or empty.
	Next    string       `json:"next,omitempty"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

// E2EEWorkspaceItemRef names an item with its content: a changed item is another one. An entry of a list, such as one
// port forwarding rule, is an item of its own.
type E2EEWorkspaceItemRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Hash string `json:"hash"`
}

type E2EEWorkspaceItem struct {
	E2EEWorkspaceItemRef
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	// Records is more than 1 for an item that stands for a whole kind, such as the command history.
	Records   int64                  `json:"records"`
	UpdatedAt int64                  `json:"updatedAt,omitempty"`
	State     E2EEWorkspaceItemState `json:"state"`
	// Unavailable is why the item cannot be transferred or exported: secret, damaged, unsupported, locked, which
	// E2EEWorkspaceEntry.Locked explains, safeguard for a setting that protects the user and that only the user sets, or
	// redacted for a text whose copy would hide a secret. Such an item can still be given up.
	Unavailable string `json:"unavailable,omitempty"`
	// References are the items of the server that this one refers to, with their state.
	References []E2EEWorkspaceReference `json:"references,omitempty"`
}

// E2EEWorkspaceTransferRequest copies every open item of the kinds, or of all kinds. Items that differ from the encrypted
// account come back as conflicts; UseServer names those whose server version shall replace the one of the account.
type E2EEWorkspaceTransferRequest struct {
	Kinds     []string               `json:"kinds,omitempty"`
	UseServer []E2EEWorkspaceItemRef `json:"useServer,omitempty"`
	// Approve names the items of E2EEWorkspaceTransferResult.Review that the user has seen and agreed to.
	Approve []E2EEWorkspaceApproval `json:"approve,omitempty"`
}

// E2EEWorkspaceApproval repeats an item of a review with its Content. It counts only for exactly that content.
type E2EEWorkspaceApproval struct {
	E2EEWorkspaceItemRef
	Content string `json:"content"`
}

// E2EEWorkspaceReview is an item that the user has to see before it is copied. It stays open without the consent. An item
// can be a conflict as well; then it needs both decisions, and one request can carry both.
//
// Everything in it is read on this device from the checked content that would be copied, never from what the server says
// about the item.
type E2EEWorkspaceReview struct {
	E2EEWorkspaceItemRef
	Name    string `json:"name"`
	NameCut bool   `json:"nameCut,omitempty"`
	// NameExists: the account or this device has another entry of this kind with the name.
	NameExists bool               `json:"nameExists,omitempty"`
	Level      E2EEWorkspaceLevel `json:"level"`
	// Content is computed on this device from everything the item holds, also from what is cut in Fields.
	Content string                     `json:"content"`
	Fields  []E2EEWorkspaceReviewField `json:"fields"`
}

// E2EEWorkspaceLevel says why an item is in a review.
type E2EEWorkspaceLevel string

const (
	// E2EEWorkspaceActs: it can run something, lowers a check, works at once, has the name of another entry, or holds
	// something that this version does not know.
	E2EEWorkspaceActs E2EEWorkspaceLevel = "acts"
	// E2EEWorkspaceTarget: an address together with a credential, a remote desktop that shares the clipboard, or the key of a
	// host that neither the account nor this device trusts yet.
	E2EEWorkspaceTarget E2EEWorkspaceLevel = "target"
)

// E2EEWorkspaceReviewField is one value of the item. All values are there, those with Acts first. These names are fixed:
// type, address, port, user, credential, jumpHost, proxy and tls. A name can come more than once. All other names are the
// technical ones of the stored content, such as proxyCommand, env or pattern.
type E2EEWorkspaceReviewField struct {
	Field string `json:"field"`
	// Text is the value as it is stored. For a credential, a jump host or another entry it is the name of that entry.
	Text string `json:"text"`
	Cut  bool   `json:"cut,omitempty"`
	// Secret marks a value that is there and not shown.
	Secret bool `json:"secret,omitempty"`
	// Acts marks the values that are the reason for the level acts.
	Acts bool `json:"acts,omitempty"`
	// InTransfer: the entry that the value names comes from the server as well and was not trusted before. This covers one
	// call: an entry that an earlier call copied is in the account and is not marked any more, so the interface keeps the
	// marks of earlier answers.
	InTransfer bool `json:"inTransfer,omitempty"`
	// Missing: the value names an entry that neither the account nor this device nor the transfer has. Text is its id.
	Missing bool `json:"missing,omitempty"`
}

type E2EEWorkspaceTransferResult struct {
	Transferred int64                   `json:"transferred"`
	Unavailable int64                   `json:"unavailable"`
	Conflicts   []E2EEWorkspaceConflict `json:"conflicts"`
	// Review are the items that were not copied because the user has to see what they hold first. It is complete for the
	// kinds of the request: a server with more of them than a person can look at ends the transfer with a problem.
	Review []E2EEWorkspaceReview `json:"review"`
	// Full are items that were not copied because the list they belong to has no room for them. The account and this device
	// are unchanged. The user removes entries of the list in the app and transfers again, or gives the item up. They cannot
	// be exported, and UseServer does not help.
	Full []E2EEWorkspaceFull `json:"full"`
	// Waiting are items whose copy is in the account but does not count, because something they refer to is neither there
	// nor given up. They stay open.
	Waiting []E2EEWorkspaceWaiting `json:"waiting"`
	// Replaced counts the versions of the account that UseServer replaced. No device can get them back.
	Replaced int64        `json:"replaced"`
	Problem  *E2EEProblem `json:"problem,omitempty"`
}

// E2EEWorkspaceFull is an entry without room. List is the key of the preference that holds the list, such as
// terminal.quickCommands or workspace.layoutTemplates.
type E2EEWorkspaceFull struct {
	E2EEWorkspaceItemRef
	Name    string `json:"name"`
	NameCut bool   `json:"nameCut,omitempty"`
	List    string `json:"list"`
}

type E2EEWorkspaceWaiting struct {
	E2EEWorkspaceItemRef
	Name    string                   `json:"name"`
	Missing []E2EEWorkspaceReference `json:"missing"`
}

// E2EEWorkspaceConflict is an item whose version in the encrypted account, or on this device, differs. The user keeps the
// one of the account with E2EEWorkspaceGiveUpRequest.KeepAccount, or takes the one of the server with
// E2EEWorkspaceTransferRequest.UseServer.
type E2EEWorkspaceConflict struct {
	E2EEWorkspaceItemRef
	Name    string `json:"name"`
	NameCut bool   `json:"nameCut,omitempty"`
	// NameExists: the account or this device has yet another entry of this kind with the name.
	NameExists      bool  `json:"nameExists,omitempty"`
	ServerUpdatedAt int64 `json:"serverUpdatedAt"`
	// AccountUpdatedAt is the time of the deletion when AccountDeleted is set. A version that is deleted on the server is
	// no conflict: the one of the account or of this device stays, and the item counts as account_kept.
	AccountUpdatedAt int64 `json:"accountUpdatedAt"`
	AccountDeleted   bool  `json:"accountDeleted"`
	// OnDevice: the account has no version, and the one that is shown is this device's: it does not sync or was not sent
	// yet. AccountUpdatedAt, AccountDeleted and the account side of Fields describe that one. KeepAccount leaves such an
	// item alone; to stay with the version of the device the user gives the item up.
	OnDevice bool `json:"onDevice,omitempty"`
	// Fields are all values that differ, without times and the place in a list. With AccountDeleted they are all values of the server's version, with an empty
	// account side. It is empty when the other version cannot be read.
	Fields []E2EEWorkspaceConflictField `json:"fields"`
}

// E2EEWorkspaceConflictField has a name like in E2EEWorkspaceReviewField. A side without the value is empty. Secret stands
// for two different values that are not shown, or with AccountDeleted for one.
type E2EEWorkspaceConflictField struct {
	Field      string `json:"field"`
	Server     string `json:"server"`
	Account    string `json:"account"`
	ServerCut  bool   `json:"serverCut,omitempty"`
	AccountCut bool   `json:"accountCut,omitempty"`
	Secret     bool   `json:"secret,omitempty"`
}

// E2EEWorkspaceExportRequest saves every open item of the kinds, or of all kinds with the fate export, to one zip file at
// Path. The file is not encrypted. Path may be a mobile download reference, as in transcript_export_archive.
type E2EEWorkspaceExportRequest struct {
	Path  string   `json:"path"`
	Kinds []string `json:"kinds,omitempty"`
	// Again also saves what was exported before. Those items stay exported whatever happens to this file.
	Again bool `json:"again,omitempty"`
}

type E2EEWorkspaceExportResult struct {
	// Path is where the file is. It was read back and compared before an item counted as exported.
	Path string `json:"path,omitempty"`
	// Saved counts the records in the file, Exported those that count as exported since this export.
	Saved    int64 `json:"saved"`
	Exported int64 `json:"exported"`
	// Suggested is a free path in the same folder. It is set with the problem workspace_file_exists: an earlier file may
	// hold the only copy of what counts as exported, so an export never replaces a file.
	Suggested string `json:"suggested,omitempty"`
	// Unavailable counts records that cannot be exported and stay open.
	Unavailable int64        `json:"unavailable"`
	Bytes       int64        `json:"bytes"`
	Problem     *E2EEProblem `json:"problem,omitempty"`
}

// E2EEWorkspaceGiveUpRequest agrees to lose items. Undo makes items that were given up open again, which is possible
// until the deletion is confirmed.
type E2EEWorkspaceGiveUpRequest struct {
	Items []E2EEWorkspaceItemRef `json:"items"`
	Undo  bool                   `json:"undo,omitempty"`
	// KeepAccount settles items for the version of the encrypted account. Items without one there are left alone.
	KeepAccount bool `json:"keepAccount,omitempty"`
}

type E2EEWorkspaceGiveUpResult struct {
	// GivenUp counts the records given up, or with Undo those that are open again.
	GivenUp int64 `json:"givenUp"`
	// Changed counts items that were left alone because their content is not the one the request named.
	Changed int64 `json:"changed"`
	// Missing counts items that KeepAccount left alone, because the account has no version of them.
	Missing int64        `json:"missing"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

// E2EEWorkspaceDeleteRequest confirms the deletion of what one inventory showed. Digest, Deletable, Lost and AccountKept
// repeat its values; Password and Code are those of the account, as for a switch.
type E2EEWorkspaceDeleteRequest struct {
	Digest      string `json:"digest"`
	Deletable   int64  `json:"deletable"`
	Lost        int64  `json:"lost"`
	AccountKept int64  `json:"accountKept"`
	Password    string `json:"password"`
	Code        string `json:"code,omitempty"`
}

func (s *Service) registerE2EEWorkspaceCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceStatus, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEWorkspaceStatus, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceStatus{}, err
				}
				return s.E2EEWorkspaceStatus(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceInventory, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEWorkspaceInventory, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceInventory{}, err
				}
				return s.E2EEWorkspaceInventory(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceItems, func(ctx context.Context, _ *ipc.Call, input E2EEWorkspaceItemsRequest) (E2EEWorkspaceItemsResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceItemsResult{}, err
				}
				return s.E2EEWorkspaceItems(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceTransfer, func(ctx context.Context, _ *ipc.Call, input E2EEWorkspaceTransferRequest) (E2EEWorkspaceTransferResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceTransferResult{}, err
				}
				return s.E2EEWorkspaceTransfer(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceExport, func(ctx context.Context, _ *ipc.Call, input E2EEWorkspaceExportRequest) (E2EEWorkspaceExportResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceExportResult{}, err
				}
				return s.E2EEWorkspaceExport(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceGiveUp, func(ctx context.Context, _ *ipc.Call, input E2EEWorkspaceGiveUpRequest) (E2EEWorkspaceGiveUpResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceGiveUpResult{}, err
				}
				return s.E2EEWorkspaceGiveUp(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceDelete, func(ctx context.Context, _ *ipc.Call, input E2EEWorkspaceDeleteRequest) (E2EEWorkspaceStatus, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceStatus{}, err
				}
				return s.E2EEWorkspaceDelete(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEWorkspaceStop, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEWorkspaceStatus, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEWorkspaceStatus{}, err
				}
				return s.E2EEWorkspaceStop(ctx)
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

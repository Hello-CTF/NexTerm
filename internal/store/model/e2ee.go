package model

// UserE2EE is the end-to-end encryption state of an account; an ordinary account has no row. The server never
// interprets LogHead or Manifest beyond comparing them.
type UserE2EE struct {
	UserID string `gorm:"size:191;column:user_id;primaryKey" json:"userId"`
	// Mode is enabling, active or disabling. It has no CHECK constraint, so a later version can add a mode;
	// readers treat a mode they do not know as encrypted.
	Mode        string `gorm:"size:191;column:mode;not null" json:"mode"`
	OperationID string `gorm:"size:191;column:operation_id;not null;default:''" json:"operationId"`
	// CancelledOperation is the last operation to turn encryption off that was cancelled. A late request must not start it
	// again.
	CancelledOperation string `gorm:"size:191;column:cancelled_operation;not null;default:''" json:"cancelledOperation"`
	// Generation is the live generation of UserE2EEObject, also for a while after encryption was turned off;
	// StagingGeneration is the one being filled. While encryption is being turned off it only numbers the runs.
	Generation        int64  `gorm:"column:generation;not null;default:0" json:"generation"`
	StagingGeneration int64  `gorm:"column:staging_generation;not null;default:0" json:"stagingGeneration"`
	LogLength         int64  `gorm:"column:log_length;not null;default:0" json:"logLength"`
	LogHead           []byte `gorm:"column:log_head" json:"logHead"`
	Manifest          []byte `gorm:"column:manifest" json:"manifest"`
	ManifestVersion   int64  `gorm:"column:manifest_version;not null;default:0" json:"manifestVersion"`
	// MaxSeq is the last sequence number given to an object. It is stored, not derived from the rows, because removing
	// the newest row must not make its number available again: a client that saw it would skip the next object.
	MaxSeq         int64  `gorm:"column:max_seq;not null;default:0" json:"maxSeq"`
	ResetTokenHash string `gorm:"size:191;column:reset_token_hash;not null;default:''" json:"-"`
	// CleanupState is the progress of the resumable workspace cleanup; empty means nothing is pending.
	CleanupState string `gorm:"size:191;column:cleanup_state;not null;default:''" json:"cleanupState"`
	// CleanupSeq is the newest ordinary object the cleanup may delete. Newer ones arrived after the switch. While
	// encryption is being turned off, the objects of the copy are the ones above it, up to MaxSeq.
	CleanupSeq int64   `gorm:"column:cleanup_seq;not null;default:0" json:"cleanupSeq"`
	CreatedAt  int64   `gorm:"column:created_at;not null" json:"createdAt"`
	UpdatedAt  int64   `gorm:"column:updated_at;not null" json:"updatedAt"`
	User       AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EE) TableName() string { return "user_e2ee" }

// UserE2EELog is one opaque entry of the append-only key log of an account.
type UserE2EELog struct {
	UserID    string  `gorm:"size:191;column:user_id;primaryKey" json:"userId"`
	Idx       int64   `gorm:"column:idx;primaryKey" json:"idx"`
	Entry     []byte  `gorm:"column:entry;not null" json:"entry"`
	EntryHash []byte  `gorm:"column:entry_hash;not null" json:"entryHash"`
	CreatedAt int64   `gorm:"column:created_at;not null" json:"createdAt"`
	User      AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EELog) TableName() string { return "user_e2ee_log" }

// UserE2EEManifest is one signed manifest of an account. All of them are kept: a device follows the chain from the one
// it accepted last, and could not notice a server that shows two histories otherwise.
type UserE2EEManifest struct {
	UserID    string  `gorm:"size:191;column:user_id;primaryKey" json:"userId"`
	Version   int64   `gorm:"column:version;primaryKey" json:"version"`
	Manifest  []byte  `gorm:"column:manifest;not null" json:"manifest"`
	CreatedAt int64   `gorm:"column:created_at;not null" json:"createdAt"`
	User      AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EEManifest) TableName() string { return "user_e2ee_manifest" }

// UserE2EEObject is one sealed sync object of an account within a generation.
type UserE2EEObject struct {
	UserID     string `gorm:"size:191;column:user_id;primaryKey;index:idx_user_e2ee_object_seq,priority:1" json:"userId"`
	Generation int64  `gorm:"column:generation;primaryKey;index:idx_user_e2ee_object_seq,priority:2" json:"generation"`
	WireID     string `gorm:"size:191;column:wire_id;primaryKey" json:"wireId"`
	Seq        int64  `gorm:"column:seq;not null;index:idx_user_e2ee_object_seq,priority:3" json:"seq"`
	BlobHash   []byte `gorm:"column:blob_hash;not null" json:"blobHash"`
	// Blob is the last column: SQLite reads through a large value to reach the columns after it, and every commit
	// reads all hashes.
	Blob []byte  `gorm:"column:blob;not null" json:"blob"`
	User AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EEObject) TableName() string { return "user_e2ee_object" }

// UserE2EERequest carries the messages of one device approval between two login sessions of an account. The server cannot
// read them; internal/account decides which session may write which one, each of them once.
type UserE2EERequest struct {
	ID     string `gorm:"size:191;column:id;primaryKey" json:"id"`
	UserID string `gorm:"size:191;column:user_id;not null;index:idx_user_e2ee_request_user" json:"userId"`
	Kind   string `gorm:"size:191;column:kind;not null" json:"kind"`
	// Label is the name the new device gave itself in the code flow. Nothing proves it before the codes match.
	Label string `gorm:"size:191;column:label;not null;default:''" json:"label"`
	// SessionID is the login session that made the request, PeerSessionID the first one that answered it. They are not
	// foreign keys: a request whose session is gone is refused and expires.
	SessionID     string `gorm:"size:191;column:session_id;not null;default:''" json:"sessionId"`
	PeerSessionID string `gorm:"size:191;column:peer_session_id;not null;default:''" json:"peerSessionId"`
	// Payload is the first message of the new device, Offer the approver's answer in the code flow, Reveal the new
	// device's second message there, and Reply the approver's last message.
	Payload   []byte  `gorm:"column:payload;not null" json:"payload"`
	Offer     []byte  `gorm:"column:offer" json:"offer"`
	Reveal    []byte  `gorm:"column:reveal" json:"reveal"`
	Reply     []byte  `gorm:"column:reply" json:"reply"`
	State     string  `gorm:"size:191;column:state;not null" json:"state"`
	Attempts  int64   `gorm:"column:attempts;not null;default:0" json:"attempts"`
	CreatedAt int64   `gorm:"column:created_at;not null" json:"createdAt"`
	ExpiresAt int64   `gorm:"column:expires_at;not null;index:idx_user_e2ee_request_expires" json:"expiresAt"`
	User      AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EERequest) TableName() string { return "user_e2ee_request" }

// UserE2EEWorkspace is the deletion of the readable data the server still holds for an encrypted account.
type UserE2EEWorkspace struct {
	UserID string `gorm:"size:191;column:user_id;primaryKey" json:"userId"`
	// State is empty, deleting or done.
	State string `gorm:"size:191;column:state;not null;default:''" json:"state"`
	// Revision changes with every decision about an item, so that a confirmation meets the decisions the user saw.
	Revision int64 `gorm:"column:revision;not null;default:0" json:"revision"`
	// Digest names the inventory the user confirmed, and MemberID the device that did.
	Digest    string  `gorm:"size:191;column:digest;not null;default:''" json:"digest"`
	MemberID  string  `gorm:"size:191;column:member_id;not null;default:''" json:"memberId"`
	Total     int64   `gorm:"column:total;not null;default:0" json:"total"`
	Deleted   int64   `gorm:"column:deleted;not null;default:0" json:"deleted"`
	Remaining int64   `gorm:"column:remaining;not null;default:0" json:"remaining"`
	Missing   int64   `gorm:"column:missing;not null;default:0" json:"missing"`
	UpdatedAt int64   `gorm:"column:updated_at;not null" json:"updatedAt"`
	User      AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EEWorkspace) TableName() string { return "user_e2ee_workspace" }

// UserE2EEWorkspaceItem is the decision about one readable item. It counts only while the item has this hash. During a
// deletion these rows are the complete list of what may be deleted; each goes in the transaction that deletes its item.
type UserE2EEWorkspaceItem struct {
	UserID string `gorm:"size:191;column:user_id;primaryKey" json:"userId"`
	Kind   string `gorm:"size:64;column:kind;primaryKey" json:"kind"`
	ItemID string `gorm:"size:191;column:item_id;primaryKey" json:"itemId"`
	Hash   []byte `gorm:"column:hash;not null" json:"hash"`
	// Status is transferred, exported, given_up, or lost for a kind that is deleted without a decision per item.
	Status    string  `gorm:"size:191;column:status;not null" json:"status"`
	Records   int64   `gorm:"column:records;not null;default:0" json:"records"`
	UpdatedAt int64   `gorm:"column:updated_at;not null" json:"updatedAt"`
	User      AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EEWorkspaceItem) TableName() string { return "user_e2ee_workspace_item" }

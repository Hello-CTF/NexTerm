package model

// UserE2EE is the end-to-end encryption state of an account; an ordinary account has no row. The server never
// interprets LogHead or Manifest beyond comparing them.
type UserE2EE struct {
	UserID string `gorm:"size:191;column:user_id;primaryKey" json:"userId"`
	// Mode is enabling, active or disabling. It has no CHECK constraint, so a later version can add a mode;
	// readers treat a mode they do not know as encrypted.
	Mode        string `gorm:"size:191;column:mode;not null" json:"mode"`
	OperationID string `gorm:"size:191;column:operation_id;not null;default:''" json:"operationId"`
	// Generation is the live generation of UserE2EEObject; StagingGeneration is the one being filled.
	Generation        int64  `gorm:"column:generation;not null;default:0" json:"generation"`
	StagingGeneration int64  `gorm:"column:staging_generation;not null;default:0" json:"stagingGeneration"`
	LogLength         int64  `gorm:"column:log_length;not null;default:0" json:"logLength"`
	LogHead           []byte `gorm:"column:log_head" json:"logHead"`
	Manifest          []byte `gorm:"column:manifest" json:"manifest"`
	ManifestVersion   int64  `gorm:"column:manifest_version;not null;default:0" json:"manifestVersion"`
	ResetTokenHash    string `gorm:"size:191;column:reset_token_hash;not null;default:''" json:"-"`
	// CleanupState is the progress of the resumable workspace cleanup; empty means nothing is pending.
	CleanupState string  `gorm:"size:191;column:cleanup_state;not null;default:''" json:"cleanupState"`
	CreatedAt    int64   `gorm:"column:created_at;not null" json:"createdAt"`
	UpdatedAt    int64   `gorm:"column:updated_at;not null" json:"updatedAt"`
	User         AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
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

// UserE2EEObject is one sealed sync object of an account within a generation.
type UserE2EEObject struct {
	UserID     string  `gorm:"size:191;column:user_id;primaryKey;index:idx_user_e2ee_object_seq,priority:1" json:"userId"`
	Generation int64   `gorm:"column:generation;primaryKey;index:idx_user_e2ee_object_seq,priority:2" json:"generation"`
	WireID     string  `gorm:"size:191;column:wire_id;primaryKey" json:"wireId"`
	Seq        int64   `gorm:"column:seq;not null;index:idx_user_e2ee_object_seq,priority:3" json:"seq"`
	Blob       []byte  `gorm:"column:blob;not null" json:"blob"`
	BlobHash   []byte  `gorm:"column:blob_hash;not null" json:"blobHash"`
	User       AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EEObject) TableName() string { return "user_e2ee_object" }

// UserE2EERequest is a device waiting for a member device to approve it; Reply is empty until one answers.
type UserE2EERequest struct {
	ID        string  `gorm:"size:191;column:id;primaryKey" json:"id"`
	UserID    string  `gorm:"size:191;column:user_id;not null;index:idx_user_e2ee_request_user" json:"userId"`
	Kind      string  `gorm:"size:191;column:kind;not null" json:"kind"`
	Payload   []byte  `gorm:"column:payload;not null" json:"payload"`
	Reply     []byte  `gorm:"column:reply" json:"reply"`
	State     string  `gorm:"size:191;column:state;not null" json:"state"`
	Attempts  int64   `gorm:"column:attempts;not null;default:0" json:"attempts"`
	CreatedAt int64   `gorm:"column:created_at;not null" json:"createdAt"`
	ExpiresAt int64   `gorm:"column:expires_at;not null;index:idx_user_e2ee_request_expires" json:"expiresAt"`
	User      AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (UserE2EERequest) TableName() string { return "user_e2ee_request" }

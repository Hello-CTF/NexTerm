package model

// ShareTranscriptLink is a public, time-limited replay link of a terminal history. The server holds only the
// encrypted replay, stored as a file under the server data directory and named by the link ID; the key stays in the
// link's URL fragment and never reaches the server.
type ShareTranscriptLink struct {
	ID             string  `gorm:"column:id;primaryKey" json:"id"`
	OwnerID        string  `gorm:"size:191;column:owner_id;not null;index:idx_share_transcript_link_owner" json:"ownerId"`
	TranscriptID   string  `gorm:"size:191;column:transcript_id;not null;default:'';index:idx_share_transcript_link_transcript" json:"transcriptId"`
	Label          string  `gorm:"size:255;column:label;not null;default:''" json:"label"`
	TokenHash      string  `gorm:"column:token_hash;not null;size:191;uniqueIndex:idx_share_transcript_token_hash" json:"tokenHash"`
	Size           int64   `gorm:"column:size;not null;default:0" json:"size"`
	CreatedAt      int64   `gorm:"column:created_at;not null" json:"createdAt"`
	ExpiresAt      int64   `gorm:"column:expires_at;not null;index:idx_share_transcript_link_expires" json:"expiresAt"`
	RevokedAt      *int64  `gorm:"column:revoked_at" json:"revokedAt"`
	LastAccessedAt *int64  `gorm:"column:last_accessed_at" json:"lastAccessedAt"`
	Owner          AppUser `gorm:"foreignKey:OwnerID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (ShareTranscriptLink) TableName() string { return "share_transcript_link" }

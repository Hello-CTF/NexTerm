package model

// MCPToken is a browser-mode server account's MCP client token. Only the SHA-256 of a secret is kept; a rotated
// token's previous hash opens it until PreviousUntil. NameKey is the SHA-256 (hex) of the case-folded name, unique per
// owner and compared byte for byte on every backend whatever its collation. Times are unix milliseconds; a zero
// ExpiresAt never expires.
type MCPToken struct {
	ID            string  `gorm:"column:id;primaryKey" json:"id"`
	OwnerID       string  `gorm:"size:191;column:owner_id;not null;uniqueIndex:idx_mcp_token_owner_name,priority:1" json:"ownerId"`
	Name          string  `gorm:"size:191;column:name;not null" json:"name"`
	NameKey       string  `gorm:"size:64;column:name_key;not null;uniqueIndex:idx_mcp_token_owner_name,priority:2" json:"-"`
	Scope         string  `gorm:"size:32;column:scope;not null" json:"scope"`
	Hash          string  `gorm:"size:64;column:hash;not null;uniqueIndex:idx_mcp_token_hash" json:"-"`
	PreviousHash  string  `gorm:"size:64;column:previous_hash;not null;default:'';index:idx_mcp_token_previous_hash" json:"-"`
	PreviousUntil int64   `gorm:"column:previous_until;not null;default:0" json:"previousUntil"`
	CreatedAt     int64   `gorm:"column:created_at;not null" json:"createdAt"`
	RotatedAt     int64   `gorm:"column:rotated_at;not null;default:0" json:"rotatedAt"`
	ExpiresAt     int64   `gorm:"column:expires_at;not null;default:0" json:"expiresAt"`
	LastUsedAt    int64   `gorm:"column:last_used_at;not null;default:0" json:"lastUsedAt"`
	Owner         AppUser `gorm:"foreignKey:OwnerID;references:ID;constraint:OnDelete:CASCADE" json:"-"`
}

func (MCPToken) TableName() string { return "mcp_token" }

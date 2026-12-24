package model

// ConnectionTrust records that a person used a target from this installation: Fingerprint covers where the target leads
// and how it is reached, never a secret in readable form. Work that runs with nobody present uses a target only while
// its present fingerprint equals the record. Rows belong to this installation and never sync: a target that arrives by
// sync has to be used once here.
type ConnectionTrust struct {
	OwnerID     string `gorm:"column:owner_id;size:191;primaryKey" json:"-"`
	Kind        string `gorm:"column:kind;size:32;primaryKey" json:"kind"`
	SubjectID   string `gorm:"column:subject_id;size:191;primaryKey" json:"subjectId"`
	Fingerprint string `gorm:"column:fingerprint;size:128;not null" json:"-"`
	UpdatedAt   int64  `gorm:"column:updated_at;not null" json:"updatedAt"`
}

func (ConnectionTrust) TableName() string { return "connection_trust" }

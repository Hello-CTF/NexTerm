package store

import (
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"github.com/Hello-CTF/NexTerm/internal/store/querycache"
	"gorm.io/gorm"
)

// NewQuery builds a GORM Gen query template for a long-lived service to cache;
// see querycache.New.
func NewQuery(db *gorm.DB) *query.Query { return querycache.New(db) }

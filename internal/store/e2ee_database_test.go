package store_test

import (
	"bytes"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// releasedSyncHead is user_sync_head as 2.0 created it, before the sealed column.
type releasedSyncHead struct {
	UserID   string        `gorm:"size:191;column:user_id;primaryKey"`
	HeadHash string        `gorm:"column:head_hash;not null"`
	User     store.AppUser `gorm:"foreignKey:UserID;references:ID;constraint:OnDelete:CASCADE"`
}

func (releasedSyncHead) TableName() string { return "user_sync_head" }

func TestDatabaseE2EEMigratesReleasedDatabase(t *testing.T) {
	fixture := dbtest.NewFixture(t)
	var dialector gorm.Dialector
	switch fixture.Backend {
	case store.BackendSQLite:
		dialector = sqlite.Open(fixture.DSN)
	case store.BackendPostgres:
		dialector = postgres.Open(fixture.DSN)
	case store.BackendMySQL, store.BackendMariaDB:
		dialector = mysql.Open(fixture.DSN)
	default:
		t.Fatalf("unsupported fixture backend %s", fixture.Backend)
	}
	released, err := gorm.Open(dialector, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	migration := released
	if fixture.Backend == store.BackendMySQL || fixture.Backend == store.BackendMariaDB {
		migration = migration.Set("gorm:table_options", "CHARACTER SET utf8mb4 COLLATE utf8mb4_bin")
	}
	if err := migration.AutoMigrate(&store.AppUser{}, &releasedSyncHead{}); err != nil {
		t.Fatal(err)
	}
	if released.Migrator().HasColumn(&store.UserSyncHead{}, "sealed") {
		t.Fatal("the released schema already has the sealed column")
	}
	if err := released.Create(&store.AppUser{ID: "u1", Username: "alice", Role: "user", PasswordHash: "x", State: "active", CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := released.Omit("User").Create(&releasedSyncHead{UserID: "u1", HeadHash: "released-head"}).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, err := released.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}

	db := fixture.OpenStore(t).GORM()
	var head store.UserSyncHead
	if err := db.Where("user_id = ?", "u1").First(&head).Error; err != nil {
		t.Fatal(err)
	}
	if head.HeadHash != "released-head" || head.Sealed {
		t.Fatalf("migrated head = %+v, want the released hash and sealed=false", head)
	}

	blob := bytes.Repeat([]byte{0, 255, 1}, 40_000) // larger than a 64 KiB BLOB column
	for _, row := range []any{
		// LogHead and Manifest are unset until the account is switched.
		&store.UserE2EE{UserID: "u1", Mode: "enabling", CreatedAt: 1, UpdatedAt: 1},
		&store.UserE2EELog{UserID: "u1", Idx: 0, Entry: blob, EntryHash: []byte{1}, CreatedAt: 1},
		&store.UserE2EELog{UserID: "u1", Idx: 1, Entry: blob, EntryHash: []byte{2}, CreatedAt: 1},
		&store.UserE2EEManifest{UserID: "u1", Version: 1, Manifest: blob, CreatedAt: 1},
		&store.UserE2EEManifest{UserID: "u1", Version: 2, Manifest: blob, CreatedAt: 1},
		&store.UserE2EEObject{UserID: "u1", Generation: 1, WireID: "object", Seq: 1, Blob: blob, BlobHash: []byte{3}},
		&store.UserE2EEObject{UserID: "u1", Generation: 2, WireID: "object", Seq: 1, Blob: blob, BlobHash: []byte{3}},
		&store.UserE2EERequest{ID: "r1", UserID: "u1", Kind: "device", Payload: blob, State: "pending", CreatedAt: 1, ExpiresAt: 2},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("insert %T: %v", row, err)
		}
	}
	if err := db.Create(&store.UserE2EELog{UserID: "u1", Idx: 1, Entry: []byte{9}, EntryHash: []byte{9}, CreatedAt: 1}).Error; !store.IsUniqueErr(err) {
		t.Fatalf("second log entry at one index: %v, want a unique violation", err)
	}
	if err := db.Model(&store.UserSyncHead{}).Where("user_id = ?", "u1").Update("sealed", true).Error; err != nil {
		t.Fatal(err)
	}

	// Migrating again keeps the rows.
	db = fixture.OpenStore(t).GORM()
	if err := db.Where("user_id = ?", "u1").First(&head).Error; err != nil || head.HeadHash != "released-head" || !head.Sealed {
		t.Fatalf("head after a second migration = %+v, %v; want it sealed and unchanged", head, err)
	}
	var object store.UserE2EEObject
	if err := db.Where("user_id = ? AND generation = ? AND wire_id = ?", "u1", 2, "object").First(&object).Error; err != nil || !bytes.Equal(object.Blob, blob) {
		t.Fatalf("object after a second migration: %d bytes, %v; want %d", len(object.Blob), err, len(blob))
	}

	// Deleting the account row cascades to every new table.
	if err := db.Where("id = ?", "u1").Delete(&store.AppUser{}).Error; err != nil {
		t.Fatal(err)
	}
	for _, model := range []any{&store.UserSyncHead{}, &store.UserE2EE{}, &store.UserE2EELog{}, &store.UserE2EEManifest{}, &store.UserE2EEObject{}, &store.UserE2EERequest{}} {
		var count int64
		if err := db.Model(model).Count(&count).Error; err != nil || count != 0 {
			t.Errorf("%T rows after deleting the account = %d, %v", model, count, err)
		}
	}
}

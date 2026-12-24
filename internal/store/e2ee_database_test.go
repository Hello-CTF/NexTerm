package store_test

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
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

// releasedSession is user_session as 2.0 created it, as far as rows need it.
type releasedSession struct {
	ID        string `gorm:"size:191;column:id;primaryKey"`
	UserID    string `gorm:"size:191;column:user_id;not null"`
	TokenHash string `gorm:"column:token_hash;not null;size:191"`
	CreatedAt int64  `gorm:"column:created_at;not null"`
	TouchedAt int64  `gorm:"column:touched_at;not null"`
	ExpiresAt int64  `gorm:"column:expires_at;not null"`
}

func (releasedSession) TableName() string { return "user_session" }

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
	if err := migration.AutoMigrate(&store.AppUser{}, &releasedSyncHead{}, &releasedSession{}); err != nil {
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
	if err := released.Create(&releasedSession{ID: "s1", UserID: "u1", TokenHash: "h", CreatedAt: 1, TouchedAt: 1, ExpiresAt: 2}).Error; err != nil {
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

	var session store.UserSession
	if err := db.Where("id = ? AND e2ee_member = ''", "s1").First(&session).Error; err != nil {
		t.Fatalf("migrated session: %v; want it without a member", err)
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

func TestDatabaseE2EERetention(t *testing.T) {
	ctx := context.Background()
	db := dbtest.NewFixture(t).OpenStore(t)
	now := time.Now()
	recent, old := now.Add(-time.Hour).UnixMilli(), now.Add(-store.E2EEStagingMaxAge-time.Hour).UnixMilli()
	create := func(row any) {
		t.Helper()
		if err := db.GORM().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// staged is still being uploaded, abandoned was given up, switched has the generation before the last left over.
	for id, state := range map[string]store.UserE2EE{
		"staged":    {Mode: "enabling", Generation: 0, StagingGeneration: 1, UpdatedAt: recent},
		"abandoned": {Mode: "enabling", Generation: 0, StagingGeneration: 1, UpdatedAt: old},
		"switched":  {Mode: "active", Generation: 2, UpdatedAt: old, CleanupState: store.E2EECleanupOrdinaryObjects, CleanupSeq: 300},
		// Encryption was turned off: the sealed objects stay for a while.
		"off-recently": {Mode: "off", Generation: 1, UpdatedAt: recent},
		"off-long-ago": {Mode: "off", Generation: 1, UpdatedAt: old},
		// An attempt to turn it on again lies there unfinished.
		"on-again-abandoned": {Mode: "enabling", Generation: 1, StagingGeneration: 2, UpdatedAt: old},
		"on-again":           {Mode: "enabling", Generation: 1, StagingGeneration: 2, UpdatedAt: recent},
	} {
		create(&store.AppUser{ID: id, Username: id, Role: "user", PasswordHash: "x", State: "active", CreatedAt: 1, UpdatedAt: 1})
		state.UserID, state.CreatedAt = id, 1
		create(&state)
		for i := range 200 { // more than one batch
			create(&store.UserE2EEObject{UserID: id, Generation: 1, WireID: fmt.Sprintf("%064d", i), BlobHash: []byte{1}, Blob: []byte("sealed")})
		}
	}
	// A cleanup that failed goes on, and leaves what arrived after the switch.
	for i := range 301 {
		create(&store.UserSyncObject{UserID: "switched", ID: fmt.Sprint(i), Seq: int64(i + 1), Blob: []byte("old"), BlobHash: []byte{1}})
	}
	create(&store.UserSyncObject{UserID: "off-long-ago", ID: "mine", Seq: 1, Blob: []byte("ordinary"), BlobHash: []byte{1}})
	create(&store.UserE2EEObject{UserID: "switched", Generation: 2, WireID: fmt.Sprintf("%064d", 1), BlobHash: []byte{1}, Blob: []byte("live")})
	for id, expires := range map[string]time.Time{"over": now.Add(-store.E2EERequestGrace - time.Second), "finishing": now.Add(-time.Second), "waiting": now.Add(time.Minute)} {
		create(&store.UserE2EERequest{ID: id, UserID: "switched", Kind: "code", Payload: []byte("x"), State: "open", CreatedAt: 1, ExpiresAt: expires.UnixMilli()})
	}
	result, err := db.EnforceRetention(ctx, store.RetentionPolicy{UserSessionMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.E2EERequestsDeleted != 1 || result.E2EEObjectsDeleted != 800 {
		t.Fatalf("deleted = %+v, want 1 request and 800 objects", result)
	}
	count := func(model any, where string, args ...any) (n int64) {
		t.Helper()
		if err := db.GORM().Model(model).Where(where, args...).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	if staged, live := count(&store.UserE2EEObject{}, "user_id = ?", "staged"), count(&store.UserE2EEObject{}, "user_id = ?", "switched"); staged != 200 || live != 1 {
		t.Fatalf("left: %d staged and %d live objects", staged, live)
	}
	if kept := count(&store.UserE2EEObject{}, "user_id = ?", "off-recently"); kept != 200 {
		t.Fatalf("%d sealed objects left after encryption was turned off", kept)
	}
	if kept := count(&store.UserE2EEObject{}, "user_id = ?", "on-again"); kept != 200 {
		t.Fatalf("%d sealed objects left while encryption is turned on again", kept)
	}
	if newer, ordinary := count(&store.UserSyncObject{}, "user_id = ?", "switched"), count(&store.UserSyncObject{}, "user_id = ?", "off-long-ago"); newer != 1 || ordinary != 1 {
		t.Fatalf("left: %d newer and %d ordinary objects", newer, ordinary)
	}
	if left := count(&store.UserE2EERequest{}, "id IN ?", []string{"finishing", "waiting"}); left != 2 {
		t.Fatalf("requests left = %d", left)
	}
	if again, err := db.EnforceRetention(ctx, store.RetentionPolicy{UserSessionMaxAge: time.Hour}); err != nil || again.E2EEObjectsDeleted+again.E2EERequestsDeleted != 0 {
		t.Fatalf("second run = %+v, %v", again, err)
	}
}

// An older server version numbers objects after the newest one it finds, and from 1 in an emptied table. The cleanup must be
// over by then.
func TestDatabaseE2EECleanupEndsWithItsLastBatch(t *testing.T) {
	ctx := context.Background()
	db := dbtest.NewFixture(t).OpenStore(t)
	for _, row := range []any{
		&store.AppUser{ID: "u1", Username: "u1", Role: "user", PasswordHash: "x", State: "active", CreatedAt: 1, UpdatedAt: 1},
		&store.UserE2EE{UserID: "u1", Mode: "active", Generation: 1, CleanupState: store.E2EECleanupOrdinaryObjects, CleanupSeq: 2, CreatedAt: 1, UpdatedAt: 1},
		&store.UserSyncObject{UserID: "u1", ID: "a", Seq: 1, Blob: []byte("old"), BlobHash: []byte{1}},
		&store.UserSyncObject{UserID: "u1", ID: "b", Seq: 2, Blob: []byte("old"), BlobHash: []byte{1}},
	} {
		if err := db.GORM().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	drop := func() (done bool) {
		t.Helper()
		if err := db.GORM().Transaction(func(tx *gorm.DB) (err error) {
			done, err = store.DropReplacedObjects(ctx, db.GORM(), tx, query.Use(db.GORM()), "u1", 2)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return done
	}
	drop()
	if err := db.GORM().Create(&store.UserSyncObject{UserID: "u1", ID: "new", Seq: 1, Blob: []byte("new"), BlobHash: []byte{1}}).Error; err != nil {
		t.Fatal(err)
	}
	for !drop() {
	}
	var left int64
	if err := db.GORM().Model(&store.UserSyncObject{}).Count(&left).Error; err != nil || left != 1 {
		t.Fatalf("%d objects left, %v", left, err)
	}
}

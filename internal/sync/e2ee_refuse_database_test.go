package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	gosync "sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// switchToEncrypted does what the encryption switch does to the rows this store decides by: lock the mode, create
// the head row if it is missing, lock it, then set both. underLock runs with the locked head before the commit.
func switchToEncrypted(db *gorm.DB, userID string, underLock func(tx *gorm.DB, head string)) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.UserE2EE{}).Where("user_id = ?", userID).Update("mode", string(account.E2EEActive)).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoNothing: true}).
			Create(&store.UserSyncHead{UserID: userID, HeadHash: genesisHead(userID)}).Error; err != nil {
			return err
		}
		var head store.UserSyncHead
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("user_id = ?", userID).First(&head).Error; err != nil {
			return err
		}
		if err := tx.Model(&store.UserSyncHead{}).Where("user_id = ?", userID).Update("sealed", true).Error; err != nil {
			return err
		}
		if underLock != nil {
			underLock(tx, head.HeadHash)
		}
		return nil
	})
}

func createEnablingSyncUser(t *testing.T, db *store.Store) string {
	t.Helper()
	userID := createDatabaseSyncUser(t, context.Background(), db)
	if err := db.GORM().Create(&store.UserE2EE{UserID: userID, Mode: string(account.E2EEEnabling), CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	return userID
}

func syncRows(t *testing.T, db *gorm.DB, userID string) (objects []store.UserSyncObject, heads []store.UserSyncHead) {
	t.Helper()
	if err := db.Where("user_id = ?", userID).Order("id").Find(&objects).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("user_id = ?", userID).Find(&heads).Error; err != nil {
		t.Fatal(err)
	}
	return objects, heads
}

func postObjectSync(t *testing.T, handler http.Handler, userID, path string, body any) (int, ipc.Code, http.Header) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Error(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request.WithContext(WithUserID(request.Context(), userID)))
	var failure struct {
		Error struct {
			Code ipc.Code `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
		t.Errorf("%s answered %q: %v", path, recorder.Body.String(), err)
	}
	return recorder.Code, failure.Error.Code, recorder.Header()
}

// Every state an encrypted account can be stored in refuses every request of a protocol 4 client, whatever head the
// client knows, and writes nothing.
func TestDatabaseEncryptedAccountRefusesObjectSync(t *testing.T) {
	db := newDatabaseSyncStore(t)
	ctx := context.Background()
	handler := NewObjectHandler(db.GORM(), nil)
	blob := []byte("opaque")
	for _, test := range []struct {
		name   string
		mode   string
		head   bool
		sealed bool
	}{
		{"active", string(account.E2EEActive), true, true},
		{"disabling", string(account.E2EEDisabling), true, true},
		{"unknown mode", "from-a-later-version", true, true},
		{"sealed head only", "", true, true},
		{"head recreated unsealed by an old server", string(account.E2EEActive), true, false},
		{"head dropped by an old server", string(account.E2EEActive), false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			userID := createDatabaseSyncUser(t, ctx, db)
			_, _, head, _, err := handler.store.push(ctx, userID, genesisHead(userID), []WireObject{{ID: "stray", Blob: blob}})
			if err != nil {
				t.Fatal(err)
			}
			if test.mode != "" {
				if err := db.GORM().Create(&store.UserE2EE{UserID: userID, Mode: test.mode, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if test.head {
				err = db.GORM().Model(&store.UserSyncHead{}).Where("user_id = ?", userID).Update("sealed", test.sealed).Error
			} else {
				head = genesisHead(userID)
				err = db.GORM().Where("user_id = ?", userID).Delete(&store.UserSyncHead{}).Error
			}
			if err != nil {
				t.Fatal(err)
			}
			objects, heads := syncRows(t, db.GORM(), userID)
			for _, known := range []string{head, hashBlobHex([]byte("another head"))} {
				for path, body := range map[string]any{
					"/sync/v2/ids":    IDsRequest{Protocol: ProtocolVersion, KnownHead: known},
					"/sync/v2/pull":   PullRequest{Protocol: ProtocolVersion, IDs: []string{"stray"}},
					"/sync/v2/push":   PushRequest{Protocol: ProtocolVersion, KnownHead: known, Objects: []WireObject{{ID: "new", Blob: blob}}},
					"/sync/v2/delete": DeleteRequest{Protocol: ProtocolVersion, KnownHead: known, ID: "stray", BlobHash: hashBlobHex(blob)},
					"/sync/v2/wait":   WaitRequest{Protocol: ProtocolVersion, KnownHead: known},
				} {
					status, code, header := postObjectSync(t, handler, userID, path, body)
					if status != http.StatusForbidden || code != ipc.CodeForbidden || header.Get(protocolHeader) != fmt.Sprint(ProtocolVersion) {
						t.Errorf("%s = %d %q, want 403 forbidden", path, status, code)
					}
				}
			}
			if status, code, _ := postObjectSync(t, handler, userID, "/sync/v2/push", PushRequest{Protocol: ProtocolVersion, KnownHead: head}); status != http.StatusForbidden || code != ipc.CodeForbidden {
				t.Errorf("empty push = %d %q, want 403 forbidden", status, code)
			}
			afterObjects, afterHeads := syncRows(t, db.GORM(), userID)
			if !reflect.DeepEqual(objects, afterObjects) || !reflect.DeepEqual(heads, afterHeads) {
				t.Fatalf("a refused request wrote: %+v %+v, before %+v %+v", afterObjects, afterHeads, objects, heads)
			}
		})
	}
}

func TestDatabaseEnablingAccountStillSyncs(t *testing.T) {
	db := newDatabaseSyncStore(t)
	ctx := context.Background()
	userID := createEnablingSyncUser(t, db)
	objects := newObjectStore(db.GORM())
	_, _, head, _, err := objects.push(ctx, userID, genesisHead(userID), []WireObject{{ID: "a", Blob: []byte("a")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := objects.deleteObject(ctx, userID, "a", head, hashBlobHex([]byte("a"))); err != nil {
		t.Fatal(err)
	}
}

// A write that starts while the switch holds the head lock waits for it and is refused, also when the switch
// created the head row itself.
func TestDatabaseWriteWaitsForTheSwitchAndIsRefused(t *testing.T) {
	db := newDatabaseSyncStore(t)
	ctx := context.Background()
	objects := newObjectStore(db.GORM())
	blob := []byte("a")
	for _, test := range []struct {
		name  string
		first bool
		write func(userID, head string) error
	}{
		{"first push", true, func(userID, head string) error {
			_, _, _, _, err := objects.push(ctx, userID, head, []WireObject{{ID: "b", Blob: blob}})
			return err
		}},
		{"push", false, func(userID, head string) error {
			_, _, _, _, err := objects.push(ctx, userID, head, []WireObject{{ID: "b", Blob: blob}})
			return err
		}},
		{"delete", false, func(userID, head string) error {
			_, _, err := objects.deleteObject(ctx, userID, "a", head, hashBlobHex(blob))
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			userID := createEnablingSyncUser(t, db)
			head := genesisHead(userID)
			if !test.first {
				var err error
				if _, _, head, _, err = objects.push(ctx, userID, head, []WireObject{{ID: "a", Blob: blob}}); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := syncRows(t, db.GORM(), userID)
			result := make(chan error, 1)
			if err := switchToEncrypted(db.GORM(), userID, func(*gorm.DB, string) {
				go func() { result <- test.write(userID, head) }()
				select {
				case err := <-result:
					t.Errorf("the write did not wait for the open switch: %v", err)
					result <- err
				case <-time.After(100 * time.Millisecond):
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-result; !errors.Is(err, account.ErrE2EEAccount) {
				t.Fatalf("write after the switch = %v, want the refusal", err)
			}
			after, heads := syncRows(t, db.GORM(), userID)
			if !reflect.DeepEqual(before, after) || len(heads) != 1 || heads[0].HeadHash != head || !heads[0].Sealed {
				t.Fatalf("rows after the refused write = %+v %+v", after, heads)
			}
		})
	}
}

// Whatever the interleaving, the head and objects the switch saw under its lock are the final ones: a push landed
// before the switch or was refused.
func TestDatabasePushesRacingTheSwitch(t *testing.T) {
	db := newDatabaseSyncStore(t)
	ctx := context.Background()
	const workers = 4
	for round := range 5 {
		userID := createEnablingSyncUser(t, db)
		objects := newObjectStore(db.GORM())
		landed := make([]int, workers)
		start := make(chan struct{})
		failures := make(chan error, workers)
		var wg gosync.WaitGroup
		for worker := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for {
					head, err := objects.currentHead(ctx, userID)
					if err == nil {
						_, _, _, _, err = objects.push(ctx, userID, head, []WireObject{{ID: fmt.Sprintf("%d-%d", worker, landed[worker]), Blob: []byte("x")}})
					}
					switch {
					case err == nil:
						landed[worker]++
					case errors.Is(err, errHeadMismatch):
					case errors.Is(err, account.ErrE2EEAccount):
						return
					default:
						failures <- err
						return
					}
				}
			}()
		}
		close(start)
		time.Sleep(time.Duration(round) * 10 * time.Millisecond)
		var seenHead string
		var seenObjects int64
		err := switchToEncrypted(db.GORM(), userID, func(tx *gorm.DB, head string) {
			seenHead = head
			if err := tx.Model(&store.UserSyncObject{}).Where("user_id = ?", userID).Count(&seenObjects).Error; err != nil {
				t.Error(err)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		close(failures)
		for err := range failures {
			t.Errorf("a racing push failed with something else than a refusal: %v", err)
		}
		total := 0
		for _, n := range landed {
			total += n
		}
		rows, heads := syncRows(t, db.GORM(), userID)
		if len(rows) != total || int64(total) != seenObjects || len(heads) != 1 || heads[0].HeadHash != seenHead {
			t.Fatalf("round %d: %d pushes landed, %d rows, the switch saw %d; head %+v, the switch saw %s", round, total, len(rows), seenObjects, heads, seenHead)
		}
	}
}

func TestDatabaseWaitEndsWithTheRefusalAfterTheSwitch(t *testing.T) {
	db := newDatabaseSyncStore(t)
	handler := NewObjectHandler(db.GORM(), nil)
	for _, notify := range []bool{true, false} {
		userID := createEnablingSyncUser(t, db)
		type answer struct {
			status int
			code   ipc.Code
		}
		answered := make(chan answer, 1)
		go func() {
			status, code, _ := postObjectSync(t, handler, userID, "/sync/v2/wait", WaitRequest{Protocol: ProtocolVersion, KnownHead: genesisHead(userID)})
			answered <- answer{status, code}
		}()
		select {
		case got := <-answered:
			t.Fatalf("the wait ended before the switch: %+v", got)
		case <-time.After(200 * time.Millisecond):
		}
		if err := switchToEncrypted(db.GORM(), userID, nil); err != nil {
			t.Fatal(err)
		}
		// Without the wake the periodic recheck ends the wait, which covers a switch made by another process.
		limit := headWaitRecheck + 5*time.Second
		if notify {
			notifyHeadChanged(userID)
		}
		select {
		case got := <-answered:
			if got.status != http.StatusForbidden || got.code != ipc.CodeForbidden {
				t.Fatalf("wait after the switch = %+v, want 403 forbidden", got)
			}
		case <-time.After(limit):
			t.Fatalf("the wait still held %v after the switch (notify=%v)", limit, notify)
		}
	}
}

package sync

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

func TestRecordProbeLeavesLegacyPlaintextUntouched(t *testing.T) {
	ctx := context.Background()
	instance := newTestInstance(t, false)
	plaintext := `{"url":"https://sync.example.com","username":"u","password":"p"}`
	if err := instance.db.SettingSet(ctx, settingLink, plaintext); err != nil {
		t.Fatal(err)
	}

	instance.service.recordProbe(ctx, linkSecret{URL: "https://sync.example.com", Username: "u"}, errors.New("probe exploded"))

	stored, found, err := instance.db.SettingGet(ctx, settingLink)
	if err != nil || !found || stored != plaintext {
		t.Fatalf("legacy link changed after probe: %q %v %v", stored, found, err)
	}
}

func TestServiceBackgroundSync(t *testing.T) {
	instance := newTestInstance(t, true)
	server := newTestSyncServer(t)
	ctx := context.Background()
	const password = "alice-password"
	server.createUser(t, "alice", password)
	groupID := ids.New()
	putTestGroup(t, instance, groupID, nil, "background")
	if _, err := instance.service.LinkSet(ctx, LinkPatch{
		URL: testPtr(server.URL), Username: testPtr("alice"), Password: testPtr(password),
	}); err != nil {
		t.Fatal(err)
	}
	instance.service.syncPeriod = 5 * time.Millisecond
	if err := instance.service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := instance.service.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		var count int
		if err := server.db.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM user_sync_object WHERE id = ?", groupID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background sync did not push the local group")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLinkSetBroadcastsCurrentIdentityAfterLoginSwitchAndDisconnect(t *testing.T) {
	instance := newTestInstance(t, true)
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-password")
	server.createUser(t, "bob", "bob-password")
	ctx := context.Background()
	var observed []Status
	instance.service.events = ipc.EmitterFunc(func(ctx context.Context, event ipc.Event) error {
		if event.Event != ipc.TopicSyncStatus {
			return nil
		}
		status, err := instance.service.Status(ctx)
		if err == nil {
			observed = append(observed, status)
		}
		return err
	})

	for _, attempt := range []struct {
		username string
		password string
		loggedIn bool
	}{
		{"alice", "alice-password", true},
		{"bob", "wrong-password", false},
		{"bob", "bob-password", true},
		{"", "", false},
	} {
		if _, err := instance.service.LinkSet(ctx, LinkPatch{
			URL: testPtr(server.URL), Username: testPtr(attempt.username), Password: testPtr(attempt.password),
		}); err != nil {
			t.Fatal(err)
		}
		if len(observed) == 0 {
			t.Fatal("link write did not broadcast sync status")
		}
		status := observed[len(observed)-1]
		if status.Username != attempt.username || status.LoggedIn != attempt.loggedIn ||
			(status.LoggedIn && status.UserID == "") || (!status.LoggedIn && status.UserID != "") {
			t.Fatalf("status after link write = %+v, want username %q loggedIn %v", status, attempt.username, attempt.loggedIn)
		}
	}
	if len(observed) != 4 {
		t.Fatalf("sync status events = %d, want 4", len(observed))
	}
}

func TestServiceAutomaticSlowRoundEmitsCompletionAfterLastSuccessAt(t *testing.T) {
	instance := newTestInstance(t, true)
	server := newTestSyncServer(t)
	ctx := context.Background()
	const password = "alice-password"
	server.createUser(t, "alice", password)
	if _, err := instance.service.LinkSet(ctx, LinkPatch{
		URL: testPtr(server.URL), Username: testPtr("alice"), Password: testPtr(password),
	}); err != nil {
		t.Fatal(err)
	}

	idsReached := make(chan struct{})
	releaseSync := make(chan struct{})
	server.afterIDs = func() {
		close(idsReached)
		<-releaseSync
	}
	type completionResult struct {
		status Status
		err    error
	}
	completion := make(chan completionResult, 1)
	instance.service.events = ipc.EmitterFunc(func(_ context.Context, event ipc.Event) error {
		if event.Event != syncRoundCompleteTopic {
			return nil
		}
		status, err := instance.service.Status(context.Background())
		completion <- completionResult{status: status, err: err}
		return nil
	})
	select {
	case <-instance.service.wakeCh:
	default:
	}
	instance.service.syncPeriod = time.Hour
	if err := instance.service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		select {
		case <-releaseSync:
		default:
			close(releaseSync)
		}
		if err := instance.service.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()

	select {
	case <-idsReached:
	case <-time.After(3 * time.Second):
		t.Fatal("automatic sync round did not reach the remote IDs request")
	}
	select {
	case result := <-completion:
		t.Fatalf("round completion emitted before the slow round finished: %+v", result)
	default:
	}
	before, err := instance.service.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !before.LastSuccessAt.IsZero() {
		t.Fatalf("LastSuccessAt before the slow round finished = %v, want zero", before.LastSuccessAt)
	}

	close(releaseSync)
	var result completionResult
	select {
	case result = <-completion:
	case <-time.After(3 * time.Second):
		t.Fatal("automatic sync round did not emit round completion")
	}
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.status.LastSuccessAt.IsZero() {
		t.Fatal("round completion observed a zero LastSuccessAt")
	}
	after, err := instance.service.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !result.status.LastSuccessAt.Equal(after.LastSuccessAt) {
		t.Fatalf("round completion LastSuccessAt = %v, current status = %v", result.status.LastSuccessAt, after.LastSuccessAt)
	}
}

func TestServiceLinkSetWakesBackgroundSync(t *testing.T) {
	instance := newTestInstance(t, true)
	server := newTestSyncServer(t)
	ctx := context.Background()
	const password = "alice-password"
	server.createUser(t, "alice", password)
	groupID := ids.New()
	putTestGroup(t, instance, groupID, nil, "wake")
	instance.service.syncPeriod = time.Hour
	if err := instance.service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := instance.service.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	if _, err := instance.service.LinkSet(ctx, LinkPatch{
		URL: testPtr(server.URL), Username: testPtr("alice"), Password: testPtr(password),
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		var count int
		if err := server.db.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM user_sync_object WHERE id = ?", groupID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("LinkSet did not wake background sync")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServiceSyncSerializesProbeAndLinkSet(t *testing.T) {
	instance := newTestInstance(t, true)
	serverA := newTestSyncServer(t)
	serverB := newTestSyncServer(t)
	ctx := context.Background()
	serverA.createUser(t, "alice", "alice-password")
	serverB.createUser(t, "bob", "bob-password")
	if _, err := instance.service.LinkSet(ctx, LinkPatch{
		URL: testPtr(serverA.URL), Username: testPtr("alice"), Password: testPtr("alice-password"),
	}); err != nil {
		t.Fatal(err)
	}
	idsReached := make(chan struct{})
	releaseSync := make(chan struct{})
	serverA.afterIDs = func() {
		close(idsReached)
		<-releaseSync
	}
	defer func() {
		select {
		case <-releaseSync:
		default:
			close(releaseSync)
		}
	}()

	syncDone := make(chan error, 1)
	go func() {
		_, err := instance.service.Sync(ctx)
		syncDone <- err
	}()
	<-idsReached
	linkStarted := make(chan struct{})
	linkDone := make(chan error, 1)
	go func() {
		close(linkStarted)
		_, err := instance.service.LinkSet(ctx, LinkPatch{
			URL: testPtr(serverB.URL), Username: testPtr("bob"), Password: testPtr("bob-password"),
		})
		linkDone <- err
	}()
	<-linkStarted
	select {
	case err := <-linkDone:
		t.Fatalf("LinkSet completed before probe finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseSync)
	if err := <-syncDone; err != nil {
		t.Fatal(err)
	}
	if err := <-linkDone; err != nil {
		t.Fatal(err)
	}
	link, err := instance.service.LinkGet(ctx)
	if err != nil || link.URL != serverB.URL {
		t.Fatalf("LinkSet was overwritten by an old probe: %+v, %v", link, err)
	}
}

func TestServiceShutdownHonorsContext(t *testing.T) {
	instance := newTestInstance(t, true)
	instance.service.cancel = func() {}
	instance.service.done = make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := instance.service.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown error = %v, want DeadlineExceeded", err)
	}
	if err := instance.service.Start(context.Background()); err == nil {
		t.Fatal("Start succeeded while shutdown was still in progress")
	}
}

func TestServiceSyncEmitsChangedStatus(t *testing.T) {
	instance := newTestInstance(t, true)
	server := newTestSyncServer(t)
	ctx := context.Background()
	const password = "alice-password"
	server.createUser(t, "alice", password)
	var events []ipc.Event
	instance.service.events = ipc.EmitterFunc(func(_ context.Context, event ipc.Event) error {
		events = append(events, event)
		return nil
	})
	groupID := ids.New()
	putTestGroup(t, instance, groupID, nil, "sync-event")
	if _, err := instance.service.LinkSet(ctx, LinkPatch{
		URL: testPtr(server.URL), Username: testPtr("alice"), Password: testPtr(password),
	}); err != nil {
		t.Fatal(err)
	}
	events = nil
	if _, err := instance.service.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Event != ipc.TopicSyncStatus {
		t.Fatalf("events = %+v, want one sync status event", events)
	}
	payload, ok := events[0].Payload.(ipc.SyncStatusEvent)
	if !ok || payload.OwnerID != "" || !payload.Applied {
		t.Fatalf("desktop sync status payload = %+v, want an ownerless notification flagged applied", events[0].Payload)
	}
}

func TestServiceStatusUsesCachedCursorAcrossSyncImportAndLinkChanges(t *testing.T) {
	ctx := context.Background()
	instance := newTestInstance(t, true)
	server := newTestSyncServer(t)
	aliceID, _ := seedTestSyncUser(t, server.db, "alice", "alice-password")
	bobID, _ := seedTestSyncUser(t, server.db, "bob", "bob-password")

	var aliceReads, bobReads atomic.Int64
	if err := instance.db.GORM().Callback().Query().After("gorm:query").Register("test:count_sync_cursor_reads", func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		for _, value := range tx.Statement.Vars {
			switch value {
			case cursorSettingKey(aliceID):
				aliceReads.Add(1)
			case cursorSettingKey(bobID):
				bobReads.Add(1)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := instance.service.LinkSet(ctx, linkPatch(server.URL, "alice", "alice-password")); err != nil {
		t.Fatal(err)
	}
	status, err := instance.service.Status(ctx)
	if err != nil || !status.LoggedIn || status.UserID != aliceID {
		t.Fatalf("initial status = %+v, err=%v", status, err)
	}
	if got := aliceReads.Load(); got != 1 {
		t.Fatalf("cursor reads after first Status = %d, want 1", got)
	}
	for i := 0; i < 5; i++ {
		if _, err := instance.service.Status(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := aliceReads.Load(); got != 1 {
		t.Fatalf("unchanged Status polling re-read cursor: reads = %d, want 1", got)
	}

	bundle := SyncBundle{
		Protocol: BundleProtocolVersion,
		Groups:   []SyncBundleGroup{{ID: ids.New(), Name: "imported", CreatedAt: 1, UpdatedAt: 1}},
	}
	if _, err := instance.service.ImportBundle(ctx, ImportBundleRequest{Bundle: bundle}); err != nil {
		t.Fatal(err)
	}
	beforeSync, err := instance.service.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	report, err := instance.service.Sync(ctx)
	if err != nil || report.Pushed == 0 || report.Head == "" || report.Seq == 0 {
		t.Fatalf("sync report = %+v, err=%v", report, err)
	}
	afterSync, err := instance.service.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterSync.Head != report.Head || afterSync.Seq != report.Seq || afterSync.Head == beforeSync.Head {
		t.Fatalf("status after sync = %+v, want head %q seq %d", afterSync, report.Head, report.Seq)
	}
	_, waitHead, ok, err := instance.service.engine.remoteWaitTarget(ctx)
	if err != nil || !ok || waitHead != report.Head {
		t.Fatalf("remoteWaitTarget head = %q ok=%v err=%v, want %q", waitHead, ok, err, report.Head)
	}
	if got := aliceReads.Load(); got != 1 {
		t.Fatalf("Sync/Import/Status re-read cursor from DB: reads = %d, want 1", got)
	}

	freshEngine := NewEngine(instance.db, instance.vault, nil)
	persistedCursor, err := freshEngine.loadCursor(ctx, aliceID)
	if err != nil || persistedCursor.Head != report.Head || persistedCursor.Seq != report.Seq {
		t.Fatalf("persisted cursor = %+v, err=%v", persistedCursor, err)
	}
	if got := aliceReads.Load(); got != 2 {
		t.Fatalf("fresh engine cursor reads = %d, want 2", got)
	}

	if _, err := instance.service.LinkSet(ctx, LinkPatch{Username: testPtr(""), Password: testPtr("")}); err != nil {
		t.Fatal(err)
	}
	disconnected, err := instance.service.Status(ctx)
	if err != nil || disconnected.LoggedIn || disconnected.Head != "" || disconnected.Seq != 0 {
		t.Fatalf("disconnected status = %+v, err=%v", disconnected, err)
	}

	if _, err := instance.service.LinkSet(ctx, linkPatch(server.URL, "alice", "alice-password")); err != nil {
		t.Fatal(err)
	}
	reconnected, err := instance.service.Status(ctx)
	if err != nil || !reconnected.LoggedIn || reconnected.Head != report.Head || reconnected.Seq != report.Seq {
		t.Fatalf("reconnected status = %+v, err=%v", reconnected, err)
	}
	if got := aliceReads.Load(); got != 2 {
		t.Fatalf("reconnect re-read alice cursor: reads = %d, want 2", got)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = instance.service.Sync(ctx)
		}()
		go func() {
			defer wg.Done()
			polled, pollErr := instance.service.Status(ctx)
			if pollErr != nil || !polled.LoggedIn {
				t.Errorf("concurrent Status = %+v, err=%v", polled, pollErr)
			}
		}()
	}
	wg.Wait()
	if got := aliceReads.Load(); got != 2 {
		t.Fatalf("concurrent Sync/Status re-read alice cursor: reads = %d, want 2", got)
	}

	if _, err := instance.service.LinkSet(ctx, linkPatch(server.URL, "bob", "bob-password")); err != nil {
		t.Fatal(err)
	}
	switched, err := instance.service.Status(ctx)
	if err != nil || !switched.LoggedIn || switched.UserID != bobID || switched.Head != "" || switched.Seq != 0 {
		t.Fatalf("switched status = %+v, err=%v", switched, err)
	}
	if aliceReads.Load() != 2 || bobReads.Load() != 1 {
		t.Fatalf("cursor reads after account switch: alice=%d bob=%d, want 2 and 1", aliceReads.Load(), bobReads.Load())
	}
}

func TestEngineLoadCursorDoesNotCacheReadFailures(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(db, nil, nil)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.loadCursor(ctx, "user-1"); err == nil {
		t.Fatal("loadCursor on a closed store must fail")
	}
	engine.cursorMu.RLock()
	cached := len(engine.cursors)
	engine.cursorMu.RUnlock()
	if cached != 0 {
		t.Fatalf("failed loadCursor cached %d entries", cached)
	}
}

func TestSyncReportChangedIgnoresPulledOnly(t *testing.T) {
	for _, test := range []struct {
		name   string
		report SyncReport
		want   bool
	}{
		{name: "pulled only", report: SyncReport{Pulled: 1, PullSkipped: 1}, want: false},
		{name: "decrypt failure", report: SyncReport{Pulled: 1, DecryptFailed: 1}, want: false},
		{name: "applied", report: SyncReport{Applied: 1}, want: true},
		{name: "pushed", report: SyncReport{Pushed: 1}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := syncReportChanged(test.report); got != test.want {
				t.Fatalf("syncReportChanged(%+v) = %v, want %v", test.report, got, test.want)
			}
		})
	}
}

func TestApplyObjectsEmitsChangedStatus(t *testing.T) {
	for _, test := range []struct {
		name    string
		ownerID string
	}{
		{name: "desktop-local"},
		{name: "account", ownerID: "account-a"},
	} {
		t.Run(test.name, func(t *testing.T) {
			instance := newTestInstance(t, false)
			ctx := context.Background()
			if test.ownerID != "" {
				ctx = WithUserID(ctx, test.ownerID)
			}
			var events []ipc.Event
			instance.service.events = ipc.EmitterFunc(func(_ context.Context, event ipc.Event) error {
				events = append(events, event)
				return nil
			})
			reloads := 0
			instance.service.profilesReload = func(context.Context) error {
				reloads++
				return nil
			}
			result, err := instance.service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{
				applyKnownHost(t, ids.New(), "sync.example.com", 22, "ssh-ed25519", "SHA256:sync", 100),
			}})
			if err != nil {
				t.Fatal(err)
			}
			if result.Applied != 1 {
				t.Fatalf("apply result = %+v, want one applied object", result)
			}
			if reloads != 1 {
				t.Fatalf("profile reloads = %d, want 1", reloads)
			}
			if len(events) != 1 || events[0].Event != ipc.TopicSyncStatus {
				t.Fatalf("events = %+v, want one sync status event", events)
			}
			payload, ok := events[0].Payload.(ipc.SyncStatusEvent)
			if !ok || payload.OwnerID != test.ownerID {
				t.Fatalf("sync status payload = %+v, want owner %q", events[0].Payload, test.ownerID)
			}
		})
	}
}

package privacy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
)

// An INT8 or FP16 selection saved before 1.4.6 still loads: redaction stays
// enabled and keeps blocking requests with a reason until an FP32 model is
// chosen, and Start removes the retired installation directories.
func TestManagerRetiredPrecisionSelectionBlocksUntilRecovered(t *testing.T) {
	manager, settings, installation, loads := managedFixture(t)
	retired := strings.Repeat("b", 40)
	retiredDirectory := filepath.Join(manager.root, retired+"-int8")
	if err := os.MkdirAll(retiredDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retiredDirectory, "model_int8.onnx"), []byte("int8"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := privacyAdmin(t, "alice")
	if err := settings.SettingSet(ctx, configKey("alice"), `{"enabled":true,"precision":"int8","revision":"`+retired+`","version":"v0.1.0"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Configure(ctx, true, Precision("int8"), retired); err == nil {
		t.Fatal("selected an INT8 model")
	}
	if _, err := manager.StartDownload(ctx, Precision("fp16")); err == nil {
		t.Fatal("started an FP16 download")
	}
	status, err := manager.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Config.Enabled || status.Config.Precision != FP32 || status.Config.Revision != "" || status.Config.Version != "" {
		t.Fatalf("config = %+v", status.Config)
	}
	if status.Selection == nil || status.Selection.Available || !strings.Contains(status.Selection.Error, "FP32") {
		t.Fatalf("selection = %+v", status.Selection)
	}
	if slices.ContainsFunc(status.Installed, func(i Installation) bool { return i.Precision != FP32 }) {
		t.Fatalf("retired model listed: %+v", status.Installed)
	}
	if err := protectOnce(t, manager, ctx, "secret"); err == nil || !strings.Contains(err.Error(), "FP32") {
		t.Fatalf("protected with a retired selection: %v", err)
	}
	if loads.Load() != 0 {
		t.Fatal("a retired selection reached the engine loader")
	}
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(retiredDirectory); !os.IsNotExist(err) {
		t.Fatalf("retired installation kept: %v", err)
	}
	if _, err := os.Stat(manager.modelDir(Config{Precision: FP32, Revision: installation.Revision})); err != nil {
		t.Fatalf("FP32 installation removed: %v", err)
	}
	status, err = manager.Configure(ctx, true, FP32, installation.Revision)
	if err != nil {
		t.Fatalf("could not recover with an FP32 model: %v", err)
	}
	if status.Selection == nil || !status.Selection.Available {
		t.Fatalf("recovered selection = %+v", status.Selection)
	}
	if err := protectOnce(t, manager, ctx, "secret"); err != nil {
		t.Fatalf("protect after recovery: %v", err)
	}
}

func TestManagerReportsBrokenEnabledSelection(t *testing.T) {
	manager, _, installation, _ := managedFixture(t)
	ctx := privacyOwner(t, "alice", "conversation")
	if _, err := manager.Configure(ctx, true, FP32, installation.Revision); err != nil {
		t.Fatal(err)
	}
	status, err := manager.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Selection == nil || !status.Selection.Available {
		t.Fatalf("healthy selection = %+v", status.Selection)
	}
	if err := os.Remove(filepath.Join(manager.modelDir(status.Config), modelFileName(FP32))); err != nil {
		t.Fatal(err)
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Config.Enabled || status.Selection == nil || status.Selection.Available || status.Selection.Error == "" {
		t.Fatalf("broken selection hidden: %+v", status)
	}
	if err := os.RemoveAll(manager.modelDir(status.Config)); err != nil {
		t.Fatal(err)
	}
	status, err = manager.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Config.Revision != installation.Revision || len(status.Installed) != 0 || status.Selection.Available {
		t.Fatalf("missing selection not kept visible: %+v", status)
	}
}

func TestManagerRemoveProtectsActiveSelectionAndRequiresAdmin(t *testing.T) {
	manager, _, installation, _ := managedFixture(t)
	admin := privacyAdmin(t, "alice")
	if _, err := manager.Remove(privacyOwner(t, "bob", "conversation"), installation.Revision, FP32); err == nil {
		t.Fatal("non-admin removed a shared model")
	}
	if _, err := manager.Configure(admin, true, FP32, installation.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Remove(admin, installation.Revision, FP32); err == nil {
		t.Fatal("removed the model protection is using")
	}
	if _, err := manager.Configure(admin, false, FP32, installation.Revision); err != nil {
		t.Fatal(err)
	}
	status, err := manager.Remove(admin, installation.Revision, FP32)
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Installed) != 0 || status.DiskUsage != 0 || status.Config.Revision != "" {
		t.Fatalf("removal incomplete: %+v", status)
	}
}

func TestManagerServerAccountsCannotManageModels(t *testing.T) {
	manager, _, _, _ := managedFixture(t)
	ctx := privacyOwner(t, "bob", "conversation")
	status, err := manager.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.CanManage {
		t.Fatal("server account allowed to manage models")
	}
	for name, run := range map[string]func() error{
		"download": func() error { _, err := manager.StartDownload(ctx, FP32); return err },
		"check":    func() error { _, err := manager.CheckUpdates(ctx); return err },
	} {
		if err := run(); err == nil {
			t.Fatalf("%s allowed for non-admin", name)
		}
	}
	admin, err := manager.Status(privacyAdmin(t, "alice"))
	if err != nil || !admin.CanManage {
		t.Fatalf("admin status = %+v, %v", admin, err)
	}
}

type blockingEngine struct {
	fixtureEngine
	release chan struct{}
	failed  atomic.Bool
}

func (e *blockingEngine) Detect(ctx context.Context, text string) ([]Span, error) {
	if text == "fail" {
		e.failed.Store(true)
		return nil, errors.New("native failure")
	}
	select {
	case <-e.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return e.fixtureEngine.Detect(ctx, text)
}

func TestManagerConfigureLoadDoesNotBlockStatusOrRequests(t *testing.T) {
	settings := newPrivacySettings()
	root := t.TempDir()
	installation, files := fixtureInstallation(t, FP32)
	writeFixtureInstallation(t, root, installation, files)
	loading := make(chan struct{})
	unblock := make(chan struct{})
	manager := NewManager(settings, root, false, func(ctx context.Context, _ string, _ Installation) (Engine, error) {
		close(loading)
		<-unblock
		return &fixtureEngine{}, nil
	})
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	ctx := privacyOwner(t, "alice", "conversation")
	done := make(chan error, 1)
	go func() { _, err := manager.Configure(ctx, true, FP32, installation.Revision); done <- err }()
	<-loading
	status, err := manager.Status(ctx)
	if err != nil || status.Config.Enabled {
		t.Fatalf("status during load = %+v, %v", status, err)
	}
	if exchange, err := manager.Exchange(ctx); exchange != nil || err != nil {
		t.Fatalf("exchange during load = %v, %v", exchange, err)
	}
	close(unblock)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if status, _ := manager.Status(ctx); !status.Config.Enabled {
		t.Fatal("configure did not save after load")
	}
}

func TestManagerDetectHonorsContextAndReloadsAfterNativeFailure(t *testing.T) {
	settings := newPrivacySettings()
	root := t.TempDir()
	installation, files := fixtureInstallation(t, FP32)
	writeFixtureInstallation(t, root, installation, files)
	var loads atomic.Int64
	engines := make(chan *blockingEngine, 4)
	manager := NewManager(settings, root, false, func(context.Context, string, Installation) (Engine, error) {
		loads.Add(1)
		engine := &blockingEngine{release: make(chan struct{})}
		engines <- engine
		return engine, nil
	})
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	ctx := privacyOwner(t, "alice", "conversation")
	if _, err := manager.Configure(ctx, true, FP32, installation.Revision); err != nil {
		t.Fatal(err)
	}
	first := <-engines
	detector := managedDetector{manager: manager, config: Config{Enabled: true, Precision: FP32, Revision: installation.Revision}}
	busy := make(chan error, 1)
	go func() { _, err := detector.Detect(ctx, "secret"); busy <- err }()
	// Wait until the first request holds the engine.
	deadline := time.After(5 * time.Second)
	for len(manager.engineSlot) == 0 {
		select {
		case <-deadline:
			t.Fatal("first request did not start")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	waiting, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := detector.Detect(waiting, "secret"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued request ignored its context: %v", err)
	}
	close(first.release)
	if err := <-busy; err != nil {
		t.Fatal(err)
	}
	if _, err := detector.Detect(ctx, "fail"); err == nil {
		t.Fatal("native failure hidden")
	}
	if !first.closed.Load() {
		t.Fatal("failed engine was not closed")
	}
	second := make(chan error, 1)
	go func() { _, err := detector.Detect(ctx, "secret"); second <- err }()
	next := <-engines
	close(next.release)
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 2 {
		t.Fatalf("loads = %d", loads.Load())
	}
}

func TestManagerCancellationNoticeClearsOnNextAction(t *testing.T) {
	manager, _, installation, _ := managedFixture(t)
	ctx := privacyAdmin(t, "alice")
	manager.mu.Lock()
	manager.downloads["alice"] = DownloadState{Precision: FP32, Error: "Download canceled", Canceled: true}
	manager.mu.Unlock()
	status, err := manager.Configure(ctx, false, FP32, installation.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if status.Download.Canceled || status.Download.Error != "" {
		t.Fatalf("cancellation notice kept: %+v", status.Download)
	}
}

func TestManagerStartSweepsStaleDirectoriesAndWarmsEngine(t *testing.T) {
	settings := newPrivacySettings()
	root := t.TempDir()
	installation, files := fixtureInstallation(t, FP32)
	writeFixtureInstallation(t, root, installation, files)
	for _, name := range []string{".download-123", ".replaced-456"} {
		if err := os.MkdirAll(filepath.Join(root, name, "partial"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var loads atomic.Int64
	loader := func(context.Context, string, Installation) (Engine, error) {
		loads.Add(1)
		return &fixtureEngine{}, nil
	}
	first := NewManager(settings, root, true, loader)
	if _, err := first.Configure(t.Context(), true, FP32, installation.Revision); err != nil {
		t.Fatal(err)
	}
	if err := first.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(settings, root, true, loader)
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	manager.workers.Wait()
	if loads.Load() != 2 {
		t.Fatalf("startup did not warm the engine: loads=%d", loads.Load())
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			t.Fatalf("stale directory kept: %s", entry.Name())
		}
	}
}

func TestCatalogStalledTransferFailsAndShortCircuitsInstalledModel(t *testing.T) {
	installation, files := fixtureInstallation(t, FP32)
	var fileRequests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileRequests.Add(1)
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	catalog := &Catalog{baseURL: server.URL, client: server.Client(), idleTimeout: 50 * time.Millisecond}
	if _, err := catalog.Download(t.Context(), t.TempDir(), installation, nil, nil); !errors.Is(err, ErrStalled) {
		t.Fatalf("stalled transfer error = %v", err)
	}
	root := t.TempDir()
	writeFixtureInstallation(t, root, installation, files)
	fileRequests.Store(0)
	if _, err := catalog.Download(t.Context(), root, installation, nil, nil); err != nil {
		t.Fatal(err)
	}
	if fileRequests.Load() != 0 {
		t.Fatal("installed model was downloaded again")
	}
}

func TestDescribeDownloadErrorUsesReadableSummaries(t *testing.T) {
	for _, test := range []struct {
		err     error
		summary string
	}{
		{fmt.Errorf("write: %w", syscall.ENOSPC), "Not enough disk space"},
		{fmt.Errorf("%w: model.onnx", ErrIntegrity), "verification failed"},
		{&HTTPStatusError{Code: 503}, "HTTP 503"},
		{ErrStalled, "no progress"},
		{&netError{}, "Unable to connect"},
	} {
		summary, detail := describeDownloadError(test.err)
		if !strings.Contains(summary, test.summary) || detail == "" {
			t.Fatalf("%v => %q / %q", test.err, summary, detail)
		}
	}
}

type netError struct{}

func (*netError) Error() string   { return "dial tcp: connection refused" }
func (*netError) Timeout() bool   { return false }
func (*netError) Temporary() bool { return false }

// The desktop's shared selection from before 1.4.6 neither loads nor gets rewritten at startup, and keeps blocking.
func TestSharedRetiredPrecisionSelectionStaysBlockedAfterStart(t *testing.T) {
	settings := newPrivacySettings()
	root := t.TempDir()
	loads := &atomic.Int64{}
	manager := NewManager(settings, root, true, func(context.Context, string, Installation) (Engine, error) {
		loads.Add(1)
		return &fixtureEngine{}, nil
	})
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	stored := `{"enabled":true,"precision":"fp16","revision":"` + strings.Repeat("c", 40) + `"}`
	ctx := WithConversation(t.Context(), "conversation")
	if err := settings.SettingSet(ctx, configKey(""), stored); err != nil {
		t.Fatal(err)
	}
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := protectOnce(t, manager, ctx, "secret"); err == nil || !strings.Contains(err.Error(), "FP32") {
		t.Fatalf("protected with a retired shared selection: %v", err)
	}
	if err := manager.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 0 {
		t.Fatal("a retired shared selection reached the engine loader")
	}
	if raw, _, err := settings.SettingGet(ctx, configKey("")); err != nil || raw != stored {
		t.Fatalf("stored selection rewritten: %q %v", raw, err)
	}
}

// Settings that were deleted from the server while the filter was on: nothing is sent, the reason names the way out, and
// both ways out work.
func TestManagerBlocksAfterTheSettingsWereDeleted(t *testing.T) {
	manager, settings, installation, _ := managedFixture(t)
	ctx := privacyOwner(t, "alice", "c")
	settings.values[restricted.Key(restricted.Privacy, "alice")] = restricted.Mark
	blocked := func() {
		t.Helper()
		status, err := manager.Status(ctx)
		if err != nil || !status.Config.Enabled || status.Selection == nil || status.Selection.Available || !strings.Contains(status.Selection.Error, "deleted") {
			t.Fatalf("status = %+v, %v", status, err)
		}
		if _, err := manager.Exchange(ctx); err == nil || !strings.Contains(err.Error(), "turn masking off") {
			t.Fatalf("exchange = %v", err)
		}
	}
	blocked()
	if status, err := manager.Status(privacyOwner(t, "bob", "c")); err != nil || status.Config.Enabled {
		t.Fatalf("another account = %+v, %v", status, err)
	}
	if _, err := manager.Configure(ctx, true, installation.Precision, installation.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Exchange(ctx); err != nil {
		t.Fatalf("exchange with a model = %v", err)
	}
	delete(settings.values, configKey("alice"))
	blocked()
	if status, err := manager.Configure(ctx, false, FP32, ""); err != nil || status.Config.Enabled {
		t.Fatalf("turned off = %+v, %v", status, err)
	}
	if _, err := manager.Exchange(ctx); err != nil {
		t.Fatalf("exchange with the filter off = %v", err)
	}
}

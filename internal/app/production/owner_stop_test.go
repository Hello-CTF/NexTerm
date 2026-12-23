//go:build !windows

package production

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/execbatch"
	"github.com/Hello-CTF/NexTerm/internal/forward"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/runbook"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

// dialingLocal is a local shell that can also dial, which a forward needs.
type dialingLocal struct {
	*local.Transport
	*net.Dialer
}

func localConnector() session.Connector {
	return session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
		return dialingLocal{Transport: local.NewWithConfig(local.Config{Shell: "/bin/sh"}), Dialer: &net.Dialer{}}, nil
	})
}

// hangingModel answers no request until the caller gives up.
func hangingModel(t *testing.T) (url string, calls <-chan struct{}) {
	t.Helper()
	started, release := make(chan struct{}, 64), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	return server.URL, started
}

func newOwnerStopProduction(t *testing.T, dataDir string) *Production {
	t.Helper()
	production, err := NewProduction(t.Context(), ProductionConfig{DataDir: dataDir, Connector: localConnector()})
	if err != nil {
		t.Fatal(err)
	}
	if err := account.New(production.Services.Store.GORM()).SetEgressServerHostAllowed(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	return production
}

func setEncrypted(t *testing.T, database *store.Store, ownerID, mode string) {
	t.Helper()
	if err := database.GORM().Create(&store.AppUser{ID: ownerID, Username: ownerID, Role: "user", State: "active", PasswordHash: "x", CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := database.GORM().Save(&store.UserE2EE{UserID: ownerID, Mode: mode, Manifest: []byte("m"), ResetTokenHash: "hash-" + ownerID, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type idleStream struct{ closed chan struct{} }

func (s *idleStream) Write(context.Context, []byte) error { return nil }
func (s *idleStream) Partial() string                     { return "" }
func (s *idleStream) Err() error                          { return nil }
func (s *idleStream) Finish(context.Context) (string, error) {
	return "", nil
}
func (s *idleStream) Close() error {
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	return nil
}

// ownerWork is one live item of every kind for one account.
type ownerWork struct {
	ctx         context.Context
	ownerID     string
	sessionID   string
	tabID       string
	runID       string
	job         cron.Job
	batchEnd    chan error
	voice       *idleStream
	forwardAddr string
}

func startOwnerWork(t *testing.T, production *Production, ownerID, modelURL string, modelCalls <-chan struct{}) *ownerWork {
	t.Helper()
	services := &production.Services
	work := &ownerWork{ctx: ipc.WithUserID(t.Context(), ownerID), ownerID: ownerID, batchEnd: make(chan error, 1), voice: &idleStream{closed: make(chan struct{})}}
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s for %s: %v", what, ownerID, err)
		}
	}
	host := "host.example"
	asset, err := services.Store.AssetCreate(work.ctx, store.AssetInput{Kind: session.KindSSH, Name: "host", Host: &host, OptionsJSON: "{}"})
	must("asset", err)
	connected, err := services.Sessions.ConnectFor(work.ctx, session.Asset{ID: asset.ID, Name: "host", Kind: session.KindSSH})
	must("connect", err)
	work.sessionID = connected.ID
	tab, err := services.Sessions.CreateTab(work.ctx, session.CreateTabOptions{SessionID: connected.ID, ForceRegular: true, Cols: 80, Rows: 24})
	must("open terminal", err)
	work.tabID = tab.ID
	spec, err := services.Forward.CreateLocal(work.ctx, forward.CreateLocalArgs{SessionID: connected.ID, TargetHost: "127.0.0.1", TargetPort: 9})
	must("forward", err)
	work.forwardAddr = net.JoinHostPort(spec.ListenHost, fmt.Sprint(spec.ListenPort))
	go func() {
		_, err := services.ExecBatches.Execute(work.ctx, ownerID, execbatch.Request{BatchID: "batch-" + ownerID, SessionIDs: []string{connected.ID}, Command: "sleep 60"})
		work.batchEnd <- err
	}()
	eventually(t, "the batch runs", func() bool {
		select {
		case err := <-work.batchEnd:
			t.Fatalf("batch for %s ended at once: %v", ownerID, err)
		default:
		}
		_, _, running := services.ExecBatches.BatchProgress(ownerID, "batch-"+ownerID)
		return running
	})
	_, err = services.Runbook.Start(work.ctx, ownerID, runbook.StartRequest{RunID: "run-" + ownerID, RunbookID: "book", RunbookName: "r", Steps: []runbook.Step{{ID: "s", Name: "s", Command: "sleep 60"}}, SessionIDs: []string{connected.ID}})
	must("runbook", err)
	_, err = services.watches.executorFor(work.ctx, ownerID)
	must("AI watches", err)
	_, err = services.voice.service.Start(work.ctx, ownerID, voice.SessionConfig{}, func(context.Context) (voice.Stream, error) { return work.voice, nil })
	must("voice input", err)

	_, err = services.Profiles.Save(work.ctx, profiles.Profile{BaseURL: modelURL, APIKey: "k", Model: "m", ContextWindow: 32768})
	must("model profile", err)
	conversation, err := services.Store.ConvCreate(work.ctx, "job", map[string]any{"scope": tools.Scope{SessionID: connected.ID}})
	must("conversation", err)
	run, err := services.Agent.Start(work.ctx, agent.ChatArgs{Message: "go", Scope: tools.Scope{SessionID: connected.ID}}, agent.StaticStream(&agent.SliceStream{}))
	must("AI run", err)
	work.runID = run.JobID
	<-modelCalls
	work.job, err = services.cron.scheduler.Register(work.ctx, cron.Registration{SessionID: conversation.ID, Prompt: "report", Schedule: cron.AtExpression(time.Now().Add(2 * time.Second)), Timezone: "UTC"})
	must("job", err)
	<-modelCalls
	return work
}

func (w *ownerWork) currentJob(t *testing.T, production *Production) cron.Job {
	t.Helper()
	job, err := production.Services.cron.scheduler.Get(w.ctx, w.job.SessionID, w.job.ID)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func TestStopOwnerEndsEveryKindOfWork(t *testing.T) {
	production := newOwnerStopProduction(t, t.TempDir())
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = production.Shutdown(context.Background()) })
	if err := production.Services.Vault.InitMaster(t.Context(), "test-password"); err != nil {
		t.Fatal(err)
	}
	modelURL, modelCalls := hangingModel(t)
	alice := startOwnerWork(t, production, "alice", modelURL, modelCalls)
	bob := startOwnerWork(t, production, "bob", modelURL, modelCalls)
	services := &production.Services

	setEncrypted(t, services.Store, "alice", "active")
	for range 2 {
		if err := production.StopOwner(t.Context(), "alice"); err != nil {
			t.Fatal(err)
		}
	}

	if infos, err := services.Sessions.ListSessionsFor(alice.ctx); err != nil || len(infos) != 0 {
		t.Errorf("alice's sessions = %+v, %v", infos, err)
	}
	if _, err := services.Sessions.TabFor(alice.ctx, alice.tabID); !errors.Is(err, session.ErrTabNotFound) {
		t.Errorf("alice's terminal = %v", err)
	}
	if specs := services.Forward.ListFor(alice.ctx); len(specs) != 0 {
		t.Errorf("alice's forwards = %+v", specs)
	}
	if conn, err := net.DialTimeout("tcp", alice.forwardAddr, time.Second); err == nil {
		_ = conn.Close()
		t.Error("alice's forward still listens")
	}
	select {
	case <-alice.batchEnd:
	case <-time.After(10 * time.Second):
		t.Error("alice's batch still runs")
	}
	eventually(t, "alice's runbook ends", func() bool {
		state, err := services.Runbook.Get(t.Context(), "alice", "run-alice")
		return err != nil || runbookRunTerminal(state.Status)
	})
	select {
	case <-alice.voice.closed:
	default:
		t.Error("alice's voice input is still open")
	}
	if row, err := services.Store.RunGet(alice.ctx, alice.runID); err != nil || row.Status != store.RunStatusCanceled {
		t.Errorf("alice's AI run = %+v, %v", row, err)
	}
	job := alice.currentJob(t, production)
	if job.Running() || !job.Enabled || job.ConsecutiveFailures != 0 || job.LastError != cron.ErrOwnerStopped.Error() || job.Schedule != alice.job.Schedule || job.ConfigUpdatedAt.UnixMilli() != alice.job.ConfigUpdatedAt.UnixMilli() {
		t.Errorf("alice's job after the stop = %+v", job)
	}

	// Nothing starts again.
	if _, err := services.Sessions.ConnectFor(alice.ctx, session.Asset{ID: "again", Kind: session.KindSSH}); !errors.Is(err, account.ErrE2EEServerClosed) {
		t.Errorf("connect after the stop = %v", err)
	}
	if _, err := services.Agent.Start(alice.ctx, agent.ChatArgs{Message: "go"}, agent.StaticStream(&agent.SliceStream{})); !errors.Is(err, account.ErrE2EEServerClosed) {
		t.Errorf("AI run after the stop = %v", err)
	}
	if _, err := services.watches.executorFor(alice.ctx, "alice"); !errors.Is(err, account.ErrE2EEServerClosed) {
		t.Errorf("AI watches after the stop = %v", err)
	}
	var jobs []cron.Job
	requireStoreTestResponse(t, dispatchWithOwner(production.Dispatcher, "alice", "cron_list", `{"sessionId":"`+alice.job.SessionID+`"}`), &jobs)
	if len(jobs) != 1 || jobs[0].ClosedReason != account.ErrE2EEServerClosed.Error() {
		t.Errorf("the job list does not say why nothing runs: %+v", jobs)
	}

	// The other account keeps everything.
	if _, err := services.Sessions.TabFor(bob.ctx, bob.tabID); err != nil {
		t.Errorf("bob's terminal = %v", err)
	}
	if specs := services.Forward.ListFor(bob.ctx); len(specs) != 1 {
		t.Errorf("bob's forwards = %+v", specs)
	}
	select {
	case err := <-bob.batchEnd:
		t.Errorf("bob's batch ended: %v", err)
	default:
	}
	if state, err := services.Runbook.Get(t.Context(), "bob", "run-bob"); err != nil || runbookRunTerminal(state.Status) {
		t.Errorf("bob's runbook = %+v, %v", state, err)
	}
	select {
	case <-bob.voice.closed:
		t.Error("bob's voice input was closed")
	default:
	}
	if row, err := services.Store.RunGet(bob.ctx, bob.runID); err != nil || row.Status != store.RunStatusRunning {
		t.Errorf("bob's AI run = %+v, %v", row, err)
	}
	if job := bob.currentJob(t, production); !job.Running() {
		t.Errorf("bob's job = %+v", job)
	}
	var bobJobs []cron.Job
	requireStoreTestResponse(t, dispatchWithOwner(production.Dispatcher, "bob", "cron_list", `{"sessionId":"`+bob.job.SessionID+`"}`), &bobJobs)
	if len(bobJobs) != 1 || bobJobs[0].ClosedReason != "" {
		t.Errorf("bob's job list = %+v", bobJobs)
	}
}

func TestStartupLeavesAnEncryptedAccountAlone(t *testing.T) {
	dataDir := t.TempDir()
	first := newOwnerStopProduction(t, dataDir)
	database := first.Services.Store
	seeded := map[string]cron.Job{}
	runs := map[string]string{}
	seed := func(owner string) {
		ctx := ipc.WithUserID(t.Context(), owner)
		conversation, err := database.ConvCreate(ctx, "job", map[string]any{"scope": tools.Scope{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := database.RunInsert(ctx, store.RunRow{ID: "run-" + owner, ConversationID: conversation.ID, Status: store.RunStatusRunning, Source: "chat"}); err != nil {
			t.Fatal(err)
		}
		runs[owner] = "run-" + owner
		job, err := first.Services.cron.scheduler.Register(ctx, cron.Registration{SessionID: conversation.ID, Prompt: "p", Schedule: cron.AtExpression(time.Now().Add(1100 * time.Millisecond)), Timezone: "UTC"})
		if err != nil {
			t.Fatal(err)
		}
		// Read back, so both sides of the later comparison come from the database.
		if seeded[owner], err = first.Services.cron.scheduler.Get(ctx, conversation.ID, job.ID); err != nil {
			t.Fatal(err)
		}
	}
	seed("alice")
	seed("bob")
	setEncrypted(t, database, "alice", "disabling")
	if err := first.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	second := newOwnerStopProduction(t, dataDir)
	if err := second.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Shutdown(context.Background()) })
	get := func(owner string) cron.Job {
		job, err := second.Services.cron.scheduler.Get(ipc.WithUserID(t.Context(), owner), seeded[owner].SessionID, seeded[owner].ID)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	// Bob's job is tried, which proves the scheduler looked at both due jobs.
	eventually(t, "bob's job is tried", func() bool { return !get("bob").LastRunAt.IsZero() })
	if job := get("alice"); !reflect.DeepEqual(job, seeded["alice"]) {
		t.Errorf("alice's job changed:\n got %+v\nwant %+v", job, seeded["alice"])
	}
	status := func(owner string) string {
		row, err := second.Services.Store.RunGet(ipc.WithUserID(t.Context(), owner), runs[owner])
		if err != nil {
			t.Fatal(err)
		}
		return row.Status
	}
	if got := status("alice"); got != store.RunStatusRunning {
		t.Errorf("alice's AI run was settled as %s", got)
	}
	if got := status("bob"); got == store.RunStatusRunning {
		t.Error("bob's AI run was not recovered")
	}
}

// A connection that is being made while the account is stopped must not survive the stop.
func TestConnectionMadeDuringTheStopIsClosed(t *testing.T) {
	closed := false
	dialing := session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
		closed = true
		return local.NewWithConfig(local.Config{Shell: "/bin/sh"}), nil
	})
	connector := gatedConnector{Connector: dialing, gate: func(context.Context, string) error {
		if closed {
			return account.ErrE2EEServerClosed
		}
		return nil
	}}
	asset := session.Asset{ID: "a", Kind: session.KindSSH, Options: map[string]any{"userId": "alice"}}
	if transport, err := connector.Connect(t.Context(), asset, 1); transport != nil || err == nil || !strings.Contains(err.Error(), account.ErrE2EEServerClosed.Message) {
		t.Fatalf("connect = %v, %v", transport, err)
	}
}

package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/coder/websocket"
)

func TestStopAccountClosesOnlyItsSockets(t *testing.T) {
	env := newRevocationEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sockets := env.openSockets(t, ctx)
	markEncrypted(t, env.fixture, env.users["bob"])
	for range 2 {
		if err := env.fixture.server.StopAccount(ctx, env.users["bob"]); err != nil {
			t.Fatal(err)
		}
	}
	for _, socket := range sockets {
		if ownerOf(socket.label) == "bob" {
			select {
			case <-socket.done:
			case <-ctx.Done():
				t.Fatalf("%s %s stayed open", socket.label, socket.kind)
			}
			continue
		}
		select {
		case err := <-socket.done:
			t.Errorf("%s %s of another account closed: %v", socket.label, socket.kind, err)
		default:
		}
	}
	if left := env.fixture.server.sockets.countOwned(env.users["carol"]); left != 2 {
		t.Errorf("carol has %d connections, want 2", left)
	}
}

func TestStopAccountEndsRunningRequests(t *testing.T) {
	started, release := make(chan string, 4), make(chan struct{})
	dispatcher := ipc.NewDispatcher()
	for command, obey := range map[string]bool{"obedient": true, "stubborn": false} {
		if err := dispatcher.RegisterRaw(command, func(ctx context.Context, _ *ipc.Call) (any, error) {
			started <- command
			if obey {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-release:
					return "finished", nil
				}
			}
			<-release
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	stopped := make(chan string, 4)
	fixture := newClosedFixture(t, func(config *Config) {
		config.Dispatcher = dispatcher
		config.AccountStop = func(_ context.Context, ownerID string) error {
			stopped <- ownerID
			return nil
		}
	})
	aliceID, _ := fixture.createKeyedUser(t, "alice")
	fixture.createKeyedUser(t, "bob")
	alice, bob := fixture.loginAs(t, "alice", "desktop"), fixture.loginAs(t, "bob", "desktop")
	run := func(session *accountTestSession, command string) <-chan int {
		done := make(chan int, 1)
		go func() {
			request, err := http.NewRequest(http.MethodPost, fixture.http.URL+"/rpc", strings.NewReader(`{"cmd":"`+command+`","args":{}}`))
			if err != nil {
				done <- 0
				return
			}
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set(csrfHeaderName, session.csrf)
			request.AddCookie(session.cookie)
			response, err := fixture.client.Do(request)
			if err != nil {
				done <- 0
				return
			}
			_ = response.Body.Close()
			done <- response.StatusCode
		}()
		<-started
		return done
	}
	aliceCall, bobCall := run(alice, "obedient"), run(bob, "obedient")
	fixture.setMode(t, aliceID, "active")
	if err := fixture.server.StopAccount(t.Context(), aliceID); err != nil {
		t.Fatal(err)
	}
	<-aliceCall
	if owner := <-stopped; owner != aliceID {
		t.Fatalf("background stop for %q", owner)
	}
	select {
	case status := <-bobCall:
		t.Fatalf("another account's request ended with %d", status)
	default:
	}
	if _, closed := fixture.mcp.snapshot(); len(closed) == 0 {
		t.Error("MCP calls were not ended")
	}

	// A handler that ignores its context is reported instead of being waited for forever.
	fixture.setMode(t, aliceID, string(account.E2EEEnabling))
	stubborn := run(alice, "stubborn")
	fixture.server.stopWait = 100 * time.Millisecond
	fixture.setMode(t, aliceID, "active")
	if err := fixture.server.StopAccount(t.Context(), aliceID); err == nil || !strings.Contains(err.Error(), "1 requests") {
		t.Errorf("stop with a stubborn request = %v", err)
	}
	close(release)
	<-stubborn
	if status := <-bobCall; status != http.StatusOK {
		t.Errorf("another account's request = %d", status)
	}
	if err := fixture.server.StopAccount(t.Context(), aliceID); err != nil {
		t.Errorf("stop with nothing left: %v", err)
	}
}

// A device asks for a stop of its own account in a request: that one is not waited for, another one is.
func TestStopSparesTheRequestThatAsksForIt(t *testing.T) {
	fixture := newClosedFixture(t)
	fixture.server.stopWait = 50 * time.Millisecond
	aliceID, _ := fixture.createKeyedUser(t, "alice")
	calls := &fixture.server.ownerCalls
	begin := func() (*ownerCall, context.Context) {
		call := calls.begin()
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), ownerCallKey{}, call))
		call.cancel = cancel
		calls.bind(call, aliceID)
		return call, ctx
	}
	self, ctx := begin()
	if err := fixture.server.StopAccount(ctx, aliceID); err != nil || ctx.Err() != nil {
		t.Fatalf("stop from its own request = %v, context %v", err, ctx.Err())
	}
	other, otherCtx := begin()
	if err := fixture.server.StopAccount(ctx, aliceID); err == nil || !strings.Contains(err.Error(), "1 requests") {
		t.Fatalf("stop with another request = %v", err)
	}
	if ctx.Err() != nil || otherCtx.Err() == nil {
		t.Fatal("the stop ended the wrong request")
	}
	calls.end(self)
	calls.end(other)
}

// A request that passed the gate just before the switch reads the mode again when it registers after the stop.
func TestRequestAdmittedDuringAStopIsRefused(t *testing.T) {
	fixture := newClosedFixture(t)
	aliceID, _ := fixture.createKeyedUser(t, "alice")
	identity := &account.Identity{UserID: aliceID}
	call := fixture.server.ownerCalls.begin()
	ctx := context.WithValue(t.Context(), ownerCallKey{}, call)
	call.cancel = func() {}
	fixture.setMode(t, aliceID, "active")
	if err := fixture.server.StopAccount(t.Context(), aliceID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.server.bindOwnerCall(ctx, identity); err != account.ErrE2EEServerClosed {
		t.Fatalf("a request from before the stop = %v, want the refusal", err)
	}
	fixture.server.ownerCalls.end(call)
	if left := fixture.server.ownerCalls.count(aliceID); left != 0 {
		t.Fatalf("%d requests left", left)
	}
}

// The socket tracker does not know whose a remote desktop is, and a long poll is on a route the gate leaves open.
func TestStopAccountEndsRemoteDesktopsAndLongPolls(t *testing.T) {
	fixture := newClosedFixture(t)
	aliceID, _ := fixture.createKeyedUser(t, "alice")
	alice := fixture.loginAs(t, "alice", "browser")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	desktop, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(fixture.http.URL, "http")+"/ws/remotedesktop?ticket=t",
		&websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {alice.cookie.Name + "=" + alice.cookie.Value}, "Origin": {fixture.http.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = desktop.CloseNow() }()
	desktopEnded := make(chan error, 1)
	go func() {
		_, _, err := desktop.Read(ctx)
		desktopEnded <- err
	}()

	ids := fixture.call(t, http.MethodPost, "/sync/v2/ids", syncservice.IDsRequest{Protocol: syncservice.ProtocolVersion}, alice, alice.csrf, nil)
	head, _ := ids.body["head"].(string)
	if head == "" {
		t.Fatalf("ids = %d %v", ids.status, ids.body)
	}
	polled := make(chan accountCall, 1)
	go func() {
		polled <- fixture.call(t, http.MethodPost, "/sync/v2/wait", syncservice.WaitRequest{Protocol: syncservice.ProtocolVersion, KnownHead: head}, alice, alice.csrf, nil)
	}()
	select {
	case call := <-polled:
		t.Fatalf("the long poll did not wait: %d %v", call.status, call.body)
	case <-time.After(300 * time.Millisecond):
	}

	fixture.setMode(t, aliceID, "active")
	started := time.Now()
	if err := fixture.server.StopAccount(ctx, aliceID); err != nil {
		t.Fatal(err)
	}
	select {
	case call := <-polled:
		if call.status != http.StatusForbidden {
			t.Errorf("long poll = %d %v", call.status, call.body)
		}
	case <-ctx.Done():
		t.Fatal("the long poll kept waiting")
	}
	select {
	case <-desktopEnded:
	case <-ctx.Done():
	}
	if ctx.Err() != nil || time.Since(started) > 10*time.Second {
		t.Fatalf("the remote desktop ended after %s", time.Since(started))
	}
}

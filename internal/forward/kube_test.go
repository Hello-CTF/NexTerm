package forward

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// fakeKube resolves every target to the next pod of pods (an empty name: no pod left) and dials by the pod name:
// "echo-*" reaches the echo server, "gone" fails to dial, "refused" reports a refused connection on the stream and
// "broken" breaks it. A production cluster asks for the confirmation "confirmed".
type fakeKube struct {
	echo       string
	production bool

	mu       sync.Mutex
	pods     []string
	resolved int
	audits   []string
	silent   []*silentConn
	guarded  int
}

func (k *fakeKube) GuardKubeForward(_ context.Context, _ KubeTarget, confirmation json.RawMessage) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.guarded++
	if k.production && string(confirmation) != `"confirmed"` {
		return ipc.NewError(ipc.CodeNeedsConfirm, "type the environment name")
	}
	return nil
}

// silentConn is a pod side that never answers and has no half-close, like the WebSocket stream: its Read waits
// until it is closed.
type silentConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *silentConn) Read([]byte) (int, error)       { <-c.closed; return 0, io.EOF }
func (c *silentConn) Write(data []byte) (int, error) { return len(data), nil }
func (c *silentConn) Close() error                   { c.once.Do(func() { close(c.closed) }); return nil }

func (k *fakeKube) ResolveKubeForward(_ context.Context, target KubeTarget) (KubeEndpoint, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if target.Name == "missing" {
		return KubeEndpoint{}, ipc.NewError(ipc.CodeNotFound, "not found")
	}
	pod := k.pods[min(k.resolved, len(k.pods)-1)]
	k.resolved++
	if pod == "" {
		return KubeEndpoint{}, ipc.NewError(ipc.CodeNotFound, "The service web has no ready pod")
	}
	return KubeEndpoint{Pod: pod, Port: target.Port + 1}, nil
}

type refusedError struct{}

func (refusedError) Error() string            { return "error forwarding port: connection refused" }
func (refusedError) PortForwardFailure() bool { return true }

// endedConn is a pod side that ends at once with a stream error.
type endedConn struct {
	net.Conn
	err error
}

func (c endedConn) StreamError() error { return c.err }

func (k *fakeKube) DialKubeForward(ctx context.Context, _ KubeTarget, endpoint KubeEndpoint) (net.Conn, error) {
	switch {
	case strings.HasPrefix(endpoint.Pod, "echo"):
		return (&net.Dialer{}).DialContext(ctx, "tcp", k.echo)
	case endpoint.Pod == "silent":
		conn := &silentConn{closed: make(chan struct{})}
		k.mu.Lock()
		k.silent = append(k.silent, conn)
		k.mu.Unlock()
		return conn, nil
	case endpoint.Pod == "refused", endpoint.Pod == "broken":
		local, remote := net.Pipe()
		_ = remote.Close()
		var err error = refusedError{}
		if endpoint.Pod == "broken" {
			err = errors.New("stream reset by the API server")
		}
		return endedConn{Conn: local, err: err}, nil
	}
	return nil, ipc.NewError(ipc.CodeNotFound, "Not found in the cluster: pods \"gone\" not found")
}

func (k *fakeKube) AuditKubeForward(_ context.Context, target KubeTarget, endpoint KubeEndpoint, listen string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.audits = append(k.audits, target.Name+"->"+endpoint.Pod+":"+strconv.Itoa(int(endpoint.Port))+"@"+listen)
}

func (k *fakeKube) auditList() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.audits...)
}

func newKubeService(t *testing.T, kube *fakeKube) *Service {
	t.Helper()
	service := NewService(Config{Kube: kube, Policy: Policy{Desktop: true}, DialTimeout: time.Second, HandshakeTimeout: time.Second})
	t.Cleanup(func() { _ = service.Close() })
	return service
}

var webService = KubeTarget{AssetID: "cluster-1", Namespace: "apps", Kind: KubeTargetService, Name: "web", Port: 8080}

func forwardSpec(t *testing.T, service *Service, id string) Spec {
	t.Helper()
	for _, spec := range service.List() {
		if spec.ID == id {
			return spec
		}
	}
	t.Fatalf("forward %s is not listed", id)
	return Spec{}
}

// waitSpec waits for a forward to reach a state; the forward changes state in its connection goroutine.
func waitSpec(t *testing.T, service *Service, id string, done func(Spec) bool) Spec {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		spec := forwardSpec(t, service, id)
		if done(spec) {
			return spec
		}
		if time.Now().After(deadline) {
			t.Fatalf("forward %s stayed %+v", id, spec)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestKubeForwardRelaysAndIsListedWithoutSession(t *testing.T) {
	kube := &fakeKube{echo: startEchoServer(t), pods: []string{"echo-1"}}
	service := newKubeService(t, kube)
	ctx := ipc.WithUserID(context.Background(), "user-1")
	spec, err := service.CreateKube(ctx, CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Kind != KindKube || spec.SessionID != "" || spec.HostID != "cluster-1" || spec.ListenHost != "127.0.0.1" || spec.ListenPort == 0 {
		t.Fatalf("spec = %+v", spec)
	}
	if spec.Kube == nil || spec.Kube.Endpoint != (KubeEndpoint{Pod: "echo-1", Port: 8081}) || *spec.TargetHost != "service/web" || *spec.TargetPort != 8080 {
		t.Fatalf("kube spec = %+v", spec.Kube)
	}
	assertEcho(t, dialForward(t, spec), "hello through the pod")
	if listed := service.ListFor(ctx); len(listed) != 1 || listed[0].ID != spec.ID {
		t.Fatalf("owner list = %+v", listed)
	}
	if listed := service.ListFor(ipc.WithUserID(context.Background(), "user-2")); len(listed) != 0 {
		t.Fatalf("another owner sees %+v", listed)
	}
	if audits := kube.auditList(); len(audits) != 1 || audits[0] != "web->echo-1:8081@127.0.0.1:"+strconv.Itoa(int(spec.ListenPort)) {
		t.Fatalf("audits = %v", audits)
	}
	// Terminal session sweeps never touch a kube forward.
	service.FailSession("", "gone")
	service.CloseSession("")
	if service.InUse("") || forwardSpec(t, service, spec.ID).Status != StatusActive {
		t.Fatal("a session sweep changed the kube forward")
	}
	if err := service.RemoveFor(ctx, spec.ID); err != nil {
		t.Fatal(err)
	}
	if len(service.List()) != 0 {
		t.Fatal("the removed forward is still listed")
	}
}

// A connection whose pod is gone moves to the pod the service resolves to now; the forward keeps listening.
func TestKubeForwardMovesToAReadyPodWhenTheDialFails(t *testing.T) {
	kube := &fakeKube{echo: startEchoServer(t), pods: []string{"gone", "echo-2"}}
	service := newKubeService(t, kube)
	spec, err := service.CreateKube(context.Background(), CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	assertEcho(t, dialForward(t, spec), "through the next pod")
	moved := forwardSpec(t, service, spec.ID)
	if moved.Status != StatusActive || moved.Kube.Endpoint.Pod != "echo-2" || moved.Error != "" {
		t.Fatalf("moved forward = %+v", moved)
	}
	if audits := kube.auditList(); len(audits) != 2 || !strings.Contains(audits[1], "echo-2") {
		t.Fatalf("audits = %v", audits)
	}
}

// A dial that fails while the target still resolves to the same pod ends only that connection.
func TestKubeForwardKeepsListeningAfterAFailedDial(t *testing.T) {
	kube := &fakeKube{pods: []string{"gone"}}
	service := newKubeService(t, kube)
	spec, err := service.CreateKube(context.Background(), CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	conn := dialForward(t, spec)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Read(make([]byte, 1))
	_ = conn.Close()
	failed := waitSpec(t, service, spec.ID, func(spec Spec) bool { return spec.Error != "" })
	if failed.Status != StatusActive || !strings.Contains(failed.Error, "A connection failed") || !strings.Contains(failed.Error, "gone") {
		t.Fatalf("after a failed dial = %+v", failed)
	}
	probe := dialForward(t, spec)
	_ = probe.Close()
}

func TestKubeForwardStopsWhenThePodIsGoneAndRetryResolvesAgain(t *testing.T) {
	kube := &fakeKube{echo: startEchoServer(t), pods: []string{"gone", "", "echo-2"}}
	service := newKubeService(t, kube)
	ctx := context.Background()
	spec, err := service.CreateKube(ctx, CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	conn := dialForward(t, spec)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !isReset(err) {
		t.Fatalf("read from a failed forward = %v", err)
	}
	failed := waitSpec(t, service, spec.ID, func(spec Spec) bool { return spec.Status == StatusFailed })
	if !strings.Contains(failed.Error, "no ready pod") {
		t.Fatalf("failed forward error = %q", failed.Error)
	}
	// The listener stopped with the forward; nothing retries on its own.
	if probe, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(spec.ListenPort))), time.Second); err == nil {
		_ = probe.Close()
		t.Fatal("the failed forward still listens")
	}
	retried, err := service.RetryFor(ctx, spec.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if retried.Status != StatusActive || retried.ListenPort != spec.ListenPort || retried.Kube.Endpoint.Pod != "echo-2" || retried.Error != "" {
		t.Fatalf("retried = %+v", retried)
	}
	assertEcho(t, dialForward(t, retried), "after restart")
	if audits := kube.auditList(); len(audits) != 2 {
		t.Fatalf("audits = %v", audits)
	}
}

func isReset(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

func TestKubeForwardStreamErrors(t *testing.T) {
	kube := &fakeKube{pods: []string{"refused"}}
	service := newKubeService(t, kube)
	spec, err := service.CreateKube(context.Background(), CreateKubeArgs{Target: webService, ListenHost: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	conn := dialForward(t, spec)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Read(make([]byte, 1))
	_ = conn.Close()
	refused := waitSpec(t, service, spec.ID, func(spec Spec) bool { return spec.Error != "" })
	if refused.Status != StatusActive || !strings.Contains(refused.Error, "connection refused") {
		t.Fatalf("a refused connection changed the forward: %+v", refused)
	}

	// A broken stream ends its connection only; the next connection resolves the target again.
	broken := &fakeKube{echo: startEchoServer(t), pods: []string{"broken", "echo-3"}}
	service = newKubeService(t, broken)
	spec, err = service.CreateKube(context.Background(), CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	conn = dialForward(t, spec)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Read(make([]byte, 1))
	_ = conn.Close()
	reported := waitSpec(t, service, spec.ID, func(spec Spec) bool { return spec.Error != "" })
	if reported.Status != StatusActive || !strings.Contains(reported.Error, "stream reset") {
		t.Fatalf("broken stream = %+v", reported)
	}
	assertEcho(t, dialForward(t, spec), "after a broken stream")
	if moved := forwardSpec(t, service, spec.ID); moved.Kube.Endpoint.Pod != "echo-3" {
		t.Fatalf("after a broken stream the forward reaches %+v", moved.Kube.Endpoint)
	}
}

// A forward to a production cluster asks for the confirmation on start and on every restart; a challenge leaves
// the forward as it was.
func TestKubeForwardToProductionNeedsConfirmation(t *testing.T) {
	kube := &fakeKube{echo: startEchoServer(t), pods: []string{"echo-1"}, production: true}
	service := newKubeService(t, kube)
	ctx := context.Background()
	var ipcErr *ipc.Error
	if _, err := service.CreateKube(ctx, CreateKubeArgs{Target: webService}); !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		t.Fatalf("unconfirmed start err = %v", err)
	}
	if len(service.List()) != 0 || len(kube.auditList()) != 0 {
		t.Fatal("an unconfirmed forward started")
	}
	spec, err := service.CreateKube(ctx, CreateKubeArgs{Target: webService, Confirmation: json.RawMessage(`"confirmed"`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.RetryFor(ctx, spec.ID, ""); !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		t.Fatalf("unconfirmed restart err = %v", err)
	}
	assertEcho(t, dialForward(t, forwardSpec(t, service, spec.ID)), "still running")
	retried, err := service.RetryConfirmed(ctx, spec.ID, "", json.RawMessage(`"confirmed"`))
	if err != nil || retried.Status != StatusActive {
		t.Fatalf("confirmed restart = %+v, %v", retried, err)
	}
}

func TestKubeForwardBindAddressAndValidation(t *testing.T) {
	service := newKubeService(t, &fakeKube{pods: []string{"echo-1"}})
	ctx := context.Background()
	_, err := service.CreateKube(ctx, CreateKubeArgs{Target: webService, ListenHost: "0.0.0.0"})
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNeedsConfirm {
		t.Fatalf("exposed bind err = %v", err)
	}
	if risk, ok := ipcErr.Detail.(ExposureRisk); !ok || risk.Risk != "unauthenticated_exposed_kube_forward" || risk.ListenHost != "0.0.0.0" {
		t.Fatalf("risk = %#v", ipcErr.Detail)
	}
	bad := []CreateKubeArgs{
		{Target: webService, ListenHost: "example.com"},
		{Target: KubeTarget{AssetID: "cluster-1", Namespace: "apps", Kind: "deployment", Name: "web", Port: 80}},
		{Target: KubeTarget{AssetID: "cluster-1", Namespace: "apps", Kind: KubeTargetPod, Name: "web"}},
		{Target: KubeTarget{Namespace: "apps", Kind: KubeTargetPod, Name: "web", Port: 80}},
	}
	for _, args := range bad {
		if _, err := service.CreateKube(ctx, args); !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeBadParam {
			t.Fatalf("CreateKube(%+v) err = %v", args, err)
		}
	}
	missing := webService
	missing.Name = "missing"
	if _, err := service.CreateKube(ctx, CreateKubeArgs{Target: missing}); !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeNotFound {
		t.Fatalf("missing target err = %v", err)
	}
	if len(service.List()) != 0 {
		t.Fatalf("a refused forward is listed: %+v", service.List())
	}
	plain := NewService(Config{Policy: Policy{Desktop: true}})
	defer plain.Close()
	if _, err := plain.CreateKube(ctx, CreateKubeArgs{Target: webService}); !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeUnsupported {
		t.Fatalf("unconfigured err = %v", err)
	}
}

// In server mode a kube forward's port would open on the NexTerm host, where other users and processes reach the
// cluster with the owner's credentials, so it is refused.
func TestKubeForwardIsDesktopOnly(t *testing.T) {
	kube := &fakeKube{pods: []string{"echo-1"}}
	server := NewService(Config{Kube: kube, Policy: Policy{Desktop: false}})
	defer server.Close()
	_, err := server.CreateKube(context.Background(), CreateKubeArgs{Target: webService})
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeUnsupported || !strings.Contains(ipcErr.Message, "desktop app") {
		t.Fatalf("server-mode kube forward err = %v", err)
	}
	if len(server.List()) != 0 || len(kube.auditList()) != 0 || kube.guarded != 0 {
		t.Fatal("a refused kube forward reached the cluster")
	}
}

func TestKubeForwardsEndWithTheirLoginSession(t *testing.T) {
	kube := &fakeKube{echo: startEchoServer(t), pods: []string{"echo-1"}}
	service := newKubeService(t, kube)
	first := ipc.WithAccountSessionID(ipc.WithUserID(context.Background(), "user-1"), "login-1")
	second := ipc.WithAccountSessionID(ipc.WithUserID(context.Background(), "user-1"), "login-2")
	a, err := service.CreateKube(first, CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	b, err := service.CreateKube(second, CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.CloseAccountSession("login-1"); err != nil {
		t.Fatal(err)
	}
	if listed := service.List(); len(listed) != 1 || listed[0].ID != b.ID {
		t.Fatalf("after sign-out = %+v (a = %s)", listed, a.ID)
	}
	service.CloseAccountUser("user-1", "login-2")
	if len(service.List()) != 1 {
		t.Fatal("the kept login session lost its forward")
	}
	service.CloseAccountUser("user-1", "")
	if len(service.List()) != 0 {
		t.Fatal("the user's forwards survived")
	}
	if err := service.CloseAccountSession(""); err != nil {
		t.Fatal(err)
	}
}

func TestKubeForwardClosesThePodSideWhenTheClientLeaves(t *testing.T) {
	kube := &fakeKube{pods: []string{"silent"}}
	service := newKubeService(t, kube)
	spec, err := service.CreateKube(context.Background(), CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	conn := dialForward(t, spec)
	if _, err := conn.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	var pod *silentConn
	deadline := time.Now().Add(5 * time.Second)
	for pod == nil {
		kube.mu.Lock()
		if len(kube.silent) > 0 {
			pod = kube.silent[0]
		}
		kube.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("the forward did not dial the pod")
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = conn.Close()
	select {
	case <-pod.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the pod side stayed open after the client left")
	}
	if spec := forwardSpec(t, service, spec.ID); spec.Status != StatusActive || spec.Error != "" {
		t.Fatalf("a client leaving changed the forward: %+v", spec)
	}
}

func TestKubeForwardCapsConcurrentConnections(t *testing.T) {
	kube := &fakeKube{pods: []string{"silent"}}
	service := newKubeService(t, kube)
	spec, err := service.CreateKube(context.Background(), CreateKubeArgs{Target: webService})
	if err != nil {
		t.Fatal(err)
	}
	for range maxKubeConnections {
		conn := dialForward(t, spec)
		t.Cleanup(func() { _ = conn.Close() })
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		kube.mu.Lock()
		dialed := len(kube.silent)
		kube.mu.Unlock()
		if dialed == maxKubeConnections {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dialed %d pod streams", dialed)
		}
		time.Sleep(5 * time.Millisecond)
	}
	extra := dialForward(t, spec)
	_ = extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil {
		t.Fatal("a connection over the cap was relayed")
	}
	refused := waitSpec(t, service, spec.ID, func(spec Spec) bool { return spec.Error != "" })
	if refused.Status != StatusActive || !strings.Contains(refused.Error, "at most 64") {
		t.Fatalf("over the cap = %+v", refused)
	}
	kube.mu.Lock()
	dialed := len(kube.silent)
	kube.mu.Unlock()
	if dialed != maxKubeConnections {
		t.Fatalf("the refused connection dialed the pod (%d streams)", dialed)
	}
}

package kube

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/forward"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/coder/websocket"
)

// fastKeepalive pings every 20ms for the test. A stream started while patient is true waits 10s for a pong, so a
// loaded machine does not drop it; otherwise it gives up after 100ms.
func fastKeepalive(t *testing.T) {
	t.Helper()
	interval := keepaliveInterval.Swap(int64(20 * time.Millisecond))
	timeout := keepaliveTimeout.Load()
	t.Cleanup(func() {
		keepaliveInterval.Store(interval)
		keepaliveTimeout.Store(timeout)
	})
	patientPings(true)
}

func patientPings(patient bool) {
	if patient {
		keepaliveTimeout.Store(int64(10 * time.Second))
	} else {
		keepaliveTimeout.Store(int64(100 * time.Millisecond))
	}
}

// serveUnanswered sends the port headers and then stops reading, so no ping is answered: a pod side whose
// connection a load balancer dropped without closing it.
func serveUnanswered(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{portForwardProtocol}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	port, _ := strconv.Atoi(r.URL.Query().Get("ports"))
	header := binary.LittleEndian.AppendUint16(nil, uint16(port))
	_ = conn.Write(r.Context(), websocket.MessageBinary, append([]byte{0}, header...))
	_ = conn.Write(r.Context(), websocket.MessageBinary, append([]byte{1}, header...))
	select {
	case <-r.Context().Done():
	case <-time.After(3 * time.Second):
	}
}

// newKeepaliveCluster answers port 83 without reading for its first `unanswered` connections, then echoes.
func newKeepaliveCluster(t *testing.T, unanswered int32) *fakeCluster {
	fake, _ := newPortForwardCluster(t)
	base := fake.extra
	var served atomic.Int32
	fake.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.URL.Path == "/api/v1/namespaces/default/pods/web-1/portforward" && r.URL.Query().Get("ports") == "83" && served.Add(1) <= unanswered {
			serveUnanswered(w, r)
			return true
		}
		return base(w, r, body)
	}
	return fake
}

func TestPortForwardKeepaliveKeepsAnIdleStreamAndDropsAnUnansweredOne(t *testing.T) {
	fastKeepalive(t)
	fake := newKeepaliveCluster(t, 1)
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()

	idle, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	// A relay keeps reading, so pongs are processed while the stream is idle.
	replies := make(chan string, 1)
	go func() {
		reply := make([]byte, len("still here"))
		_, err := io.ReadFull(idle, reply)
		if err != nil {
			replies <- err.Error()
			return
		}
		replies <- string(reply)
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := idle.Write([]byte("still here")); err != nil {
		t.Fatal(err)
	}
	if reply := <-replies; reply != "still here" {
		t.Fatalf("idle stream after pings = %q", reply)
	}
	if streamErr := idle.(interface{ StreamError() error }).StreamError(); streamErr != nil {
		t.Fatalf("an answered ping reports %v", streamErr)
	}

	patientPings(false)
	silent, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 83})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	read := make(chan error, 1)
	go func() {
		_, err := silent.Read(make([]byte, 16))
		read <- err
	}()
	select {
	case err := <-read:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("read on an unanswered stream = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an unanswered stream stayed open")
	}
	if streamErr := silent.(interface{ StreamError() error }).StreamError(); streamErr == nil || !strings.Contains(streamErr.Error(), "stopped answering") {
		t.Fatalf("unanswered stream error = %v", streamErr)
	}
	// The idle stream is untouched by the other one's failure.
	if _, err := idle.Write([]byte("x")); err != nil {
		t.Fatalf("the other stream ended: %v", err)
	}
}

func TestExecKeepaliveKeepsAnIdleSession(t *testing.T) {
	fastKeepalive(t)
	fake := newFakeCluster(t)
	service := NewService(newResolver(fake.asset()))
	sink := newSink()
	ctx := context.Background()
	id, err := service.Exec(ctx, "cluster-1", "default", "web-1", ExecOptions{Container: "app", Command: []string{"/bin/sh"}, TTY: true, Cols: 80, Rows: 24}, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer service.CloseStream(ctx, id)
	time.Sleep(200 * time.Millisecond)
	if err := service.ExecInput(ctx, id, []byte("after idle")); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for !strings.Contains(text.String(), "after idle") {
		event := sink.next(t)
		if event.Type != EventData {
			t.Fatalf("event = %+v", event)
		}
		text.Write(event.Data)
	}
}

func TestGuardPortForwardAsksForTheTarget(t *testing.T) {
	fake := newFakeCluster(t)
	var guarded []Operation
	challenge := ipc.NewError(ipc.CodeNeedsConfirm, "confirm")
	guard := func(_ context.Context, asset Asset, operation Operation, confirmation json.RawMessage) error {
		guarded = append(guarded, operation)
		if string(confirmation) != `"ok"` {
			return challenge
		}
		return nil
	}
	service := NewService(newResolver(fake.asset()), WithGuard(guard))
	target := PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "web", Port: 8080}
	if err := service.GuardPortForward(context.Background(), "cluster-1", target, nil); !errors.Is(err, challenge) {
		t.Fatalf("unconfirmed guard = %v", err)
	}
	if err := service.GuardPortForward(context.Background(), "cluster-1", target, json.RawMessage(`"ok"`)); err != nil {
		t.Fatal(err)
	}
	want := Operation{Kind: OperationPortForward, Resource: servicesRef, Namespace: "default", Name: "web", Port: 8080}
	if len(guarded) != 2 || guarded[0].Kind != want.Kind || guarded[0].Resource != want.Resource || guarded[0].Name != want.Name || guarded[0].Port != want.Port || guarded[0].Pod != "" {
		t.Fatalf("guarded = %+v", guarded)
	}
	if err := NewService(newResolver(fake.asset())).GuardPortForward(context.Background(), "cluster-1", target, nil); err != nil {
		t.Fatalf("no guard = %v", err)
	}
}

// forwardAdapter connects the forward service to this service as the desktop and server do.
type forwardAdapter struct{ service *Service }

func adaptTarget(target forward.KubeTarget) PortForwardTarget {
	return PortForwardTarget{Namespace: target.Namespace, Kind: target.Kind, Name: target.Name, Port: target.Port}
}

func (a forwardAdapter) GuardKubeForward(ctx context.Context, target forward.KubeTarget, confirmation json.RawMessage) error {
	return a.service.GuardPortForward(ctx, target.AssetID, adaptTarget(target), confirmation)
}

func (a forwardAdapter) ResolveKubeForward(ctx context.Context, target forward.KubeTarget) (forward.KubeEndpoint, error) {
	endpoint, err := a.service.ResolvePortForward(ctx, target.AssetID, adaptTarget(target))
	return forward.KubeEndpoint{Pod: endpoint.Pod, Port: endpoint.Port}, err
}

func (a forwardAdapter) DialKubeForward(ctx context.Context, target forward.KubeTarget, endpoint forward.KubeEndpoint) (net.Conn, error) {
	return a.service.DialPortForward(ctx, target.AssetID, target.Namespace, PortForwardEndpoint{Pod: endpoint.Pod, Port: endpoint.Port})
}

func (a forwardAdapter) AuditKubeForward(ctx context.Context, target forward.KubeTarget, endpoint forward.KubeEndpoint, listen string) {
	a.service.AuditPortForward(ctx, target.AssetID, adaptTarget(target), PortForwardEndpoint{Pod: endpoint.Pod, Port: endpoint.Port}, listen)
}

// Through the fake API server: a connection whose pings go unanswered ends alone with its error on the forward,
// and the forward keeps listening for the next connection.
func TestForwardOutlivesAConnectionThatStoppedAnswering(t *testing.T) {
	fastKeepalive(t)
	fake := newKeepaliveCluster(t, 1)
	forwards := forward.NewService(forward.Config{Kube: forwardAdapter{service: NewService(newResolver(fake.asset()))}, Policy: forward.Policy{Desktop: true}, DialTimeout: time.Second, HandshakeTimeout: time.Second})
	t.Cleanup(func() { _ = forwards.Close() })
	spec, err := forwards.CreateKube(context.Background(), forward.CreateKubeArgs{Target: forward.KubeTarget{AssetID: "cluster-1", Namespace: "default", Kind: forward.KubeTargetPod, Name: "web-1", Port: 83}})
	if err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(spec.ListenPort)))
	patientPings(false)
	first, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := first.Read(make([]byte, 1)); err == nil {
		t.Fatal("the unanswered connection carried data")
	}
	_ = first.Close()
	var current forward.Spec
	deadline := time.Now().Add(5 * time.Second)
	for {
		current = forwards.List()[0]
		if current.Error != "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if current.Status != forward.StatusActive || !strings.Contains(current.Error, "stopped answering") {
		t.Fatalf("after an unanswered connection = %+v", current)
	}
	patientPings(true)
	second, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	_ = second.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := second.Write([]byte("next")); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(second, reply); err != nil || string(reply) != "next" {
		t.Fatalf("next connection = %q, %v", reply, err)
	}
}

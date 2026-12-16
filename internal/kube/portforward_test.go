package kube

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/coder/websocket"
)

// servePortForward speaks the kubelet's WebSocket port forward protocol (v4.channel.k8s.io): the port as a
// little-endian uint16 first on the data and the error channel of each port, then the data. Port 80 echoes its
// input; port 81 reports a refused connection on the error channel; port 82 answers and ends the stream.
func servePortForward(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{portForwardProtocol}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := r.Context()
	port, _ := strconv.Atoi(r.URL.Query().Get("ports"))
	header := binary.LittleEndian.AppendUint16(nil, uint16(port))
	_ = conn.Write(ctx, websocket.MessageBinary, append([]byte{0}, header...))
	_ = conn.Write(ctx, websocket.MessageBinary, append([]byte{1}, header...))
	switch port {
	case 81:
		_ = conn.Write(ctx, websocket.MessageBinary, append([]byte{1}, "error forwarding port 81 to pod web-1, uid : dial tcp4 127.0.0.1:81: connect: connection refused"...))
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return
	case 82:
		_ = conn.Write(ctx, websocket.MessageBinary, append([]byte{0}, "done"...))
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return
	}
	for {
		_, frame, err := conn.Read(ctx)
		if err != nil || len(frame) == 0 {
			return
		}
		if frame[0] != 0 {
			continue
		}
		if err := conn.Write(ctx, websocket.MessageBinary, append([]byte{0}, frame[1:]...)); err != nil {
			return
		}
	}
}

func readyPod(name string, ready bool, port map[string]int) map[string]any {
	status := "False"
	if ready {
		status = "True"
	}
	ports := []any{}
	for portName, number := range port {
		ports = append(ports, map[string]any{"name": portName, "containerPort": number})
	}
	return map[string]any{
		"metadata": map[string]any{"name": name},
		"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "ports": ports}}},
		"status":   map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": status}}},
	}
}

func newPortForwardCluster(t *testing.T) (*fakeCluster, *atomic.Value) {
	fake := newFakeCluster(t)
	selectors := &atomic.Value{}
	selectors.Store("")
	fake.extra = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		switch r.URL.Path {
		case "/api/v1/namespaces/default/pods/web-1/portforward":
			servePortForward(w, r)
		case "/api/v1/namespaces/default/pods/web-1":
			writeJSON(w, readyPod("web-1", true, nil))
		case "/api/v1/namespaces/default/pods/stopped":
			writeJSON(w, map[string]any{"status": map[string]any{"phase": "Succeeded"}})
		case "/api/v1/namespaces/default/services/web":
			writeJSON(w, map[string]any{"spec": map[string]any{"selector": map[string]any{"tier": "front", "app": "web"}, "ports": []any{
				map[string]any{"port": 8080, "targetPort": "http"},
				map[string]any{"port": 9090, "targetPort": 9091},
				map[string]any{"port": 7070},
			}}})
		case "/api/v1/namespaces/default/services/headless":
			writeJSON(w, map[string]any{"spec": map[string]any{"ports": []any{map[string]any{"port": 80}}}})
		case "/api/v1/namespaces/default/services/idle":
			writeJSON(w, map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "idle"}, "ports": []any{map[string]any{"port": 80}}}})
		case "/api/v1/namespaces/default/pods":
			selector := r.URL.Query().Get("labelSelector")
			selectors.Store(selector)
			if selector == "app=idle" {
				writeJSON(w, map[string]any{"items": []any{readyPod("idle-1", false, nil)}})
				return true
			}
			writeJSON(w, map[string]any{"items": []any{
				readyPod("web-2", true, map[string]int{"http": 8000}),
				readyPod("web-0", false, map[string]int{"http": 8000}),
				readyPod("web-1", true, map[string]int{"http": 8000}),
			}})
		default:
			return false
		}
		return true
	}
	return fake, selectors
}

func TestResolvePortForwardTargets(t *testing.T) {
	fake, selectors := newPortForwardCluster(t)
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	cases := []struct {
		target PortForwardTarget
		want   PortForwardEndpoint
	}{
		{PortForwardTarget{Namespace: "default", Kind: ForwardPod, Name: "web-1", Port: 5432}, PortForwardEndpoint{Pod: "web-1", Port: 5432}},
		// A named target port is the ready pod's container port; the first ready pod by name is used.
		{PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "web", Port: 8080}, PortForwardEndpoint{Pod: "web-1", Port: 8000}},
		{PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "web", Port: 9090}, PortForwardEndpoint{Pod: "web-1", Port: 9091}},
		{PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "web", Port: 7070}, PortForwardEndpoint{Pod: "web-1", Port: 7070}},
	}
	for _, item := range cases {
		got, err := service.ResolvePortForward(ctx, "cluster-1", item.target)
		if err != nil || got != item.want {
			t.Fatalf("ResolvePortForward(%+v) = %+v, %v; want %+v", item.target, got, err, item.want)
		}
	}
	if selector := selectors.Load().(string); selector != "app=web,tier=front" {
		t.Fatalf("label selector = %q", selector)
	}
	failures := []struct {
		target PortForwardTarget
		code   ipc.Code
	}{
		// A pod that is not running is gone for a forward, which then stops instead of dialing it again.
		{PortForwardTarget{Namespace: "default", Kind: ForwardPod, Name: "stopped", Port: 80}, ipc.CodeNotFound},
		{PortForwardTarget{Namespace: "default", Kind: ForwardPod, Name: "missing", Port: 80}, ipc.CodeNotFound},
		{PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "web", Port: 1}, ipc.CodeBadParam},
		{PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "headless", Port: 80}, ipc.CodeBadParam},
		{PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "idle", Port: 80}, ipc.CodeNotFound},
		{PortForwardTarget{Namespace: "default", Kind: "deployment", Name: "web", Port: 80}, ipc.CodeBadParam},
		{PortForwardTarget{Namespace: "default", Kind: ForwardPod, Name: "web-1"}, ipc.CodeBadParam},
	}
	for _, item := range failures {
		if _, err := service.ResolvePortForward(ctx, "cluster-1", item.target); ipcCode(err) != item.code {
			t.Fatalf("ResolvePortForward(%+v) err = %v, want %s", item.target, err, item.code)
		}
	}
}

func TestPortForwardRelaysThroughJumpDialer(t *testing.T) {
	fake, _ := newPortForwardCluster(t)
	asset := fake.asset()
	asset.Options.ViaAssetID = "jump-1"
	var dials atomic.Int32
	factory := func(context.Context, string) (DialContextFunc, error) {
		return func(ctx context.Context, network, address string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}, nil
	}
	service := NewService(newResolver(asset), WithDialerFactory(factory))
	ctx := context.Background()
	conn, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if dials.Load() == 0 {
		t.Fatal("the port forward did not dial through the jump host")
	}
	payload := strings.Repeat("0123456789", 8<<10)
	go func() { _, _ = conn.Write([]byte(payload)) }()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatal("echoed data differs")
	}
	if _, ok := conn.(interface{ CloseWrite() error }); ok {
		t.Fatal("the stream offers a half-close the protocol cannot carry")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read after close = %v", err)
	}
}

func TestPortForwardStreamEnds(t *testing.T) {
	fake, _ := newPortForwardCluster(t)
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()

	refused, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 81})
	if err != nil {
		t.Fatal(err)
	}
	defer refused.Close()
	_, err = refused.Read(make([]byte, 16))
	var forwardErr *PortForwardError
	if !errors.As(err, &forwardErr) || !strings.Contains(forwardErr.Message, "connection refused") || !forwardErr.PortForwardFailure() {
		t.Fatalf("refused read err = %v", err)
	}
	if streamErr := refused.(interface{ StreamError() error }).StreamError(); !errors.As(streamErr, &forwardErr) {
		t.Fatalf("stream error = %v", streamErr)
	}

	done, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 82})
	if err != nil {
		t.Fatal(err)
	}
	defer done.Close()
	data, err := io.ReadAll(done)
	if err != nil || string(data) != "done" {
		t.Fatalf("ended stream = %q, %v", data, err)
	}
	if streamErr := done.(interface{ StreamError() error }).StreamError(); streamErr != nil {
		t.Fatalf("a normal end reports %v", streamErr)
	}

	if _, err := service.DialPortForward(ctx, "cluster-1", "default", PortForwardEndpoint{Pod: "gone", Port: 80}); ipcCode(err) != ipc.CodeNotFound {
		t.Fatalf("dial to a missing pod err = %v", err)
	}
}

func TestPortForwardIsAudited(t *testing.T) {
	fake, _ := newPortForwardCluster(t)
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	service.AuditPortForward(context.Background(), "cluster-1", PortForwardTarget{Namespace: "default", Kind: ForwardService, Name: "web", Port: 8080}, PortForwardEndpoint{Pod: "web-1", Port: 8000}, "127.0.0.1:18080")
	if got := strings.Join(auditor.kinds(), ","); got != OperationPortForward {
		t.Fatalf("audit = %s", got)
	}
	operation := auditor.entries[0].Payload.(map[string]any)["operation"].(Operation)
	if operation.Resource != servicesRef || operation.Pod != "web-1:8000" || operation.Listen != "127.0.0.1:18080" || operation.Port != 8080 {
		t.Fatalf("operation = %+v", operation)
	}
}

func TestAccessChecksPortForward(t *testing.T) {
	fake := newFakeCluster(t)
	fake.denied["create pods/portforward"] = true
	service := NewService(newResolver(fake.asset()))
	access, err := service.Access(context.Background(), "cluster-1", podsResource, "default")
	if err != nil {
		t.Fatal(err)
	}
	if access.PortForward || !access.Exec {
		t.Fatalf("access = %+v", access)
	}
}

// Closing the stream locally while a read waits on a silent pod is a normal end, not a stream failure, so a client
// that leaves does not fail the forward.
func TestPortForwardLocalCloseEndsAPendingReadCleanly(t *testing.T) {
	fake, _ := newPortForwardCluster(t)
	service := NewService(newResolver(fake.asset()))
	conn, err := service.DialPortForward(context.Background(), "cluster-1", "default", PortForwardEndpoint{Pod: "web-1", Port: 80})
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 16))
		read <- err
	}()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-read:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("pending read after close = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pending read outlived the close")
	}
	if streamErr := conn.(interface{ StreamError() error }).StreamError(); streamErr != nil {
		t.Fatalf("a local close reports %v", streamErr)
	}
}

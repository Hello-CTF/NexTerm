package kube

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const fakeToken = "secret-token"

// fakeCluster is an API server that serves the endpoints the client uses.
type fakeCluster struct {
	t      *testing.T
	server *httptest.Server

	mu       sync.Mutex
	requests []string
	bodies   map[string]string
	resizes  []string
	denied   map[string]bool
	// allowedNames grants "verb resource name" to a review of that object even when denied names the kind;
	// nameReviews counts the reviews of single objects.
	allowedNames map[string]bool
	nameReviews  int

	// extra serves a request before the built-in routes when it returns true.
	extra func(w http.ResponseWriter, r *http.Request, body []byte) bool

	// watchEvents are written to a watch, which then stays open until the client leaves.
	watchEvents []string
	watchClosed chan struct{}
}

func newFakeCluster(t *testing.T) *fakeCluster {
	t.Helper()
	fake := &fakeCluster{t: t, bodies: map[string]string{}, denied: map[string]bool{}, allowedNames: map[string]bool{}, watchClosed: make(chan struct{}, 4)}
	fake.server = httptest.NewUnstartedServer(http.HandlerFunc(fake.serve))
	fake.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	fake.server.StartTLS()
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeCluster) caPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw}))
}

func (f *fakeCluster) asset() Asset {
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(f.server.URL, "https://"))
	portNumber, _ := strconv.Atoi(port)
	return Asset{ID: "cluster-1", Name: "test", Kind: AssetKind, Host: host, Port: portNumber, AuthKind: AuthToken, Secret: fakeToken, Options: Options{CAData: f.caPEM(), AIRead: true}, Version: "1"}
}

func (f *fakeCluster) record(r *http.Request, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.requests = append(f.requests, key)
	if body != "" {
		f.bodies[key] = body
	}
}

func (f *fakeCluster) body(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[key]
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func status(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "message": message, "code": code})
}

func podRow(name, uid, phase string) map[string]any {
	return map[string]any{
		"cells":  []any{name, "1/1", phase, 0, "5m"},
		"object": map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": map[string]any{"name": name, "namespace": "default", "uid": uid}},
	}
}

func podTable(rows ...map[string]any) map[string]any {
	return map[string]any{
		"kind": "Table", "apiVersion": "meta.k8s.io/v1", "metadata": map[string]any{"resourceVersion": "100"},
		"columnDefinitions": []any{
			map[string]any{"name": "Name", "type": "string", "format": "name"},
			map[string]any{"name": "Ready", "type": "string"},
			map[string]any{"name": "Status", "type": "string"},
			map[string]any{"name": "Restarts", "type": "integer"},
			map[string]any{"name": "Age", "type": "string"},
		},
		"rows": rows,
	}
}

func (f *fakeCluster) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+fakeToken {
		status(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.record(r, string(body))
	if f.extra != nil && f.extra(w, r, body) {
		return
	}
	path := r.URL.Path
	switch {
	case path == "/version":
		writeJSON(w, map[string]any{"gitVersion": "v1.35.0"})
	case path == "/apis":
		writeJSON(w, map[string]any{"kind": "APIGroupList", "groups": []any{
			map[string]any{"name": "apps", "versions": []any{map[string]any{"groupVersion": "apps/v1", "version": "v1"}}, "preferredVersion": map[string]any{"groupVersion": "apps/v1", "version": "v1"}},
			map[string]any{"name": "example.com", "versions": []any{map[string]any{"groupVersion": "example.com/v1", "version": "v1"}}, "preferredVersion": map[string]any{"groupVersion": "example.com/v1", "version": "v1"}},
			map[string]any{"name": "broken.io", "versions": []any{map[string]any{"groupVersion": "broken.io/v1", "version": "v1"}}, "preferredVersion": map[string]any{"groupVersion": "broken.io/v1", "version": "v1"}},
		}})
	case path == "/api/v1":
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
			map[string]any{"name": "pods", "kind": "Pod", "namespaced": true, "verbs": []string{"get", "list", "watch", "delete"}, "shortNames": []string{"po"}},
			map[string]any{"name": "pods/log", "kind": "Pod", "namespaced": true, "verbs": []string{"get"}},
			map[string]any{"name": "namespaces", "kind": "Namespace", "namespaced": false, "verbs": []string{"get", "list"}},
			map[string]any{"name": "bindings", "kind": "Binding", "namespaced": true, "verbs": []string{"create"}},
		}})
	case path == "/apis/apps/v1":
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "apps/v1", "resources": []any{
			map[string]any{"name": "deployments", "kind": "Deployment", "namespaced": true, "verbs": []string{"get", "list", "watch", "patch", "delete"}},
			map[string]any{"name": "deployments/scale", "kind": "Scale", "group": "autoscaling", "version": "v1", "namespaced": true, "verbs": []string{"get", "patch"}},
		}})
	case path == "/apis/example.com/v1":
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "example.com/v1", "resources": []any{
			map[string]any{"name": "widgets", "kind": "Widget", "namespaced": true, "verbs": []string{"get", "list"}},
		}})
	case path == "/apis/broken.io/v1":
		status(w, http.StatusServiceUnavailable, "the server is currently unable to handle the request")
	case path == "/api/v1/namespaces":
		writeJSON(w, map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": "kube-system"}}, map[string]any{"metadata": map[string]any{"name": "default"}}}})
	case path == "/api/v1/namespaces/default/pods" && r.URL.Query().Get("watch") == "true":
		f.serveWatch(w, r)
	case path == "/api/v1/namespaces/default/pods":
		if !strings.Contains(r.Header.Get("Accept"), "as=Table") {
			status(w, http.StatusNotAcceptable, "table expected")
			return
		}
		writeJSON(w, podTable(podRow("web-1", "uid-1", "Running")))
	case path == "/api/v1/namespaces/default/pods/web-1" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]any{"name": "web-1", "namespace": "default", "uid": "uid-1", "managedFields": []any{map[string]any{"manager": "kubectl"}}},
			"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}, map[string]any{"name": "sidecar"}}, "initContainers": []any{map[string]any{"name": "init"}}}})
	case path == "/api/v1/namespaces/default/pods/web-1" && r.Method == http.MethodDelete:
		writeJSON(w, map[string]any{"kind": "Status", "status": "Success"})
	case path == "/api/v1/namespaces/default/pods/missing":
		status(w, http.StatusNotFound, `pods "missing" not found`)
	case path == "/api/v1/namespaces/default/events":
		writeJSON(w, map[string]any{"items": []any{
			map[string]any{"type": "Normal", "reason": "Pulled", "message": "pulled", "count": 2, "lastTimestamp": "2026-01-01T00:00:00Z", "source": map[string]any{"component": "kubelet"}},
			map[string]any{"type": "Warning", "reason": "BackOff", "message": "back-off", "lastTimestamp": "2026-01-02T00:00:00Z"},
		}})
	case path == "/apis/apps/v1/namespaces/default/deployments/web/scale" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"kind": "Scale", "spec": map[string]any{"replicas": 4}})
	case path == "/apis/apps/v1/namespaces/default/deployments/web/scale" && r.Method == http.MethodPatch,
		path == "/apis/apps/v1/namespaces/default/deployments/web" && r.Method == http.MethodPatch:
		if r.Header.Get("Content-Type") != mergePatch {
			status(w, http.StatusUnsupportedMediaType, "merge patch expected")
			return
		}
		writeJSON(w, map[string]any{"kind": "Deployment"})
	case path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
		var review struct {
			Spec struct {
				ResourceAttributes struct {
					Verb, Resource, Subresource, Name string
				} `json:"resourceAttributes"`
			} `json:"spec"`
		}
		_ = json.Unmarshal(body, &review)
		attributes := review.Spec.ResourceAttributes
		f.mu.Lock()
		denied := f.denied[attributes.Verb+" "+attributes.Resource+"/"+attributes.Subresource]
		if attributes.Name != "" {
			// A review of one object: rules scoped to resource names grant what the kind-level rule denies.
			f.nameReviews++
			denied = denied && !f.allowedNames[attributes.Verb+" "+attributes.Resource+" "+attributes.Name]
		}
		f.mu.Unlock()
		writeJSON(w, map[string]any{"status": map[string]any{"allowed": !denied}})
	case path == "/api/v1/namespaces/default/pods/web-1/log":
		f.serveLogs(w, r)
	case path == "/api/v1/namespaces/default/pods/web-1/exec":
		f.serveExec(w, r)
	default:
		status(w, http.StatusNotFound, "no route "+path)
	}
}

func (f *fakeCluster) serveWatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	flusher := w.(http.Flusher)
	for _, event := range f.watchEvents {
		_, _ = io.WriteString(w, event+"\n")
		flusher.Flush()
	}
	if r.URL.Query().Get("resourceVersion") == "expired" {
		return
	}
	<-r.Context().Done()
	f.watchClosed <- struct{}{}
}

func (f *fakeCluster) serveLogs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	flusher := w.(http.Flusher)
	_, _ = fmt.Fprintf(w, "container=%s tail=%s\n", query.Get("container"), query.Get("tailLines"))
	flusher.Flush()
	if query.Get("follow") != "true" {
		return
	}
	for i := 0; ; i++ {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
		_, _ = fmt.Fprintf(w, "line %d\n", i)
		flusher.Flush()
	}
}

// serveExec speaks the v5 channel protocol: stdin is echoed on stdout, "big" answers with a frame larger than
// the default WebSocket read limit, "exit" ends the command with exit code 3 and "quit" closes without a status.
func (f *fakeCluster) serveExec(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocolV5}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := r.Context()
	send := func(channel byte, data []byte) error {
		return conn.Write(ctx, websocket.MessageBinary, append([]byte{channel}, data...))
	}
	_ = send(channelStdout, []byte("command="+strings.Join(r.URL.Query()["command"], " ")+" container="+r.URL.Query().Get("container")+"\n"))
	for {
		_, frame, err := conn.Read(ctx)
		if err != nil || len(frame) == 0 {
			return
		}
		switch frame[0] {
		case channelResize:
			f.mu.Lock()
			f.resizes = append(f.resizes, string(frame[1:]))
			f.mu.Unlock()
		case channelStdin:
			input := strings.TrimSpace(string(frame[1:]))
			switch input {
			case "quit":
				// Ends the stream without a status frame.
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return
			case "big":
				_ = send(channelStdout, []byte(strings.Repeat("x", 40<<10)))
			case "exit":
				statusJSON, _ := json.Marshal(map[string]any{"status": "Failure", "reason": "NonZeroExitCode", "details": map[string]any{"causes": []any{map[string]any{"reason": "ExitCode", "message": "3"}}}})
				_ = send(channelError, statusJSON)
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return
			default:
				_ = send(channelStdout, frame[1:])
			}
		}
	}
}

// fakeResolver serves one asset.
type fakeResolver struct{ asset atomic.Pointer[Asset] }

func (r *fakeResolver) ResolveKubeAsset(_ context.Context, id string) (Asset, error) {
	asset := r.asset.Load()
	if asset == nil || asset.ID != id {
		return Asset{}, fmt.Errorf("asset %s not found", id)
	}
	return *asset, nil
}

func newResolver(asset Asset) *fakeResolver {
	resolver := &fakeResolver{}
	resolver.asset.Store(&asset)
	return resolver
}

// channelSink collects stream events.
type channelSink struct {
	events chan KubeStreamEvent
	closed chan struct{}
	once   sync.Once
}

func newSink() *channelSink {
	return &channelSink{events: make(chan KubeStreamEvent, 256), closed: make(chan struct{})}
}

func (s *channelSink) Send(ctx context.Context, event KubeStreamEvent) error {
	select {
	case s.events <- event:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *channelSink) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *channelSink) next(t *testing.T) KubeStreamEvent {
	t.Helper()
	select {
	case event := <-s.events:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("no stream event")
		return KubeStreamEvent{}
	}
}

func (s *channelSink) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("stream sink was not closed")
	}
}

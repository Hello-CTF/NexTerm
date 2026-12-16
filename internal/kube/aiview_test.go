package kube

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

const aiFakeToken = "ai-view-token"

// aiCluster is an API server for the read views: discovery with an ambiguous kind, tables, a Secret with
// last-applied data, a pod with status, logs, events and a namespace the credentials may not read.
type aiCluster struct {
	server *httptest.Server
	mu     sync.Mutex
	query  map[string]string
}

func newAICluster(t *testing.T) *aiCluster {
	t.Helper()
	fake := &aiCluster{query: map[string]string{}}
	fake.server = httptest.NewUnstartedServer(http.HandlerFunc(fake.serve))
	fake.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	fake.server.StartTLS()
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *aiCluster) service() *Service {
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(f.server.URL, "https://"))
	number, _ := strconv.Atoi(port)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw}))
	resolver := &fakeAIResolver{asset: Asset{ID: "cluster-ai", Name: "ai", Kind: AssetKind, Host: host, Port: number, AuthKind: AuthToken, Secret: aiFakeToken, Options: Options{CAData: ca, Namespace: "team", AIRead: true}, Version: "1"}}
	return NewService(resolver)
}

type fakeAIResolver struct{ asset Asset }

func (r *fakeAIResolver) ResolveKubeAsset(_ context.Context, id string) (Asset, error) {
	if id != r.asset.ID {
		return Asset{}, ipc.NewError(ipc.CodeNotFound, "asset not found")
	}
	return r.asset, nil
}

func (f *aiCluster) lastQuery(path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.query[path]
}

func aiJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

func aiStatus(w http.ResponseWriter, code int, message string) {
	aiJSON(w, code, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "message": message, "code": code})
}

func aiGroup(name string) map[string]any {
	version := map[string]any{"groupVersion": name + "/v1", "version": "v1"}
	return map[string]any{"name": name, "versions": []any{version}, "preferredVersion": version}
}

func aiResources(group string, resources ...map[string]any) map[string]any {
	return map[string]any{"kind": "APIResourceList", "groupVersion": group, "resources": resources}
}

func aiResource(name, kind string, namespaced bool, shortNames ...string) map[string]any {
	return map[string]any{"name": name, "kind": kind, "namespaced": namespaced, "verbs": []string{"get", "list", "watch"}, "shortNames": shortNames}
}

const secretLastApplied = `{"apiVersion":"v1","data":{"password":"c3VwZXItc2VjcmV0"},"kind":"Secret"}`

func (f *aiCluster) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+aiFakeToken {
		aiStatus(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	f.mu.Lock()
	f.query[r.URL.Path] = r.URL.RawQuery
	f.mu.Unlock()
	path := r.URL.Path
	table := strings.Contains(r.Header.Get("Accept"), "as=Table")
	switch {
	case path == "/version":
		aiJSON(w, http.StatusOK, map[string]any{"gitVersion": "v1.35.0"})
	case path == "/apis":
		aiJSON(w, http.StatusOK, map[string]any{"kind": "APIGroupList", "groups": []any{aiGroup("apps"), aiGroup("events.k8s.io"), aiGroup("example.com"), aiGroup("other.io")}})
	case path == "/api/v1":
		aiJSON(w, http.StatusOK, aiResources("v1",
			aiResource("pods", "Pod", true, "po"), aiResource("secrets", "Secret", true),
			aiResource("events", "Event", true, "ev"), aiResource("nodes", "Node", false, "no")))
	case path == "/apis/apps/v1":
		aiJSON(w, http.StatusOK, aiResources("apps/v1", aiResource("deployments", "Deployment", true, "deploy")))
	case path == "/apis/events.k8s.io/v1":
		aiJSON(w, http.StatusOK, aiResources("events.k8s.io/v1", aiResource("events", "Event", true, "ev")))
	case path == "/apis/example.com/v1":
		aiJSON(w, http.StatusOK, aiResources("example.com/v1", aiResource("widgets", "Widget", true)))
	case path == "/apis/other.io/v1":
		aiJSON(w, http.StatusOK, aiResources("other.io/v1", aiResource("widgets", "Widget", true)))
	case strings.HasPrefix(path, "/api/v1/namespaces/locked/"):
		aiStatus(w, http.StatusForbidden, `pods is forbidden: User "ai" cannot list resource "pods" in the namespace "locked"`)
	case (path == "/api/v1/namespaces/team/pods" || path == "/api/v1/pods") && table:
		rows := []any{}
		for i := range 3 {
			name := "web-" + strconv.Itoa(i)
			rows = append(rows, map[string]any{
				"cells":  []any{name, "1/1", "Running", float64(i), "5m", "10.0.0." + strconv.Itoa(i)},
				"object": map[string]any{"metadata": map[string]any{"name": name, "namespace": "team", "uid": "uid-" + name}},
			})
		}
		aiJSON(w, http.StatusOK, map[string]any{
			"kind": "Table", "apiVersion": "meta.k8s.io/v1", "metadata": map[string]any{"resourceVersion": "7"},
			"columnDefinitions": []any{
				map[string]any{"name": "Name", "type": "string", "format": "name"}, map[string]any{"name": "Ready", "type": "string"},
				map[string]any{"name": "Status", "type": "string"}, map[string]any{"name": "Restarts", "type": "integer"},
				map[string]any{"name": "Age", "type": "string"}, map[string]any{"name": "IP", "type": "string", "priority": 1},
			},
			"rows": rows,
		})
	case path == "/api/v1/namespaces/team/secrets" && table:
		aiJSON(w, http.StatusOK, map[string]any{
			"kind": "Table", "apiVersion": "meta.k8s.io/v1", "metadata": map[string]any{},
			"columnDefinitions": []any{map[string]any{"name": "Name", "type": "string"}, map[string]any{"name": "Type", "type": "string"}, map[string]any{"name": "Data", "type": "integer"}},
			"rows": []any{map[string]any{"cells": []any{"db", "Opaque", float64(1)}, "object": map[string]any{"metadata": map[string]any{
				"name": "db", "namespace": "team", "uid": "uid-db", "annotations": map[string]any{LastAppliedAnnotation: secretLastApplied},
			}}}},
		})
	case path == "/api/v1/namespaces/team/secrets/db":
		aiJSON(w, http.StatusOK, map[string]any{
			"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
			"metadata": map[string]any{
				"name": "db", "namespace": "team", "uid": "uid-db",
				"annotations":   map[string]any{LastAppliedAnnotation: secretLastApplied, "owner": "team-a"},
				"managedFields": []any{map[string]any{"manager": "kubectl"}},
			},
			"data":       map[string]any{"password": "c3VwZXItc2VjcmV0"},
			"stringData": map[string]any{"token": "plain-token-value"},
		})
	case path == "/api/v1/namespaces/team/pods/web-0" && r.Method == http.MethodGet:
		aiJSON(w, http.StatusOK, map[string]any{
			"apiVersion": "v1", "kind": "Pod",
			"metadata": map[string]any{
				"name": "web-0", "namespace": "team", "uid": "uid-web-0", "creationTimestamp": "2026-01-01T00:00:00Z",
				"labels": map[string]any{"app": "web"}, "ownerReferences": []any{map[string]any{"kind": "ReplicaSet", "name": "web-abc"}},
			},
			"spec": map[string]any{"nodeName": "node-1", "containers": []any{map[string]any{"name": "app", "image": "nginx:1.27", "ports": []any{map[string]any{"containerPort": float64(80), "protocol": "TCP"}}}}},
			"status": map[string]any{
				"phase": "Running", "podIP": "10.0.0.5",
				"conditions":        []any{map[string]any{"type": "Ready", "status": "False", "reason": "ContainersNotReady"}},
				"containerStatuses": []any{map[string]any{"name": "app", "ready": false, "restartCount": float64(4), "state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}, "lastState": map[string]any{"terminated": map[string]any{"reason": "Error", "exitCode": float64(137)}}}},
			},
		})
	case path == "/api/v1/namespaces/team/pods/web-0/log":
		if r.URL.Query().Get("container") == "big" {
			_, _ = io.WriteString(w, strings.Repeat("y", aiLogMaxBytes+100))
			return
		}
		_, _ = io.WriteString(w, "line 1\nline 2\n")
	case path == "/api/v1/namespaces/team/events" || path == "/api/v1/events":
		items := []any{
			map[string]any{"type": "Normal", "reason": "Pulled", "message": "pulled image", "count": float64(2), "lastTimestamp": "2026-01-01T00:00:00Z", "metadata": map[string]any{"namespace": "team"}, "involvedObject": map[string]any{"kind": "Pod", "name": "web-0"}},
			map[string]any{"type": "Warning", "reason": "BackOff", "message": "back-off restarting", "lastTimestamp": "2026-01-02T00:00:00Z", "metadata": map[string]any{"namespace": "team"}, "involvedObject": map[string]any{"kind": "Pod", "name": "web-0"}},
		}
		if r.URL.Query().Get("fieldSelector") == "type=Warning" {
			items = items[1:]
		}
		aiJSON(w, http.StatusOK, map[string]any{"items": items})
	default:
		aiStatus(w, http.StatusNotFound, "no route "+path)
	}
}

func TestAIResolveKindByNameShortNameGroupAndAmbiguity(t *testing.T) {
	fake := newAICluster(t)
	service := fake.service()
	_, c, err := service.connect(context.Background(), "cluster-ai")
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]string{"pods": "pods", "Pod": "pods", "po": "pods", "deploy": "deployments", "deployments.apps": "deployments", "EVENTS": "events", "widgets.other.io": "widgets"} {
		resource, err := c.resolveKind(context.Background(), kind)
		if err != nil || resource.Resource != want {
			t.Fatalf("resolveKind(%q) = %+v, %v", kind, resource, err)
		}
	}
	if resource, _ := c.resolveKind(context.Background(), "events"); resource.Group != "" {
		t.Fatalf("the core group must win: %+v", resource)
	}
	_, err = c.resolveKind(context.Background(), "widget")
	if aiCode(err) != ipc.CodeBadParam || !strings.Contains(err.Error(), "widgets.example.com") || !strings.Contains(err.Error(), "widgets.other.io") {
		t.Fatalf("ambiguous kind: %v", err)
	}
	if _, err := c.resolveKind(context.Background(), "gadgets"); aiCode(err) != ipc.CodeNotFound {
		t.Fatalf("unknown kind: %v", err)
	}
	if _, err := c.resolveKind(context.Background(), " "); aiCode(err) != ipc.CodeBadParam {
		t.Fatalf("empty kind: %v", err)
	}
}

func TestAIListPrintsTheTableWithLimitAndNamespaces(t *testing.T) {
	fake := newAICluster(t)
	service := fake.service()
	ctx := context.Background()
	text, err := service.AIList(ctx, "cluster-ai", AIListQuery{Kind: "po", LabelSelector: "app=web", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pods in namespace team", "NAME", "RESTARTS", "web-0", "web-1", "[showing 2 of 3"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "web-2") || strings.Contains(text, "10.0.0.") {
		t.Fatalf("limit or priority columns ignored:\n%s", text)
	}
	if query := fake.lastQuery("/api/v1/namespaces/team/pods"); !strings.Contains(query, "labelSelector=app%3Dweb") {
		t.Fatalf("selector not sent: %s", query)
	}
	text, err = service.AIList(ctx, "cluster-ai", AIListQuery{Kind: "pods", AllNamespaces: true})
	if err != nil || !strings.Contains(text, "NAMESPACE") || !strings.Contains(text, "all namespaces") || !strings.Contains(text, "web-2") {
		t.Fatalf("all namespaces: %v\n%s", err, text)
	}
	if _, err := service.AIList(ctx, "cluster-ai", AIListQuery{Kind: "pods", Limit: AIListMaxLimit + 1}); aiCode(err) != ipc.CodeBadParam {
		t.Fatalf("limit bound: %v", err)
	}
}

func TestAIListOfSecretsShowsNoValues(t *testing.T) {
	fake := newAICluster(t)
	text, err := fake.service().AIList(context.Background(), "cluster-ai", AIListQuery{Kind: "secrets"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "db") || strings.Contains(text, "c3VwZXItc2VjcmV0") || strings.Contains(text, "last-applied") {
		t.Fatalf("secret list leaked:\n%s", text)
	}
}

// A Secret's annotations are dropped: tools such as Helm keep the values in them.
func TestAIGetRedactsSecretDataStringDataAndAnnotations(t *testing.T) {
	fake := newAICluster(t)
	text, err := fake.service().AIGet(context.Background(), "cluster-ai", AIObjectQuery{Kind: "secret", Name: "db"})
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"c3VwZXItc2VjcmV0", "plain-token-value", `"password"`, "managedFields", "annotations", LastAppliedAnnotation} {
		if strings.Contains(text, leaked) {
			t.Fatalf("%q leaked:\n%s", leaked, text)
		}
	}
	for _, want := range []string{"password: <redacted>", "token: <redacted>", "name: db"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func TestAIDescribeSummarizesStatusContainersAndEvents(t *testing.T) {
	fake := newAICluster(t)
	service := fake.service()
	text, err := service.AIDescribe(context.Background(), "cluster-ai", AIObjectQuery{Kind: "pod", Name: "web-0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Kind: Pod (v1)", "Namespace: team", "app=web", "Controlled by: ReplicaSet/web-abc", "Spec nodeName: node-1", "app: image nginx:1.27, ports 80/TCP", "Status phase: Running", "Ready=False (ContainersNotReady)", "restarts=4 state=waiting CrashLoopBackOff last=terminated Error exit 137", "BackOff", "Pulled"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if query := fake.lastQuery("/api/v1/namespaces/team/events"); !strings.Contains(query, "involvedObject.uid%3Duid-web-0") {
		t.Fatalf("events not selected by uid: %s", query)
	}
	secret, err := service.AIDescribe(context.Background(), "cluster-ai", AIObjectQuery{Kind: "secrets", Name: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(secret, "c3VwZXItc2VjcmV0") || strings.Contains(secret, "plain-token-value") || !strings.Contains(secret, "data keys (values not shown): password") {
		t.Fatalf("secret describe:\n%s", secret)
	}
}

func TestAILogsSendsOptionsAndCapsTheSize(t *testing.T) {
	fake := newAICluster(t)
	service := fake.service()
	text, err := service.AILogs(context.Background(), "cluster-ai", AILogQuery{Pod: "web-0", Container: "app", TailLines: 50, SinceSeconds: 600, Previous: true})
	if err != nil || text != "line 1\nline 2\n" {
		t.Fatalf("logs %q %v", text, err)
	}
	query := fake.lastQuery("/api/v1/namespaces/team/pods/web-0/log")
	for _, want := range []string{"container=app", "tailLines=50", "sinceSeconds=600", "previous=true", "limitBytes=" + strconv.Itoa(aiLogMaxBytes)} {
		if !strings.Contains(query, want) {
			t.Fatalf("missing %q in %s", want, query)
		}
	}
	big, err := service.AILogs(context.Background(), "cluster-ai", AILogQuery{Pod: "web-0", Container: "big"})
	if err != nil || len(big) > aiLogMaxBytes+200 || !strings.Contains(big, "cut at 256 KiB") {
		t.Fatalf("cap: len=%d err=%v", len(big), err)
	}
	for _, bad := range []AILogQuery{{Pod: "web-0", TailLines: AILogMaxTail + 1}, {Pod: "web-0", SinceSeconds: -1}, {Pod: " "}} {
		if _, err := service.AILogs(context.Background(), "cluster-ai", bad); aiCode(err) != ipc.CodeBadParam {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
}

func TestAIEventsOfObjectAndNamespace(t *testing.T) {
	fake := newAICluster(t)
	service := fake.service()
	ctx := context.Background()
	text, err := service.AIEvents(ctx, "cluster-ai", AIEventsQuery{Kind: "pod", Name: "web-0"})
	if err != nil || strings.Index(text, "BackOff") > strings.Index(text, "Pulled") || strings.Contains(text, "OBJECT") {
		t.Fatalf("object events %v:\n%s", err, text)
	}
	text, err = service.AIEvents(ctx, "cluster-ai", AIEventsQuery{WarningsOnly: true, Limit: 5})
	if err != nil || !strings.Contains(text, "team/Pod/web-0") || strings.Contains(text, "Pulled") {
		t.Fatalf("warnings %v:\n%s", err, text)
	}
	if query := fake.lastQuery("/api/v1/namespaces/team/events"); !strings.Contains(query, "type%3DWarning") {
		t.Fatalf("warning selector not sent: %s", query)
	}
	text, err = service.AIEvents(ctx, "cluster-ai", AIEventsQuery{AllNamespaces: true, Limit: 1})
	if err != nil || !strings.Contains(text, "all namespaces") || !strings.Contains(text, "newest 1 of 2") {
		t.Fatalf("all namespaces %v:\n%s", err, text)
	}
	if _, err := service.AIEvents(ctx, "cluster-ai", AIEventsQuery{Limit: AIEventsMaxLimit + 1}); aiCode(err) != ipc.CodeBadParam {
		t.Fatalf("limit bound: %v", err)
	}
}

func TestAIReadsReportRBACDenials(t *testing.T) {
	fake := newAICluster(t)
	_, err := fake.service().AIList(context.Background(), "cluster-ai", AIListQuery{Kind: "pods", Namespace: "locked"})
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeForbidden || !strings.Contains(ipcErr.Message, "cannot list resource") {
		t.Fatalf("rbac: %v", err)
	}
}

func TestRedactObjectLeavesOtherKindsData(t *testing.T) {
	object := map[string]any{"kind": "ConfigMap", "data": map[string]any{"mode": "fast"}, "metadata": map[string]any{"annotations": map[string]any{LastAppliedAnnotation: "{}"}}}
	RedactObject(KubeResourceRef{Version: "v1", Resource: "configmaps"}, object)
	if object["data"].(map[string]any)["mode"] != "fast" {
		t.Fatalf("config map data changed: %v", object)
	}
	if object["metadata"].(map[string]any)["annotations"].(map[string]any)[LastAppliedAnnotation] != redactedValue {
		t.Fatalf("last-applied kept: %v", object)
	}
}

func aiCode(err error) ipc.Code {
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) {
		return ipcErr.Code
	}
	return ""
}

// The kube_* reads need the cluster asset's permission, read from the stored asset on every call.
func TestAIReadsNeedTheClusterPermission(t *testing.T) {
	fake := newAICluster(t)
	service := fake.service()
	resolver := service.resolver.(*fakeAIResolver)
	resolver.asset.Options.AIRead = false
	ctx := context.Background()
	reads := map[string]func() error{
		"list": func() error { _, err := service.AIList(ctx, "cluster-ai", AIListQuery{Kind: "pods"}); return err },
		"get": func() error {
			_, err := service.AIGet(ctx, "cluster-ai", AIObjectQuery{Kind: "pods", Name: "web-0"})
			return err
		},
		"describe": func() error {
			_, err := service.AIDescribe(ctx, "cluster-ai", AIObjectQuery{Kind: "pods", Name: "web-0"})
			return err
		},
		"logs":   func() error { _, err := service.AILogs(ctx, "cluster-ai", AILogQuery{Pod: "web-0"}); return err },
		"events": func() error { _, err := service.AIEvents(ctx, "cluster-ai", AIEventsQuery{}); return err },
		"object events": func() error {
			_, err := service.AIEvents(ctx, "cluster-ai", AIEventsQuery{Kind: "pods", Name: "web-0"})
			return err
		},
	}
	for name, read := range reads {
		err := read()
		if ipcCode(err) != ipc.CodeForbidden || !strings.Contains(err.Error(), "Allow the AI assistant to read this cluster") {
			t.Errorf("%s without permission = %v", name, err)
		}
	}
	resolver.asset.Options.AIRead = true
	if _, err := service.AIList(ctx, "cluster-ai", AIListQuery{Kind: "pods"}); err != nil {
		t.Fatalf("list with permission = %v", err)
	}
}

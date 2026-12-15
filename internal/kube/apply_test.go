package kube

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// applyServer serves a deployment "web" and ConfigMap creation for the YAML tests.
type applyServer struct {
	mu sync.Mutex
	// ssa is false for a server without server-side apply.
	ssa bool
	// conflict makes an unforced server-side apply fail with a field manager conflict.
	conflict bool
	queries  []string
	patches  []string
	creates  []string
	// team and crd record that the namespace "team" and the Widget definition were created; lookups counts the
	// discovery of example.com/v1 after it, which the server only serves from the second lookup on.
	team, crd bool
	lookups   int
}

func (a *applyServer) log(kind, query, body string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.queries = append(a.queries, kind+" "+query)
	if kind == "create" {
		a.creates = append(a.creates, body)
	} else {
		a.patches = append(a.patches, body)
	}
}

func (a *applyServer) snapshot() (queries, patches, creates []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.queries...), append([]string(nil), a.patches...), append([]string(nil), a.creates...)
}

func liveDeployment() map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "default", "resourceVersion": "7", "uid": "dep-1", "creationTimestamp": "2026-01-01T00:00:00Z", "labels": map[string]any{"app": "web", "tier": "front"},
			"managedFields": []any{map[string]any{"manager": "kubectl"}}},
		"spec":   map[string]any{"replicas": 2, "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "web:1"}}}}},
		"status": map[string]any{"readyReplicas": 2},
	}
}

func (a *applyServer) serve(w http.ResponseWriter, r *http.Request, body []byte) bool {
	path := r.URL.Path
	switch {
	case path == "/apis/apps/v1/namespaces/default/deployments/web" && r.Method == http.MethodGet:
		writeJSON(w, liveDeployment())
	case path == "/apis/apps/v1/namespaces/default/deployments/web" && r.Method == http.MethodPatch:
		contentType := r.Header.Get("Content-Type")
		a.mu.Lock()
		ssa, conflict := a.ssa, a.conflict
		a.mu.Unlock()
		if contentType == applyPatch && !ssa {
			status(w, http.StatusUnsupportedMediaType, "the body of the request was in an unknown format")
			return true
		}
		if contentType != applyPatch && contentType != mergePatch {
			return false
		}
		a.log(contentType, r.URL.RawQuery, string(body))
		if contentType == applyPatch && conflict && r.URL.Query().Get("force") != "true" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409,
				"message": "Apply failed with 1 conflict: conflict with \"kubectl\": .spec.replicas",
				"details": map[string]any{"causes": []any{map[string]any{"reason": "FieldManagerConflict", "message": "conflict with \"kubectl\"", "field": ".spec.replicas"}}}})
			return true
		}
		stored := liveDeployment()
		var changed map[string]any
		_ = json.Unmarshal(body, &changed)
		if spec, ok := changed["spec"].(map[string]any); ok && spec["replicas"] != nil {
			stored["spec"].(map[string]any)["replicas"] = spec["replicas"]
		}
		writeJSON(w, stored)
	case path == "/api/v1/namespaces/default/configmaps" && r.Method == http.MethodPost,
		path == "/apis/apps/v1/namespaces/default/deployments" && r.Method == http.MethodPost:
		a.log("create", r.URL.RawQuery, string(body))
		var object map[string]any
		_ = json.Unmarshal(body, &object)
		if stringField(object, "metadata", "name") == "bad" {
			status(w, http.StatusUnprocessableEntity, `ConfigMap "bad" is invalid: data: Invalid value`)
			return true
		}
		if stringField(object, "metadata", "name") == "late" && r.URL.Query().Get("dryRun") == "" {
			status(w, http.StatusConflict, `configmaps "late" already exists`)
			return true
		}
		if stringField(object, "metadata", "name") == "" {
			object["metadata"].(map[string]any)["name"] = stringField(object, "metadata", "generateName") + "x1"
		}
		writeJSON(w, object)
	case path == "/api/v1" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
			map[string]any{"name": "pods", "kind": "Pod", "namespaced": true, "verbs": []string{"get", "list"}},
			map[string]any{"name": "configmaps", "kind": "ConfigMap", "namespaced": true, "verbs": []string{"create", "get", "list"}},
			map[string]any{"name": "namespaces", "kind": "Namespace", "namespaced": false, "verbs": []string{"create", "get", "list"}},
		}})
	case path == "/api/v1/namespaces" && r.Method == http.MethodPost:
		a.log("create", r.URL.RawQuery, string(body))
		if r.URL.Query().Get("dryRun") == "" && strings.Contains(string(body), `"name":"team"`) {
			a.mu.Lock()
			a.team = true
			a.mu.Unlock()
		}
		writeJSON(w, map[string]any{"kind": "Namespace"})
	case path == "/api/v1/namespaces/team/configmaps" && r.Method == http.MethodPost,
		path == "/apis/example.com/v1/namespaces/team/widgets" && r.Method == http.MethodPost:
		a.mu.Lock()
		team := a.team
		a.mu.Unlock()
		if !team {
			status(w, http.StatusNotFound, `namespaces "team" not found`)
			return true
		}
		a.log("create", r.URL.RawQuery, string(body))
		var object map[string]any
		_ = json.Unmarshal(body, &object)
		if stringField(object, "metadata", "name") == "bad" {
			status(w, http.StatusUnprocessableEntity, `ConfigMap "bad" is invalid: data: Invalid value`)
			return true
		}
		writeJSON(w, object)
	case path == "/apis/apiextensions.k8s.io/v1" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "apiextensions.k8s.io/v1", "resources": []any{
			map[string]any{"name": "customresourcedefinitions", "kind": "CustomResourceDefinition", "namespaced": false, "verbs": []string{"create", "get", "list"}},
		}})
	case path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions" && r.Method == http.MethodPost:
		a.log("create", r.URL.RawQuery, string(body))
		if r.URL.Query().Get("dryRun") == "" {
			a.mu.Lock()
			a.crd = true
			a.mu.Unlock()
		}
		writeJSON(w, map[string]any{"kind": "CustomResourceDefinition"})
	case path == "/apis/example.com/v1" && r.Method == http.MethodGet:
		a.mu.Lock()
		served := false
		if a.crd {
			a.lookups++
			served = a.lookups > 1
		}
		a.mu.Unlock()
		if !served {
			status(w, http.StatusNotFound, "the server could not find the requested resource")
			return true
		}
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "example.com/v1", "resources": []any{
			map[string]any{"name": "widgets", "kind": "Widget", "namespaced": true, "verbs": []string{"create", "get", "list"}},
		}})
	default:
		return false
	}
	return true
}

func newApplyCluster(t *testing.T, ssa bool) (*fakeCluster, *applyServer) {
	fake := newFakeCluster(t)
	server := &applyServer{ssa: ssa}
	fake.extra = server.serve
	return fake, server
}

const editedWeb = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: default
  resourceVersion: "7"
  labels:
    app: web
spec:
  replicas: 3
  template:
    spec:
      containers:
      - name: app
        image: web:1
status:
  readyReplicas: 9
`

func TestEditYAMLStripsStatusAndManagedFields(t *testing.T) {
	fake, _ := newApplyCluster(t, true)
	service := NewService(newResolver(fake.asset()))
	text, err := service.EditYAML(context.Background(), "cluster-1", deploymentsResource, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "managedFields") || strings.Contains(text, "status:") || !strings.Contains(text, "replicas: 2") {
		t.Fatalf("edit YAML = %s", text)
	}
}

func TestApplyDryRunUsesServerSideApplyAndReportsChangedFields(t *testing.T) {
	fake, server := newApplyCluster(t, true)
	auditor := &recordingAuditor{}
	guarded := 0
	guard := func(context.Context, Asset, Operation, json.RawMessage) error { guarded++; return nil }
	service := NewService(newResolver(fake.asset()), WithGuard(guard), WithAuditor(auditor))
	original, _ := service.EditYAML(context.Background(), "cluster-1", deploymentsResource, "default", "web")
	result, err := service.Apply(context.Background(), "cluster-1", deploymentsResource, "default", "web", original, editedWeb, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.DryRun || result.Method != MethodServerSide || strings.Join(result.Changes, ",") != "~ spec.replicas" {
		t.Fatalf("dry run = %+v", result)
	}
	queries, patches, _ := server.snapshot()
	if len(queries) != 1 || queries[0] != applyPatch+" dryRun=All&fieldManager=nexterm" {
		t.Fatalf("queries = %v", queries)
	}
	if strings.Contains(patches[0], "readyReplicas") || strings.Contains(patches[0], "managedFields") {
		t.Fatalf("apply sent the status: %s", patches[0])
	}
	if guarded != 0 || len(auditor.kinds()) != 0 {
		t.Fatalf("a dry run was guarded (%d) or audited (%v)", guarded, auditor.kinds())
	}
}

func TestApplyConflictNeedsForce(t *testing.T) {
	fake, server := newApplyCluster(t, true)
	server.conflict = true
	auditor := &recordingAuditor{}
	var operations []Operation
	guard := func(_ context.Context, _ Asset, operation Operation, _ json.RawMessage) error {
		operations = append(operations, operation)
		return nil
	}
	service := NewService(newResolver(fake.asset()), WithGuard(guard), WithAuditor(auditor))
	ctx := context.Background()
	// Force before the cluster reported a conflict is refused.
	if _, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", "", editedWeb, false, true, nil); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("force without a conflict = %v", err)
	}
	_, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", "", editedWeb, true, false, nil)
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != "conflict" {
		t.Fatalf("conflict err = %v", err)
	}
	detail, ok := ipcErr.Detail.(KubeConflictDetail)
	if !ok || detail.Kind != ConflictKind || len(detail.Conflicts) != 1 || detail.Conflicts[0].Field != ".spec.replicas" {
		t.Fatalf("conflict detail = %#v", ipcErr.Detail)
	}
	// A conflict is no successful review: the change is not applied without force.
	if _, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", "", editedWeb, false, false, nil); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("apply after a conflicting review = %v", err)
	}
	if _, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", "", editedWeb, false, true, nil); err != nil {
		t.Fatal(err)
	}
	queries, _, _ := server.snapshot()
	if last := queries[len(queries)-1]; last != applyPatch+" fieldManager=nexterm&force=true" {
		t.Fatalf("forced apply query = %s", last)
	}
	if got := strings.Join(auditor.kinds(), ","); got != "kube_apply" {
		t.Fatalf("audit = %s", got)
	}
	want := manifestDigest(deploymentsResource.Group, deploymentsResource.Version, deploymentsResource.Resource, "default", "web", "", editedWeb)
	if len(operations) != 1 || !operations[0].Force || operations[0].Manifest != want {
		t.Fatalf("guarded operations = %+v", operations)
	}
	payload, _ := json.Marshal(auditor.entries[0].Payload)
	if strings.Contains(string(payload), "web:1") {
		t.Fatalf("the audit kept the manifest: %s", payload)
	}
}

// A change is applied only after a dry run of the same original and edited text, within the review window.
func TestApplyNeedsARecentReviewOfTheSameChange(t *testing.T) {
	fake, _ := newApplyCluster(t, true)
	service := NewService(newResolver(fake.asset()))
	now := time.Unix(1_800_000_000, 0)
	service.now = func() time.Time { return now }
	ctx := context.Background()
	original, err := service.EditYAML(ctx, "cluster-1", deploymentsResource, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	apply := func(original string) error {
		_, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", original, editedWeb, false, false, nil)
		return err
	}
	if err := apply(original); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("apply without a review = %v", err)
	}
	if _, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", original, editedWeb, true, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := apply(original + "# other base\n"); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("apply of a change reviewed from another original = %v", err)
	}
	other := ipc.WithUserID(ctx, "someone-else")
	if _, err := service.Apply(other, "cluster-1", deploymentsResource, "default", "web", original, editedWeb, false, false, nil); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("another owner used the review: %v", err)
	}
	now = now.Add(reviewWindow + time.Second)
	if err := apply(original); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("apply after the review expired = %v", err)
	}
	if _, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", original, editedWeb, true, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := apply(original); err != nil {
		t.Fatalf("apply after a fresh review = %v", err)
	}
}

func TestApplyFallsBackToMergePatchWithoutServerSideApply(t *testing.T) {
	fake, server := newApplyCluster(t, false)
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	original, err := service.EditYAML(ctx, "cluster-1", deploymentsResource, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Apply(ctx, "cluster-1", deploymentsResource, "default", "web", original, editedWeb, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Method != MethodMergePatch || strings.Join(result.Changes, ",") != "~ spec.replicas" {
		t.Fatalf("merge patch dry run = %+v", result)
	}
	queries, patches, _ := server.snapshot()
	if len(queries) != 1 || queries[0] != mergePatch+" dryRun=All&fieldManager=nexterm" {
		t.Fatalf("queries = %v", queries)
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(patches[0]), &patch); err != nil {
		t.Fatal(err)
	}
	metadata := patch["metadata"].(map[string]any)
	labels := metadata["labels"].(map[string]any)
	if _, removed := labels["tier"]; !removed || labels["tier"] != nil || metadata["resourceVersion"] != "7" {
		t.Fatalf("merge patch does not delete the removed label or lacks the resource version: %s", patches[0])
	}
	if patch["spec"].(map[string]any)["replicas"] != float64(3) || patch["status"] != nil {
		t.Fatalf("merge patch = %s", patches[0])
	}
	if _, touched := metadata["creationTimestamp"]; touched {
		t.Fatalf("merge patch clears the creation time: %s", patches[0])
	}
	if _, hasStatus := patch["status"]; hasStatus {
		t.Fatalf("merge patch touches the status: %s", patches[0])
	}
}

func TestApplyRefusesAnotherObject(t *testing.T) {
	fake, server := newApplyCluster(t, true)
	service := NewService(newResolver(fake.asset()))
	other := strings.Replace(editedWeb, "name: web", "name: api", 1)
	if _, err := service.Apply(context.Background(), "cluster-1", deploymentsResource, "default", "web", "", other, true, false, nil); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("renamed apply err = %v", err)
	}
	if _, err := service.Apply(context.Background(), "cluster-1", deploymentsResource, "default", "web", "", "a: [", true, false, nil); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("broken YAML err = %v", err)
	}
	if queries, _, _ := server.snapshot(); len(queries) != 0 {
		t.Fatalf("a refused apply reached the server: %v", queries)
	}
}

const twoConfigMaps = `apiVersion: v1
kind: ConfigMap
metadata:
  name: one
data:
  a: "1"
---
# a comment-only document is skipped
---
apiVersion: v1
kind: ConfigMap
metadata:
  generateName: gen-
`

func TestCreateFromMultiDocumentYAML(t *testing.T) {
	fake, server := newApplyCluster(t, true)
	auditor := &recordingAuditor{}
	var operation Operation
	guard := func(_ context.Context, _ Asset, op Operation, _ json.RawMessage) error { operation = op; return nil }
	service := NewService(newResolver(fake.asset()), WithGuard(guard), WithAuditor(auditor))
	ctx := context.Background()

	dry, err := service.Create(ctx, "cluster-1", "default", twoConfigMaps, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !dry.DryRun || dry.Failed || len(dry.Items) != 2 || dry.Items[0].Created || dry.Items[1].Namespace != "default" {
		t.Fatalf("dry run = %+v", dry)
	}
	result, err := service.Create(ctx, "cluster-1", "default", twoConfigMaps, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.DryRun || result.Failed || !result.Items[0].Created || result.Items[1].Name != "gen-x1" {
		t.Fatalf("create = %+v", result)
	}
	queries, _, creates := server.snapshot()
	// Two dry runs for the review, two before the create and two creates.
	if len(queries) != 6 || queries[4] != "create fieldManager=nexterm" || queries[0] != "create dryRun=All&fieldManager=nexterm" {
		t.Fatalf("queries = %v", queries)
	}
	if !strings.Contains(creates[5], `"namespace":"default"`) {
		t.Fatalf("created object has no namespace: %s", creates[5])
	}
	if operation.Kind != OperationCreate || len(operation.Objects) != 2 || operation.Objects[0] != "ConfigMap default/one" || operation.Manifest == "" {
		t.Fatalf("guarded operation = %+v", operation)
	}
	if got := strings.Join(auditor.kinds(), ","); got != "kube_create" {
		t.Fatalf("audit = %s", got)
	}
}

func TestCreateDryRunFailureCreatesNothing(t *testing.T) {
	fake, server := newApplyCluster(t, true)
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	text := twoConfigMaps + "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: bad\n---\napiVersion: v1\nkind: Gadget\nmetadata:\n  name: g\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: elsewhere\n  namespace: other\n"
	result, err := service.Create(context.Background(), "cluster-1", "default", text, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Failed || !result.DryRun || len(result.Items) != 5 {
		t.Fatalf("result = %+v", result)
	}
	if result.Items[0].Error != "" || !strings.Contains(result.Items[2].Error, "Invalid value") || !strings.Contains(result.Items[3].Error, "Gadget") || !strings.Contains(result.Items[4].Error, "other") {
		t.Fatalf("item errors = %+v", result.Items)
	}
	for _, query := range func() []string { q, _, _ := server.snapshot(); return q }() {
		if !strings.Contains(query, "dryRun=All") {
			t.Fatalf("an object was created after a failed dry run: %s", query)
		}
	}
	if len(auditor.kinds()) != 0 {
		t.Fatalf("a failed dry run was audited: %v", auditor.kinds())
	}
}

func TestCreateReportsLateFailuresAndCreatesClusterScopedObjects(t *testing.T) {
	fake, _ := newApplyCluster(t, true)
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	text := "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: team\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: late\n"
	result, err := service.Create(context.Background(), "cluster-1", "default", text, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Failed || result.DryRun || !result.Items[0].Created || result.Items[0].Namespace != "" || result.Items[1].Created || !strings.Contains(result.Items[1].Error, "already exists") {
		t.Fatalf("result = %+v", result)
	}
	if entry := auditor.entries[0]; entry.ExitCode == nil || *entry.ExitCode != 1 {
		t.Fatalf("partial failure audit = %+v", entry)
	}
}

func TestCreateRejectsEmptyAndOversizedYAML(t *testing.T) {
	fake, _ := newApplyCluster(t, true)
	service := NewService(newResolver(fake.asset()))
	for _, text := range []string{"", "---\n# nothing\n", strings.Repeat("a", maxManifestBytes+1)} {
		if _, err := service.Create(context.Background(), "cluster-1", "default", text, true, nil); ipcCode(err) != ipc.CodeBadParam {
			t.Fatalf("Create(%.20q) err = %v", text, err)
		}
	}
	list := "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n  metadata:\n    name: a\n- apiVersion: v1\n  kind: ConfigMap\n  metadata:\n    name: b\n"
	result, err := service.Create(context.Background(), "cluster-1", "default", list, true, nil)
	if err != nil || len(result.Items) != 2 {
		t.Fatalf("List create = %+v, %v", result, err)
	}
}

func TestMergeDiff(t *testing.T) {
	from := map[string]any{"a": 1.0, "b": map[string]any{"c": "x", "d": "y"}, "list": []any{1.0}, "gone": "z"}
	to := map[string]any{"a": 1.0, "b": map[string]any{"c": "x2"}, "list": []any{1.0, 2.0}, "new": true}
	patch, _ := json.Marshal(mergeDiff(from, to))
	if string(patch) != `{"b":{"c":"x2","d":null},"gone":null,"list":[1,2],"new":true}` {
		t.Fatalf("merge diff = %s", patch)
	}
	if len(mergeDiff(from, from)) != 0 {
		t.Fatal("an unchanged object has a patch")
	}
}

const teamWithWidget = `apiVersion: v1
kind: Namespace
metadata:
  name: team
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
  namespace: team
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
---
apiVersion: example.com/v1
kind: Widget
metadata:
  name: first
  namespace: team
`

// A YAML that creates a namespace and a custom resource definition validates the documents that need them when
// it creates them, in document order.
func TestCreateInDocumentOrderWithANamespaceAndACRD(t *testing.T) {
	previous := crdServeTimeout
	crdServeTimeout = time.Second
	t.Cleanup(func() { crdServeTimeout = previous })
	fake, server := newApplyCluster(t, true)
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	ctx := context.Background()

	dry, err := service.Create(ctx, "cluster-1", "", teamWithWidget, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dry.Failed || dry.Items[0].Deferred || !dry.Items[1].Deferred || dry.Items[2].Deferred || !dry.Items[3].Deferred || dry.Items[2].Error != "" {
		t.Fatalf("validation = %+v", dry.Items)
	}
	result, err := service.Create(ctx, "cluster-1", "", teamWithWidget, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Failed || result.DryRun {
		t.Fatalf("create = %+v", result)
	}
	for _, item := range result.Items {
		if !item.Created || item.Error != "" {
			t.Fatalf("item = %+v", item)
		}
	}
	queries, _, creates := server.snapshot()
	var order []string
	for index, query := range queries {
		if query == "create fieldManager=nexterm" {
			var object map[string]any
			_ = json.Unmarshal([]byte(creates[index]), &object)
			order = append(order, stringField(object, "kind"))
		}
	}
	if strings.Join(order, ",") != "Namespace,ConfigMap,CustomResourceDefinition,Widget" {
		t.Fatalf("created in order %v", order)
	}
	if entry := auditor.entries[0]; entry.Kind != OperationCreate || *entry.ExitCode != 0 {
		t.Fatalf("audit = %+v", entry)
	}
}

// Creation in document order stops at the first failure and reports which documents were created.
func TestCreateInDocumentOrderStopsAtTheFirstFailure(t *testing.T) {
	fake, server := newApplyCluster(t, true)
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	text := "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: team\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: bad\n  namespace: team\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: after\n  namespace: team\n"
	result, err := service.Create(context.Background(), "cluster-1", "", text, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	items := result.Items
	if !result.Failed || !items[0].Created || items[1].Created || !strings.Contains(items[1].Error, "Invalid value") || items[2].Created || !strings.Contains(items[2].Error, "earlier document failed") {
		t.Fatalf("result = %+v", result)
	}
	_, _, creates := server.snapshot()
	for _, body := range creates {
		if strings.Contains(body, `"after"`) {
			t.Fatalf("a document after the failure reached the server: %s", body)
		}
	}
	if entry := auditor.entries[0]; *entry.ExitCode != 1 {
		t.Fatalf("audit = %+v", entry)
	}
}

// Audit rows keep the HTTP code and the Status reason of a failure, never the API server's message, which can
// echo field values.
func TestAuditRowsKeepNoAPIErrorText(t *testing.T) {
	fake, _ := newApplyCluster(t, true)
	base := fake.extra
	fake.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/deployments/web") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Invalid", "code": 422,
				"message": `Deployment "web" is invalid: password: Invalid value: "hunter2-in-message"`})
			return true
		}
		return base(w, r, body)
	}
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	ctx := context.Background()
	if err := service.Delete(ctx, "cluster-1", deploymentsResource, "default", "web", nil); err == nil {
		t.Fatal("the refused delete succeeded")
	}
	// A late create failure of one document of an unordered YAML.
	if _, err := service.Create(ctx, "cluster-1", "default", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: late\n", false, nil); err != nil {
		t.Fatal(err)
	}
	if len(auditor.entries) != 2 {
		t.Fatalf("audits = %v", auditor.kinds())
	}
	for _, entry := range auditor.entries {
		payload, _ := json.Marshal(entry.Payload)
		if strings.Contains(string(payload), "hunter2") || strings.Contains(string(payload), "already exists") || strings.Contains(string(payload), "is invalid") {
			t.Fatalf("audit kept the API message: %s", payload)
		}
	}
	deleted, _ := json.Marshal(auditor.entries[0].Payload)
	if !strings.Contains(string(deleted), `"error":{"code":422,"reason":"Invalid"}`) {
		t.Fatalf("delete audit = %s", deleted)
	}
	created, _ := json.Marshal(auditor.entries[1].Payload)
	if !strings.Contains(string(created), `"documents":[{"index":0,"kind":"ConfigMap","name":"late","code":409,"reason":"Conflict"}]`) {
		t.Fatalf("create audit = %s", created)
	}
}

// The recorded reviews stay bounded: expired ones go on every lookup, and past the cap the oldest go first.
func TestApplyReviewsStayBounded(t *testing.T) {
	service := NewService(newResolver(Asset{}))
	now := time.Unix(1_800_000_000, 0)
	service.now = func() time.Time { return now }
	review := func(index int) applyReview { return applyReview{owner: "u", asset: "a", digest: strconv.Itoa(index)} }
	for index := range maxReviews + 10 {
		now = now.Add(time.Millisecond)
		service.recordReview(review(index), false)
	}
	if len(service.reviews) != maxReviews {
		t.Fatalf("reviews = %d", len(service.reviews))
	}
	if service.reviewed(review(0), false) || !service.reviewed(review(maxReviews+9), false) || !service.reviewed(review(10), false) {
		t.Fatal("the oldest reviews were not the ones evicted")
	}
	now = now.Add(reviewWindow + time.Second)
	if service.reviewed(review(maxReviews+9), false) || len(service.reviews) != 0 {
		t.Fatalf("a lookup kept %d expired reviews", len(service.reviews))
	}
}

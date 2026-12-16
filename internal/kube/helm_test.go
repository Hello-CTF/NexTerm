package kube

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// helmEncode encodes a release as Helm's storage driver does: JSON, gzip, base64.
func helmEncode(t *testing.T, release map[string]any) string {
	t.Helper()
	data, err := json.Marshal(release)
	if err != nil {
		t.Fatal(err)
	}
	return helmEncodeBytes(t, data)
}

func helmEncodeBytes(t *testing.T, data []byte) string {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(compressed.Bytes())
}

func helmReleaseJSON(name, namespace string, revision int, status, manifest string, config map[string]any) map[string]any {
	return map[string]any{
		"name": name, "namespace": namespace, "version": revision,
		"info": map[string]any{"status": status, "last_deployed": fmt.Sprintf("2026-01-%02dT00:00:00Z", revision), "description": "Upgrade complete", "notes": "Visit https://admin:hunter2@web.example.com"},
		"chart": map[string]any{
			"metadata":  map[string]any{"name": "web", "version": fmt.Sprintf("1.%d.0", revision), "appVersion": "2.0"},
			"values":    map[string]any{"replicas": 1, "image": map[string]any{"repository": "nginx", "tag": "1.0"}, "debug": true},
			"templates": []any{map[string]any{"name": "templates/deploy.yaml", "data": "aGVsbG8="}},
		},
		"config":   config,
		"manifest": manifest,
	}
}

// helmStore serves Helm storage objects, the discovery the uninstall uses and object deletion. Secrets carry the
// release text base64-encoded again, as the Secret API returns data; ConfigMaps carry it as is.
type helmStore struct {
	mu         sync.Mutex
	secrets    map[string]map[string]any // object name -> Secret
	configMaps map[string]map[string]any
	failDelete map[string]bool
	deleted    []string
	// owners overrides the release ("name/namespace", or "" for none) an object's annotations name; every other
	// namespaced object, and each path in clusterObjects, is owned by web in apps.
	owners         map[string]string
	clusterObjects map[string]bool
	// unannotated makes objects without an owner override carry no Helm annotations, as before Helm 3.2.
	unannotated bool
}

var namespacedObjectPath = regexp.MustCompile(`^/apis?/(?:[^/]+/)?v[0-9a-z]+/namespaces/[^/]+/[^/]+/[^/]+$`)

func newHelmStore() *helmStore {
	return &helmStore{secrets: map[string]map[string]any{}, configMaps: map[string]map[string]any{}, failDelete: map[string]bool{}, owners: map[string]string{}, clusterObjects: map[string]bool{}}
}

func (h *helmStore) addSecret(namespace, name string, revision int, status, text string) {
	object := fmt.Sprintf("sh.helm.release.v1.%s.v%d", name, revision)
	h.secrets[object] = map[string]any{
		"metadata": map[string]any{"name": object, "namespace": namespace, "labels": map[string]any{"owner": "helm", "name": name, "version": fmt.Sprint(revision), "status": status}},
		"type":     helmSecretType,
		"data":     map[string]any{"release": base64.StdEncoding.EncodeToString([]byte(text))},
	}
}

func (h *helmStore) addConfigMap(namespace, name string, revision int, status, text string) {
	object := fmt.Sprintf("sh.helm.release.v1.%s.v%d", name, revision)
	h.configMaps[object] = map[string]any{
		"metadata": map[string]any{"name": object, "namespace": namespace, "labels": map[string]any{"owner": "helm", "name": name, "version": fmt.Sprint(revision), "status": status}},
		"data":     map[string]any{"release": text},
	}
}

func selected(object map[string]any, selector string) bool {
	labels := object["metadata"].(map[string]any)["labels"].(map[string]any)
	for _, term := range strings.Split(selector, ",") {
		key, value, _ := strings.Cut(term, "=")
		if labels[key] != value {
			return false
		}
	}
	return true
}

func (h *helmStore) serve(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	path := r.URL.Path
	switch {
	case path == "/apis":
		group := func(name, version string) map[string]any {
			gv := map[string]any{"groupVersion": name + "/" + version, "version": version}
			return map[string]any{"name": name, "versions": []any{gv}, "preferredVersion": gv}
		}
		writeJSON(w, map[string]any{"kind": "APIGroupList", "groups": []any{group("apps", "v1"), group("example.com", "v1"), group("policy", "v1")}})
		return true
	case path == "/apis/policy/v1":
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "policy/v1", "resources": []any{
			map[string]any{"name": "poddisruptionbudgets", "kind": "PodDisruptionBudget", "namespaced": true, "verbs": []string{"get", "list", "delete"}},
		}})
		return true
	case path == "/api/v1":
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
			map[string]any{"name": "pods", "kind": "Pod", "namespaced": true, "verbs": []string{"get", "list", "delete"}},
			map[string]any{"name": "services", "kind": "Service", "namespaced": true, "verbs": []string{"get", "list", "delete"}},
			map[string]any{"name": "configmaps", "kind": "ConfigMap", "namespaced": true, "verbs": []string{"get", "list", "delete"}},
			map[string]any{"name": "secrets", "kind": "Secret", "namespaced": true, "verbs": []string{"get", "list", "delete"}},
			map[string]any{"name": "serviceaccounts", "kind": "ServiceAccount", "namespaced": true, "verbs": []string{"get", "list", "delete"}},
			map[string]any{"name": "namespaces", "kind": "Namespace", "namespaced": false, "verbs": []string{"get", "list"}},
		}})
		return true
	case strings.HasSuffix(path, "/secrets") || strings.HasSuffix(path, "/configmaps"):
		store := h.secrets
		if strings.HasSuffix(path, "/configmaps") {
			store = h.configMaps
		}
		items := []any{}
		for _, name := range sortedKeys(store) {
			object := store[name]
			namespace := object["metadata"].(map[string]any)["namespace"]
			if strings.Contains(path, "/namespaces/") && !strings.Contains(path, "/namespaces/"+fmt.Sprint(namespace)+"/") {
				continue
			}
			if selected(object, r.URL.Query().Get("labelSelector")) {
				items = append(items, object)
			}
		}
		writeJSON(w, map[string]any{"kind": "List", "metadata": map[string]any{}, "items": items})
		return true
	case strings.Contains(path, "/secrets/sh.helm.release.v1.") || strings.Contains(path, "/configmaps/sh.helm.release.v1."):
		store := h.secrets
		if strings.Contains(path, "/configmaps/") {
			store = h.configMaps
		}
		name := path[strings.LastIndex(path, "/")+1:]
		object, ok := store[name]
		if !ok {
			status(w, http.StatusNotFound, "not found")
			return true
		}
		if r.Method == http.MethodDelete && h.failDelete["storage "+name] {
			status(w, http.StatusInternalServerError, "etcd is down")
			return true
		}
		if r.Method == http.MethodDelete {
			delete(store, name)
			h.deleted = append(h.deleted, "storage "+name)
		}
		writeJSON(w, object)
		return true
	case r.Method == http.MethodGet && (namespacedObjectPath.MatchString(path) || h.clusterObjects[path]):
		owner, set := h.owners[path]
		if !set && !h.unannotated {
			owner = "web/apps"
		}
		metadata := map[string]any{"name": path[strings.LastIndex(path, "/")+1:], "uid": "uid-" + path}
		if name, namespace, found := strings.Cut(owner, "/"); found {
			metadata["annotations"] = map[string]any{HelmReleaseNameAnnotation: name, HelmReleaseNamespaceAnnotation: namespace}
		}
		writeJSON(w, map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": metadata})
		return true
	case r.Method == http.MethodDelete:
		if h.failDelete[path] {
			status(w, http.StatusInternalServerError, "etcd is down")
			return true
		}
		h.deleted = append(h.deleted, path)
		writeJSON(w, map[string]any{"kind": "Status", "status": "Success"})
		return true
	}
	return false
}

func (h *helmStore) deletions() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.deleted)
}

func sortedKeys(values map[string]map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

const helmManifest = `---
# Source: web/templates/cm.yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: web-config
data:
  url: postgres://app:s3cret@db:5432/app
---
# Source: web/templates/deploy.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  template:
    spec:
      containers:
        - name: app
          env:
            - name: API_TOKEN
              value: tok-123
            - name: MODE
              value: prod
---
# Source: web/templates/secret.yaml
apiVersion: v1
kind: Secret
metadata:
  name: web-keep
  annotations:
    helm.sh/resource-policy: keep
data:
  password: c2VjcmV0
---
# Source: web/templates/sa.yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: web
---
# Source: web/templates/widget.yaml
apiVersion: example.com/v1
kind: Widget
metadata:
  name: web-widget
---
# Source: web/templates/gone.yaml
apiVersion: gone.io/v1
kind: Gadget
metadata:
  name: web-gadget
---
# Source: web/templates/svc.yaml
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: apps
`

func newHelmFixture(t *testing.T) (*fakeCluster, *helmStore) {
	t.Helper()
	return newHelmFixtureWith(t, helmManifest)
}

func newHelmFixtureWith(t *testing.T, manifest string) (*fakeCluster, *helmStore) {
	t.Helper()
	fake := newFakeCluster(t)
	store := newHelmStore()
	config := map[string]any{"replicas": 3, "debug": nil, "db": map[string]any{"password": "pw-1", "url": "mysql://root:rootpw@db/app"},
		"extraEnv": []any{map[string]any{"name": "SECRET_KEY", "value": "abc"}, map[string]any{"name": "LOG", "value": "info"}},
		"auth":     map[string]any{"enabled": true},
		"tokens":   []any{"tok-a", "tok-b"}, "credentials": map[string]any{"pass": "cred-1", "nested": map[string]any{"user": "u-1"}}}
	for revision := 1; revision <= 10; revision++ {
		status := "superseded"
		if revision == 10 {
			status = "deployed"
		}
		store.addSecret("apps", "web", revision, status, helmEncode(t, helmReleaseJSON("web", "apps", revision, status, manifest, config)))
	}
	store.addConfigMap("tools", "cm-release", 2, "deployed", helmEncode(t, helmReleaseJSON("cm-release", "tools", 2, "deployed", "", nil)))
	fake.extra = store.serve
	return fake, store
}

func TestHelmListsReleasesFromSecretsAndConfigMaps(t *testing.T) {
	fake, _ := newHelmFixture(t)
	service := NewService(newResolver(fake.asset()))
	list, err := service.HelmReleases(context.Background(), "cluster-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Releases) != 2 {
		t.Fatalf("releases = %+v", list.Releases)
	}
	web := list.Releases[0]
	if web.Name != "web" || web.Namespace != "apps" || web.Revision != 10 || web.Status != "deployed" || web.Chart != "web" ||
		web.ChartVersion != "1.10.0" || web.AppVersion != "2.0" || web.Driver != HelmDriverSecret || web.Updated != "2026-01-10T00:00:00Z" {
		t.Fatalf("web = %+v", web)
	}
	if cm := list.Releases[1]; cm.Name != "cm-release" || cm.Revision != 2 || cm.Driver != HelmDriverConfigMap {
		t.Fatalf("configmap release = %+v", cm)
	}
	history, err := service.HelmHistory(context.Background(), "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 10 || history[0].Revision != 10 || history[9].Revision != 1 || history[1].Status != "superseded" {
		t.Fatalf("history = %+v", history)
	}
}

func TestHelmReleaseDetailRedactsValuesManifestAndNotes(t *testing.T) {
	fake, _ := newHelmFixture(t)
	service := NewService(newResolver(fake.asset()))
	detail, err := service.HelmRelease(context.Background(), "cluster-1", "apps", "web", 4)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Revision != 4 || detail.ChartVersion != "1.4.0" {
		t.Fatalf("detail = %+v", detail.HelmRelease)
	}
	everything := detail.Values + detail.ComputedValues + detail.Manifest + detail.Notes
	for _, secret := range []string{"pw-1", "rootpw", "abc", "s3cret", "tok-123", "c2VjcmV0", "hunter2", "tok-a", "tok-b", "cred-1", "u-1"} {
		if strings.Contains(everything, secret) {
			t.Fatalf("%q leaked:\n%s", secret, everything)
		}
	}
	for _, kept := range []string{"mysql://root:<redacted>@db/app", "LOG", "info", "enabled: true", "MODE", "prod", "# Source: web/templates/deploy.yaml", "https://admin:<redacted>@web.example.com"} {
		if !strings.Contains(everything, kept) {
			t.Fatalf("%q missing:\n%s", kept, everything)
		}
	}
	// Computed values merge the user's over the chart defaults; a null removes a default.
	if !strings.Contains(detail.ComputedValues, "replicas: 3") || !strings.Contains(detail.ComputedValues, "repository: nginx") || strings.Contains(detail.ComputedValues, "debug") {
		t.Fatalf("computed values:\n%s", detail.ComputedValues)
	}
	if strings.Contains(detail.Values, "repository") {
		t.Fatalf("user values carry chart defaults:\n%s", detail.Values)
	}
	if _, err := service.HelmRelease(context.Background(), "cluster-1", "apps", "web", 99); ipcCode(err) != ipc.CodeNotFound {
		t.Fatalf("missing revision err = %v", err)
	}
	if _, err := service.HelmRelease(context.Background(), "cluster-1", "apps", "../x", 0); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("bad release name err = %v", err)
	}
}

func TestHelmDecodingRejectsBombsAndDeepNesting(t *testing.T) {
	bomb := helmEncodeBytes(t, make([]byte, helmMaxDecoded+1024))
	if len(bomb) > 1<<20 {
		t.Fatalf("the bomb fixture is %d bytes", len(bomb))
	}
	if _, err := decodeHelmRelease(bomb); !errors.Is(err, errHelmTooLarge) {
		t.Fatalf("bomb err = %v", err)
	}
	deep := []byte(`{"name":"x","config":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`)
	if _, err := decodeHelmRelease(helmEncodeBytes(t, deep)); !errors.Is(err, errHelmTooDeep) {
		t.Fatalf("deep err = %v", err)
	}
	// Brackets inside strings do not count.
	quoted := []byte(`{"name":"x","manifest":"` + strings.Repeat(`[{\"`, 500) + `"}`)
	if record, err := decodeHelmRelease(helmEncodeBytes(t, quoted)); err != nil || record.Name != "x" {
		t.Fatalf("quoted brackets: %+v, %v", record, err)
	}
	plain := base64.StdEncoding.EncodeToString([]byte(`{"name":"old","version":1}`))
	if record, err := decodeHelmRelease(plain); err != nil || record.Name != "old" {
		t.Fatalf("uncompressed release: %+v, %v", record, err)
	}

	fake, store := newHelmFixture(t)
	store.addSecret("apps", "boom", 1, "deployed", bomb)
	service := NewService(newResolver(fake.asset()))
	list, err := service.HelmReleases(context.Background(), "cluster-1", "apps")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Releases) != 2 || list.Releases[0].Name != "boom" || list.Releases[0].Error == "" || list.Releases[1].Error != "" {
		t.Fatalf("releases = %+v", list.Releases)
	}
	if _, err := service.HelmRelease(context.Background(), "cluster-1", "apps", "boom", 0); err == nil {
		t.Fatal("a bomb release was read")
	}
}

func TestHelmUninstallDeletesInHelmOrderAndKeepsAnnotated(t *testing.T) {
	fake, store := newHelmFixture(t)
	auditor := &recordingAuditor{}
	var guarded []Operation
	guard := func(_ context.Context, _ Asset, operation Operation, _ json.RawMessage) error {
		guarded = append(guarded, operation)
		return nil
	}
	service := NewService(newResolver(fake.asset()), WithGuard(guard), WithAuditor(auditor))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, item := range plan.Delete {
		order = append(order, item.Kind+"/"+item.Name)
	}
	want := []string{"Service/web", "Deployment/web", "ConfigMap/web-config", "ServiceAccount/web", "Gadget/web-gadget", "Widget/web-widget"}
	if !slices.Equal(order, want) {
		t.Fatalf("plan order = %v, want %v", order, want)
	}
	if len(plan.Keep) != 1 || plan.Keep[0].Name != "web-keep" || len(plan.Storage) != 10 || len(plan.Denied) != 0 || plan.Revision != 10 {
		t.Fatalf("plan = %+v", plan)
	}
	if len(guarded) != 0 || len(store.deletions()) != 0 {
		t.Fatal("the plan deleted or was guarded")
	}

	result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	deleted := store.deletions()
	wantPaths := []string{
		"/api/v1/namespaces/apps/services/web",
		"/apis/apps/v1/namespaces/apps/deployments/web",
		"/api/v1/namespaces/apps/configmaps/web-config",
		"/api/v1/namespaces/apps/serviceaccounts/web",
		"/apis/example.com/v1/namespaces/apps/widgets/web-widget",
	}
	if len(deleted) != len(wantPaths)+10 || !slices.Equal(deleted[:len(wantPaths)], wantPaths) {
		t.Fatalf("deleted = %v", deleted)
	}
	for _, path := range deleted[len(wantPaths):] {
		if !strings.HasPrefix(path, "storage sh.helm.release.v1.web.v") {
			t.Fatalf("storage deletion = %q", path)
		}
	}
	if slices.ContainsFunc(deleted, func(path string) bool { return strings.Contains(path, "web-keep") }) {
		t.Fatal("a kept resource was deleted")
	}
	if !result.StorageDeleted || len(result.Kept) != 1 || len(result.AlreadyGone) != 1 || len(result.Deleted) != 5 {
		t.Fatalf("result = %+v", result)
	}
	if len(guarded) != 1 || guarded[0].Kind != OperationHelmUninstall || guarded[0].Manifest != plan.Digest || len(guarded[0].Objects) != 0 {
		t.Fatalf("guarded = %+v", guarded)
	}
	if kinds := auditor.kinds(); !slices.Equal(kinds, []string{OperationHelmUninstall}) {
		t.Fatalf("audit = %v", kinds)
	}
	payload, _ := json.Marshal(auditor.entries[0].Payload)
	if strings.Contains(string(payload), "s3cret") || strings.Contains(string(payload), "tok-123") || !strings.Contains(string(payload), plan.Digest) ||
		!strings.Contains(string(payload), `"deleted":5`) || !strings.Contains(string(payload), "ConfigMap apps/web-config") || !strings.Contains(string(payload), "Secret apps/web-keep") {
		t.Fatalf("audit payload = %s", payload)
	}
	if _, err := service.HelmReleases(ctx, "cluster-1", "apps"); err != nil {
		t.Fatal(err)
	}
}

func TestHelmUninstallRefusesDeniedStaleAndUnconfirmed(t *testing.T) {
	ctx := context.Background()
	t.Run("denied", func(t *testing.T) {
		fake, store := newHelmFixture(t)
		fake.denied["delete deployments/"] = true
		service := NewService(newResolver(fake.asset()))
		plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(plan.Denied, []string{"Deployment apps/web"}) {
			t.Fatalf("denied = %v", plan.Denied)
		}
		if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); ipcCode(err) != ipc.CodeForbidden {
			t.Fatalf("err = %v", err)
		}
		if len(store.deletions()) != 0 {
			t.Fatalf("deleted = %v", store.deletions())
		}
	})
	t.Run("stale", func(t *testing.T) {
		fake, store := newHelmFixture(t)
		service := NewService(newResolver(fake.asset()))
		plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
		if err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		store.addSecret("apps", "web", 11, "deployed", helmEncode(t, helmReleaseJSON("web", "apps", 11, "deployed", "", nil)))
		store.mu.Unlock()
		if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); ipcCode(err) != ipc.Code("conflict") {
			t.Fatalf("err = %v", err)
		}
		if len(store.deletions()) != 0 {
			t.Fatal("a stale plan deleted objects")
		}
	})
	t.Run("production", func(t *testing.T) {
		fake, store := newHelmFixture(t)
		guard := func(context.Context, Asset, Operation, json.RawMessage) error {
			return ipc.NewError(ipc.CodeNeedsConfirm, "confirm")
		}
		service := NewService(newResolver(fake.asset()), WithGuard(guard))
		plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); ipcCode(err) != ipc.CodeNeedsConfirm {
			t.Fatalf("err = %v", err)
		}
		if len(store.deletions()) != 0 {
			t.Fatal("an unconfirmed uninstall deleted objects")
		}
	})
	t.Run("failed delete keeps storage", func(t *testing.T) {
		fake, store := newHelmFixture(t)
		store.failDelete["/apis/apps/v1/namespaces/apps/deployments/web"] = true
		service := NewService(newResolver(fake.asset()))
		plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
		if err != nil {
			t.Fatal(err)
		}
		result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.StorageDeleted || len(result.Failed) != 1 || !strings.HasPrefix(result.Failed[0], "Deployment apps/web") {
			t.Fatalf("result = %+v", result)
		}
		if slices.ContainsFunc(store.deletions(), func(path string) bool { return strings.HasPrefix(path, "storage ") }) {
			t.Fatal("storage was deleted after a failure")
		}
	})
}

func TestHelmAIViewsAreGatedAndRedacted(t *testing.T) {
	fake, _ := newHelmFixture(t)
	asset := fake.asset()
	resolver := newResolver(asset)
	service := NewService(resolver)
	ctx := context.Background()
	text, err := service.AIHelmReleases(ctx, "cluster-1", AIHelmReleasesQuery{AllNamespaces: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "web") || !strings.Contains(text, "cm-release") || !strings.Contains(text, "web-1.10.0") {
		t.Fatalf("releases:\n%s", text)
	}
	text, err = service.AIHelmRelease(ctx, "cluster-1", AIHelmReleaseQuery{Namespace: "apps", Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Revision: 10") || !strings.Contains(text, "History") || strings.Contains(text, "pw-1") || strings.Contains(text, "Manifest") {
		t.Fatalf("release:\n%s", text)
	}
	text, err = service.AIHelmRelease(ctx, "cluster-1", AIHelmReleaseQuery{Namespace: "apps", Name: "web", Manifest: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "kind: Deployment") || strings.Contains(text, "tok-123") || strings.Contains(text, "c2VjcmV0") {
		t.Fatalf("manifest:\n%s", text)
	}
	asset.Options.AIRead = false
	resolver.asset.Store(&asset)
	if _, err := service.AIHelmReleases(ctx, "cluster-1", AIHelmReleasesQuery{}); ipcCode(err) != ipc.CodeForbidden {
		t.Fatalf("gate err = %v", err)
	}
	if _, err := service.AIHelmRelease(ctx, "cluster-1", AIHelmReleaseQuery{Namespace: "apps", Name: "web"}); ipcCode(err) != ipc.CodeForbidden {
		t.Fatalf("gate err = %v", err)
	}
}

func TestHelmManifestSplittingKeepsEveryDocument(t *testing.T) {
	manifest := "---\r\n# Source: web/templates/pdb.yaml\r\napiVersion: policy/v1beta1\r\nkind: PodDisruptionBudget\r\nmetadata:\r\n  name: web\r\n" +
		"---\r\napiVersion: v1\r\nkind: List\r\nitems:\r\n  - apiVersion: v1\r\n    kind: Secret\r\n    metadata:\r\n      name: listed\r\n    data:\r\n      token: bGlzdGVk\r\n" +
		"  - apiVersion: v1\r\n    kind: ConfigMap\r\n    metadata:\r\n      name: listed-config\r\n"
	redacted := RedactManifest(manifest)
	if strings.Contains(redacted, "bGlzdGVk") || !strings.Contains(redacted, "name: listed-config") || !strings.Contains(redacted, "# Source: web/templates/pdb.yaml") {
		t.Fatalf("redacted manifest:\n%s", redacted)
	}
	fake, store := newHelmFixtureWith(t, manifest)
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, item := range plan.Delete {
		order = append(order, fmt.Sprintf("%s/%s unserved=%v", item.Kind, item.Name, item.Unserved))
	}
	if !slices.Equal(order, []string{"ConfigMap/listed-config unserved=false", "Secret/listed unserved=false", "PodDisruptionBudget/web unserved=false"}) {
		t.Fatalf("plan = %v", order)
	}
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(store.deletions(), "/apis/policy/v1/namespaces/apps/poddisruptionbudgets/web") {
		t.Fatalf("the PodDisruptionBudget was not deleted through policy/v1: %v", store.deletions())
	}
}

func TestHelmUninstallRefusesKindsItCannotPlace(t *testing.T) {
	ctx := context.Background()
	fake, store := newHelmFixtureWith(t, "---\napiVersion: old.example.com/v1\nkind: Widget\nmetadata:\n  name: w\n")
	service := NewService(newResolver(fake.asset()))
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Denied) != 1 || !strings.Contains(plan.Denied[0], "another API group") {
		t.Fatalf("denied = %v", plan.Denied)
	}
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); ipcCode(err) != ipc.CodeForbidden {
		t.Fatalf("err = %v", err)
	}
	if len(store.deletions()) != 0 {
		t.Fatal("deleted after a refusal")
	}

	fake, _ = newHelmFixtureWith(t, "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  generateName: x-\n")
	if _, err := NewService(newResolver(fake.asset())).HelmUninstallPlan(ctx, "cluster-1", "apps", "web"); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("a nameless object err = %v", err)
	}
}

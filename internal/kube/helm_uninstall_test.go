package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

const helmWideManifest = `---
apiVersion: v1
kind: Namespace
metadata:
  name: team
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: shared
  namespace: other
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: local
`

func TestHelmUninstallConfirmsObjectsBeyondTheNamespace(t *testing.T) {
	fake, store := newHelmFixtureWith(t, helmWideManifest)
	store.clusterObjects["/api/v1/namespaces/team"] = true
	var guarded []Operation
	guard := func(_ context.Context, _ Asset, operation Operation, _ json.RawMessage) error {
		guarded = append(guarded, operation)
		return nil
	}
	service := NewService(newResolver(fake.asset()), WithGuard(guard))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]string{}
	for _, item := range plan.Delete {
		flags[item.label()] = fmt.Sprintf("%s cluster=%v outside=%v", item.APIVersion, item.ClusterScoped, item.OutsideNamespace)
	}
	want := map[string]string{"Namespace team": "v1 cluster=true outside=false", "ConfigMap other/shared": "v1 cluster=false outside=true", "ConfigMap apps/local": "v1 cluster=false outside=false"}
	if !plan.Wide || fmt.Sprint(flags) != fmt.Sprint(want) {
		t.Fatalf("wide = %v, flags = %v", plan.Wide, flags)
	}
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("unconfirmed err = %v", err)
	}
	if len(store.deletions()) != 0 || len(guarded) != 0 {
		t.Fatalf("an unconfirmed wide uninstall went on: %v", store.deletions())
	}
	result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, true, nil)
	if err != nil || len(result.Deleted) != 3 || !result.StorageDeleted {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if len(guarded) != 1 || !slices.Equal(guarded[0].Objects, []string{"v1 ConfigMap other/shared", "v1 Namespace team"}) {
		t.Fatalf("the guard did not see the wide objects: %+v", guarded)
	}
}

func TestHelmUninstallLeavesObjectsOfOtherReleases(t *testing.T) {
	fake, store := newHelmFixtureWith(t, helmWideManifest)
	store.clusterObjects["/api/v1/namespaces/team"] = true
	store.owners["/api/v1/namespaces/team"] = ""
	store.owners["/api/v1/namespaces/other/configmaps/shared"] = "web/other"
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Deleted, []string{"ConfigMap apps/local"}) || !slices.Equal(result.NotOwned, []string{"ConfigMap other/shared", "Namespace team"}) || !result.StorageDeleted {
		t.Fatalf("result = %+v", result)
	}
	for _, path := range store.deletions() {
		if strings.Contains(path, "shared") || strings.HasSuffix(path, "/namespaces/team") {
			t.Fatalf("deleted an object another release owns: %s", path)
		}
	}
}

func TestHelmUninstallDeletesStorageNewestLast(t *testing.T) {
	fake, store := newHelmFixtureWith(t, "")
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for revision := 1; revision <= 10; revision++ {
		want = append(want, fmt.Sprintf("storage sh.helm.release.v1.web.v%d", revision))
	}
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); err != nil {
		t.Fatal(err)
	}
	if got := store.deletions(); !slices.Equal(got, want) {
		t.Fatalf("storage order = %v", got)
	}
}

func TestHelmUninstallReportsAStorageFailureWithWhatWasDeleted(t *testing.T) {
	fake, store := newHelmFixtureWith(t, helmWideManifest)
	store.clusterObjects["/api/v1/namespaces/team"] = true
	store.failDelete["storage sh.helm.release.v1.web.v3"] = true
	auditor := &recordingAuditor{}
	service := NewService(newResolver(fake.asset()), WithAuditor(auditor))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Deleted) != 3 || result.StorageDeleted || len(result.Failed) != 1 || !strings.Contains(result.Failed[0], "sh.helm.release.v1.web.v3") {
		t.Fatalf("result = %+v", result)
	}
	payload, _ := json.Marshal(auditor.entries[0].Payload)
	if !strings.Contains(string(payload), `"failed":1`) || !strings.Contains(string(payload), `"error"`) || strings.Contains(string(payload), "etcd is down") {
		t.Fatalf("audit payload = %s", payload)
	}
}

func TestHelmReleaseNamingAnotherReleaseIsFlaggedAndNotUninstalled(t *testing.T) {
	fake, store := newHelmFixture(t)
	store.addSecret("apps", "web", 11, "deployed", helmEncode(t, helmReleaseJSON("payments", "billing", 11, "deployed", "", nil)))
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	detail, err := service.HelmRelease(ctx, "cluster-1", "apps", "web", 0)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Name != "web" || detail.Namespace != "apps" || detail.Revision != 11 || !detail.Mismatch {
		t.Fatalf("detail = %+v", detail.HelmRelease)
	}
	if _, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web"); ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("plan err = %v", err)
	}
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", "digest", false, nil); ipcCode(err) != ipc.CodeBadParam || len(store.deletions()) != 0 {
		t.Fatalf("uninstall err = %v, deleted %v", err, store.deletions())
	}
}

func TestHelmUninstallNeedsGetToCheckOwners(t *testing.T) {
	fake, store := newHelmFixture(t)
	fake.denied["get configmaps/"] = true
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Denied, []string{"ConfigMap apps/web-config"}) {
		t.Fatalf("denied = %v", plan.Denied)
	}
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); ipcCode(err) != ipc.CodeForbidden || len(store.deletions()) != 0 {
		t.Fatalf("err = %v, deleted %v", err, store.deletions())
	}
}

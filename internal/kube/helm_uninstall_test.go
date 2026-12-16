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

func TestHelmUninstallLeavesObjectsOfOtherReleasesAndKeepsStorage(t *testing.T) {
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
	if len(plan.Foreign) != 1 || plan.Foreign[0].label() != "ConfigMap other/shared" || plan.Foreign[0].OwnedBy != "other/web" || len(plan.Delete) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Deleted, []string{"ConfigMap apps/local", "Namespace team"}) || !slices.Equal(result.NotOwned, []string{"ConfigMap other/shared"}) || result.StorageDeleted {
		t.Fatalf("result = %+v", result)
	}
	for _, path := range store.deletions() {
		if strings.Contains(path, "shared") || strings.HasPrefix(path, "storage ") {
			t.Fatalf("deleted %s although another release owns an object of the manifest", path)
		}
	}
}

func TestHelmUninstallTakesObjectsWithoutAnnotations(t *testing.T) {
	fake, store := newHelmFixture(t)
	store.unannotated = true
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Foreign) != 0 {
		t.Fatalf("foreign = %+v", plan.Foreign)
	}
	result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil)
	if err != nil || len(result.Deleted) != 5 || len(result.NotOwned) != 0 || !result.StorageDeleted {
		t.Fatalf("result = %+v, %v", result, err)
	}
}

// An object another release takes over between the review and the uninstall is left, and the storage kept.
func TestHelmUninstallRechecksOwnersBeforeDeleting(t *testing.T) {
	fake, store := newHelmFixture(t)
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.owners["/api/v1/namespaces/apps/configmaps/web-config"] = "other/apps"
	store.mu.Unlock()
	// The plan's digest covers the owners, so the stale review is refused.
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil); ipcCode(err) != ipc.Code("conflict") {
		t.Fatalf("err = %v", err)
	}
	_, c, err := service.connect(ctx, "cluster-1")
	if err != nil {
		t.Fatal(err)
	}
	result := c.uninstall(ctx, plan)
	if !slices.Equal(result.NotOwned, []string{"ConfigMap apps/web-config"}) || result.StorageDeleted {
		t.Fatalf("result = %+v", result)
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

// RBAC that grants get and delete only on named objects refuses the kind-level review; the uninstall then reviews
// each object by name and goes on when every one is granted.
func TestHelmUninstallChecksNameScopedPermissions(t *testing.T) {
	fake, store := newHelmFixture(t)
	fake.denied["get configmaps/"] = true
	fake.denied["delete configmaps/"] = true
	fake.denied["delete secrets/"] = true
	fake.allowedNames["get configmaps web-config"] = true
	fake.allowedNames["delete configmaps web-config"] = true
	for revision := 1; revision <= 10; revision++ {
		fake.allowedNames[fmt.Sprintf("delete secrets sh.helm.release.v1.web.v%d", revision)] = true
	}
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	plan, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Denied) != 0 {
		t.Fatalf("denied = %v", plan.Denied)
	}
	fake.mu.Lock()
	reviews := fake.nameReviews
	delete(fake.allowedNames, "delete secrets sh.helm.release.v1.web.v3")
	fake.mu.Unlock()
	if reviews != 12 {
		t.Fatalf("name reviews = %d, want 12", reviews)
	}
	denied, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(denied.Denied, []string{"release storage sh.helm.release.v1.web.v3"}) {
		t.Fatalf("denied = %v", denied.Denied)
	}
	fake.mu.Lock()
	fake.allowedNames["delete secrets sh.helm.release.v1.web.v3"] = true
	fake.mu.Unlock()
	result, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", plan.Digest, false, nil)
	if err != nil || !result.StorageDeleted || len(result.Failed) != 0 {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if !slices.Contains(store.deletions(), "storage sh.helm.release.v1.web.v10") {
		t.Fatalf("deletions = %v", store.deletions())
	}
}

func TestHelmUninstallRefusesBeyondTheNameReviewCap(t *testing.T) {
	var manifest strings.Builder
	for index := range helmNameReviews + 1 {
		fmt.Fprintf(&manifest, "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-%d\n", index)
	}
	fake, store := newHelmFixtureWith(t, manifest.String())
	fake.denied["get configmaps/"] = true
	service := NewService(newResolver(fake.asset()))
	ctx := context.Background()
	if _, err := service.HelmUninstallPlan(ctx, "cluster-1", "apps", "web"); ipcCode(err) != ipc.CodeForbidden || !strings.Contains(err.Error(), "501 reviews") {
		t.Fatalf("err = %v", err)
	}
	if _, err := service.HelmUninstall(ctx, "cluster-1", "apps", "web", "digest", false, nil); ipcCode(err) != ipc.CodeForbidden || len(store.deletions()) != 0 {
		t.Fatalf("err = %v, deleted %v", err, store.deletions())
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.nameReviews != 0 {
		t.Fatalf("%d name reviews were sent beyond the cap", fake.nameReviews)
	}
}

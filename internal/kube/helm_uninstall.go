package kube

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	// OperationHelmUninstall is the operation and audit kind of a release uninstall.
	OperationHelmUninstall = "kube_helm_uninstall"
	// HelmResourcePolicy is the annotation whose value "keep" makes Helm leave a resource on uninstall.
	HelmResourcePolicy = "helm.sh/resource-policy"
	// HelmReleaseNameAnnotation and HelmReleaseNamespaceAnnotation name the release that owns an object; Helm sets
	// them on every object it installs.
	HelmReleaseNameAnnotation      = "meta.helm.sh/release-name"
	HelmReleaseNamespaceAnnotation = "meta.helm.sh/release-namespace"
	// helmAuditObjects caps each object list the uninstall audit row keeps.
	helmAuditObjects = 50
	// helmNameReviews caps the per-object permission reviews one plan sends when a kind-level review denies;
	// helmReviewParallelism bounds those running at once.
	helmNameReviews       = 500
	helmReviewParallelism = 8
)

// helmUninstallOrder is Helm's UninstallOrder (pkg/release/v1/util/kind_sorter.go): kinds not listed go last,
// sorted by kind, and objects of one kind keep their manifest order.
var helmUninstallOrder = []string{
	"ValidatingWebhookConfiguration", "MutatingWebhookConfiguration", "APIService", "Ingress", "IngressClass", "Service",
	"CronJob", "Job", "StatefulSet", "HorizontalPodAutoscaler", "Deployment", "ReplicaSet", "ReplicationController", "Pod",
	"DaemonSet", "RoleBindingList", "RoleBinding", "RoleList", "Role", "ClusterRoleBindingList", "ClusterRoleBinding",
	"ClusterRoleList", "ClusterRole", "CustomResourceDefinition", "PersistentVolumeClaim", "PersistentVolume",
	"StorageClass", "ConfigMap", "SecretList", "Secret", "ServiceAccount", "PodDisruptionBudget", "PodSecurityPolicy",
	"LimitRange", "ResourceQuota", "NetworkPolicy", "Namespace", "PriorityClass",
}

// HelmPlanObject is one object of the release manifest.
type HelmPlanObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	// Unserved marks an object whose kind the cluster no longer serves; there is nothing left to delete.
	Unserved bool `json:"unserved,omitempty"`
	// ClusterScoped marks an object that belongs to no namespace, such as a Namespace or a CustomResourceDefinition;
	// OutsideNamespace marks one in another namespace than the release's.
	ClusterScoped    bool `json:"clusterScoped,omitempty"`
	OutsideNamespace bool `json:"outsideNamespace,omitempty"`
	// OwnedBy is the namespace/name of the other release the object's Helm annotations name; such an object is not
	// deleted.
	OwnedBy string `json:"ownedBy,omitempty"`

	resource KubeResource
}

func (o HelmPlanObject) label() string {
	if o.Namespace != "" {
		return o.Kind + " " + o.Namespace + "/" + o.Name
	}
	return o.Kind + " " + o.Name
}

// HelmUninstallPlan is what an uninstall deletes, in order: the objects of the newest revision's manifest, then the
// storage objects of every revision, oldest first. Objects annotated helm.sh/resource-policy: keep are kept. Denied
// lists what the credentials may not delete; an uninstall with denials is refused. Wide is set when it deletes a
// cluster-scoped object or one outside the release namespace, which the uninstall must confirm separately. Digest
// binds the uninstall to this plan.
type HelmUninstallPlan struct {
	Release   string           `json:"release"`
	Namespace string           `json:"namespace"`
	Revision  int              `json:"revision"`
	Delete    []HelmPlanObject `json:"delete"`
	Keep      []HelmPlanObject `json:"keep"`
	// Foreign lists the objects of the manifest that another release owns now; they are left, and so is the
	// release storage, so the helm CLI can still see the release.
	Foreign []HelmPlanObject `json:"foreign"`
	Storage []string         `json:"storage"`
	Denied  []string         `json:"denied,omitempty"`
	Wide    bool             `json:"wide,omitempty"`
	Digest  string           `json:"digest"`
}

// HelmUninstallResult reports an uninstall. NotOwned lists objects left alone because their Helm annotations name
// another release. When an object fails or is left, the release storage is kept, so the release stays visible to
// Helm and the uninstall can be run again.
type HelmUninstallResult struct {
	Deleted        []string `json:"deleted"`
	AlreadyGone    []string `json:"alreadyGone,omitempty"`
	Kept           []string `json:"kept,omitempty"`
	NotOwned       []string `json:"notOwned,omitempty"`
	Failed         []string `json:"failed,omitempty"`
	StorageDeleted bool     `json:"storageDeleted"`
}

func uninstallRank(kind string) (int, bool) {
	for index, candidate := range helmUninstallOrder {
		if candidate == kind {
			return index, true
		}
	}
	return 0, false
}

// sortUninstall orders objects as Helm's kind sorter does with UninstallOrder.
func sortUninstall(objects []HelmPlanObject) {
	sort.SliceStable(objects, func(i, j int) bool {
		first, aok := uninstallRank(objects[i].Kind)
		second, bok := uninstallRank(objects[j].Kind)
		switch {
		case !aok && !bok:
			return objects[i].Kind < objects[j].Kind
		case !aok:
			return false
		case !bok:
			return true
		default:
			return first < second
		}
	})
}

// helmKeep reports whether the annotations ask Helm to keep the object on uninstall.
func helmKeep(object map[string]any) bool {
	metadata, _ := object["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	policy, _ := annotations[HelmResourcePolicy].(string)
	return strings.EqualFold(strings.TrimSpace(policy), "keep")
}

// helmPlan reads the release and builds its uninstall plan, with the permission check of every deletion.
func (c *client) helmPlan(ctx context.Context, namespace, release string) (HelmUninstallPlan, error) {
	refs, err := c.releaseRefs(ctx, namespace, release)
	if err != nil {
		return HelmUninstallPlan{}, err
	}
	record, err := c.readHelm(ctx, refs[0])
	if err != nil {
		return HelmUninstallPlan{}, err
	}
	if record.mismatch(refs[0]) {
		return HelmUninstallPlan{}, ipc.NewError(ipc.CodeBadParam, msg.T("The stored release names another release than its storage object; uninstall it with the helm CLI"))
	}
	plan := HelmUninstallPlan{Release: release, Namespace: namespace, Revision: refs[0].revision, Delete: []HelmPlanObject{}, Keep: []HelmPlanObject{}, Foreign: []HelmPlanObject{}}
	unreadable := ipc.NewError(ipc.CodeBadParam, msg.T("The release manifest cannot be read; uninstall it with the helm CLI"))
	objects, err := manifestObjects(record.Manifest)
	if err != nil {
		return HelmUninstallPlan{}, unreadable
	}
	// Objects whose kind the cluster serves only in another API group cannot be found reliably; they refuse the
	// uninstall like a denied deletion.
	var elsewhere []string
	for _, entry := range objects {
		if entry.err != nil {
			return HelmUninstallPlan{}, unreadable
		}
		object := entry.object
		item := HelmPlanObject{APIVersion: stringField(object, "apiVersion"), Kind: stringField(object, "kind"), Name: stringField(object, "metadata", "name"), Namespace: stringField(object, "metadata", "namespace")}
		if item.Kind == "" || item.Name == "" {
			return HelmUninstallPlan{}, unreadable
		}
		resource, err := c.resourceForKind(ctx, item.APIVersion, item.Kind)
		if err != nil && notFound(err) {
			resource, err = c.servedElsewhere(ctx, item)
			if errors.Is(err, errOtherGroup) {
				elsewhere = append(elsewhere, msg.Sprintf("%s (its kind is served only by another API group; use the helm CLI)", item.label()))
				err = nil
			}
		}
		switch {
		case err != nil && notFound(err):
			item.Unserved = true
		case err != nil:
			return HelmUninstallPlan{}, err
		default:
			item.resource = resource
			if !resource.Namespaced {
				item.Namespace = ""
				item.ClusterScoped = true
			} else if item.Namespace == "" {
				item.Namespace = namespace
			}
			if err := checkObject(resource.Resource, item.Namespace, item.Name); err != nil {
				return HelmUninstallPlan{}, err
			}
		}
		item.OutsideNamespace = item.Namespace != "" && item.Namespace != namespace
		if helmKeep(object) {
			plan.Keep = append(plan.Keep, item)
			continue
		}
		if !item.Unserved {
			live, err := c.liveOwner(ctx, item)
			switch {
			case err != nil && (notFound(err) || forbidden(err)):
				// A missing object is reported as gone when the uninstall runs; one the credentials may not read
				// is listed as denied by the permission check below.
			case err != nil:
				return HelmUninstallPlan{}, err
			default:
				item.OwnedBy = live.otherRelease(namespace, release)
			}
		}
		if item.OwnedBy != "" {
			plan.Foreign = append(plan.Foreign, item)
		} else {
			plan.Delete = append(plan.Delete, item)
		}
	}
	sortUninstall(plan.Delete)
	for _, item := range plan.Delete {
		plan.Wide = plan.Wide || (!item.Unserved && (item.ClusterScoped || item.OutsideNamespace))
	}
	// The storage goes oldest revision first, so an interrupted uninstall leaves the newest revision readable.
	storage := slices.Clone(refs)
	slices.SortStableFunc(storage, func(a, b helmRef) int { return cmp.Compare(a.revision, b.revision) })
	for _, ref := range storage {
		plan.Storage = append(plan.Storage, ref.driver+"/"+ref.object)
	}
	denied, err := c.uninstallDenied(ctx, plan, refs)
	if err != nil {
		return HelmUninstallPlan{}, err
	}
	plan.Denied = append(elsewhere, denied...)
	parts := []string{"helm-uninstall-v3", namespace, release, strconv.Itoa(plan.Revision), strconv.FormatBool(plan.Wide)}
	for _, item := range plan.Delete {
		parts = append(parts, "delete", item.APIVersion, item.Kind, item.Namespace, item.Name, strconv.FormatBool(item.Unserved),
			strconv.FormatBool(item.ClusterScoped), strconv.FormatBool(item.OutsideNamespace))
	}
	for _, item := range plan.Keep {
		parts = append(parts, "keep", item.APIVersion, item.Kind, item.Namespace, item.Name)
	}
	for _, item := range plan.Foreign {
		parts = append(parts, "foreign", item.APIVersion, item.Kind, item.Namespace, item.Name, item.OwnedBy)
	}
	parts = append(parts, plan.Storage...)
	plan.Digest = manifestDigest(parts...)
	return plan, nil
}

var errOtherGroup = errors.New("kind served by another group")

// servedElsewhere finds the kind of an object whose apiVersion the cluster no longer serves: through another version
// of its group (a release installed with policy/v1beta1 lives on under policy/v1). A kind discovery lists only in
// another group is errOtherGroup; a kind listed nowhere is not found, so nothing of it is left.
func (c *client) servedElsewhere(ctx context.Context, item HelmPlanObject) (KubeResource, error) {
	group, _, found := strings.Cut(item.APIVersion, "/")
	if !found {
		group = ""
	}
	info, err := c.discover(ctx, true)
	if err != nil {
		return KubeResource{}, err
	}
	other := false
	for _, resource := range info.Resources {
		if resource.Kind != item.Kind {
			continue
		}
		if resource.Group == group {
			return resource, nil
		}
		other = true
	}
	if other {
		return KubeResource{}, errOtherGroup
	}
	return KubeResource{}, ipc.NewError(ipc.CodeNotFound, msg.Sprintf("The cluster does not serve the kind %s", item.Kind))
}

// uninstallDenied asks the API server whether the credentials may delete every object and storage object of the
// plan. A kind the review denies is asked again object by object, since RBAC may grant a verb for named objects only;
// those reviews are capped at helmNameReviews, beyond which the plan is refused. A permission check that cannot be
// made refuses the uninstall, since it would stop part way otherwise.
func (c *client) uninstallDenied(ctx context.Context, plan HelmUninstallPlan, refs []helmRef) ([]string, error) {
	// Each object is read before it is deleted, to check its owner, so it needs get as well as delete.
	type check struct{ verb, namespace, group, resource string }
	type target struct{ name, label string }
	var checks []check
	targets := map[check][]target{}
	add := func(item check, name, label string) {
		if _, seen := targets[item]; !seen {
			checks = append(checks, item)
		}
		targets[item] = append(targets[item], target{name, label})
	}
	for _, item := range plan.Delete {
		if !item.Unserved {
			add(check{"get", item.Namespace, item.resource.Group, item.resource.Resource}, item.Name, item.label())
			add(check{"delete", item.Namespace, item.resource.Group, item.resource.Resource}, item.Name, item.label())
		}
	}
	for _, ref := range refs {
		resource := "secrets"
		if ref.driver == HelmDriverConfigMap {
			resource = "configmaps"
		}
		add(check{"delete", ref.namespace, "", resource}, ref.object, msg.Sprintf("release storage %s", ref.object))
	}
	checkFailed := func(err error) error {
		return ipc.WrapError(ipc.CodeForbidden, msg.Sprintf("The permission to uninstall cannot be checked: %s", errorText(err)), err)
	}
	// review is one per-name review: a target of a check the kind-level review denied.
	type review struct {
		check
		target
		allowed bool
	}
	var reviews []review
	for _, item := range checks {
		allowed, err := c.allowed(ctx, item.namespace, item.verb, item.group, item.resource, "")
		if err != nil {
			return nil, checkFailed(err)
		}
		if allowed {
			continue
		}
		names := map[string]bool{}
		for _, entry := range targets[item] {
			if !names[entry.name] {
				names[entry.name] = true
				reviews = append(reviews, review{check: item, target: entry})
			}
		}
	}
	if len(reviews) > helmNameReviews {
		return nil, ipc.NewError(ipc.CodeForbidden, msg.Sprintf("Your cluster permissions are granted per object; checking them for this release needs %d reviews, more than the %d allowed, so uninstall it with the helm CLI", len(reviews), helmNameReviews))
	}
	if err := reviewNames(ctx, len(reviews), func(ctx context.Context, index int) error {
		item := &reviews[index]
		allowed, err := c.allowedName(ctx, item.namespace, item.verb, item.group, item.resource, item.name)
		item.allowed = allowed
		return err
	}); err != nil {
		return nil, checkFailed(err)
	}
	type named struct {
		check
		name string
	}
	refused := map[named]bool{}
	for _, item := range reviews {
		if !item.allowed {
			refused[named{item.check, item.name}] = true
		}
	}
	var denied []string
	seen := map[string]bool{}
	for _, item := range checks {
		for _, entry := range targets[item] {
			if refused[named{item, entry.name}] && !seen[entry.label] {
				seen[entry.label] = true
				denied = append(denied, entry.label)
			}
		}
	}
	return denied, nil
}

// reviewNames runs count per-name reviews, at most helmReviewParallelism at once, and returns the first error. The
// first error cancels the context run gets, so the reviews in flight stop too.
func reviewNames(ctx context.Context, count int, run func(ctx context.Context, index int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	slots := make(chan struct{}, helmReviewParallelism)
	for index := range count {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if err := run(ctx, index); err != nil {
				once.Do(func() {
					first = err
					cancel()
				})
			}
		}()
	}
	wg.Wait()
	if first == nil && ctx.Err() != nil {
		// The caller's context ended before every review ran.
		first = context.Cause(ctx)
	}
	return first
}

func (s *Service) HelmUninstallPlan(ctx context.Context, assetID, namespace, release string) (HelmUninstallPlan, error) {
	if err := checkHelmTarget(namespace, release); err != nil {
		return HelmUninstallPlan{}, err
	}
	_, c, err := s.connect(ctx, assetID)
	if err != nil {
		return HelmUninstallPlan{}, err
	}
	plan, err := c.helmPlan(ctx, namespace, release)
	return plan, IPCError(err)
}

// wideObjects lists the plan's deletions outside the release namespace, cluster-scoped ones included.
func (p HelmUninstallPlan) wideObjects() []string {
	var wide []string
	for _, item := range p.Delete {
		if !item.Unserved && (item.ClusterScoped || item.OutsideNamespace) {
			wide = append(wide, item.APIVersion+" "+item.label())
		}
	}
	return wide
}

// HelmUninstall deletes a release as its reviewed plan says: digest must be the plan's, which is built again here so
// a release that changed since the review is refused, and a plan that reaches beyond the release namespace needs
// confirmWide. Each object is deleted only while its Helm annotations name this release. It passes the production
// guard, whose confirmation covers the objects beyond the namespace, and the audit, which keeps the plan's digest and
// what was deleted, kept and left. Rollback and hooks are not supported.
func (s *Service) HelmUninstall(ctx context.Context, assetID, namespace, release, digest string, confirmWide bool, confirmation json.RawMessage) (HelmUninstallResult, error) {
	if err := checkHelmTarget(namespace, release); err != nil {
		return HelmUninstallResult{}, err
	}
	asset, c, err := s.connect(ctx, assetID)
	if err != nil {
		return HelmUninstallResult{}, err
	}
	plan, err := c.helmPlan(ctx, namespace, release)
	if err != nil {
		return HelmUninstallResult{}, IPCError(err)
	}
	if digest == "" || plan.Digest != digest {
		return HelmUninstallResult{}, ipc.NewError(ipc.Code("conflict"), msg.T("The release changed since its uninstall was reviewed; review it again"))
	}
	if len(plan.Denied) > 0 {
		return HelmUninstallResult{}, ipc.NewError(ipc.CodeForbidden, msg.Sprintf("Your cluster permissions do not allow deleting: %s", strings.Join(plan.Denied, ", ")))
	}
	if plan.Wide && !confirmWide {
		return HelmUninstallResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("This uninstall deletes cluster-scoped objects or objects outside the release namespace; confirm them to continue"))
	}
	operation := Operation{Kind: OperationHelmUninstall, Resource: KubeResourceRef{Group: "helm.sh", Version: "v3", Resource: "releases"}, Namespace: namespace, Name: release, Manifest: plan.Digest, Objects: plan.wideObjects()}
	if s.guard != nil {
		if err := s.guard(ctx, asset, operation, confirmation); err != nil {
			return HelmUninstallResult{}, IPCError(err)
		}
	}
	result := c.uninstall(ctx, plan)
	var failure error
	if len(result.Failed) > 0 {
		failure = &helmUninstallFailed{count: len(result.Failed)}
	}
	s.auditWith(ctx, asset, operation, failure, map[string]any{"result": result.audit()})
	// The deletions that failed are in the result; when any did, the storage stays for another attempt.
	return result, nil
}

// uninstall deletes the plan's objects that this release still owns, then, when none failed, its storage.
func (c *client) uninstall(ctx context.Context, plan HelmUninstallPlan) HelmUninstallResult {
	result := HelmUninstallResult{Deleted: []string{}}
	for _, item := range plan.Keep {
		result.Kept = append(result.Kept, item.label())
	}
	for _, item := range plan.Foreign {
		result.NotOwned = append(result.NotOwned, item.label())
	}
	for _, item := range plan.Delete {
		if item.Unserved {
			result.AlreadyGone = append(result.AlreadyGone, item.label())
			continue
		}
		owned, err := c.deleteOwned(ctx, item, plan.Namespace, plan.Release)
		switch {
		case err == nil && owned:
			result.Deleted = append(result.Deleted, item.label())
		case err == nil:
			result.NotOwned = append(result.NotOwned, item.label())
		case notFound(err):
			result.AlreadyGone = append(result.AlreadyGone, item.label())
		default:
			result.Failed = append(result.Failed, item.label()+": "+errorText(err))
		}
	}
	if len(result.Failed) > 0 || len(result.NotOwned) > 0 {
		return result
	}
	for _, storage := range plan.Storage {
		driver, object, _ := strings.Cut(storage, "/")
		resource := KubeResource{Version: "v1", Resource: "secrets", Namespaced: true}
		if driver == HelmDriverConfigMap {
			resource.Resource = "configmaps"
		}
		if err := c.delete(ctx, resource, plan.Namespace, object); err != nil && !notFound(err) {
			result.Failed = append(result.Failed, msg.Sprintf("release storage %s", object)+": "+errorText(err))
			return result
		}
	}
	result.StorageDeleted = true
	return result
}

const acceptMetadata = "application/json;as=PartialObjectMetadata;v=v1;g=meta.k8s.io,application/json"

// liveObject is what an uninstall reads of an object before it deletes it.
type liveObject struct {
	Metadata struct {
		UID         string            `json:"uid"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
}

// otherRelease names the release other than the given one that the object's Helm annotations name, or is empty.
// An object without the annotations belongs to the release whose manifest lists it, as Helm decides: releases
// installed before Helm 3.2 or migrated from Helm 2 carry none.
func (o liveObject) otherRelease(namespace, release string) string {
	name, hasName := o.Metadata.Annotations[HelmReleaseNameAnnotation]
	owner, hasNamespace := o.Metadata.Annotations[HelmReleaseNamespaceAnnotation]
	if (hasName && name != release) || (hasNamespace && owner != namespace) {
		return firstOf(owner, namespace) + "/" + firstOf(name, release)
	}
	return ""
}

func forbidden(err error) bool {
	var ipcErr *ipc.Error
	return errors.As(IPCError(err), &ipcErr) && ipcErr.Code == ipc.CodeForbidden
}

func (c *client) liveOwner(ctx context.Context, item HelmPlanObject) (liveObject, error) {
	var object liveObject
	data, err := c.do(ctx, request{method: http.MethodGet, path: resourcePath(item.resource.ref(), item.resource.Namespaced, item.Namespace, item.Name, ""), accept: acceptMetadata})
	if err != nil {
		return object, err
	}
	if err := json.Unmarshal(data, &object); err != nil {
		return object, err
	}
	return object, nil
}

// deleteOwned deletes an object unless another release owns it now, and only the very object it checked: the
// deletion carries its UID as a precondition. It reports false when another release owns it.
func (c *client) deleteOwned(ctx context.Context, item HelmPlanObject, namespace, release string) (bool, error) {
	object, err := c.liveOwner(ctx, item)
	if err != nil {
		return false, err
	}
	if object.otherRelease(namespace, release) != "" {
		return false, nil
	}
	options := map[string]any{"kind": "DeleteOptions", "apiVersion": "v1", "propagationPolicy": "Background"}
	if object.Metadata.UID != "" {
		options["preconditions"] = map[string]any{"uid": object.Metadata.UID}
	}
	body, _ := json.Marshal(options)
	_, err = c.do(ctx, request{method: http.MethodDelete, path: resourcePath(item.resource.ref(), item.resource.Namespaced, item.Namespace, item.Name, ""), body: body, contentType: acceptJSON})
	return err == nil, err
}

// audit is what the audit row keeps of a result: counts and the objects, capped, without error details or values.
func (r HelmUninstallResult) audit() map[string]any {
	capped := func(items []string) []string {
		if len(items) > helmAuditObjects {
			return items[:helmAuditObjects]
		}
		return items
	}
	failed := make([]string, 0, len(r.Failed))
	for _, item := range r.Failed {
		label, _, _ := strings.Cut(item, ": ")
		failed = append(failed, label)
	}
	return map[string]any{
		"counts": map[string]int{
			"deleted": len(r.Deleted), "alreadyGone": len(r.AlreadyGone), "kept": len(r.Kept), "notOwned": len(r.NotOwned), "failed": len(r.Failed),
		},
		"deleted": capped(r.Deleted), "alreadyGone": capped(r.AlreadyGone), "kept": capped(r.Kept), "notOwned": capped(r.NotOwned),
		"failed": capped(failed), "storageDeleted": r.StorageDeleted,
	}
}

type helmUninstallFailed struct{ count int }

func (e *helmUninstallFailed) Error() string {
	return fmt.Sprintf("%d objects could not be deleted", e.count)
}

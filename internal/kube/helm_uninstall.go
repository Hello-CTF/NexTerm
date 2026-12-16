package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	// OperationHelmUninstall is the operation and audit kind of a release uninstall.
	OperationHelmUninstall = "kube_helm_uninstall"
	// HelmResourcePolicy is the annotation whose value "keep" makes Helm leave a resource on uninstall.
	HelmResourcePolicy = "helm.sh/resource-policy"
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

	resource KubeResource
}

func (o HelmPlanObject) label() string {
	if o.Namespace != "" {
		return o.Kind + " " + o.Namespace + "/" + o.Name
	}
	return o.Kind + " " + o.Name
}

// HelmUninstallPlan is what an uninstall deletes, in order: the objects of the newest revision's manifest, then the
// storage objects of every revision. Objects annotated helm.sh/resource-policy: keep are kept. Denied lists what the
// credentials may not delete; an uninstall with denials is refused. Digest binds the uninstall to this plan.
type HelmUninstallPlan struct {
	Release   string           `json:"release"`
	Namespace string           `json:"namespace"`
	Revision  int              `json:"revision"`
	Delete    []HelmPlanObject `json:"delete"`
	Keep      []HelmPlanObject `json:"keep"`
	Storage   []string         `json:"storage"`
	Denied    []string         `json:"denied,omitempty"`
	Digest    string           `json:"digest"`
}

// HelmUninstallResult reports an uninstall. When an object fails, the release storage is kept, so the uninstall
// can be run again.
type HelmUninstallResult struct {
	Deleted        []string `json:"deleted"`
	AlreadyGone    []string `json:"alreadyGone,omitempty"`
	Kept           []string `json:"kept,omitempty"`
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
	plan := HelmUninstallPlan{Release: release, Namespace: namespace, Revision: refs[0].revision, Delete: []HelmPlanObject{}, Keep: []HelmPlanObject{}}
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
			} else if item.Namespace == "" {
				item.Namespace = namespace
			}
			if err := checkObject(resource.Resource, item.Namespace, item.Name); err != nil {
				return HelmUninstallPlan{}, err
			}
		}
		if helmKeep(object) {
			plan.Keep = append(plan.Keep, item)
		} else {
			plan.Delete = append(plan.Delete, item)
		}
	}
	sortUninstall(plan.Delete)
	for _, ref := range refs {
		plan.Storage = append(plan.Storage, ref.driver+"/"+ref.object)
	}
	sort.Strings(plan.Storage)
	denied, err := c.uninstallDenied(ctx, plan, refs)
	if err != nil {
		return HelmUninstallPlan{}, err
	}
	plan.Denied = append(elsewhere, denied...)
	parts := []string{"helm-uninstall-v1", namespace, release, strconv.Itoa(plan.Revision)}
	for _, item := range plan.Delete {
		parts = append(parts, "delete", item.APIVersion, item.Kind, item.Namespace, item.Name, strconv.FormatBool(item.Unserved))
	}
	for _, item := range plan.Keep {
		parts = append(parts, "keep", item.APIVersion, item.Kind, item.Namespace, item.Name)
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
// plan. A permission check that cannot be made refuses the uninstall, since it would stop part way otherwise.
func (c *client) uninstallDenied(ctx context.Context, plan HelmUninstallPlan, refs []helmRef) ([]string, error) {
	type check struct{ namespace, group, resource string }
	var checks []check
	labels := map[check][]string{}
	add := func(item check, label string) {
		if _, seen := labels[item]; !seen {
			checks = append(checks, item)
		}
		labels[item] = append(labels[item], label)
	}
	for _, item := range plan.Delete {
		if !item.Unserved {
			add(check{item.Namespace, item.resource.Group, item.resource.Resource}, item.label())
		}
	}
	for _, ref := range refs {
		resource := "secrets"
		if ref.driver == HelmDriverConfigMap {
			resource = "configmaps"
		}
		add(check{ref.namespace, "", resource}, msg.Sprintf("release storage %s", ref.object))
	}
	var denied []string
	for _, item := range checks {
		allowed, err := c.allowed(ctx, item.namespace, "delete", item.group, item.resource, "")
		if err != nil {
			return nil, ipc.WrapError(ipc.CodeForbidden, msg.Sprintf("The permission to uninstall cannot be checked: %s", errorText(err)), err)
		}
		if !allowed {
			denied = append(denied, labels[item]...)
		}
	}
	return denied, nil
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

// HelmUninstall deletes a release as its reviewed plan says: digest must be the plan's, which is built again here so
// a release that changed since the review is refused. It passes the production guard and the audit, which keeps
// the plan's digest. Rollback and hooks are not supported.
func (s *Service) HelmUninstall(ctx context.Context, assetID, namespace, release, digest string, confirmation json.RawMessage) (HelmUninstallResult, error) {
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
	operation := Operation{Kind: OperationHelmUninstall, Resource: KubeResourceRef{Group: "helm.sh", Version: "v3", Resource: "releases"}, Namespace: namespace, Name: release, Manifest: plan.Digest}
	result := HelmUninstallResult{Deleted: []string{}}
	err = s.mutate(ctx, asset, operation, confirmation, func() error {
		for _, item := range plan.Keep {
			result.Kept = append(result.Kept, item.label())
		}
		for _, item := range plan.Delete {
			if item.Unserved {
				result.AlreadyGone = append(result.AlreadyGone, item.label())
				continue
			}
			err := c.delete(ctx, item.resource, item.Namespace, item.Name)
			switch {
			case err == nil:
				result.Deleted = append(result.Deleted, item.label())
			case notFound(err):
				result.AlreadyGone = append(result.AlreadyGone, item.label())
			default:
				result.Failed = append(result.Failed, item.label()+": "+errorText(err))
			}
		}
		if len(result.Failed) > 0 {
			return &helmUninstallFailed{count: len(result.Failed)}
		}
		for _, storage := range plan.Storage {
			driver, object, _ := strings.Cut(storage, "/")
			resource := KubeResource{Version: "v1", Resource: "secrets", Namespaced: true}
			if driver == HelmDriverConfigMap {
				resource.Resource = "configmaps"
			}
			if err := c.delete(ctx, resource, namespace, object); err != nil && !notFound(err) {
				return fmt.Errorf("delete release storage %s: %w", object, err)
			}
		}
		result.StorageDeleted = true
		return nil
	})
	var failed *helmUninstallFailed
	if errors.As(err, &failed) {
		// The deletions that failed are in the result; the storage stays for another attempt.
		return result, nil
	}
	if err != nil {
		return HelmUninstallResult{}, err
	}
	return result, nil
}

type helmUninstallFailed struct{ count int }

func (e *helmUninstallFailed) Error() string {
	return fmt.Sprintf("%d objects could not be deleted", e.count)
}
